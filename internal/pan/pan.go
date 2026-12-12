// Package pan 用蓝牙 PAN(NAP) 给手机提供一条 IP 通道：
// 创建 br0 网桥 → 注册 BlueZ NAP 服务 → 在 br0 上跑 DHCP，
// 手机配对并启用「互联网访问」后即可通过 192.168.88.1 访问设备网页。
package pan

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"

	"w102d-netd/internal/syspaths"
)

const (
	// BridgeName 蓝牙 PAN 使用的网桥
	BridgeName = "br0"
	// BridgeCIDR 设备在 PAN 网络中的地址
	BridgeCIDR = syspaths.APCIDR
	// Addr 设备在 PAN 网络中的 IP
	Addr = syspaths.APAddr

	confPath  = "/run/w102d/dnsmasq-br0.conf"
	logPath   = "/run/w102d/dnsmasq-br0.log"
	agentPath = dbus.ObjectPath("/org/w102d/agent")
	bluezName = "org.bluez"
)

// Server PAN 服务管理器
type Server struct {
	Log *slog.Logger

	mu      sync.Mutex
	conn    *dbus.Conn
	adapter dbus.ObjectPath
	agent   *agent
	started bool
}

// New 创建 PAN 服务
func New(log *slog.Logger) *Server { return &Server{Log: log} }

// Start 建立网桥、注册 NAP 服务并启动 DHCP
func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return nil
	}

	if err := ensureBridge(ctx); err != nil {
		return err
	}
	if err := s.startDHCP(ctx); err != nil {
		s.Log.Warn("启动 PAN DHCP 失败", "err", err)
	}

	conn, err := dbus.SystemBusPrivate()
	if err != nil {
		return fmt.Errorf("连接系统总线失败: %w", err)
	}
	if err := conn.Auth(nil); err != nil {
		conn.Close()
		return fmt.Errorf("D-Bus 认证失败: %w", err)
	}
	if err := conn.Hello(); err != nil {
		conn.Close()
		return fmt.Errorf("D-Bus Hello 失败: %w", err)
	}

	adapter, err := findAdapter(conn)
	if err != nil {
		conn.Close()
		return err
	}

	// 打开适配器并允许配对
	_ = conn.Object(bluezName, adapter).Call("org.freedesktop.DBus.Properties.Set", 0,
		"org.bluez.Adapter1", "Powered", dbus.MakeVariant(true)).Err
	_ = conn.Object(bluezName, adapter).Call("org.freedesktop.DBus.Properties.Set", 0,
		"org.bluez.Adapter1", "Pairable", dbus.MakeVariant(true)).Err

	// 注册免确认配对代理，手机端只需点一下配对
	ag := &agent{}
	if err := conn.Export(ag, agentPath, "org.bluez.Agent1"); err != nil {
		conn.Close()
		return fmt.Errorf("导出配对代理失败: %w", err)
	}
	if err := conn.Object(bluezName, "/org/bluez").Call("org.bluez.AgentManager1.RegisterAgent", 0,
		agentPath, "NoInputNoOutput").Err; err != nil {
		s.Log.Warn("注册配对代理失败", "err", err)
	}
	_ = conn.Object(bluezName, "/org/bluez").Call("org.bluez.AgentManager1.RequestDefaultAgent", 0, agentPath).Err

	// 注册 NAP 服务（uuid 只能是 nap 或 gn）
	_ = conn.Object(bluezName, adapter).Call("org.bluez.NetworkServer1.Unregister", 0, "nap").Err
	if err := conn.Object(bluezName, adapter).Call("org.bluez.NetworkServer1.Register", 0,
		"nap", BridgeName).Err; err != nil {
		conn.Close()
		return fmt.Errorf("注册 NAP 服务失败: %w", err)
	}

	s.conn = conn
	s.adapter = adapter
	s.agent = ag
	s.started = true
	s.Log.Info("蓝牙 PAN 已开启", "bridge", BridgeName, "addr", Addr)
	return nil
}

// Stop 关闭 PAN 服务
func (s *Server) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started {
		return
	}
	_ = s.conn.Object(bluezName, s.adapter).Call("org.bluez.NetworkServer1.Unregister", 0, "nap").Err
	_ = s.conn.Object(bluezName, "/org/bluez").Call("org.bluez.AgentManager1.UnregisterAgent", 0, agentPath).Err
	s.conn.Close()
	s.conn = nil
	s.started = false
	s.stopDHCP()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _ = run(ctx, "ip", "link", "del", BridgeName)
	s.Log.Info("蓝牙 PAN 已关闭")
}

