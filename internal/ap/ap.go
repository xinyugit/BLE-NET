// Package ap 封装基于 NetworkManager 的 WiFi 操作：扫描、开启配网热点、切回客户端连接。
package ap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"w102d-netd/internal/syspaths"
)

// Network 扫描到的一个 SSID
type Network struct {
	SSID     string `json:"ssid"`
	Signal   int    `json:"signal"`
	Security string `json:"security"`
	InUse    bool   `json:"in_use"`
}

// Manager WiFi 管理器
type Manager struct {
	Iface   string
	APConn  string
	STAConn string
	Addr    string
	Log     *slog.Logger
}

// New 使用设备默认参数创建管理器
func New(log *slog.Logger) *Manager {
	return &Manager{
		Iface:   syspaths.WifiIface,
		APConn:  syspaths.APConnName,
		STAConn: syspaths.STAConnName,
		Addr:    syspaths.APCIDR,
		Log:     log,
	}
}

// run 执行外部命令并返回合并输出
func (m *Manager) run(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, name, args...)
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if cctx.Err() == context.DeadlineExceeded {
			return text, fmt.Errorf("%s %s 超时", name, strings.Join(args, " "))
		}
		return text, fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return text, nil
}

// Scan 扫描周边 SSID。
// 注意：本机驱动在 AP 模式下扫描基本失效（列表不刷新），因此必须在开热点之前完成扫描；
// 热点已开启时只做一次轻量尝试，供页面「重新扫描」使用。
func (m *Manager) Scan(ctx context.Context, rescan bool) ([]Network, error) {
	if !rescan {
		return m.list(ctx)
	}
	if mode, err := m.Mode(ctx); err == nil && strings.EqualFold(mode, "AP") {
		_, _ = m.run(ctx, 15*time.Second, "nmcli", "device", "wifi", "rescan")
		time.Sleep(2 * time.Second)
		return m.list(ctx)
	}

	// 若 NetworkManager 里已有较完整的结果，直接复用，避免拖慢进入热点
	best, _ := m.list(ctx)
	if len(best) >= 3 {
		return best, nil
	}
	// 只做一轮补扫：长时间扫描会拖慢进入热点，且本机驱动对扫描很敏感
	_, _ = m.run(ctx, 15*time.Second, "nmcli", "device", "wifi", "rescan")
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(1500 * time.Millisecond)
		nets, err := m.list(ctx)
		if err != nil {
			continue
		}
		if len(nets) > len(best) {
			best = nets
		}
		if len(best) >= 4 {
			break
		}
	}
	if len(best) == 0 {
		return nil, errors.New("未扫描到任何 WiFi")
	}
	return best, nil
}

func (m *Manager) list(ctx context.Context) ([]Network, error) {
	out, err := m.run(ctx, 40*time.Second, "nmcli", "--mode", "multiline",
		"--fields", "IN-USE,SSID,SIGNAL,SECURITY", "device", "wifi", "list")
	if err != nil {
		return nil, fmt.Errorf("读取扫描结果失败: %w (%s)", err, out)
	}

	type item struct {
		inUse    bool
		ssid     string
		signal   int
		security string
	}
	var items []*item
	var cur *item
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimRight(raw, "\r")
		if strings.TrimSpace(line) == "" {
			if cur != nil {
				items = append(items, cur)
				cur = nil
			}
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k == "IN-USE" {
			// multiline 模式下记录之间没有空行，IN-USE 即为新记录的开始
			if cur != nil {
				items = append(items, cur)
			}
			cur = &item{inUse: v == "*"}
			continue
		}
		if cur == nil {
			continue
		}
		switch k {
		case "SSID":
			cur.ssid = v
		case "SIGNAL":
			cur.signal, _ = strconv.Atoi(v)
		case "SECURITY":
			cur.security = v
		}
	}
	if cur != nil {
		items = append(items, cur)
	}

	best := make(map[string]Network)
	var order []string
	for _, it := range items {
		if it.ssid == "" {
			continue
		}
		n := Network{SSID: it.ssid, Signal: it.signal, Security: it.security, InUse: it.inUse}
		if prev, ok := best[n.SSID]; ok {
			if n.Signal > prev.Signal {
				best[n.SSID] = n
			}
			continue
		}
		best[n.SSID] = n
		order = append(order, n.SSID)
	}
	res := make([]Network, 0, len(order))
	for _, ssid := range order {
		res = append(res, best[ssid])
	}
	return res, nil
}

