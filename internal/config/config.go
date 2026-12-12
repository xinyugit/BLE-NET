// Package config 负责配网服务自身的配置读写（热点名称、密码、信道、超时）。
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"w102d-netd/internal/syspaths"
)

// DefaultHotspotSSID 默认热点名
const DefaultHotspotSSID = "w102d"

// DefaultHotspotPSK 默认热点密码
const DefaultHotspotPSK = "1234567890"

// DefaultChannel 默认热点信道
const DefaultChannel = 6

// DefaultIdleTimeoutMin 配网空闲超时（分钟）
// 蓝牙配对、手动操作都可能耗时较长，留足余量避免中途被回收
const DefaultIdleTimeoutMin = 30

// Config 持久化在 /etc/w102d/config.json
type Config struct {
	HotspotSSID    string `json:"hotspot_ssid"`
	HotspotPSK     string `json:"hotspot_psk"`
	Channel        int    `json:"channel"`
	IdleTimeoutMin int    `json:"idle_timeout_min"`
}

// Store 带锁的配置容器
type Store struct {
	mu  sync.RWMutex
	cfg Config
}

// Load 读取配置，文件不存在时按默认值创建。
func Load(path string) (*Store, error) {
	s := &Store{cfg: Config{
		HotspotSSID:    DefaultHotspotSSID,
		HotspotPSK:     DefaultHotspotPSK,
		Channel:        DefaultChannel,
		IdleTimeoutMin: DefaultIdleTimeoutMin,
	}}
	b, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("读取配置 %s: %w", path, err)
		}
		if err := s.save(path); err != nil {
			return nil, err
		}
		return s, nil
	}
	if err := json.Unmarshal(b, &s.cfg); err != nil {
		return nil, fmt.Errorf("解析配置 %s: %w", path, err)
	}
	s.cfg.normalize()
	return s, nil
}

// Get 返回配置副本
func (s *Store) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// SetHotspot 更新热点参数并落盘
func (s *Store) SetHotspot(path, ssid, psk string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.cfg
	next.HotspotSSID = ssid
	next.HotspotPSK = psk
	next.normalize()
	if err := writeFile(path, next); err != nil {
		return err
	}
	s.cfg = next
	return nil
}

func (s *Store) save(path string) error {
	s.mu.RLock()
	cfg := s.cfg
	s.mu.RUnlock()
	return writeFile(path, cfg)
}

func writeFile(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (c *Config) normalize() {
	if c.HotspotSSID == "" {
		c.HotspotSSID = DefaultHotspotSSID
	}
	if c.Channel < 1 || c.Channel > 13 {
		c.Channel = DefaultChannel
	}
	if c.IdleTimeoutMin <= 0 {
		c.IdleTimeoutMin = DefaultIdleTimeoutMin
	}
}

// ConfigFilePath 返回默认配置文件路径
func ConfigFilePath() string { return syspaths.ConfigFile }
