// Package portal 提供设备管理网页：静态页面 + JSON 接口。
// 页面监听所有接口，手机经蓝牙 PAN（192.168.88.1:5580）或局域网（w102d.local:5580）均可访问。
// 除登录接口外，所有接口都需要登录后才能访问。
package portal

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"w102d-netd/internal/ap"
	"w102d-netd/internal/auth"
	"w102d-netd/internal/sysinfo"
)

//go:embed assets
var assetsFS embed.FS

const (
	// sessionCookie 登录态 Cookie 名
	sessionCookie = "w102d_sess"
	// sessionTTL 会话空闲有效期，访问会自动续期
	sessionTTL = 60 * time.Minute
	// maxLoginFails 连续失败多少次后锁定
	maxLoginFails = 5
	// loginLock 锁定时长
	loginLock = 60 * time.Second
)

// Backend 由 app 实现
type Backend interface {
	Scan(ctx context.Context) ([]ap.Network, error)
	Status() (upSSID, hotspotSSID string)
	// CurrentIP 返回 wlan0 当前 IPv4，用于页面展示
	CurrentIP() string
	SaveWiFi(ssid, psk string) error
	// ApplyWiFi 直接应用配置，返回连接后拿到的 IPv4（可能为空）
	ApplyWiFi(ctx context.Context) (string, error)
	// System 采集设备信息与各接口状态
	System(ctx context.Context) (sysinfo.Info, error)
	// Reboot / PowerOff 供页面远程操作设备
	Reboot()
	PowerOff()
}

// Server 配网网页服务
type Server struct {
	backend Backend
	pass    *auth.Store
	log     *slog.Logger
	srv     *http.Server

	mu       sync.Mutex
	sessions map[string]time.Time // 会话 token -> 过期时间
	fails    map[string]*loginFail
}

type loginFail struct {
	count int
	last  time.Time
	until time.Time
}

// Start 在指定地址启动网页服务
func Start(addr string, backend Backend, pass *auth.Store, log *slog.Logger) (*Server, error) {
	s := &Server{
		backend:  backend,
		pass:     pass,
		log:      log,
		sessions: make(map[string]time.Time),
		fails:    make(map[string]*loginFail),
	}
	mux := http.NewServeMux()

	static, err := fs.Sub(assetsFS, "assets")
	if err != nil {
		return nil, err
	}
	files := http.FileServer(http.FS(static))

	mux.HandleFunc("/api/session", s.handleSession)
	mux.HandleFunc("/api/login", s.handleLogin)
	mux.HandleFunc("/api/logout", s.handleLogout)
	mux.HandleFunc("/api/password", s.requireAuth(s.handlePassword))
	mux.HandleFunc("/api/status", s.requireAuth(s.handleStatus))
	mux.HandleFunc("/api/scan", s.requireAuth(s.handleScan))
	mux.HandleFunc("/api/save", s.requireAuth(s.handleSave))
	mux.HandleFunc("/api/system", s.requireAuth(s.handleSystem))
	mux.HandleFunc("/api/reboot", s.requireAuth(s.handleReboot))
	mux.HandleFunc("/api/poweroff", s.requireAuth(s.handlePowerOff))
	mux.Handle("/", files)

	s.srv = &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		if err := s.srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Error("配网网页服务退出", "err", err)
		}
	}()
	log.Info("配网网页已启动", "addr", addr)
	return s, nil
}

// Stop 关闭网页服务
func (s *Server) Stop() {
	if s.srv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.srv.Shutdown(ctx)
	s.srv = nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

/* ---------- 登录态 ---------- */

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"ok": false, "auth": false, "error": "登录已失效，请重新登录",
			})
			return
		}
		next(w, r)
	}
}

// authed 校验会话 Cookie，命中时自动续期。
func (s *Server) authed(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.sessions[c.Value]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(s.sessions, c.Value)
		return false
	}
	s.sessions[c.Value] = time.Now().Add(sessionTTL)
	return true
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	resp := map[string]any{"ok": true, "authed": s.authed(r)}
	if resp["authed"] == true {
		resp["default_password"] = s.pass.IsDefault()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求格式错误"})
		return
	}
	ip := clientIP(r)
	if left := s.lockedFor(ip); left > 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "error": fmt.Sprintf("密码错误次数过多，请 %d 秒后再试", int(left.Seconds())+1),
		})
		return
	}
	if req.Password == "" || !s.pass.Verify(req.Password) {
		s.recordFail(ip)
		s.log.Warn("管理页面登录失败", "ip", ip)
		time.Sleep(400 * time.Millisecond)
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "密码错误"})
		return
	}
	s.clearFail(ip)
	token := newToken()
	s.mu.Lock()
	s.sessions[token] = time.Now().Add(sessionTTL)
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
	s.log.Info("管理页面登录成功", "ip", ip)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "default_password": s.pass.IsDefault()})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.mu.Lock()
		delete(s.sessions, c.Value)
		s.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handlePassword 修改管理密码，成功后注销其它会话。
