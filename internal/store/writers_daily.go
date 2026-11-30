package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// WriterDelta 描述单次采样周期内某个进程/容器身份产生的新增写入字节。
type WriterDelta struct {
	Key          string // 稳定聚合键：name|container
	Name         string
	Container    string
	Category     string
	Command      string
	DeltaBytes   uint64 // 本周期新增写入字节
	BootTotal    uint64 // 该进程当前从开机/启动以来的内核累计写入
}

// WriterDayRecord 记录某一天内单个进程/容器的累计写入。
type WriterDayRecord struct {
	Key          string `json:"key"`
	Name         string `json:"name"`
	Container    string `json:"container,omitempty"`
	Category     string `json:"category,omitempty"`
	Command      string `json:"command,omitempty"`
	WrittenBytes uint64 `json:"written_bytes"`
}

// WriterRankEntry 是多周期写入排行（今日 / 本月 / 总累计）返回给前端的条目。
type WriterRankEntry struct {
	Key           string `json:"key"`
	Name          string `json:"name"`
	Container     string `json:"container,omitempty"`
	Category      string `json:"category"`
	Command       string `json:"command,omitempty"`
	PeriodBytes   uint64 `json:"period_write_bytes"`
	AllTimeBytes  uint64 `json:"all_time_write_bytes"`
}

type writersDiskFile struct {
	Days   map[string][]WriterDayRecord `json:"days"`
	Totals []WriterDayRecord            `json:"totals"`
}

// WritersDailyStore 持久化各进程/容器的每日写入与历史总累计写入（/data/writers_daily.json）。
// 每天仅保留写入量 Top 40，总累计保留 Top 80，严格限制磁盘与内存占用不随运行时间膨胀。
type WritersDailyStore struct {
	mu            sync.Mutex
	path          string
	retainDays    int
	flushInterval time.Duration
	days          map[string]map[string]*WriterDayRecord // date(YYYY-MM-DD) -> key -> rec
	totals        map[string]*WriterDayRecord            // key -> all-time accumulated rec
	dirty         bool
	lastFlush     time.Time
}

// OpenWritersDaily 打开或初始化 writers_daily.json。
func OpenWritersDaily(dataDir string, retainDays int) (*WritersDailyStore, error) {
	if retainDays <= 0 {
		retainDays = 180
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建数据目录失败：%w", err)
	}
	s := &WritersDailyStore{
		path:          filepath.Join(dataDir, "writers_daily.json"),
		retainDays:    retainDays,
		flushInterval: 5 * time.Minute,
		days:          make(map[string]map[string]*WriterDayRecord),
		totals:        make(map[string]*WriterDayRecord),
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *WritersDailyStore) SetRetainDays(days int) {
	if days <= 0 {
		return
	}
	s.mu.Lock()
	s.retainDays = days
	s.dirty = true
	s.mu.Unlock()
}

func (s *WritersDailyStore) SetFlushInterval(d time.Duration) {
	if d < time.Minute {
		d = time.Minute
	}
	s.mu.Lock()
	s.flushInterval = d
	s.mu.Unlock()
}

func (s *WritersDailyStore) load() error {
	b, err := os.ReadFile(s.path)
	if os.IsNotExist(err) || len(b) == 0 {
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取 %s 失败：%w", s.path, err)
	}
	var raw writersDiskFile
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil
	}
	cutoff := time.Now().AddDate(0, 0, -s.retainDays).Local().Format("2006-01-02")
	for dt, list := range raw.Days {
		if dt == "" || dt < cutoff {
			continue
		}
		m := make(map[string]*WriterDayRecord, len(list))
		for _, r := range list {
			if r.Key == "" || r.WrittenBytes == 0 {
				continue
			}
			cp := r
			m[r.Key] = &cp
		}
		if len(m) > 0 {
			s.days[dt] = m
		}
	}
	for _, r := range raw.Totals {
		if r.Key == "" || r.WrittenBytes == 0 {
			continue
		}
		cp := r
		s.totals[r.Key] = &cp
	}
	return nil
}

