package store

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// DailyIORecord 保存单个设备在某个自然日的累计写入统计，持久化至 daily_io.json。
// LastRawBytes 记录最近一次读取到的内核单调写入计数器值（SectorsWritten * 512），
// 用于在容器重启或宿主机重启后无跳变、不重复地续算当日写入量。
type DailyIORecord struct {
	Date         string `json:"date"`
	WrittenBytes uint64 `json:"written_bytes"`
	TrackedSecs  int64  `json:"tracked_secs"`
	LastRawBytes uint64 `json:"last_raw_bytes"`
}

// DailyIOPoint 是接口返回给前端的单日写入柱状图数据点。
type DailyIOPoint struct {
	Date         string  `json:"date"`
	WrittenBytes uint64  `json:"written_bytes"`
	TrackedSecs  int64   `json:"tracked_secs"`
	AvgBps       float64 `json:"avg_bps"`
}

// DailyIOSummary 汇总单设备的长期日均写入统计与置信度，用于稳定的寿命预估。
type DailyIOSummary struct {
	Device              string         `json:"device"`
	Days                []DailyIOPoint `json:"days"`
	TrackedDays         int            `json:"tracked_days"`
	TrackedSeconds      int64          `json:"tracked_seconds"`
	TodayWrittenBytes   uint64         `json:"today_written_bytes"`
	TodayTrackedSeconds int64          `json:"today_tracked_seconds"`
	AvgDailyBytes7d     float64        `json:"avg_daily_bytes_7d"`
	AvgDailyBytes30d    float64        `json:"avg_daily_bytes_30d"`
	StableDailyBytes    float64        `json:"stable_daily_bytes"`
	Confidence          string         `json:"confidence"`       // "low" | "medium" | "high"
	ConfidenceLabel     string         `json:"confidence_label"` // 人类可读置信度说明
	BasisLabel          string         `json:"basis_label"`      // 推算口径说明
	CalibratedTierBytes float64        `json:"calibrated_tier_bytes,omitempty"`
	CalibratedNote      string         `json:"calibrated_note,omitempty"`
}

// DailyIOStore 管理所有块设备的每日累计写入落盘存储。
type DailyIOStore struct {
	mu            sync.Mutex
	path          string
	retainDays    int
	flushInterval time.Duration
	data          map[string]map[string]*DailyIORecord // device -> date -> record
	dirty         bool
	lastFlush     time.Time
}

// OpenDailyIO 打开或初始化 daily_io.json 存储。
func OpenDailyIO(dataDir string, retainDays int) (*DailyIOStore, error) {
	if retainDays <= 0 {
		retainDays = 180
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建数据目录失败：%w", err)
	}
	s := &DailyIOStore{
		path:          filepath.Join(dataDir, "daily_io.json"),
		retainDays:    retainDays,
		flushInterval: 5 * time.Minute,
		data:          make(map[string]map[string]*DailyIORecord),
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// SetRetainDays 动态更新每日写入记录的保留天数。
func (s *DailyIOStore) SetRetainDays(days int) {
	if days <= 0 {
		return
	}
	s.mu.Lock()
	s.retainDays = days
	s.dirty = true
	s.mu.Unlock()
}

// SetFlushInterval 动态调整合并落盘周期，减少对 NAS 系统盘的自身写入频次。
func (s *DailyIOStore) SetFlushInterval(d time.Duration) {
	if d < time.Minute {
		d = time.Minute
	}
	s.mu.Lock()
	s.flushInterval = d
	s.mu.Unlock()
}

// Prune 立即按当前保留天数裁剪过期记录并原子落盘。
func (s *DailyIOStore) Prune() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.flushLocked(time.Now())
}

func (s *DailyIOStore) load() error {
	b, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取 %s 失败：%w", s.path, err)
	}
	if len(b) == 0 {
		return nil
	}
	var raw map[string][]DailyIORecord
	if err := json.Unmarshal(b, &raw); err != nil {
		// 容忍损坏文件，不阻塞服务启动
		return nil
	}
	cutoff := time.Now().AddDate(0, 0, -s.retainDays).Local().Format("2006-01-02")
	for dev, list := range raw {
		if _, ok := s.data[dev]; !ok {
			s.data[dev] = make(map[string]*DailyIORecord)
		}
		for _, r := range list {
			if r.Date == "" || r.Date < cutoff {
				continue
			}
			cp := r
			s.data[dev][r.Date] = &cp
		}
	}
	return nil
}

