package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// DiskSmartDay 记录单块物理磁盘在某一天的 SMART 关键快照，用于追踪坏道增量与启停趋势。
type DiskSmartDay struct {
	Date                  string  `json:"date"`
	Device                string  `json:"device"`
	Model                 string  `json:"model,omitempty"`
	TempMaxC              float64 `json:"temp_max_c,omitempty"`
	PowerOnHours          int64   `json:"power_on_hours,omitempty"`
	UsedPercent           *int    `json:"used_percent,omitempty"`
	AvailableSpare        *int    `json:"available_spare,omitempty"`
	TotalWrittenBytes     int64   `json:"total_written_bytes,omitempty"`
	ReallocatedSectorCt   int64   `json:"reallocated_sector_ct"`
	PendingSectorCt       int64   `json:"pending_sector_ct"`
	UncorrectableSectorCt int64   `json:"uncorrectable_sector_ct"`
	UDMACRCErrorCt        int64   `json:"udma_crc_error_ct"`
	StartStopCount        int64   `json:"start_stop_count"`
	PowerCycleCount       int64   `json:"power_cycle_count"`
	LoadCycleCount        int64   `json:"load_cycle_count"`
}

// DiskSmartDelta 反映近 N 天（默认 7 天）某块物理硬盘关键健康计数的变化量。
type DiskSmartDelta struct {
	BaselineDays       int   `json:"baseline_days"`
	ReallocatedDelta   int64 `json:"reallocated_delta"`
	PendingDelta       int64 `json:"pending_delta"`
	UncorrectableDelta int64 `json:"uncorrectable_delta"`
	CRCDelta           int64 `json:"crc_delta"`
	LoadCycleDelta     int64 `json:"load_cycle_delta"`
	StartStopDelta     int64 `json:"start_stop_delta"`
	WrittenDeltaBytes  int64 `json:"written_delta_bytes"`
}

// DiskSmartStore 持久化各物理磁盘的每日 SMART 快照。
type DiskSmartStore struct {
	mu         sync.Mutex
	path       string
	retainDays int
	data       map[string]map[string]*DiskSmartDay // key(dev) -> date -> snapshot
}

// OpenDiskSmart 打开或创建 disk_smart_daily.json 存储。
func OpenDiskSmart(dataDir string, retainDays int) (*DiskSmartStore, error) {
	if retainDays <= 0 {
		retainDays = 90
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建数据目录失败：%w", err)
	}
	s := &DiskSmartStore{
		path:       filepath.Join(dataDir, "disk_smart_daily.json"),
		retainDays: retainDays,
		data:       make(map[string]map[string]*DiskSmartDay),
	}
	_ = s.load()
	return s, nil
}

func (s *DiskSmartStore) load() error {
	b, err := os.ReadFile(s.path)
	if os.IsNotExist(err) || len(b) == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	var raw map[string][]DiskSmartDay
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil
	}
	cutoff := time.Now().AddDate(0, 0, -s.retainDays).Local().Format("2006-01-02")
	for dev, list := range raw {
		m := make(map[string]*DiskSmartDay, len(list))
		for _, item := range list {
			if item.Date == "" || item.Date < cutoff {
				continue
			}
			cp := item
			m[item.Date] = &cp
		}
		if len(m) > 0 {
			s.data[dev] = m
		}
	}
	return nil
}

// SetRetainDays 动态更新物理盘每日 SMART 快照保留天数。
func (s *DiskSmartStore) SetRetainDays(days int) {
	if days <= 0 {
		return
	}
	s.mu.Lock()
	s.retainDays = days
	s.mu.Unlock()
}

// Prune 立即按当前保留天数裁剪过期物理盘快照并落盘。
func (s *DiskSmartStore) Prune() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.flushLocked()
}

