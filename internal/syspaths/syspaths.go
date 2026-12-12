// Package syspaths 集中定义设备上的固定路径与命名，避免各包硬编码不一致。
package syspaths

const (
	// ConfigDir 配置文件目录
	ConfigDir = "/etc/w102d"
	// ConfigFile 配网与热点配置
	ConfigFile = "/etc/w102d/config.json"
	// AdminPassFile 网页管理密码（加盐哈希）
	AdminPassFile = "/etc/w102d/admin.pass"

	// RunDir 运行时文件目录（dnsmasq 配置与 pid）
	RunDir = "/run/w102d"
	// DHCPConf dnsmasq 配置文件
	DHCPConf = "/run/w102d/dnsmasq.conf"

	// NMConnDir NetworkManager 连接存放目录
	NMConnDir = "/etc/NetworkManager/system-connections"
	// STAConnName 设备作为客户端连接路由器时使用的固定连接名
	STAConnName = "w102d-wlan0"
	// APConnName 配网热点使用的固定连接名
	APConnName = "w102d-ap"

	// WifiIface WiFi 网卡名
	WifiIface = "wlan0"

	// APAddr 蓝牙 PAN 网桥上设备的地址
	APAddr = "192.168.88.1"
	// APCIDR 蓝牙 PAN 网桥地址（含掩码）
	APCIDR = "192.168.88.1/24"
	// APDHCPRange PAN 网段分配给手机的地址范围
	APDHCPRange = "192.168.88.10,192.168.88.200,12h"
	// PortalPort 配网与状态页面监听端口
	PortalPort = "5580"

	// NetplanMain 出厂 netplan 主配置
	NetplanMain = "/etc/netplan/armbian.yaml"
	// BackupDir 安装迁移时的备份目录
	BackupDir = "/var/backups/w102d"
)
