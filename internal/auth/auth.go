// Package auth 维护设备管理页面的登录密码。
// 本地只保存加盐哈希，校验时实时读文件，因此 SSH 下重置密码无需重启服务。
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// DefaultPassword 出厂默认管理密码
	DefaultPassword = "11223344"
	// MinLen 管理密码最短长度
	MinLen = 6
	// MaxLen 管理密码最长长度
	MaxLen = 64

	// saltSize 随机盐字节数
	saltSize = 16
	// hashRounds 哈希迭代次数，增加暴力破解成本
	hashRounds = 10000
)

// Store 密码文件读写
type Store struct {
	path string
}

// New 指定密码文件路径
func New(path string) *Store {
	return &Store{path: path}
}

// Ensure 密码文件不存在时用默认密码创建。
func (s *Store) Ensure() error {
	if _, err := os.Stat(s.path); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	return s.Set(DefaultPassword)
}

// Verify 校验密码是否正确。每次读文件，便于命令行重置后立即生效。
func (s *Store) Verify(pw string) bool {
	salt, want, err := s.read()
	if err != nil {
		return false
	}
	got := hashPwd(salt, pw)
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// Set 设置新密码并落盘。
func (s *Store) Set(pw string) error {
	if err := CheckPassword(pw); err != nil {
		return err
	}
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return fmt.Errorf("生成随机盐失败: %w", err)
	}
	line := hex.EncodeToString(salt) + ":" + hashPwd(salt, pw) + "\n"
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, []byte(line), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Reset 恢复出厂默认密码。
func (s *Store) Reset() error {
	return s.Set(DefaultPassword)
}

// IsDefault 判断当前是否仍为默认密码。
func (s *Store) IsDefault() bool {
	return s.Verify(DefaultPassword)
}

// CheckPassword 校验密码长度
func CheckPassword(pw string) error {
	if len(pw) < MinLen || len(pw) > MaxLen {
		return fmt.Errorf("密码长度需为 %d-%d 位字符", MinLen, MaxLen)
	}
	return nil
}

func (s *Store) read() ([]byte, string, error) {
	b, err := os.ReadFile(s.path)
	if err != nil {
		return nil, "", err
	}
	parts := strings.SplitN(strings.TrimSpace(string(b)), ":", 2)
	if len(parts) != 2 {
		return nil, "", fmt.Errorf("密码文件格式错误")
	}
	salt, err := hex.DecodeString(parts[0])
	if err != nil {
		return nil, "", fmt.Errorf("密码文件盐值无效")
	}
	return salt, parts[1], nil
}

func hashPwd(salt []byte, pw string) string {
	buf := make([]byte, 0, len(salt)+len(pw))
	buf = append(buf, salt...)
	buf = append(buf, pw...)
	sum := sha256.Sum256(buf)
	for i := 0; i < hashRounds; i++ {
		buf = append(buf[:0], sum[:]...)
		buf = append(buf, salt...)
		sum = sha256.Sum256(buf)
	}
	return hex.EncodeToString(sum[:])
}