// RecordDeltas 将本周期各进程/容器新增写入字节累加到当日记录与总累计记录。
func (s *WritersDailyStore) RecordDeltas(now time.Time, deltas []WriterDelta) {
	if len(deltas) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	date := now.Local().Format("2006-01-02")
	dayMap, ok := s.days[date]
	if !ok {
		dayMap = make(map[string]*WriterDayRecord)
		s.days[date] = dayMap
	}

	changed := false
	for _, d := range deltas {
		if d.Key == "" {
			continue
		}
		if d.DeltaBytes > 0 {
			rec, exists := dayMap[d.Key]
			if !exists {
				rec = &WriterDayRecord{
					Key:       d.Key,
					Name:      d.Name,
					Container: d.Container,
					Category:  d.Category,
					Command:   d.Command,
				}
				dayMap[d.Key] = rec
			}
			rec.WrittenBytes += d.DeltaBytes
			if d.Command != "" {
				rec.Command = d.Command
			}
			if d.Category != "" {
				rec.Category = d.Category
			}

			tot, tExists := s.totals[d.Key]
			if !tExists {
				tot = &WriterDayRecord{
					Key:       d.Key,
					Name:      d.Name,
					Container: d.Container,
					Category:  d.Category,
					Command:   d.Command,
				}
				s.totals[d.Key] = tot
			}
			tot.WrittenBytes += d.DeltaBytes
			if d.BootTotal > tot.WrittenBytes {
				tot.WrittenBytes = d.BootTotal
			}
			if d.Command != "" {
				tot.Command = d.Command
			}
			changed = true
		} else if d.BootTotal > 0 {
			// 首次启动或运行中的常驻进程：将内核已累计写入作为总累计下限，但不污染「今日」增量
			tot, tExists := s.totals[d.Key]
			if !tExists {
				s.totals[d.Key] = &WriterDayRecord{
					Key:          d.Key,
					Name:         d.Name,
					Container:    d.Container,
					Category:     d.Category,
					Command:      d.Command,
					WrittenBytes: d.BootTotal,
				}
				changed = true
			} else if d.BootTotal > tot.WrittenBytes {
				tot.WrittenBytes = d.BootTotal
				changed = true
			}
		}
	}

	if changed {
		s.dirty = true
		s.maybeFlushLocked(now)
	}
}

// SeedDemo 为演示模式预填今日、本月及历史总累计进程写入排行（仅当尚无数据时填充）。
func (s *WritersDailyStore) SeedDemo(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.days) > 0 || len(s.totals) > 0 {
		return
	}

	type demoProc struct {
		name, container, cat, cmd string
		dailyGB                   float64
		priorTotalGB              float64
	}
	procs := []demoProc{
		{"dockerd", "Docker 引擎", "docker", "/usr/bin/dockerd -H fd:// --data-root=/var/lib/docker", 4.82, 420.5},
		{"postgres", "容器 c8f2a910e3b1", "docker", "postgres: walwriter (immich-db)", 3.14, 286.4},
		{"qemu-system-x86", "宿主机进程", "app", "/usr/bin/qemu-system-x86_64 -name fnOS", 2.46, 205.7},
		{"systemd-journald", "系统日志服务", "system", "/lib/systemd/systemd-journald", 1.29, 98.2},
		{"qbittorrent-nox", "容器 5e10b7d42c98", "docker", "/usr/bin/qbittorrent-nox --webui-port=8085", 0.92, 164.0},
		{"media-indexer", "系统服务", "system", "/usr/libexec/nas/media-indexer --scan-delta", 0.51, 41.8},
		{"emmcguard", "容器 21d9f0a871bc", "docker", "/usr/bin/emmcguard -data /data", 0.018, 1.4},
	}

	// 填充本月近 25 天数据（保证本月排行明显大于今日排行）
	for dayBack := 24; dayBack >= 0; dayBack-- {
		dt := now.AddDate(0, 0, -dayBack).Local().Format("2006-01-02")
		dm := make(map[string]*WriterDayRecord, len(procs))
		for idx, p := range procs {
			key := p.name + "|" + p.container
			factor := 0.82 + 0.36*float64((dayBack+idx*3)%5)/4.0
			if dayBack == 0 {
				factor = 1.0
			}
			bytes := uint64(p.dailyGB * factor * 1e9)
			dm[key] = &WriterDayRecord{
				Key:          key,
				Name:         p.name,
				Container:    p.container,
				Category:     p.cat,
				Command:      p.cmd,
				WrittenBytes: bytes,
			}
			tot, ok := s.totals[key]
			if !ok {
				tot = &WriterDayRecord{
					Key:          key,
					Name:         p.name,
					Container:    p.container,
					Category:     p.cat,
					Command:      p.cmd,
					WrittenBytes: uint64(p.priorTotalGB * 1e9),
				}
				s.totals[key] = tot
			}
			tot.WrittenBytes += bytes
		}
		s.days[dt] = dm
	}
	s.dirty = true
	_ = s.flushLocked(now)
}

