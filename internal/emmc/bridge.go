package emmc

import "fmt"

const SourceBridgeSmart = "nvme_smart_bridge"

// ApplyBridgeSmart 展示桥接固件上报的磨损百分比，保留原生 JEDEC 字段。
func (d *Device) ApplyBridgeSmart(used *int) {
	if d == nil || !d.Bridge || used == nil || *used < 0 {
		return
	}
	u := *used
	level, label := "ok", "正常"
	switch {
	case u >= 95:
		level, label = "crit", "高危：桥接层上报寿命将尽"
	case u >= 80:
		level, label = "warn", "需要关注：桥接层上报寿命已用较多"
	}
	d.Health = Health{
		Level: level, LevelLabel: label, UsedPercent: u,
		Headline: fmt.Sprintf("桥接层 NVMe SMART 上报已用 %d%%。", u),
		Advice:   "该值由桥接固件换算；JEDEC Type A/B 和 PRE_EOL_INFO 暂未取得。",
		Source:   SourceBridgeSmart,
	}
}