// CurrentSSID 返回 wlan0 当前关联的 SSID（未连接时返回空串）
func (m *Manager) CurrentSSID(ctx context.Context) string {
	out, err := m.run(ctx, 10*time.Second, "iw", "dev", m.Iface, "link")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "SSID:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// Mode 返回 iw 报告的网卡模式（AP / managed / ...）
func (m *Manager) Mode(ctx context.Context) (string, error) {
	out, err := m.run(ctx, 10*time.Second, "iw", "dev", m.Iface, "info")
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "type "); ok {
			return strings.TrimSpace(v), nil
		}
	}
	return "", errors.New("未找到网卡模式")
}

// DeviceState 返回 NetworkManager 的设备状态，例如 "100 (connected)"
func (m *Manager) DeviceState(ctx context.Context) (string, error) {
	out, err := m.run(ctx, 15*time.Second, "nmcli", "--get-values", "GENERAL.STATE", "device", "show", m.Iface)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// ActiveConnection 返回网卡当前激活的连接名
func (m *Manager) ActiveConnection(ctx context.Context) string {
	out, err := m.run(ctx, 15*time.Second, "nmcli", "--get-values", "GENERAL.CONNECTION", "device", "show", m.Iface)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// Connect 在写入 STA keyfile 后，直接激活连接到指定 ssid，不重启设备。
// wlan0 与配网用的蓝牙 PAN（br0）相互独立，切换 wlan0 不会中断手机访问页面。
func (m *Manager) Connect(ctx context.Context, ssid string) error {
	// 让 NetworkManager 重新加载连接文件，感知刚写入/修改的 keyfile
	if _, err := m.run(ctx, 12*time.Second, "nmcli", "connection", "reload"); err != nil {
		m.Log.Warn("nmcli connection reload 失败，继续尝试激活", "err", err)
	}

	out, err := m.run(ctx, 30*time.Second, "nmcli", "connection", "up", m.STAConn)
	// 密码错误时 nmcli 的提示（"Secrets were required"）落在输出文本里
	secretFail := err != nil && (strings.Contains(err.Error(), "Secrets were required") || strings.Contains(out, "Secrets were required"))
	if err != nil {
		// 密码错误：原样上报以便上层给出友好提示，不再尝试其它方式
		if secretFail {
			return fmt.Errorf("激活连接失败: %w (%s)", err, out)
		}
		// 其它失败（如上一次失败导致的 backoff/超时）改用 device connect 绕过
		m.Log.Warn("connection up 未成功，尝试 device connect 绕过 backoff", "err", err)
		if _, err2 := m.run(ctx, 30*time.Second, "nmcli", "device", "connect", m.Iface); err2 != nil {
			return fmt.Errorf("激活连接失败: %w (%s)", err, out)
		}
	}

	// 确认确实关联到了目标 SSID（nmcli up 成功但漫游到别的 BSSID 等情况也校验一下）
	deadline := time.Now().Add(12 * time.Second)
	for {
		if m.CurrentSSID(ctx) == ssid {
			return nil
		}
		if !time.Now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	if cur := m.CurrentSSID(ctx); cur != "" {
		return fmt.Errorf("已连接到 %s，而非目标 %s", cur, ssid)
	}
	return fmt.Errorf("连接未在限定时间内建立，请检查密码或信号后重试")
}

// ReloadConnections 让 NetworkManager 重新从磁盘加载连接文件。
func (m *Manager) ReloadConnections(ctx context.Context) error {
	_, err := m.run(ctx, 12*time.Second, "nmcli", "connection", "reload")
	return err
}

// ActivateDevice 让 NetworkManager 为 wlan0 选择并激活最合适的连接。
// 相比 connection up，它能绕过上一次失败留下的 backoff 状态，用于回滚后恢复旧连接。
func (m *Manager) ActivateDevice(ctx context.Context) error {
	out, err := m.run(ctx, 40*time.Second, "nmcli", "device", "connect", m.Iface)
	if err != nil {
		return fmt.Errorf("激活网卡失败: %w (%s)", err, out)
	}
	return nil
}

// IPAddr 返回 wlan0 当前的 IPv4 地址（不含掩码），尚未通过 DHCP 取得时返回空串。
func (m *Manager) IPAddr(ctx context.Context) string {
	out, err := m.run(ctx, 8*time.Second, "nmcli", "--get-values", "IP4.ADDRESS", "device", "show", m.Iface)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if ip, _, ok := strings.Cut(line, "/"); ok {
			return ip
		}
		return line
	}
	return ""
}