// Top 返回指定周期（"day" | "month" | "total"）的写入排行 Top N。
// liveBootTotals 允许传入当前实时采到的各聚合键开机总写入，保证「总累计」首日即有完整数据。
func (s *WritersDailyStore) Top(period string, now time.Time, liveBootTotals map[string]WriterDayRecord, limit int) (entries []WriterRankEntry, periodLabel string, trackedDays int) {
	if limit <= 0 {
		limit = 10
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	today := now.Local().Format("2006-01-02")
	monthPrefix := now.Local().Format("2006-01")
	trackedDays = len(s.days)

	agg := make(map[string]*WriterRankEntry)
	ensure := func(r *WriterDayRecord) *WriterRankEntry {
		e, ok := agg[r.Key]
		if !ok {
			e = &WriterRankEntry{
				Key:       r.Key,
				Name:      r.Name,
				Container: r.Container,
				Category:  r.Category,
				Command:   r.Command,
			}
			agg[r.Key] = e
		}
		if e.Command == "" && r.Command != "" {
			e.Command = r.Command
		}
		return e
	}

	switch period {
	case "day":
		periodLabel = "今日写入（" + today + "）"
		if dm, ok := s.days[today]; ok {
			for _, r := range dm {
				if r.WrittenBytes == 0 {
					continue
				}
				e := ensure(r)
				e.PeriodBytes += r.WrittenBytes
			}
		}
	case "month":
		periodLabel = "本月累计（" + monthPrefix + "）"
		monthDays := 0
		for dt, dm := range s.days {
			if !strings.HasPrefix(dt, monthPrefix) {
				continue
			}
			monthDays++
			for _, r := range dm {
				if r.WrittenBytes == 0 {
					continue
				}
				e := ensure(r)
				e.PeriodBytes += r.WrittenBytes
			}
		}
		if monthDays > 0 {
			periodLabel = fmt.Sprintf("本月累计（%s · 已录 %d 天）", monthPrefix, monthDays)
		}
	default: // "total"
		periodLabel = "历史总累计（跨重启）"
		if trackedDays > 0 {
			periodLabel = fmt.Sprintf("历史总累计（已追踪 %d 天）", trackedDays)
		}
		for _, r := range s.totals {
			if r.WrittenBytes == 0 {
				continue
			}
			e := ensure(r)
			e.PeriodBytes = r.WrittenBytes
			e.AllTimeBytes = r.WrittenBytes
		}
		for k, lr := range liveBootTotals {
			if lr.WrittenBytes == 0 {
				continue
			}
			cp := lr
			cp.Key = k
			e := ensure(&cp)
			if lr.WrittenBytes > e.PeriodBytes {
				e.PeriodBytes = lr.WrittenBytes
			}
			if lr.WrittenBytes > e.AllTimeBytes {
				e.AllTimeBytes = lr.WrittenBytes
			}
		}
	}

	// 补齐每个条目的总累计字段，供副标签展示
	for k, e := range agg {
		if tot, ok := s.totals[k]; ok && tot.WrittenBytes > e.AllTimeBytes {
			e.AllTimeBytes = tot.WrittenBytes
		}
		if lr, ok := liveBootTotals[k]; ok && lr.WrittenBytes > e.AllTimeBytes {
			e.AllTimeBytes = lr.WrittenBytes
		}
		if e.PeriodBytes > e.AllTimeBytes {
			e.AllTimeBytes = e.PeriodBytes
		}
	}

	out := make([]WriterRankEntry, 0, len(agg))
	for _, e := range agg {
		if e.PeriodBytes == 0 {
			continue
		}
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PeriodBytes != out[j].PeriodBytes {
			return out[i].PeriodBytes > out[j].PeriodBytes
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, periodLabel, trackedDays
}

func (s *WritersDailyStore) Prune() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.flushLocked(time.Now())
}

func (s *WritersDailyStore) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.flushLocked(time.Now())
}

func (s *WritersDailyStore) maybeFlushLocked(now time.Time) {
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

func (s *WritersDailyStore) flushLocked(now time.Time) error {
	const (
		maxPerDay = 40
		maxTotals = 80
	)
	cutoff := now.AddDate(0, 0, -s.retainDays).Local().Format("2006-01-02")
	outDays := make(map[string][]WriterDayRecord, len(s.days))
	for dt, dm := range s.days {
		if dt < cutoff {
			delete(s.days, dt)
			continue
		}
		list := make([]WriterDayRecord, 0, len(dm))
		for _, r := range dm {
			if r.WrittenBytes > 0 {
				list = append(list, *r)
			}
		}
		sort.Slice(list, func(i, j int) bool { return list[i].WrittenBytes > list[j].WrittenBytes })
		if len(list) > maxPerDay {
			list = list[:maxPerDay]
			// 同步裁剪内存，避免低写入长尾进程占内存
			trimmed := make(map[string]*WriterDayRecord, len(list))
			for i := range list {
				cp := list[i]
				trimmed[cp.Key] = &cp
			}
			s.days[dt] = trimmed
		}
		if len(list) > 0 {
			outDays[dt] = list
		}
	}

	outTotals := make([]WriterDayRecord, 0, len(s.totals))
	for _, r := range s.totals {
		if r.WrittenBytes > 0 {
			outTotals = append(outTotals, *r)
		}
	}
	sort.Slice(outTotals, func(i, j int) bool { return outTotals[i].WrittenBytes > outTotals[j].WrittenBytes })
	if len(outTotals) > maxTotals {
		outTotals = outTotals[:maxTotals]
		trimmed := make(map[string]*WriterDayRecord, len(outTotals))
		for i := range outTotals {
			cp := outTotals[i]
			trimmed[cp.Key] = &cp
		}
		s.totals = trimmed
	}

	payload := writersDiskFile{Days: outDays, Totals: outTotals}
	b, err := json.MarshalIndent(payload, "", "  ")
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
