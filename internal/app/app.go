// Package app 负责整体编排：开机常开蓝牙 PAN 与配网/状态页面，处理按键长按动作，
// 以及把配网结果落地到 NetworkManager。
package app

import (
	"context"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"time"

	"w102d-netd/internal/ap"
	"w102d-netd/internal/auth"
	"w102d-netd/internal/config"
	"w102d-netd/internal/key"
	"w102d-netd/internal/netcfg"
	"w102d-netd/internal/pan"
	"w102d-netd/internal/portal"
	"w102d-netd/internal/sysinfo"
	"w102d-netd/internal/syspaths"
)

// App 配网与状态服务
type App struct {
	cfg     *config.Store
	ap      *ap.Manager
	pan     *pan.Server
	portal  *portal.Server
	keys    *key.Watcher
	pass    *auth.Store
	log     *slog.Logger
	dryRun  bool
	version string

	mu          sync.RWMutex
	pendingSSID string
	prevKeyfile []byte // 写入新配置前的旧 keyfile，应用失败时回滚
}

// New 创建应用
func New(cfg *config.Store, log *slog.Logger, version string, dryRun bool) *App {
	return &App{
		cfg:     cfg,
		ap:      ap.New(log),
		pan:     pan.New(log),
		keys:    key.New(key.DefaultConfig(), log),
		pass:    auth.New(syspaths.AdminPassFile),
		log:     log,
		dryRun:  dryRun,
		version: version,
	}
}

// Run 启动常驻服务：蓝牙 PAN 与网页常开，同时监听按键长按动作。
func (a *App) Run(ctx context.Context) error {
	if ssid := a.ap.CurrentSSID(ctx); ssid != "" {
		a.log.Info("当前 wlan0 已连接", "ssid", ssid)
	}

	// 首次运行用默认密码创建密码文件；仍是默认密码时提示尽快修改
	if err := a.pass.Ensure(); err != nil {
		a.log.Error("初始化管理密码失败", "err", err)
	} else if a.pass.IsDefault() {
		a.log.Warn("管理密码仍为默认值，建议在页面中修改")
	}

	go a.startPortal(ctx)

	events := make(chan key.Event, 8)
	errCh := make(chan error, 1)
	go func() {
		if err := a.keys.Run(ctx, events); err != nil {
			errCh <- err
		}
	}()

	for {
		select {
		case <-ctx.Done():
			a.shutdown()
			return nil
		case err := <-errCh:
			return fmt.Errorf("按键监听异常退出: %w", err)
		case ev := <-events:
			a.handleKey(ev)
		}
	}
}

