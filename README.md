# W102D 配网与设备管理服务

运行在W102D 盒子（Armbian / aarch64）上的常驻服务：开机即开启蓝牙 PAN 通道，手机连接设备蓝牙后即可通过浏览器完成 WiFi 配网，也可把页面当作状态查看器查看设备与各接口的运行状态。

- 语言：Go（纯 Go 交叉编译，`CGO_ENABLED=0`）
- 运行方式：systemd 服务 `w102d-netd`
- 目标平台：linux/arm64
- 当前版本：0.8.0

## 功能

### 蓝牙配网通道（常开，无需按键）
- 开机自动创建 `br0` 网桥（`192.168.88.1/24`），在网桥上运行 dnsmasq 提供 DHCP 与网关。
- 通过 BlueZ D-Bus 注册 PAN(NAP) 服务并注册免确认配对代理，手机只需点一下配对。
- 手机配对后在蓝牙设置中开启「互联网访问」，即可通过 `http://192.168.88.1:5580` 打开管理页面。
- PAN 启动失败会自动重试（间隔 5 秒，最多 12 次），期间不影响服务其他功能。

### 无屏访问（mDNS）
- 安装脚本配置 avahi，广播主机名，同一局域网内可直接访问 `http://w102d.local:5580`，无需知道设备 IP。
- 关闭 systemd-resolved 的 MulticastDNS，避免与 avahi 争用 5353。
- 配网成功后页面会显示设备拿到的 IP，便于后续按 IP 访问。

### 网页管理（登录后使用）
- 设备信息：主机名、型号、服务版本、系统版本、内核、运行时间、负载、内存占用、CPU 温度。
- 网络接口：接口名、UP/DOWN 状态、IPv4 地址、WiFi 接口当前 SSID；支持手动刷新，并每 10 秒自动刷新。
- WiFi 配网：
  - 扫描周边 WiFi，按信号强度排序，可重新扫描；
  - 选择 SSID 并输入密码（8-63 位，开放网络可留空）；
  - 保存后直接切换 WiFi 并连接，**无需重启设备**，页面保持可用。
- 管理密码：可修改本页登录密码（6-64 位），修改后其它已登录终端自动失效。
- 设备操作：远程重启、关机（均带二次确认弹窗）。

### 配网持久化与失败回滚
- 配网结果写入 NetworkManager keyfile：`/etc/NetworkManager/system-connections/w102d-wlan0.nmconnection`（权限 600），开机自动连接。
- 写入新配置前自动备份旧 keyfile；连接失败（如密码错误）会回滚到原配置并恢复原 WiFi，配网通道保持可用，可重新尝试。

### REST 按键（长按）
- 长按 5 秒：重启设备；长按 10 秒：关机。
- 按键为 `gpiochip1` line 3，低电平有效；该 GPIO 不支持中断，采用 25ms 轮询 + 多次采样去抖识别长按。

### 登录与密码安全
- 管理页面需登录，默认密码 `11223344`。
- 密码只保存加盐 SHA-256 哈希（10000 次迭代）于 `/etc/w102d/admin.pass`（权限 600），不保存明文。
- 登录态使用 HttpOnly 会话 Cookie，空闲 60 分钟自动续期；同一 IP 连续 5 次密码错误锁定 60 秒。
- 忘记密码可通过 SSH 登录设备后重置。

## 目录结构

```
cmd/w102d-netd/        程序入口与命令行参数
deploy/                安装脚本与 systemd unit
internal/
  ap/                  NetworkManager WiFi 扫描与连接
  app/                 服务编排（PAN、网页、按键、配网应用与回滚）
  auth/                管理密码存储与校验
  config/              服务配置文件读写
  key/                 REST 按键长按检测
  netcfg/              NetworkManager keyfile 写入、备份、回滚与 netplan 迁移
  pan/                 蓝牙 PAN(NAP)、网桥与 DHCP
  portal/              网页服务与 JSON 接口（assets 为前端页面）
  sysinfo/             设备信息与网络接口状态采集
  syspaths/            设备上固定路径与命名常量
```

## 构建

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
  go build -trimpath -ldflags "-s -w -X main.Version=0.8.0" \
  -o dist/w102d-netd ./cmd/w102d-netd
