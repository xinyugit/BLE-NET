#!/bin/sh
# W102D 配网服务安装/卸载脚本
# 用法：./install.sh [install|uninstall]
set -eu

BIN=/usr/local/bin/w102d-netd
UNIT=/etc/systemd/system/w102d-netd.service
SRC=$(cd "$(dirname "$0")" && pwd)

log() { echo "[install] $*"; }
die() { echo "[install] 错误：$*" >&2; exit 1; }

[ "$(id -u)" = "0" ] || die "需要 root 权限运行"

case "${1:-install}" in
install)
    [ -f "$SRC/w102d-netd" ] || die "缺少二进制 $SRC/w102d-netd"
    [ -f "$SRC/w102d-netd.service" ] || die "缺少 unit 文件 $SRC/w102d-netd.service"

    if ! command -v dnsmasq >/dev/null 2>&1; then
        log "安装 dnsmasq-base（仅提供 PAN 网段的 DHCP，不启用系统服务）"
        apt-get install -y --no-install-recommends dnsmasq-base >/dev/null
    fi
    command -v dnsmasq >/dev/null 2>&1 || die "dnsmasq 安装失败"

    if ! command -v bluetoothctl >/dev/null 2>&1; then
        log "安装 bluez"
        apt-get install -y --no-install-recommends bluez >/dev/null
    fi
    systemctl enable --now bluetooth >/dev/null 2>&1 || log "警告：蓝牙服务启动失败，请检查硬件"

    # mDNS：设备没有屏幕，靠 avahi 广播 w102d.local，方便配网后按主机名访问
    if ! command -v avahi-daemon >/dev/null 2>&1; then
        log "安装 avahi-daemon（提供 mDNS，支持 w102d.local 访问）"
        apt-get install -y --no-install-recommends avahi-daemon libnss-mdns >/dev/null \
            || log "警告：avahi 安装失败，w102d.local 可能不可用"
    fi
    # systemd-resolved 若同时开启 mDNS 会与 avahi 争用 5353，这里明确关闭
    mkdir -p /etc/systemd/resolved.conf.d
    printf '[Resolve]\nMulticastDNS=no\n' > /etc/systemd/resolved.conf.d/10-w102d-mdns.conf
    systemctl restart systemd-resolved >/dev/null 2>&1 || true
    # 不在 docker 网桥上广播，避免解析到容器地址（172.x）
    if [ -f /etc/avahi/avahi-daemon.conf ] && ! grep -q '^deny-interfaces' /etc/avahi/avahi-daemon.conf; then
        sed -i '0,/^\[server\]/s//[server]\ndeny-interfaces=docker0/' /etc/avahi/avahi-daemon.conf
    fi
    systemctl enable avahi-daemon >/dev/null 2>&1 || true
    systemctl restart avahi-daemon >/dev/null 2>&1 || log "警告：avahi-daemon 启动失败"

    # 手机侧可能残留旧配对密钥，允许控制器在密钥失配时自动重新配对
    if [ -f /etc/bluetooth/main.conf ] && ! grep -q '^JustWorksRepairing' /etc/bluetooth/main.conf; then
        log "开启 JustWorksRepairing（修复旧配对密钥导致的配对失败）"
        sed -i '0,/^\[General\]/s//[General]\nJustWorksRepairing = always/' /etc/bluetooth/main.conf
    fi

    install -m 0755 "$SRC/w102d-netd" "$BIN"
    install -m 0644 "$SRC/w102d-netd.service" "$UNIT"

    log "迁移 netplan 的 wlan0 配置到 NetworkManager keyfile"
    "$BIN" -init

    systemctl daemon-reload
    systemctl enable w102d-netd >/dev/null 2>&1 || true
    systemctl restart bluetooth >/dev/null 2>&1 || true
    systemctl restart w102d-netd
    sleep 2
    systemctl --no-pager --lines=15 status w102d-netd || true
    log "安装完成：蓝牙已常开，手机配对 w102d 并开启「互联网访问」后访问 http://192.168.88.1:5580"
    log "同一局域网内也可通过 http://w102d.local:5580 访问（mDNS，无需知道 IP）"
    log "首次访问需输入管理密码（默认 11223344，登录后可修改）；忘记密码执行：$BIN -reset-password"
    ;;
uninstall)
    log "停止并禁用服务"
    systemctl disable --now w102d-netd >/dev/null 2>&1 || true
    log "还原 netplan 配置"
    "$BIN" -uninstall || true
    rm -f "$UNIT"
    systemctl daemon-reload
    rm -f "$BIN"
    log "卸载完成"
    ;;
*)
    die "未知参数：$1（支持 install | uninstall）"
    ;;
esac