// Running 是否已开启
func (s *Server) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started
}

func ensureBridge(ctx context.Context) error {
	if out, err := run(ctx, "ip", "link", "show", BridgeName); err == nil {
		_ = out
	} else {
		if out, err := run(ctx, "ip", "link", "add", "name", BridgeName, "type", "bridge"); err != nil {
			return fmt.Errorf("创建网桥失败: %w (%s)", err, out)
		}
	}
	_, _ = run(ctx, "ip", "addr", "add", BridgeCIDR, "dev", BridgeName)
	if out, err := run(ctx, "ip", "link", "set", BridgeName, "up"); err != nil {
		return fmt.Errorf("启用网桥失败: %w (%s)", err, out)
	}
	return nil
}

func (s *Server) startDHCP(ctx context.Context) error {
	if _, err := exec.LookPath("dnsmasq"); err != nil {
		return fmt.Errorf("未安装 dnsmasq: %w", err)
	}
	if err := os.MkdirAll("/run/w102d", 0o755); err != nil {
		return err
	}
	conf := strings.Join([]string{
		"# 由 w102d-netd 自动生成",
		"interface=" + BridgeName,
		"bind-dynamic",
		"port=0",
		"dhcp-range=" + syspaths.APDHCPRange,
		"dhcp-option=3," + Addr,
		"dhcp-option=6," + Addr,
		"dhcp-authoritative",
		"log-dhcp",
		"log-facility=" + logPath,
		"",
	}, "\n")
	if err := os.WriteFile(confPath, []byte(conf), 0o600); err != nil {
		return err
	}
	s.stopDHCP()
	if out, err := run(ctx, "dnsmasq", "--conf-file="+confPath); err != nil {
		return fmt.Errorf("启动 dnsmasq 失败: %w (%s)", err, out)
	}
	return nil
}

func (s *Server) stopDHCP() {
	_ = exec.Command("pkill", "-f", "dnsmasq --conf-file="+confPath).Run()
}

func findAdapter(conn *dbus.Conn) (dbus.ObjectPath, error) {
	var managed map[dbus.ObjectPath]map[string]map[string]dbus.Variant
	if err := conn.Object(bluezName, "/").Call("org.freedesktop.DBus.ObjectManager.GetManagedObjects", 0).
		Store(&managed); err != nil {
		return "", fmt.Errorf("枚举 BlueZ 对象失败: %w", err)
	}
	for path, ifaces := range managed {
		if _, ok := ifaces["org.bluez.Adapter1"]; ok {
			return path, nil
		}
	}
	return "", fmt.Errorf("未找到蓝牙适配器（bluetooth.service 是否运行？）")
}

func run(ctx context.Context, name string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// agent 免确认配对代理，手机侧只需点「配对」
type agent struct{}

// Release 实现 org.bluez.Agent1.Release
func (a *agent) Release() *dbus.Error { return nil }

// pinCode 传统配对（非 SSP）时使用的固定 PIN
const pinCode = "1234"

// RequestPinCode 返回固定 PIN（老设备用）
func (a *agent) RequestPinCode(device dbus.ObjectPath) (string, *dbus.Error) { return pinCode, nil }

// DisplayPinCode 忽略
func (a *agent) DisplayPinCode(device dbus.ObjectPath, pincode string) *dbus.Error { return nil }

// RequestPasskey 返回 0
func (a *agent) RequestPasskey(device dbus.ObjectPath) (uint32, *dbus.Error) { return 0, nil }

// DisplayPasskey 忽略
func (a *agent) DisplayPasskey(device dbus.ObjectPath, passkey uint32, entered uint16) *dbus.Error {
	return nil
}

// RequestConfirmation 自动确认
func (a *agent) RequestConfirmation(device dbus.ObjectPath, passkey uint32) *dbus.Error { return nil }

// RequestAuthorization 自动授权
func (a *agent) RequestAuthorization(device dbus.ObjectPath) *dbus.Error { return nil }

// AuthorizeService 自动授权服务
func (a *agent) AuthorizeService(device dbus.ObjectPath, uuid string) *dbus.Error { return nil }

// Cancel 忽略
func (a *agent) Cancel() *dbus.Error { return nil }
