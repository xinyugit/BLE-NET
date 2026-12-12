// Package sysinfo 采集设备信息与各网络接口的 IP 状态，供配网页面作为状态查看器展示。
package sysinfo

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Interface 一个网络接口的状态
type Interface struct {
	Name  string `json:"name"`
	State string `json:"state"` // UP / DOWN / UNKNOWN
	IPv4  string `json:"ipv4"`  // 带掩码，例如 192.168.1.95/24
	Note  string `json:"note"`  // 附加说明，例如 WiFi 的 SSID
}

// Info 设备整体信息
type Info struct {
	Hostname   string      `json:"hostname"`
	Model      string      `json:"model"`
	Version    string      `json:"version"`
	OS         string      `json:"os"`
	Kernel     string      `json:"kernel"`
	UptimeSec  int64       `json:"uptime_sec"`
	UptimeText string      `json:"uptime"`
	Load       string      `json:"load"`
	MemTotalMB int         `json:"mem_total_mb"`
	MemUsedMB  int         `json:"mem_used_mb"`
	MemPercent int         `json:"mem_percent"`
	TempC      float64     `json:"temp_c"`
	SSID       string      `json:"ssid"`
	Interfaces []Interface `json:"interfaces"`
}

// Collect 采集一次设备信息。version 由调用方传入（服务版本号）。
func Collect(version string) Info {
	info := Info{
		Hostname:   hostname(),
		Model:      "W102D",
		Version:    version,
		OS:         osPrettyName(),
		Kernel:     kernelRelease(),
		UptimeSec:  uptimeSeconds(),
		Load:       loadAvg(),
		Interfaces: interfaces(),
	}
	total, used := memoryMB()
	info.MemTotalMB = total
	info.MemUsedMB = used
	if total > 0 {
		info.MemPercent = used * 100 / total
	}
	info.TempC = temperature()
	info.UptimeText = humanUptime(info.UptimeSec)
	for _, it := range info.Interfaces {
		if it.Name == "wlan0" {
			info.SSID = it.Note
			break
		}
	}
	return info
}

func hostname() string {
	if h, err := os.Hostname(); err == nil {
		return h
	}
	return "-"
}

func osPrettyName() string {
	b, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return "-"
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
			return strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	return "-"
}

func kernelRelease() string {
	if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		return strings.TrimSpace(string(b))
	}
	return "-"
}

func uptimeSeconds() int64 {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return 0
	}
	f, _ := strconv.ParseFloat(fields[0], 64)
	return int64(f)
}

func loadAvg() string {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return "-"
	}
	fields := strings.Fields(string(b))
	if len(fields) < 3 {
		return "-"
	}
	return strings.Join(fields[:3], " ")
}

func memoryMB() (total, used int) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	var totalKB, availKB int
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		v, _ := strconv.Atoi(fields[1])
		switch fields[0] {
		case "MemTotal:":
			totalKB = v
		case "MemAvailable:":
			availKB = v
		}
	}
	if totalKB == 0 {
		return 0, 0
	}
	return totalKB / 1024, (totalKB - availKB) / 1024
}

func temperature() float64 {
	// 常见路径，取第一个可读的
	for _, p := range []string{
		"/sys/class/thermal/thermal_zone0/temp",
		"/sys/class/hwmon/hwmon0/temp1_input",
	} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
		if err != nil {
			continue
		}
		if v > 1000 { // 毫摄氏度
			v /= 1000
		}
		return v
	}
	return 0
}

func humanUptime(sec int64) string {
	if sec <= 0 {
		return "-"
	}
	d := time.Duration(sec) * time.Second
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	mins := int(d.Minutes()) % 60
	var b strings.Builder
	if days > 0 {
		b.WriteString(strconv.Itoa(days) + " 天 ")
	}
	if days > 0 || hours > 0 {
		b.WriteString(strconv.Itoa(hours) + " 小时 ")
	}
	b.WriteString(strconv.Itoa(mins) + " 分")
	return b.String()
}

// interfaces 解析 `ip -4 -br addr` 输出，并补充 WiFi 的 SSID。
// 过滤掉 lo、docker 及其虚拟网桥等对用户无意义的接口。
func interfaces() []Interface {
	out := runCmd(10*time.Second, "ip", "-4", "-br", "addr", "show")
	var list []Interface
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := fields[0]
		if skipIface(name) {
			continue
		}
		it := Interface{Name: name, State: fields[1]}
		if len(fields) >= 3 {
			it.IPv4 = fields[2]
		}
		if name == "wlan0" {
			it.Note = wifiSSID()
		} else if name == "br0" {
			it.Note = "蓝牙共享"
		}
		list = append(list, it)
	}
	return list
}

func skipIface(name string) bool {
	switch {
	case name == "lo", name == "docker0":
		return true
	case strings.HasPrefix(name, "veth"), strings.HasPrefix(name, "br-"):
		return true
	}
	return false
}

func wifiSSID() string {
	out := runCmd(8*time.Second, "iw", "dev", "wlan0", "link")
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "SSID:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func runCmd(timeout time.Duration, name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return ""
	}
	return string(out)
}
