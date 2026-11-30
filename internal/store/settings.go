package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// Settings 是持久化在 /data/settings.json 的服务端轻量配置，跨设备/跨浏览器同步。
type Settings struct {
	EnduranceFactor     int     `json:"endurance_factor"`       // eMMC 参考耐写倍率：500 | 1000 | 3000
	TempWarnHDD         float64 `json:"temp_warn_hdd"`          // 机械/SATA 盘高温关注线（℃）
	TempWarnNVMe        float64 `json:"temp_warn_nvme"`         // NVMe 固态盘高温关注线（℃）
	SpikeMultiplier     float64 `json:"spike_multiplier"`       // 单日写入高于均值多少倍标为异常尖峰
	DailyWriteWarnGB    float64 `json:"daily_write_warn_gb"`    // 单日写入超过多少 GB 标为高写提示
	RespectStandby      bool    `json:"respect_standby"`        // 机械盘 SMART 探测启用 -n standby 休眠避让
	ReportMaskHostname  bool    `json:"report_mask_hostname"`   // 导出体检报告时隐藏主机名
	ReportMaskModelTail bool    `json:"report_mask_model_tail"` // 导出体检报告时隐藏型号尾段编号

	// 数据保存时长与轻量化运行控制
	RetentionDays    int  `json:"retention_days"`     // 历史数据保留天数：30 | 90 | 180 | 365
	FlushIntervalMin int  `json:"flush_interval_min"` // 每日写入历史落盘合并间隔（分钟）：5 | 15 | 30
	IdlePowerSave    bool `json:"idle_power_save"`    // 无人访问页面时自动降频省电（暂停 iotop 遍历）
	EnableProcessIO  bool `json:"enable_process_io"`  // 是否开启宿主机写入进程排行追踪（iotop）
	QuietAccessLog   bool `json:"quiet_access_log"`   // 静默常规轮询 GET 日志，避免容器日志写爆系统盘
}

// DefaultSettings 返回开箱即用的稳妥默认配置。
func DefaultSettings() Settings {
	return Settings{
		EnduranceFactor:     1000,
		TempWarnHDD:         52,
		TempWarnNVMe:        65,
		SpikeMultiplier:     2.5,
		DailyWriteWarnGB:    20,
		RespectStandby:      true,
		ReportMaskHostname:  true,
		ReportMaskModelTail: false,
		RetentionDays:       180,
		FlushIntervalMin:    5,
		IdlePowerSave:       true,
		EnableProcessIO:     true,
		QuietAccessLog:      true,
	}
}

// Normalize 规范化越界配置值，避免脏输入破坏显示与探测逻辑。
func (st Settings) Normalize() Settings {
	def := DefaultSettings()
	if st.EnduranceFactor != 500 && st.EnduranceFactor != 1000 && st.EnduranceFactor != 3000 {
		st.EnduranceFactor = def.EnduranceFactor
	}
	if st.TempWarnHDD < 35 || st.TempWarnHDD > 70 {
		st.TempWarnHDD = def.TempWarnHDD
	}
	if st.TempWarnNVMe < 45 || st.TempWarnNVMe > 85 {
		st.TempWarnNVMe = def.TempWarnNVMe
	}
	if st.SpikeMultiplier < 1.5 || st.SpikeMultiplier > 10 {
		st.SpikeMultiplier = def.SpikeMultiplier
	}
	if st.DailyWriteWarnGB < 1 || st.DailyWriteWarnGB > 2000 {
		st.DailyWriteWarnGB = def.DailyWriteWarnGB
	}
	if st.RetentionDays != 30 && st.RetentionDays != 90 && st.RetentionDays != 180 && st.RetentionDays != 365 {
		st.RetentionDays = def.RetentionDays
	}
	if st.FlushIntervalMin != 5 && st.FlushIntervalMin != 15 && st.FlushIntervalMin != 30 {
		st.FlushIntervalMin = def.FlushIntervalMin
	}
	return st
}

// SettingsStore 管理 /data/settings.json 读写。
type SettingsStore struct {
	mu   sync.RWMutex
	path string
	cur  Settings
}

// OpenSettings 加载或初始化服务端配置存储。
func OpenSettings(dataDir string) (*SettingsStore, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建数据目录失败：%w", err)
	}
	ss := &SettingsStore{
		path: filepath.Join(dataDir, "settings.json"),
		cur:  DefaultSettings(),
	}
	if b, err := os.ReadFile(ss.path); err == nil && len(b) > 0 {
		loaded := DefaultSettings()
		if json.Unmarshal(b, &loaded) == nil {
			ss.cur = loaded.Normalize()
		}
	}
	return ss, nil
}

// Get 返回当前配置副本。
func (ss *SettingsStore) Get() Settings {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	return ss.cur
}

// Save 规范化并原子保存新配置。
func (ss *SettingsStore) Save(next Settings) (Settings, error) {
	norm := next.Normalize()
	b, err := json.MarshalIndent(norm, "", "  ")
	if err != nil {
		return norm, err
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	tmp := ss.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return ss.cur, err
	}
	if err := os.Rename(tmp, ss.path); err != nil {
		_ = os.Remove(tmp)
		return ss.cur, err
	}
	ss.cur = norm
	return norm, nil
}
