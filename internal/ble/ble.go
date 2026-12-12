// Package ble 用 BlueZ D-Bus 接口实现 BLE GATT 配网服务。
// 手机（nRF Connect 等通用 BLE 调试 App）写入命令特征值，设备通过通知特征值分块返回文本结果。
//
// 协议（UTF-8 文本，按行）：
//
//	help                                  → 命令帮助
//	status                                → 当前 WiFi / 热点配置
//	scan                                  → 扫描附近 WiFi，返回 NET 行
//	wifi <ssid>|<psk>                     → 保存要连接的 WiFi（psk 留空表示开放网络）
//	hotspot <ssid>|<psk>                  → 保存配网热点名称/密码（供后续使用）
//	save                                  → 应用配置并直接连接 WiFi（不重启）
//	reboot                                → 直接重启设备
package ble

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"

	"w102d-netd/internal/ap"
)

const (
	svcUUID = "9e5d1e00-9c4f-4b1e-9e6a-1c2b3a4d5e60"
	cmdUUID = "9e5d1e01-9c4f-4b1e-9e6a-1c2b3a4d5e60"
	rspUUID = "9e5d1e02-9c4f-4b1e-9e6a-1c2b3a4d5e60"

	appPath = dbus.ObjectPath("/org/w102d/gatt")
	svcPath = dbus.ObjectPath("/org/w102d/gatt/service0")
	cmdPath = dbus.ObjectPath("/org/w102d/gatt/service0/cmd")
	rspPath = dbus.ObjectPath("/org/w102d/gatt/service0/rsp")
	advPath = dbus.ObjectPath("/org/w102d/advertisement0")

	bluezName      = "org.bluez"
	gattMgrIface   = "org.bluez.GattManager1"
	advMgrIface    = "org.bluez.LEAdvertisingManager1"
	maxNotifyBytes = 20
)

// Backend 由 app 实现，提供配网所需的业务能力
type Backend interface {
	Scan(ctx context.Context) ([]ap.Network, error)
	Status() (upSSID, hotspotSSID string)
	CurrentIP() string
	SaveWiFi(ssid, psk string) error
	ApplyWiFi(ctx context.Context) (string, error)
	SaveHotspot(ssid, psk string) error
	RequestReboot()
}

// Server BLE 配网服务
type Server struct {
	backend Backend
	log     *slog.Logger

	mu      sync.Mutex
	conn    *dbus.Conn
	adapter dbus.ObjectPath
	cmd     *cmdChar
	rsp     *rspChar
	running bool

	handlerMu sync.Mutex
}

// New 创建 BLE 服务
func New(backend Backend, log *slog.Logger) *Server {
	return &Server{backend: backend, log: log}
}

// Start 注册 GATT 服务并开始广播
func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return nil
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

	// 确保适配器已上电
	if err := conn.Object(bluezName, adapter).Call("org.freedesktop.DBus.Properties.Set", 0,
		"org.bluez.Adapter1", "Powered", dbus.MakeVariant(true)).Err; err != nil {
		s.log.Warn("设置适配器上电失败（继续尝试）", "err", err)
	}

	svc := newObject("org.bluez.GattService1", map[string]dbus.Variant{
		"UUID":            dbus.MakeVariant(svcUUID),
		"Primary":         dbus.MakeVariant(true),
		"Characteristics": dbus.MakeVariant([]dbus.ObjectPath{cmdPath, rspPath}),
	})
	s.cmd = &cmdChar{object: newObject("org.bluez.GattCharacteristic1", map[string]dbus.Variant{
		"UUID":    dbus.MakeVariant(cmdUUID),
		"Service": dbus.MakeVariant(svcPath),
		"Flags":   dbus.MakeVariant([]string{"write", "write-without-response"}),
	}), srv: s}
	s.rsp = &rspChar{object: newObject("org.bluez.GattCharacteristic1", map[string]dbus.Variant{
		"UUID":    dbus.MakeVariant(rspUUID),
		"Service": dbus.MakeVariant(svcPath),
		"Flags":   dbus.MakeVariant([]string{"read", "notify"}),
		"Value":   dbus.MakeVariant([]byte{}),
	}), srv: s, conn: conn, path: rspPath}
	adv := &advObj{object: newObject("org.bluez.LEAdvertisement1", map[string]dbus.Variant{
		"Type":         dbus.MakeVariant("peripheral"),
		"ServiceUUIDs": dbus.MakeVariant([]string{svcUUID}),
		"LocalName":    dbus.MakeVariant("w102d"),
		"Includes":     dbus.MakeVariant([]string{"tx-power"}),
	})}

	export(conn, svcPath, "org.bluez.GattService1", svc)
	export(conn, cmdPath, "org.bluez.GattCharacteristic1", s.cmd)
	export(conn, rspPath, "org.bluez.GattCharacteristic1", s.rsp)
	export(conn, advPath, "org.bluez.LEAdvertisement1", adv)
	manager := &objectManager{objects: map[dbus.ObjectPath]map[string]map[string]dbus.Variant{
		svcPath: {"org.bluez.GattService1": svc.snapshot()},
		cmdPath: {"org.bluez.GattCharacteristic1": s.cmd.snapshot()},
		rspPath: {"org.bluez.GattCharacteristic1": s.rsp.snapshot()},
	}}
	export(conn, appPath, "org.freedesktop.DBus.ObjectManager", manager)

	// 注销可能残留的注册（上一进程异常退出等情况）
	_ = conn.Object(bluezName, adapter).Call(gattMgrIface+".UnregisterApplication", 0, appPath).Err
	_ = conn.Object(bluezName, adapter).Call(advMgrIface+".UnregisterAdvertisement", 0, advPath).Err

	if err := conn.Object(bluezName, adapter).Call(gattMgrIface+".RegisterApplication", 0, appPath,
		map[string]dbus.Variant{}).Err; err != nil {
		conn.Close()
		return fmt.Errorf("注册 GATT 服务失败: %w", err)
	}
	if err := conn.Object(bluezName, adapter).Call(advMgrIface+".RegisterAdvertisement", 0, advPath,
		map[string]dbus.Variant{}).Err; err != nil {
		_ = conn.Object(bluezName, adapter).Call(gattMgrIface+".UnregisterApplication", 0, appPath).Err
		conn.Close()
		return fmt.Errorf("开启 BLE 广播失败: %w", err)
	}

	s.conn = conn
	s.adapter = adapter
	s.running = true
	s.log.Info("BLE 配网服务已启动", "adapter", string(adapter), "name", "w102d")
	return nil
}

