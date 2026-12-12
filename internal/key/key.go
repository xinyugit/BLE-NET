// Package key 监听 REST 按键：该平台的 gpiochip1 line3 不支持中断（EDGE 请求返回 ENXIO），
// 因此采用定时轮询电平 + 去抖的方式识别长按（重启/关机）。配网不再依赖按键（蓝牙常开）。
package key

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/warthog618/go-gpiocdev"
)

// Event 按键动作
type Event int

const (
	// Reboot 长按 5 秒，重启设备
	Reboot Event = iota + 1
	// PowerOff 长按 10 秒，关机
	PowerOff
)

func (e Event) String() string {
	switch e {
	case Reboot:
		return "long-press-reboot"
	case PowerOff:
		return "long-press-poweroff"
	default:
		return fmt.Sprintf("event(%d)", int(e))
	}
}

// Config 按键参数
type Config struct {
	Chip         string        // GPIO 芯片
	Line         int           // 线路号
	PressedLevel int           // 按下时的电平值（低电平有效=0）
	Poll         time.Duration // 轮询周期
	Stable       int           // 连续一致采样次数（去抖）
	LongReboot   time.Duration // 长按重启阈值
	LongPowerOff time.Duration // 长按关机阈值
	Consumer     string        // 占用的 consumer 名称
}

// DefaultConfig 带默认值的按键参数
func DefaultConfig() Config {
	return Config{
		Chip:         "gpiochip1",
		Line:         3,
		PressedLevel: 0,
		Poll:         25 * time.Millisecond,
		Stable:       2,
		LongReboot:   5 * time.Second,
		LongPowerOff: 10 * time.Second,
		Consumer:     "w102d-netd",
	}
}

// Watcher REST 按键监听器
type Watcher struct {
	cfg Config
	log *slog.Logger
}

// New 创建监听器
func New(cfg Config, log *slog.Logger) *Watcher {
	if cfg.Poll <= 0 {
		cfg.Poll = 25 * time.Millisecond
	}
	if cfg.Stable <= 0 {
		cfg.Stable = 2
	}
	return &Watcher{cfg: cfg, log: log}
}

// Run 阻塞轮询按键，事件发送到 out；ctx 取消后返回。
func (w *Watcher) Run(ctx context.Context, out chan<- Event) error {
	line, err := gpiocdev.RequestLine(w.cfg.Chip, w.cfg.Line,
		gpiocdev.AsInput, gpiocdev.WithPullUp, gpiocdev.WithConsumer(w.cfg.Consumer))
	if err != nil {
		return fmt.Errorf("申请 %s line %d 失败: %w", w.cfg.Chip, w.cfg.Line, err)
	}
	defer line.Close()
	w.log.Info("REST 按键监听已启动", "chip", w.cfg.Chip, "line", w.cfg.Line, "poll", w.cfg.Poll)

	ticker := time.NewTicker(w.cfg.Poll)
	defer ticker.Stop()

	raw := -1
	stable := -1
	same := 0

	pressed := false
	var downAt time.Time

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}

		v, err := line.Value()
		if err != nil {
			w.log.Warn("读取按键电平失败", "err", err)
			continue
		}
		level := 0
		if v == w.cfg.PressedLevel {
			level = 1
		}
		if level == raw {
			same++
		} else {
			raw = level
			same = 1
		}
		if same < w.cfg.Stable || stable == raw {
			continue
		}
		stable = raw
		now := time.Now()

		if stable == 1 {
			// 按下：开始计时
			pressed = true
			downAt = now
			w.log.Debug("REST 键按下")
			continue
		}

		// 松开：按按住时长判定长按动作
		if !pressed {
			continue
		}
		pressed = false
		dur := now.Sub(downAt)
		downAt = time.Time{}
		switch {
		case dur >= w.cfg.LongPowerOff:
			w.log.Info("REST 键长按达到关机阈值", "held", dur)
			if !send(ctx, out, PowerOff) {
				return nil
			}
		case dur >= w.cfg.LongReboot:
			w.log.Info("REST 键长按达到重启阈值", "held", dur)
			if !send(ctx, out, Reboot) {
				return nil
			}
		}
	}
}

func send(ctx context.Context, out chan<- Event, e Event) bool {
	select {
	case out <- e:
		return true
	case <-ctx.Done():
		return false
	}
}