// startPortal 建立蓝牙 PAN（失败会重试）并启动网页服务。
// 网页监听所有接口，因此手机走蓝牙 PAN（192.168.88.x）或同一局域网（w102d.local）都能访问。
func (a *App) startPortal(ctx context.Context) {
	for attempt := 1; attempt <= 12; attempt++ {
		if ctx.Err() != nil {
			return
		}
		if err := a.pan.Start(ctx); err == nil {
			break
		} else {
			a.log.Warn("蓝牙 PAN 启动失败，稍后重试", "attempt", attempt, "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}

	addr := ":" + syspaths.PortalPort
	srv, err := portal.Start(addr, a, a.pass, a.log)
	if err != nil {
		a.log.Error("启动网页服务失败", "err", err)
		return
	}
	a.mu.Lock()
	a.portal = srv
	a.mu.Unlock()
	a.log.Info("配网与状态页面已就绪", "url", "http://w102d.local:"+syspaths.PortalPort, "pan", pan.Addr)
}

func (a *App) handleKey(ev key.Event) {
	a.log.Info("收到按键事件", "event", ev.String())
	if a.dryRun {
		a.log.Info("dry-run 模式：忽略按键动作", "event", ev.String())
		return
	}
	switch ev {
	case key.Reboot:
		a.log.Info("长按 5 秒：重启设备")
		a.Reboot()
	case key.PowerOff:
		a.log.Info("长按 10 秒：关闭设备")
		a.PowerOff()
	}
}

// Reboot 异步重启设备（先让 HTTP 响应返回）。
func (a *App) Reboot() {
	if a.dryRun {
		a.log.Info("dry-run 模式：忽略重启")
		return
	}
	go func() {
		time.Sleep(800 * time.Millisecond)
		a.systemctl("reboot")
	}()
}

// PowerOff 异步关机（先让 HTTP 响应返回）。
func (a *App) PowerOff() {
	if a.dryRun {
		a.log.Info("dry-run 模式：忽略关机")
		return
	}
	go func() {
		time.Sleep(800 * time.Millisecond)
		a.systemctl("poweroff")
	}()
}

func (a *App) systemctl(action string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", action, "--no-block").CombinedOutput()
	if err != nil {
		a.log.Error("执行 systemctl 失败", "action", action, "err", err, "out", string(out))
	}
}

// Scan 扫描周边 WiFi。
func (a *App) Scan(ctx context.Context) ([]ap.Network, error) {
	nets, err := a.ap.Scan(ctx, true)
	if err != nil {
		return nil, err
	}
	return a.filterOwnSSID(nets), nil
}

// Status 返回当前 WiFi SSID 与配置中的热点名。
func (a *App) Status() (upSSID, hotspotSSID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return a.ap.CurrentSSID(ctx), a.cfg.Get().HotspotSSID
}

// CurrentIP 返回 wlan0 当前 IPv4。
func (a *App) CurrentIP() string {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	return a.ap.IPAddr(ctx)
}

// System 采集设备信息与各接口状态。
func (a *App) System(ctx context.Context) (sysinfo.Info, error) {
	return sysinfo.Collect(a.version), nil
}

// SaveWiFi 保存要连接的 WiFi 到 NetworkManager 连接文件。
func (a *App) SaveWiFi(ssid, psk string) error {
	if ssid == "" {
		return fmt.Errorf("ssid 不能为空")
	}
	prev, _ := netcfg.SnapshotSTAKeyfile()
	if err := netcfg.WriteSTAKeyfile(ssid, psk, ""); err != nil {
		return fmt.Errorf("写入连接配置失败: %w", err)
	}
	a.mu.Lock()
	a.pendingSSID = ssid
	a.prevKeyfile = prev
	a.mu.Unlock()
	a.log.Info("配网：已保存 WiFi", "ssid", ssid)
	return nil
}

// ApplyWiFi 直接激活已保存的 STA 连接，不重启设备，也不关闭网页服务。
// 返回连接后 wlan0 的 IPv4（可能为空：DHCP 尚未完成）。
func (a *App) ApplyWiFi(ctx context.Context) (string, error) {
	a.mu.RLock()
	ssid := a.pendingSSID
	a.mu.RUnlock()
	if ssid == "" {
		return "", fmt.Errorf("没有待应用的 WiFi 配置")
	}
	a.log.Info("正在切换 WiFi（不重启）", "ssid", ssid)
	if err := a.ap.Connect(ctx, ssid); err != nil {
		a.log.Warn("切换 WiFi 失败，保留配网通道供重试", "err", err)
		a.rollbackPrevKeyfile()
		if strings.Contains(err.Error(), "Secrets were required") {
			return "", fmt.Errorf("WiFi 密码不正确，请重新输入")
		}
		return "", fmt.Errorf("连接失败，请检查 WiFi 名称、密码或信号后重试")
	}
	ip := a.waitIP(ctx, 8*time.Second)
	a.log.Info("WiFi 已连接", "ssid", ssid, "ip", ip)
	return ip, nil
}

// waitIP 轮询直到 wlan0 拿到 IPv4 或超时。
func (a *App) waitIP(ctx context.Context, timeout time.Duration) string {
	deadline := time.Now().Add(timeout)
	for {
		if ip := a.ap.IPAddr(ctx); ip != "" {
			return ip
		}
		if !time.Now().Before(deadline) {
			return ""
		}
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// rollbackPrevKeyfile 应用失败时把 keyfile 还原到写入前的版本，并尝试恢复旧连接。
func (a *App) rollbackPrevKeyfile() {
	a.mu.Lock()
	prev := a.prevKeyfile
	a.mu.Unlock()
	if len(prev) == 0 {
		return
	}
	if err := netcfg.RestoreSTAKeyfile(prev); err != nil {
		a.log.Warn("回滚上一份 keyfile 失败", "err", err)
		return
	}
	a.log.Info("连接失败，已回滚到上一份 WiFi 配置")
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	_ = a.ap.ReloadConnections(ctx)
	if err := a.ap.ActivateDevice(ctx); err != nil {
		a.log.Warn("回滚后恢复旧 WiFi 失败", "err", err)
		return
	}
	a.log.Info("已恢复到上一份 WiFi 连接")
}

func (a *App) shutdown() {
	a.mu.Lock()
	srv := a.portal
	a.portal = nil
	a.mu.Unlock()
	if srv != nil {
		srv.Stop()
	}
	a.pan.Stop()
}

// filterOwnSSID 过滤掉本机可能广播的名，避免用户误选。
func (a *App) filterOwnSSID(nets []ap.Network) []ap.Network {
	own := a.cfg.Get().HotspotSSID
	out := make([]ap.Network, 0, len(nets))
	for _, n := range nets {
		if n.SSID == own {
			continue
		}
		out = append(out, n)
	}
	return out
}