func (s *Server) handlePassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Old string `json:"old"`
		New string `json:"new"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求格式错误"})
		return
	}
	if !s.pass.Verify(req.Old) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "当前密码不正确"})
		return
	}
	if err := auth.CheckPassword(req.New); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if err := s.pass.Set(req.New); err != nil {
		s.log.Error("保存管理密码失败", "err", err)
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "保存失败，请重试"})
		return
	}
	// 只保留当前会话，其它终端需要重新登录
	keep := ""
	if c, err := r.Cookie(sessionCookie); err == nil {
		keep = c.Value
	}
	s.mu.Lock()
	for t := range s.sessions {
		if t != keep {
			delete(s.sessions, t)
		}
	}
	s.mu.Unlock()
	s.log.Info("管理密码已修改")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

/* ---------- 登录失败限流 ---------- */

func (s *Server) lockedFor(ip string) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.fails[ip]
	if f == nil {
		return 0
	}
	if left := time.Until(f.until); left > 0 {
		return left
	}
	return 0
}

func (s *Server) recordFail(ip string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	f := s.fails[ip]
	if f == nil {
		f = &loginFail{}
		s.fails[ip] = f
	}
	if now.Sub(f.last) > 10*time.Minute {
		f.count = 0
	}
	f.count++
	f.last = now
	if f.count >= maxLoginFails {
		f.until = now.Add(loginLock)
		f.count = 0
	}
}

func (s *Server) clearFail(ip string) {
	s.mu.Lock()
	delete(s.fails, ip)
	s.mu.Unlock()
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func newToken() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

/* ---------- 业务接口 ---------- */

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	up, hotspot := s.backend.Status()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"wifi":    up,
		"hotspot": hotspot,
		"ip":      s.backend.CurrentIP(),
	})
}

func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	nets, err := s.backend.Scan(ctx)
	if err != nil {
		s.log.Warn("扫描失败", "err", err)
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "扫描失败，请稍后重试"})
		return
	}
	type item struct {
		SSID     string `json:"ssid"`
		Signal   int    `json:"signal"`
		Security string `json:"security"`
	}
	out := make([]item, 0, len(nets))
	for _, n := range nets {
		out = append(out, item{SSID: n.SSID, Signal: n.Signal, Security: n.Security})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "networks": out})
}

func (s *Server) handleSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		SSID string `json:"ssid"`
		PSK  string `json:"psk"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求格式错误"})
		return
	}
	if err := validate(req.SSID, req.PSK); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if err := s.backend.SaveWiFi(req.SSID, req.PSK); err != nil {
		s.log.Error("保存 WiFi 失败", "err", err)
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "保存失败：" + err.Error()})
		return
	}
	// 直接激活连接，不重启；失败时保留配网通道让用户重试
	applyCtx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	ip, err := s.backend.ApplyWiFi(applyCtx)
	if err != nil {
		s.log.Warn("应用 WiFi 失败", "err", err)
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "连接失败：" + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "ssid": req.SSID, "ip": ip})
}

func (s *Server) handleSystem(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	info, err := s.backend.System(ctx)
	if err != nil {
		s.log.Warn("采集设备信息失败", "err", err)
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "读取设备信息失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "device": info})
}

func (s *Server) handleReboot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	s.log.Info("页面请求重启设备")
	s.backend.Reboot()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handlePowerOff(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	s.log.Info("页面请求关闭设备")
	s.backend.PowerOff()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func validate(ssid, psk string) error {
	if ssid == "" {
		return fmt.Errorf("请先选择要连接的 WiFi")
	}
	if len(ssid) > 32 {
		return fmt.Errorf("WiFi 名称过长")
	}
	if psk != "" && (len(psk) < 8 || len(psk) > 63) {
		return fmt.Errorf("WiFi 密码需为 8-63 位字符")
	}
	return nil
}
