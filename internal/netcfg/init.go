package netcfg

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"w102d-netd/internal/syspaths"
)

const backupPrefix = "armbian.yaml."

// wifiInfo netplan 中 wlan0 的相关配置
type wifiInfo struct {
	SSID string
	PSK  string
	MAC  string
}

// Migrate 安装/升级时执行：把 netplan 里的 wlan0 配置迁移到本服务接管的 NM keyfile，
// 保证「只有一个 wlan0 配置来源」，且迁移前后联网行为不变。
func Migrate(log *slog.Logger) error {
	raw, err := os.ReadFile(syspaths.NetplanMain)
	if err != nil {
		if os.IsNotExist(err) {
			log.Warn("未找到 netplan 主配置，跳过迁移", "path", syspaths.NetplanMain)
			return nil
		}
		return err
	}
	lines := strings.Split(string(raw), "\n")
	start, end := findBlock(lines, "wifis", 2)
	if start < 0 {
		log.Info("netplan 中没有 wlan0 配置，跳过迁移（已迁移过）")
		return nil
	}

	info := parseWifiInfo(lines[start:end])
	if info.SSID == "" {
		return fmt.Errorf("解析 netplan 失败：未找到 wlan0 的 SSID")
	}
	log.Info("解析到当前 WiFi 配置", "ssid", info.SSID, "mac", info.MAC)

	if err := os.MkdirAll(syspaths.BackupDir, 0o755); err != nil {
		return err
	}
	backup := filepath.Join(syspaths.BackupDir, backupPrefix+time.Now().Format("20060102-150405"))
	if err := os.WriteFile(backup, raw, 0o600); err != nil {
		return fmt.Errorf("备份 netplan 失败: %w", err)
	}
	log.Info("已备份 netplan", "backup", backup)

	if err := WriteSTAKeyfile(info.SSID, info.PSK, info.MAC); err != nil {
		return fmt.Errorf("写入连接文件失败: %w", err)
	}

	rest := append(append([]string{}, lines[:start]...), lines[end:]...)
	trimmed := strings.TrimRight(strings.Join(rest, "\n"), "\n") + "\n"
	if err := os.WriteFile(syspaths.NetplanMain, []byte(trimmed), 0o600); err != nil {
		return fmt.Errorf("改写 netplan 失败: %w", err)
	}

	if out, err := runCmd("netplan", "generate"); err != nil {
		_ = os.WriteFile(syspaths.NetplanMain, raw, 0o600)
		_ = RemoveSTAKeyfile()
		return fmt.Errorf("netplan generate 失败，已回滚: %w (%s)", err, out)
	}
	if out, err := runCmd("nmcli", "connection", "reload"); err != nil {
		log.Warn("nmcli connection reload 失败", "err", err, "out", out)
	}
	log.Info("netplan wlan0 配置已迁移到 NetworkManager keyfile", "keyfile", KeyfilePath())
	return nil
}

// Restore 卸载时执行：还原迁移前的 netplan 配置并删除 keyfile。
func Restore(log *slog.Logger) error {
	entries, err := os.ReadDir(syspaths.BackupDir)
	if err != nil {
		if os.IsNotExist(err) {
			log.Warn("没有可用的 netplan 备份，跳过还原")
			return nil
		}
		return err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), backupPrefix) {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		log.Warn("没有可用的 netplan 备份，跳过还原")
		return nil
	}
	sort.Strings(names)
	src := filepath.Join(syspaths.BackupDir, names[len(names)-1])
	raw, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.WriteFile(syspaths.NetplanMain, raw, 0o600); err != nil {
		return err
	}
	if err := RemoveSTAKeyfile(); err != nil {
		return err
	}
	if out, err := runCmd("netplan", "generate"); err != nil {
		return fmt.Errorf("netplan generate 失败: %w (%s)", err, out)
	}
	_, _ = runCmd("nmcli", "connection", "reload")
	log.Info("已还原 netplan 配置", "from", src)
	return nil
}

// findBlock 在按行切分的 yaml 中定位缩进为 indent 的顶层键块，返回 [start, end)。
func findBlock(lines []string, key string, indent int) (int, int) {
	prefix := strings.Repeat(" ", indent) + key + ":"
	start := -1
	for i, line := range lines {
		if strings.TrimRight(line, " \t") == prefix {
			start = i
			break
		}
	}
	if start < 0 {
		return -1, -1
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		cur := len(line) - len(strings.TrimLeft(line, " "))
		if cur <= indent {
			end = i
			break
		}
	}
	return start, end
}

func parseWifiInfo(block []string) wifiInfo {
	var info wifiInfo
	apIndent := -1 // access-points 的缩进，其下一层的键就是 SSID
	for _, line := range block {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		cur := len(line) - len(strings.TrimLeft(line, " "))
		if trimmed == "access-points:" {
			apIndent = cur
			continue
		}
		if apIndent >= 0 && info.SSID == "" && cur > apIndent {
			if name, ok := strings.CutSuffix(trimmed, ":"); ok {
				info.SSID = unquote(strings.TrimSpace(name))
				continue
			}
		}
		if v, ok := strings.CutPrefix(trimmed, "password:"); ok {
			info.PSK = unquote(strings.TrimSpace(v))
			continue
		}
		if v, ok := strings.CutPrefix(trimmed, "macaddress:"); ok && info.MAC == "" {
			info.MAC = unquote(strings.TrimSpace(v))
		}
	}
	return info
}

func unquote(s string) string {
	if len(s) >= 2 && strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`) {
		return s[1 : len(s)-1]
	}
	return s
}

func runCmd(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}
