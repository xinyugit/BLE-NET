// w102d-netd 是 W102D 盒子的配网与状态服务：蓝牙 PAN 与网页常开，
// 手机连上蓝牙后访问 http://192.168.88.1:5580 或 http://w102d.local:5580 配网、查看状态。
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"w102d-netd/internal/app"
	"w102d-netd/internal/auth"
	"w102d-netd/internal/config"
	"w102d-netd/internal/netcfg"
	"w102d-netd/internal/syspaths"
)

func main() {
	var (
		initFlag    = flag.Bool("init", false, "安装时执行一次：把 netplan 的 wlan0 配置迁移到 NetworkManager keyfile")
		uninstall   = flag.Bool("uninstall", false, "卸载时执行：还原 netplan 配置并删除 keyfile")
		dryRun      = flag.Bool("dry-run", false, "调试模式：只打印按键事件，不执行任何动作")
		verbose     = flag.Bool("v", false, "输出调试日志")
		configPath  = flag.String("config", syspaths.ConfigFile, "配置文件路径")
		showVersion = flag.Bool("version", false, "打印版本号")
		resetPass   = flag.Bool("reset-password", false, "把网页管理密码重置为默认值后退出（SSH 下找回密码用）")
		setPass     = flag.String("set-password", "", "直接设置网页管理密码后退出（SSH 下修改密码用）")
	)
	flag.Parse()

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)

	if *showVersion {
		os.Stdout.WriteString(Version + "\n")
		return
	}

	if *resetPass || *setPass != "" {
		if *resetPass && *setPass != "" {
			fmt.Fprintln(os.Stderr, "-reset-password 与 -set-password 不能同时使用")
			os.Exit(2)
		}
		pass := auth.New(syspaths.AdminPassFile)
		if *setPass != "" {
			if err := pass.Set(*setPass); err != nil {
				log.Error("设置管理密码失败", "err", err)
				os.Exit(1)
			}
			fmt.Println("管理密码已更新")
			return
		}
		if err := pass.Reset(); err != nil {
			log.Error("重置管理密码失败", "err", err)
			os.Exit(1)
		}
		fmt.Printf("管理密码已重置为默认值 %s\n", auth.DefaultPassword)
		return
	}

	if *initFlag {
		if err := netcfg.Migrate(log); err != nil {
			log.Error("初始化失败", "err", err)
			os.Exit(1)
		}
		return
	}
	if *uninstall {
		if err := netcfg.Restore(log); err != nil {
			log.Error("还原失败", "err", err)
			os.Exit(1)
		}
		return
	}

	store, err := config.Load(*configPath)
	if err != nil {
		log.Error("加载配置失败", "err", err)
		os.Exit(1)
	}
	cfg := store.Get()
	log.Info("w102d-netd 启动", "version", Version, "hotspot", cfg.HotspotSSID, "channel", cfg.Channel, "dry_run", *dryRun)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := app.New(store, log, Version, *dryRun).Run(ctx); err != nil {
		log.Error("服务异常退出", "err", err)
		os.Exit(1)
	}
	log.Info("w102d-netd 已退出")
}