```

Windows PowerShell：

```powershell
$env:CGO_ENABLED="0"; $env:GOOS="linux"; $env:GOARCH="arm64"
go build -trimpath -ldflags "-s -w -X main.Version=0.8.0" -o dist\w102d-netd ./cmd/w102d-netd
```

## 部署

把编译好的 `w102d-netd` 与 `w102d-netd.service` 放到同一目录，然后：

```bash
sudo ./install.sh          # 安装并启动
sudo ./install.sh uninstall  # 卸载
```

安装脚本会：
1. 安装依赖 `dnsmasq-base`、`bluez`、`avahi-daemon`（缺失时）；
2. 配置 avahi 的 mDNS（并关闭 systemd-resolved 的 MulticastDNS）；
3. 开启蓝牙 `JustWorksRepairing`，避免旧配对密钥导致配对失败；
4. 安装二进制与 unit，迁移 netplan 的 `wlan0` 配置到 NetworkManager keyfile；
5. 启用并启动 `w102d-netd`。

安装完成后：
- 蓝牙通道：手机配对 `w102d` 并开启「互联网访问」→ 访问 `http://192.168.88.1:5580`
- 局域网：`http://w102d.local:5580`
- 首次登录密码：`11223344`

## 命令行

```bash
w102d-netd -version                 # 打印版本号
w102d-netd -reset-password          # 把管理密码重置为默认值（忘记密码时用）
w102d-netd -set-password <新密码>    # 直接设置管理密码（6-64 位）
w102d-netd -init                    # 安装时执行一次：把 netplan 的 wlan0 配置迁移到 NM keyfile
w102d-netd -uninstall               # 卸载时执行：还原 netplan 配置并删除 keyfile
w102d-netd -dry-run                 # 调试：只打印按键事件，不执行动作
w102d-netd -v                       # 输出调试日志
w102d-netd -config <路径>            # 指定配置文件路径
```

密码修改与重置立即生效，无需重启服务。

## HTTP 接口

页面与管理接口监听所有网卡的 `5580` 端口。除登录相关接口外，均需携带登录后的 Cookie。

| 方法 | 路径 | 说明 | 需登录 |
| --- | --- | --- | --- |
| GET | `/api/session` | 查询当前登录状态 | 否 |
| POST | `/api/login` | 登录，body：`{"password":"..."}` | 否 |
| POST | `/api/logout` | 退出登录 | 是 |
| POST | `/api/password` | 修改管理密码，body：`{"old":"...","new":"..."}` | 是 |
| GET | `/api/status` | 当前 WiFi SSID 与 wlan0 IP | 是 |
| GET | `/api/scan` | 扫描周边 WiFi | 是 |
| POST | `/api/save` | 保存并连接 WiFi，body：`{"ssid":"...","psk":"..."}` | 是 |
| GET | `/api/system` | 设备信息与接口状态 | 是 |
| POST | `/api/reboot` | 重启设备 | 是 |
| POST | `/api/poweroff` | 关机 | 是 |

未登录访问受保护接口返回 `401`。

## 设备上的关键路径

| 路径 | 说明 |
| --- | --- |
| `/usr/local/bin/w102d-netd` | 服务二进制 |
| `/etc/systemd/system/w102d-netd.service` | systemd unit |
| `/etc/w102d/config.json` | 服务配置 |
| `/etc/w102d/admin.pass` | 管理密码哈希（600） |
| `/etc/NetworkManager/system-connections/w102d-wlan0.nmconnection` | WiFi 客户端连接配置（600） |
| `/run/w102d/` | 运行时文件（dnsmasq 配置与日志） |
| `/var/backups/w102d/` | 安装迁移时的备份 |

## 常见问题

**手机连上蓝牙后打不开网页？**
确认手机已在蓝牙设置中对 `w102d` 开启「互联网访问 / 网络共享」，再访问 `http://192.168.88.1:5580`；同一局域网内可改用 `http://w102d.local:5580`。

**忘记管理密码？**
SSH 登录设备后执行 `w102d-netd -reset-password`，密码恢复为 `11223344`；也可用 `w102d-netd -set-password <新密码>` 直接设置。

**配网后不知道设备 IP？**
优先访问 `http://w102d.local:5580`；或登录管理页面在「网络接口」中查看 `wlan0` 的 IPv4。

**配网密码填错会断网吗？**
不会。连接失败会自动回滚到上一份 WiFi 配置并恢复原连接，页面仍可访问，可重新输入密码。