// Record 记录某设备最新一次内核单调累计写入字节数与采样间隔秒数。
// 若当日尚无基线且未有昨日基线，先建立基线避免把开机以来的历史累计误算成“今天一秒写入”。
func (s *DailyIOStore) Record(device string, rawWrittenBytes uint64, dtSec float64, now time.Time) {
	if device == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	date := now.Local().Format("2006-01-02")
	byDate, ok := s.data[device]
	if !ok {
		byDate = make(map[string]*DailyIORecord)
		s.data[device] = byDate
	}

	rec, exists := byDate[date]
	if !exists {
		// 尝试衔接前一天最后一次 raw 计数器，这样跨午夜的第一笔增量也不会丢失。
		prevDate := now.AddDate(0, 0, -1).Local().Format("2006-01-02")
		var prevRaw uint64
		hasPrev := false
		if pr, ok := byDate[prevDate]; ok && pr.LastRawBytes > 0 {
			prevRaw = pr.LastRawBytes
			hasPrev = true
		}
		rec = &DailyIORecord{
			Date:         date,
			LastRawBytes: rawWrittenBytes,
		}
		if hasPrev {
			if rawWrittenBytes >= prevRaw {
				rec.WrittenBytes = rawWrittenBytes - prevRaw
			} else {
				// 宿主机重启导致内核计数器清零
				rec.WrittenBytes = rawWrittenBytes
			}
			if dtSec > 0 && dtSec < 3600 {
				rec.TrackedSecs = int64(math.Round(dtSec))
			}
		}
		byDate[date] = rec
		s.dirty = true
		s.maybeFlushLocked(now)
		return
	}

	if rec.LastRawBytes == 0 {
		rec.LastRawBytes = rawWrittenBytes
	} else if rawWrittenBytes >= rec.LastRawBytes {
		rec.WrittenBytes += rawWrittenBytes - rec.LastRawBytes
		rec.LastRawBytes = rawWrittenBytes
	} else {
		// 宿主机重启后计数器归零，直接把重启后的新增计数记入当日写入
		rec.WrittenBytes += rawWrittenBytes
		rec.LastRawBytes = rawWrittenBytes
	}

	if dtSec > 0 && dtSec < 3600 {
		rec.TrackedSecs += int64(math.Round(dtSec))
		if rec.TrackedSecs > 86400 {
			rec.TrackedSecs = 86400
		}
	}
	s.dirty = true
	s.maybeFlushLocked(now)
}

// SeedDay 用于演示模式或测试写入历史某天的模拟写入数据（仅在无数据时写入）。
func (s *DailyIOStore) SeedDay(device, date string, writtenBytes uint64, trackedSecs int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	byDate, ok := s.data[device]
	if !ok {
		byDate = make(map[string]*DailyIORecord)
		s.data[device] = byDate
	}
	if _, exists := byDate[date]; exists {
		return
	}
	byDate[date] = &DailyIORecord{
		Date:         date,
		WrittenBytes: writtenBytes,
		TrackedSecs:  trackedSecs,
	}
	s.dirty = true
}

// HasDevice 判断设备是否已有任何日写入记录。
func (s *DailyIOStore) HasDevice(device string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.data[device]) > 0
}

// Flush 强制将内存状态原子落盘到 daily_io.json。
func (s *DailyIOStore) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.flushLocked(time.Now())
}

func (s *DailyIOStore) maybeFlushLocked(now time.Time) {
	if !s.dirty {
		return
	}
	gap := s.flushInterval
	if gap < time.Minute {
		gap = 5 * time.Minute
	}
	if s.lastFlush.IsZero() || now.Sub(s.lastFlush) >= gap {
		_ = s.flushLocked(now)
	}
}