// Stop 停止广播并注销 GATT 服务
func (s *Server) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = ctx
	_ = s.conn.Object(bluezName, s.adapter).Call(advMgrIface+".UnregisterAdvertisement", 0, advPath).Err
	_ = s.conn.Object(bluezName, s.adapter).Call(gattMgrIface+".UnregisterApplication", 0, appPath).Err
	s.conn.Close()
	s.conn = nil
	s.running = false
	s.log.Info("BLE 配网服务已停止")
}

// Running 是否正在广播
func (s *Server) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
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

func export(conn *dbus.Conn, path dbus.ObjectPath, iface string, obj any) {
	_ = conn.Export(obj, path, iface)
	_ = conn.Export(obj, path, "org.freedesktop.DBus.Properties")
}

// object 通用属性对象，供 BlueZ 读取 GATT/广播属性
type object struct {
	iface string
	mu    sync.RWMutex
	props map[string]dbus.Variant
}

func newObject(iface string, props map[string]dbus.Variant) *object {
	return &object{iface: iface, props: props}
}

func (o *object) snapshot() map[string]dbus.Variant {
	o.mu.RLock()
	defer o.mu.RUnlock()
	out := make(map[string]dbus.Variant, len(o.props))
	for k, v := range o.props {
		out[k] = v
	}
	return out
}

func (o *object) setProp(name string, v dbus.Variant) {
	o.mu.Lock()
	o.props[name] = v
	o.mu.Unlock()
}

// Get 实现 org.freedesktop.DBus.Properties.Get
func (o *object) Get(iface string, name string) (dbus.Variant, *dbus.Error) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if v, ok := o.props[name]; ok {
		return v, nil
	}
	return dbus.Variant{}, dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []any{"unknown property " + name})
}

// GetAll 实现 org.freedesktop.DBus.Properties.GetAll
func (o *object) GetAll(iface string) (map[string]dbus.Variant, *dbus.Error) {
	return o.snapshot(), nil
}

// Set 实现 org.freedesktop.DBus.Properties.Set（BlueZ 可能写入 Notifying 等属性）
func (o *object) Set(iface string, name string, value dbus.Variant) *dbus.Error {
	o.setProp(name, value)
	return nil
}

// objectManager 让 BlueZ 能枚举 GATT 应用下的对象
type objectManager struct {
	objects map[dbus.ObjectPath]map[string]map[string]dbus.Variant
}

func (m *objectManager) GetManagedObjects() (map[dbus.ObjectPath]map[string]map[string]dbus.Variant, *dbus.Error) {
	return m.objects, nil
}

// advObj BLE 广播对象
type advObj struct{ *object }

// Release 由 BlueZ 调用
func (a *advObj) Release() *dbus.Error { return nil }

// cmdChar 命令写入特征值
type cmdChar struct {
	*object
	srv *Server
}

// WriteValue 实现 org.bluez.GattCharacteristic1.WriteValue
func (c *cmdChar) WriteValue(value []byte, options map[string]dbus.Variant) *dbus.Error {
	c.srv.handleInput(value)
	return nil
}

// rspChar 结果通知特征值
type rspChar struct {
	*object
	srv       *Server
	conn      *dbus.Conn
	path      dbus.ObjectPath
	notifying bool
}

// ReadValue 返回最近一次响应内容
func (r *rspChar) ReadValue(options map[string]dbus.Variant) ([]byte, *dbus.Error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if v, ok := r.props["Value"]; ok {
		if b, ok := v.Value().([]byte); ok {
			return b, nil
		}
	}
	return []byte{}, nil
}

