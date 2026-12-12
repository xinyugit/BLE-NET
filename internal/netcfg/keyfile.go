// Package netcfg 负责把配网结果落到 NetworkManager 连接文件，以及安装时把 netplan 的
// wlan0 配置迁移到本服务接管的 keyfile。
package netcfg

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"w102d-netd/internal/syspaths"
)

// KeyfilePath 返回客户端连接文件路径
func KeyfilePath() string {
	return filepath.Join(syspaths.NMConnDir, syspaths.STAConnName+".nmconnection")
}

// WriteSTAKeyfile 生成（覆盖）wlan0 的客户端连接文件，供 NetworkManager 开机自动连接。
func WriteSTAKeyfile(ssid, psk, mac string) error {
	uuid, err := existingUUID(KeyfilePath())
	if err != nil {
		return err
	}
	if uuid == "" {
		uuid, err = newUUID()
		if err != nil {
			return err
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "[connection]\nid=%s\nuuid=%s\ntype=wifi\ninterface-name=%s\n",
		syspaths.STAConnName, uuid, syspaths.WifiIface)
	b.WriteString("autoconnect=true\nautoconnect-priority=100\n\n")
	b.WriteString("[wifi]\nmode=infrastructure\n")
	if mac != "" {
		fmt.Fprintf(&b, "cloned-mac-address=%s\n", mac)
	}
	fmt.Fprintf(&b, "ssid=%s\n\n", ssid)
	if psk != "" {
		b.WriteString("[wifi-security]\nkey-mgmt=wpa-psk\n")
		fmt.Fprintf(&b, "psk=%s\n\n", psk)
	}
	b.WriteString("[ipv4]\nmethod=auto\n\n[ipv6]\naddr-gen-mode=default\nmethod=auto\n\n[proxy]\n")

	if err := os.MkdirAll(syspaths.NMConnDir, 0o700); err != nil {
		return fmt.Errorf("创建 %s 失败: %w", syspaths.NMConnDir, err)
	}
	tmp := KeyfilePath() + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return fmt.Errorf("写入连接文件失败: %w", err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, KeyfilePath()); err != nil {
		return fmt.Errorf("替换连接文件失败: %w", err)
	}
	return nil
}

// RemoveSTAKeyfile 删除本服务接管的连接文件
func RemoveSTAKeyfile() error {
	err := os.Remove(KeyfilePath())
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// SnapshotSTAKeyfile 返回当前 STA keyfile 内容；文件不存在时返回 nil, nil。
// 供「写入新配置前备份，应用失败时回滚」使用，避免错误密码把设备留在断网状态。
func SnapshotSTAKeyfile() ([]byte, error) {
	b, err := os.ReadFile(KeyfilePath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return b, nil
}

// RestoreSTAKeyfile 原子写回之前快照的 keyfile 内容（权限 600）。
func RestoreSTAKeyfile(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	tmp := KeyfilePath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("写入回滚文件失败: %w", err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, KeyfilePath()); err != nil {
		return fmt.Errorf("替换回滚文件失败: %w", err)
	}
	return nil
}

var uuidRe = regexp.MustCompile(`(?m)^uuid=(.+)$`)

func existingUUID(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	if m := uuidRe.FindSubmatch(b); m != nil {
		return strings.TrimSpace(string(m[1])), nil
	}
	return "", nil
}

func newUUID() (string, error) {
	var u [16]byte
	if _, err := rand.Read(u[:]); err != nil {
		return "", err
	}
	u[6] = (u[6] & 0x0f) | 0x40
	u[8] = (u[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16]), nil
}
