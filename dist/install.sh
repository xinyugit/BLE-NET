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
        log "安装 dnsmasq-base（仅提供 DHCP 能力，不启用系统服务）"
        apt-get install -y --no-install-recommends dnsmasq-base >/dev/null
    fi
    command -v dnsmasq >/dev/null 2>&1 || die "dnsmasq 安装失败"

    install -m 0755 "$SRC/w102d-netd" "$BIN"
    install -m 0644 "$SRC/w102d-netd.service" "$UNIT"

    log "迁移 netplan 的 wlan0 配置到 NetworkManager keyfile"
    "$BIN" -init

    systemctl daemon-reload
    systemctl enable w102d-netd >/dev/null 2>&1 || true
    systemctl restart w102d-netd
    sleep 2
    systemctl --no-pager --lines=15 status w102d-netd || true
    log "安装完成。双击 REST 键进入配网模式，手机连接热点后访问 http://10.42.0.1"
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