// StartNotify 客户端订阅通知
func (r *rspChar) StartNotify() *dbus.Error {
	r.notifying = true
	return nil
}

// StopNotify 客户端取消订阅
func (r *rspChar) StopNotify() *dbus.Error {
	r.notifying = false
	return nil
}

// handleInput 处理写入的命令文本
func (s *Server) handleInput(data []byte) {
	s.handlerMu.Lock()
	defer s.handlerMu.Unlock()

	text := strings.ReplaceAll(string(data), "\r", "")
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		s.log.Info("BLE 收到命令", "cmd", line)
		resp := s.dispatch(line)
		s.log.Info("BLE 返回", "resp", strings.Join(resp, " | "))
		s.respond(resp)
	}
}

func (s *Server) dispatch(line string) []string {
	fields := strings.Fields(line)
	cmd := strings.ToLower(fields[0])
	arg := ""
	if idx := strings.Index(line, " "); idx > 0 {
		arg = strings.TrimSpace(line[idx+1:])
	}

	switch cmd {
	case "help", "?":
		return []string{
			"OK commands:",
			"scan",
			"status",
			"wifi <ssid>|<psk>",
			"hotspot <ssid>|<psk>",
			"save",
			"reboot",
		}
	case "status":
		up, hotspot := s.backend.Status()
		if up == "" {
			up = "-"
		}
		ip := s.backend.CurrentIP()
		if ip == "" {
			ip = "-"
		}
		return []string{"OK status", "wifi=" + up, "ip=" + ip, "host=w102d.local", "hotspot=" + hotspot}
	case "scan":
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		nets, err := s.backend.Scan(ctx)
		if err != nil {
			return []string{"ERR scan failed: " + err.Error()}
		}
		resp := []string{fmt.Sprintf("OK scan %d", len(nets))}
		for i, n := range nets {
			sec := "sec"
			if n.Security == "" || n.Security == "--" {
				sec = "open"
			}
			resp = append(resp, fmt.Sprintf("NET %d %s %d %s", i+1, n.SSID, n.Signal, sec))
		}
		return append(resp, "END")
	case "wifi":
		ssid, psk, ok := splitPair(arg)
		if !ok || ssid == "" {
			return []string{"ERR usage: wifi <ssid>|<psk>"}
		}
		if psk != "" && (len(psk) < 8 || len(psk) > 63) {
			return []string{"ERR psk length must be 8-63"}
		}
		if err := s.backend.SaveWiFi(ssid, psk); err != nil {
			return []string{"ERR " + err.Error()}
		}
		return []string{"OK wifi saved: " + ssid, "send 'save' to connect"}
	case "hotspot":
		ssid, psk, ok := splitPair(arg)
		if !ok || ssid == "" {
			return []string{"ERR usage: hotspot <ssid>|<psk>"}
		}
		if psk != "" && (len(psk) < 8 || len(psk) > 63) {
			return []string{"ERR psk length must be 8-63"}
		}
		if err := s.backend.SaveHotspot(ssid, psk); err != nil {
			return []string{"ERR " + err.Error()}
		}
		return []string{"OK hotspot saved: " + ssid}
	case "save":
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		ip, err := s.backend.ApplyWiFi(ctx)
		if err != nil {
			return []string{"ERR apply failed: " + err.Error()}
		}
		if ip == "" {
			return []string{"OK wifi connected", "ip=-"}
		}
		return []string{"OK wifi connected", "ip=" + ip}
	case "reboot":
		s.backend.RequestReboot()
		return []string{"OK rebooting in 5s"}
	default:
		return []string{"ERR unknown command, send 'help'"}
	}
}

func splitPair(arg string) (string, string, bool) {
	ssid, psk, ok := strings.Cut(arg, "|")
	if !ok {
		return strings.TrimSpace(arg), "", true
	}
	return strings.TrimSpace(ssid), strings.TrimSpace(psk), true
}

// respond 保存响应并通过通知分块推送
func (s *Server) respond(lines []string) {
	text := strings.Join(lines, "\n") + "\n"
	data := []byte(text)

	s.rsp.mu.Lock()
	s.rsp.props["Value"] = dbus.MakeVariant(data)
	s.rsp.mu.Unlock()

	if s.conn == nil {
		return
	}
	_ = s.conn.Emit(s.rsp.path, "org.freedesktop.DBus.Properties.PropertiesChanged",
		"org.bluez.GattCharacteristic1",
		map[string]dbus.Variant{"Value": dbus.MakeVariant(data)},
		[]string{})

	if !s.rsp.notifying {
		return
	}
	for len(data) > 0 {
		n := maxNotifyBytes
		if len(data) < n {
			n = len(data)
		}
		_ = s.conn.Emit(s.rsp.path, "org.freedesktop.DBus.Properties.PropertiesChanged",
			"org.bluez.GattCharacteristic1",
			map[string]dbus.Variant{"Value": dbus.MakeVariant(data[:n])},
			[]string{})
		data = data[n:]
		time.Sleep(30 * time.Millisecond)
	}
}