func (s *DailyIOStore) flushLocked(now time.Time) error {
	cutoff := now.AddDate(0, 0, -s.retainDays).Local().Format("2006-01-02")
	out := make(map[string][]DailyIORecord, len(s.data))
	for dev, byDate := range s.data {
		list := make([]DailyIORecord, 0, len(byDate))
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
	s.dirty = false
	s.lastFlush = now
	return nil
}

// Summary 返回指定设备近 days 天的每日写入柱状图序列、7d/30d 日均及置信度评估。
// 可传入 hist 与 sizeBytes 用于检查是否存在覆盖完整的真实磨损档位跃迁，反推实测每档（10%）可写字节数。
func (s *DailyIOStore) Summary(device string, days int, hist *History, sizeBytes ...int64) DailyIOSummary {
	if days <= 0 {
		days = 30
	}
	now := time.Now()
	today := now.Local().Format("2006-01-02")

	s.mu.Lock()
	byDate := s.data[device]
	copied := make(map[string]DailyIORecord, len(byDate))
	for k, v := range byDate {
		copied[k] = *v
	}
	s.mu.Unlock()

	points := make([]DailyIOPoint, 0, days)
	for i := days - 1; i >= 0; i-- {
		d := now.AddDate(0, 0, -i).Local().Format("2006-01-02")
		pt := DailyIOPoint{Date: d}
		if rec, ok := copied[d]; ok {
			pt.WrittenBytes = rec.WrittenBytes
			pt.TrackedSecs = rec.TrackedSecs
			if rec.TrackedSecs > 0 {
				pt.AvgBps = float64(rec.WrittenBytes) / float64(rec.TrackedSecs)
			}
		}
		points = append(points, pt)
	}

	var totalTrackedDays int
	var totalTrackedSecs int64
	var todayBytes uint64
	var todaySecs int64

	if rec, ok := copied[today]; ok {
		todayBytes = rec.WrittenBytes
		todaySecs = rec.TrackedSecs
	}

	for _, rec := range copied {
		if rec.TrackedSecs > 0 || rec.WrittenBytes > 0 {
			totalTrackedDays++
			totalTrackedSecs += rec.TrackedSecs
		}
	}

	avg7 := computeRollingDailyAvg(copied, now, 7)
	avg30 := computeRollingDailyAvg(copied, now, 30)

	// 根据已积累样本天数分级选择稳定日均基准，并评估置信度：
	// - < 24h（或仅 1 天且不足 24h）：低可信度（冷启动）
	// - 1~6 天：中可信度（优先近 7 天日均）
	// - >= 7 天：高可信度（优先近 30 天去极值稳健日均）
	var stable float64
	var conf, confLabel, basis string

	switch {
	case totalTrackedDays >= 7 && totalTrackedSecs >= 5*86400:
		stable = avg30
		if stable <= 0 {
			stable = avg7
		}
		conf = "high"
		confLabel = fmt.Sprintf("长期稳定（已测 %d 天 · 可信度高）", totalTrackedDays)
		if totalTrackedDays >= 30 {
			basis = "基于近 30 天日均写入量"
		} else {
			basis = fmt.Sprintf("基于近 %d 天日均写入量", totalTrackedDays)
		}
	case totalTrackedDays >= 2 || totalTrackedSecs >= 86400:
		stable = avg7
		if stable <= 0 {
			stable = avg30
		}
		conf = "medium"
		confLabel = fmt.Sprintf("中期校准中（已测 %d 天 · 可信度中）", totalTrackedDays)
		basis = fmt.Sprintf("基于近 %d 天累计日均写入", totalTrackedDays)
	default:
		stable = avg7
		hours := float64(totalTrackedSecs) / 3600.0
		conf = "low"
		if hours >= 1 {
			confLabel = fmt.Sprintf("样本积累中（已测 %.1f 小时 · 可信度低）", hours)
		} else if totalTrackedSecs > 0 {
			confLabel = fmt.Sprintf("刚启动采样（已测 %d 分钟 · 可信度低）", int(math.Max(1, float64(totalTrackedSecs)/60.0)))
		} else {
			confLabel = "等待写入采样（可信度低）"
		}
		basis = "样本不足 24 小时，按已测时段折算日均"
	}

	sum := DailyIOSummary{
		Device:              device,
		Days:                points,
		TrackedDays:         totalTrackedDays,
		TrackedSeconds:      totalTrackedSecs,
		TodayWrittenBytes:   todayBytes,
		TodayTrackedSeconds: todaySecs,
		AvgDailyBytes7d:     avg7,
		AvgDailyBytes30d:    avg30,
		StableDailyBytes:    stable,
		Confidence:          conf,
		ConfidenceLabel:     confLabel,
		BasisLabel:          basis,
	}

	// 若长期监测中实际观测到覆盖完整的 eMMC 寿命档位（1~10 档）真实跃迁，反推每 10% 磨损的实测写入字节。
	if hist != nil {
		var devSize int64
		if len(sizeBytes) > 0 {
			devSize = sizeBytes[0]
		}
		if tierBytes, note := calibrateTierBytes(device, copied, hist, devSize); tierBytes > 0 {
			sum.CalibratedTierBytes = tierBytes
			sum.CalibratedNote = note
		}
	}

	return sum
}

// computeRollingDailyAvg 计算过去 windowDays 天的稳健日均写入字节数。
// 对已完整采集（>= 12 小时）的历史自然日直接取当日写入；对仅采了部分时间的今天，
// 当尚无完整历史日时按时间比例折算（>= 5 分钟生效），已有完整历史日时用时间加权合并，避免短时噪音放大。
// 当有效天数 >= 7 天时，轻微截尾（去除最高的 1 个极端异常备份日）提高长期预测稳定性。
func computeRollingDailyAvg(byDate map[string]DailyIORecord, now time.Time, windowDays int) float64 {
	today := now.Local().Format("2006-01-02")
	var fullDays []float64
	var totalBytes float64
	var totalSecs int64

	for i := 0; i < windowDays; i++ {
		d := now.AddDate(0, 0, -i).Local().Format("2006-01-02")
		rec, ok := byDate[d]
		if !ok || (rec.TrackedSecs <= 0 && rec.WrittenBytes == 0) {
			continue
		}
		if d != today && rec.TrackedSecs >= 12*3600 {
			fullDays = append(fullDays, float64(rec.WrittenBytes))
		}
		totalBytes += float64(rec.WrittenBytes)
		totalSecs += rec.TrackedSecs
	}

	if len(fullDays) >= 7 {
		sort.Float64s(fullDays)
		// 去掉单日最高尖峰（例如某天一次性迁移大文件），让长期日均更贴合常态负载
		trimmed := fullDays[:len(fullDays)-1]
		var sum float64
		for _, v := range trimmed {
			sum += v
		}
		return sum / float64(len(trimmed))
	}

	if len(fullDays) > 0 {
		// 将完整自然日与当日部分采样按秒加权
		if totalSecs > 0 {
			return totalBytes * (86400.0 / float64(totalSecs))
		}
		var sum float64
		for _, v := range fullDays {
			sum += v
		}
		return sum / float64(len(fullDays))
	}

	// 尚无完整历史日：只要已有至少 2 秒真实采样间隔，即按已测时段折算日均，避免刚启动几秒误显极小值
	if totalSecs >= 2 {
		return totalBytes * (86400.0 / float64(totalSecs))
	}
	return 0
}

// calibrateTierBytes 检查设备历史上是否出现过跨至少 2 个完整档位跃迁（1~10 档）且期间每日写入记录覆盖率 >= 70%，
// 同时校验反推结果符合闪存物理合理下界（每 10% 档至少 10× 标称容量，即总耐写 >= 100× P/E），避免冷启动或缺失日期导致严重低估。
func calibrateTierBytes(device string, byDate map[string]DailyIORecord, hist *History, devSizeBytes int64) (float64, string) {
	samples := hist.Recent(device, 365*24*time.Hour)
	if len(samples) < 2 {
		return 0, ""
	}
	firstTierDate := map[int]string{}
	for _, smp := range samples {
		tier := maxInt(smp.LifeTimeTypA, smp.LifeTimeTypB)
		if tier < 1 || tier > 10 {
			continue
		}
		d := smp.Time.Local().Format("2006-01-02")
		if _, ok := firstTierDate[tier]; !ok {
			firstTierDate[tier] = d
		}
	}
	if len(firstTierDate) < 3 {
		// 至少观察到 3 个不同档位（即至少跨过 1 个完整 10% 区间，规避“刚部署时恰好处于档位边缘”的误差）
		return 0, ""
	}
	tiers := make([]int, 0, len(firstTierDate))
	for t := range firstTierDate {
		tiers = append(tiers, t)
	}
	sort.Ints(tiers)
	// 从第二出现的档位起算（首次观测档位不知道已在该档内磨损了多少）
	lo, hi := tiers[1], tiers[len(tiers)-1]
	dLo, dHi := firstTierDate[lo], firstTierDate[hi]
	if hi <= lo || dHi <= dLo {
		return 0, ""
	}
	tLo, err1 := time.Parse("2006-01-02", dLo)
	tHi, err2 := time.Parse("2006-01-02", dHi)
	if err1 != nil || err2 != nil {
		return 0, ""
	}
	spanDays := int(tHi.Sub(tLo).Hours()/24) + 1
	if spanDays < 7 {
		return 0, ""
	}

	var sumBytes uint64
	var trackedDays int
	for d, rec := range byDate {
		if d >= dLo && d <= dHi && rec.TrackedSecs >= 12*3600 {
			sumBytes += rec.WrittenBytes
			trackedDays++
		}
	}
	// 期间完整记录天覆盖率不足 70% 时不触发实测校准，避免漏记数据拉低估算
	if trackedDays < 7 || float64(trackedDays)/float64(spanDays) < 0.7 {
		return 0, ""
	}
	bytesPerTier := float64(sumBytes) / float64(hi-lo)
	minPlausible := float64(100 * 1024 * 1024)
	if devSizeBytes > 0 {
		// 物理合理下界：总耐写至少 100× 标称容量（每 10% 档位至少 10× 容量）
		minPlausible = float64(devSizeBytes) * 10
	}
	if bytesPerTier < minPlausible {
		return 0, ""
	}
	note := fmt.Sprintf("已按实测磨损校准（第 %d→%d 档，实测 %d 天）", lo, hi, trackedDays)
	return bytesPerTier, note
}