// Record 更新某块盘今天的 SMART 快照（保留当日最高温度与最新坏道/计数）并落盘。
func (s *DiskSmartStore) Record(snap DiskSmartDay) error {
	if snap.Device == "" {
		return nil
	}
	if snap.Date == "" {
		snap.Date = time.Now().Local().Format("2006-01-02")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	byDate, ok := s.data[snap.Device]
	if !ok {
		byDate = make(map[string]*DiskSmartDay)
		s.data[snap.Device] = byDate
	}

	if prev, exists := byDate[snap.Date]; exists {
		if prev.TempMaxC > snap.TempMaxC {
			snap.TempMaxC = prev.TempMaxC
		}
		// 若今日所有关键 SMART 指标均无变化，跳过重复重写磁盘以减少对系统盘的写入磨损
		if prev.TempMaxC == snap.TempMaxC &&
			prev.PowerOnHours == snap.PowerOnHours &&
			prev.TotalWrittenBytes == snap.TotalWrittenBytes &&
			prev.ReallocatedSectorCt == snap.ReallocatedSectorCt &&
			prev.PendingSectorCt == snap.PendingSectorCt &&
			prev.UncorrectableSectorCt == snap.UncorrectableSectorCt &&
			prev.UDMACRCErrorCt == snap.UDMACRCErrorCt &&
			prev.StartStopCount == snap.StartStopCount &&
			prev.PowerCycleCount == snap.PowerCycleCount &&
			prev.LoadCycleCount == snap.LoadCycleCount &&
			intPtrEqual(prev.UsedPercent, snap.UsedPercent) &&
			intPtrEqual(prev.AvailableSpare, snap.AvailableSpare) {
			return nil
		}
	}
	cp := snap
	byDate[snap.Date] = &cp

	return s.flushLocked()
}

func intPtrEqual(a, b *int) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

// Delta 计算某块盘当前快照相对于最近 windowDays 天内最早基线的增量变化。
func (s *DiskSmartStore) Delta(device string, cur DiskSmartDay, windowDays int) DiskSmartDelta {
	if windowDays <= 0 {
		windowDays = 7
	}
	s.mu.Lock()
	byDate := s.data[device]
	if len(byDate) == 0 {
		s.mu.Unlock()
		return DiskSmartDelta{}
	}
	cutoff := time.Now().AddDate(0, 0, -windowDays).Local().Format("2006-01-02")
	today := time.Now().Local().Format("2006-01-02")
	var dates []string
	for d := range byDate {
		if d >= cutoff && d <= today {
			dates = append(dates, d)
		}
	}
	sort.Strings(dates)
	if len(dates) == 0 {
		s.mu.Unlock()
		return DiskSmartDelta{}
	}
	base := *byDate[dates[0]]
	s.mu.Unlock()

	var baseDays int
	if t0, err0 := time.Parse("2006-01-02", base.Date); err0 == nil {
		if t1, err1 := time.Parse("2006-01-02", today); err1 == nil {
			baseDays = int(t1.Sub(t0).Hours() / 24)
		}
	}
	if baseDays < 0 {
		baseDays = 0
	}

	nonNeg := func(a, b int64) int64 {
		if a > b {
			return a - b
		}
		return 0
	}

	return DiskSmartDelta{
		BaselineDays:       baseDays,
		ReallocatedDelta:   nonNeg(cur.ReallocatedSectorCt, base.ReallocatedSectorCt),
		PendingDelta:       nonNeg(cur.PendingSectorCt, base.PendingSectorCt),
		UncorrectableDelta: nonNeg(cur.UncorrectableSectorCt, base.UncorrectableSectorCt),
		CRCDelta:           nonNeg(cur.UDMACRCErrorCt, base.UDMACRCErrorCt),
		LoadCycleDelta:     nonNeg(cur.LoadCycleCount, base.LoadCycleCount),
		StartStopDelta:     nonNeg(cur.StartStopCount, base.StartStopCount),
		WrittenDeltaBytes:  nonNeg(cur.TotalWrittenBytes, base.TotalWrittenBytes),
	}
}

func (s *DiskSmartStore) flushLocked() error {
	cutoff := time.Now().AddDate(0, 0, -s.retainDays).Local().Format("2006-01-02")
	out := make(map[string][]DiskSmartDay, len(s.data))
	for dev, byDate := range s.data {
		list := make([]DiskSmartDay, 0, len(byDate))
		for dt, rec := range byDate {
			if dt < cutoff {
				delete(byDate, dt)
				continue
			}
			list = append(list, *rec)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Date < list[j].Date })
		if len(list) > 0 {
			out[dev] = list
		}
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
