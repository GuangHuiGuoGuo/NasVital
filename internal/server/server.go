// Package server 提供 EmmcGuard 的 HTTP 接口：实时健康数据、历史趋势、静态前端。
package server

import (
	"embed"
	"encoding/json"
	"io/fs"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"emmcguard/internal/diskstats"
	"emmcguard/internal/emmc"
	"emmcguard/internal/health"
	"emmcguard/internal/store"
)

// Config 是启动服务所需的配置。
type Config struct {
	Listen       string        // 监听地址，如 ":5000"
	SysRoot      string        // 挂载进容器的主机 /sys 路径，如 "/host/sys"
	ProcRoot     string        // 挂载进容器的主机 /proc 路径，如 "/host/proc"（用于实时写入速率/IOPS 统计）
	DataDir      string        // 历史数据落盘目录
	ScanInterval time.Duration // 后台扫描间隔
	Retain       time.Duration // 历史保留时长
	MinGap       time.Duration // 同设备落盘最小间隔
	WebFS        fs.FS         // 内嵌的前端静态文件
	Version      string
	Demo         bool // 演示模式：用虚构数据展示界面，不读取真实硬件（预览/开发用，生产不要开启）
}

// Server 持有运行时状态：最近一次扫描结果的缓存，以及历史存储。
type Server struct {
	cfg     Config
	hist    *store.History
	mu      sync.RWMutex
	last    []emmc.Device
	lastErr string
	lastAt  time.Time

	// 实时写入统计（独立于上面的寿命寄存器扫描，采样频率更高）。
	ioMu      sync.Mutex
	ioLastRaw map[string]diskstats.RawStat
	ioLastAt  time.Time
	ioSeries  map[string][]ioPoint  // 设备名 -> 最近若干个采样点（用于画速率/IOPS 折线图）
	ioCum     map[string][]cumPoint // 设备名 -> 最近 24 小时的累计写入字节数快照（用于算 24h 总写入量/DWPD）

	sysSampler   *health.Sampler
	sysMu        sync.RWMutex
	sysLast      health.SystemInfo
	sysSeries    []health.SystemPoint
	lastSMARTAt  time.Time

	consentMu sync.Mutex
}

type ioPoint struct {
	Time time.Time
	Bps  float64 // 写入速率，字节/秒
	Iops float64
}

type cumPoint struct {
	Time  time.Time
	Bytes uint64
}

// New 构造并立即执行一次扫描，确保启动后第一个请求就有数据可用。
func New(cfg Config) (*Server, error) {
	h, err := store.Open(cfg.DataDir, cfg.Retain, cfg.MinGap)
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg:        cfg,
		hist:       h,
		ioLastRaw:  make(map[string]diskstats.RawStat),
		ioSeries:   make(map[string][]ioPoint),
		ioCum:      make(map[string][]cumPoint),
		sysSampler: health.NewSampler(),
	}
	if cfg.Demo {
		s.seedDemoHistory()
	} else {
		s.sampleSystem(true)
	}
	s.scanOnce()
	return s, nil
}

// Run 启动后台扫描循环与 HTTP 服务，阻塞直到出错。
func (s *Server) Run() error {
	go s.scanLoop()
	go s.pruneLoop()
	go s.diskIOLoop()
	go s.systemLoop()

	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/scan", s.handleScan)
	mux.HandleFunc("/api/consent", s.handleConsent)
	mux.HandleFunc("/api/history", s.handleHistory)
	mux.HandleFunc("/api/version", s.handleVersion)
	mux.HandleFunc("/api/stats/daily", s.handleStatsDaily)
	mux.HandleFunc("/api/stats/monthly", s.handleStatsMonthly)
	mux.HandleFunc("/api/events/recent", s.handleEventsRecent)
	mux.HandleFunc("/api/system", s.handleSystem)
	mux.HandleFunc("/api/diskio", s.handleDiskIO)
	mux.Handle("/", s.staticHandler(http.FileServer(http.FS(s.cfg.WebFS))))

	log.Printf("EmmcGuard %s 正在监听 %s", s.cfg.Version, s.cfg.Listen)
	return http.ListenAndServe(s.cfg.Listen, logMiddleware(mux))
}

func (s *Server) scanLoop() {
	t := time.NewTicker(s.cfg.ScanInterval)
	defer t.Stop()
	for range t.C {
		s.scanOnce()
	}
}

func (s *Server) pruneLoop() {
	t := time.NewTicker(24 * time.Hour)
	defer t.Stop()
	for range t.C {
		if err := s.hist.Prune(); err != nil {
			log.Printf("清理历史数据失败：%v", err)
		}
	}
}

func (s *Server) scanOnce() {
	var devices []emmc.Device
	var err error
	if s.cfg.Demo {
		devices = emmc.DemoDevices()
	} else {
		devices, err = emmc.ScanDevices(s.cfg.SysRoot)
	}
	now := time.Now()

	s.mu.Lock()
	s.lastAt = now
	if err != nil {
		s.lastErr = err.Error()
		log.Printf("扫描 eMMC 设备失败：%v", err)
	} else {
		s.lastErr = ""
		s.last = devices
	}
	s.mu.Unlock()

	if err != nil {
		return
	}
	for _, d := range devices {
		samp := store.Sample{
			Time:         now,
			Device:       d.Name,
			LifeTimeTypA: d.LifeTimeTypA,
			LifeTimeTypB: d.LifeTimeTypB,
			PreEOLInfo:   d.PreEOLInfo,
			Level:        d.Health.Level,
		}
		if err := s.hist.Append(samp); err != nil {
			log.Printf("记录设备 %s 历史失败：%v", d.Name, err)
		}
	}
}

type healthResponse struct {
	GeneratedAt time.Time     `json:"generated_at"`
	Devices     []emmc.Device `json:"devices"`
	Error       string        `json:"error,omitempty"`
	Overall     string        `json:"overall"` // 全机汇总等级：ok/warn/crit/unknown
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	devices := s.last
	errMsg := s.lastErr
	at := s.lastAt
	s.mu.RUnlock()

	resp := healthResponse{GeneratedAt: at, Devices: devices, Error: errMsg, Overall: overallLevel(devices)}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 POST"})
		return
	}
	s.mu.RLock()
	tooSoon := !s.lastAt.IsZero() && time.Since(s.lastAt) < 3*time.Second
	s.mu.RUnlock()
	if !tooSoon {
		s.scanOnce()
		if !s.cfg.Demo {
			go s.sampleSystem(true)
		}
	}
	s.handleHealth(w, r)
}

func (s *Server) staticHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			w.Header().Set("Cache-Control", "no-cache")
		} else {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func overallLevel(devices []emmc.Device) string {
	rank := map[string]int{"unknown": 0, "ok": 1, "warn": 2, "crit": 3}
	worst := "unknown"
	for _, d := range devices {
		if rank[d.Health.Level] > rank[worst] {
			worst = d.Health.Level
		}
	}
	return worst
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	device := r.URL.Query().Get("device")
	if device == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "缺少 device 参数"})
		return
	}
	window := 90 * 24 * time.Hour
	if v := r.URL.Query().Get("days"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			window = time.Duration(n) * 24 * time.Hour
		}
	}
	samples := s.hist.Recent(device, window)
	writeJSON(w, http.StatusOK, map[string]any{"device": device, "samples": samples})
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"version": s.cfg.Version})
}

type consentState struct {
	Accepted   bool   `json:"accepted"`
	AcceptedAt string `json:"accepted_at,omitempty"`
	Version    string `json:"version"`
}

func (s *Server) handleConsent(w http.ResponseWriter, r *http.Request) {
	const consentVer = "1"
	p := filepath.Join(s.cfg.DataDir, "consent.json")

	s.consentMu.Lock()
	defer s.consentMu.Unlock()

	if r.Method == http.MethodPost {
		st := consentState{
			Accepted:   true,
			AcceptedAt: time.Now().Format(time.RFC3339),
			Version:    consentVer,
		}
		if err := os.MkdirAll(s.cfg.DataDir, 0o755); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		b, _ := json.MarshalIndent(st, "", "  ")
		if err := os.WriteFile(p, b, 0o644); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, st)
		return
	}

	b, err := os.ReadFile(p)
	if err != nil {
		writeJSON(w, http.StatusOK, consentState{Accepted: false, Version: consentVer})
		return
	}
	var st consentState
	if err := json.Unmarshal(b, &st); err != nil || st.Version != consentVer {
		writeJSON(w, http.StatusOK, consentState{Accepted: false, Version: consentVer})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func logMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		log.Printf("%s %s %s", r.Method, r.URL.Path, time.Since(start))
	})
}

func (s *Server) handleStatsDaily(w http.ResponseWriter, r *http.Request) {
	device := r.URL.Query().Get("device")
	if device == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "缺少 device 参数"})
		return
	}
	days := 90
	if v := r.URL.Query().Get("days"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			days = n
		}
	}
	stats := s.hist.DailyStats(device, days)
	writeJSON(w, http.StatusOK, map[string]any{"device": device, "stats": stats})
}

func (s *Server) handleStatsMonthly(w http.ResponseWriter, r *http.Request) {
	device := r.URL.Query().Get("device")
	if device == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "缺少 device 参数"})
		return
	}
	months := 12
	if v := r.URL.Query().Get("months"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			months = n
		}
	}
	stats := s.hist.MonthlyStats(device, months)
	writeJSON(w, http.StatusOK, map[string]any{"device": device, "stats": stats})
}

// recentEvent 是 /api/events/recent 返回给前端的扁平结构，字段名与前端 app.js 的渲染逻辑保持一致。
type recentEvent struct {
	Time         time.Time `json:"time"`
	Device       string    `json:"device"`
	Level        string    `json:"level"`
	LifeTimeTypA int       `json:"life_time_typ_a,omitempty"`
	LifeTimeTypB int       `json:"life_time_typ_b,omitempty"`
	PreEOLInfo   int       `json:"pre_eol_info,omitempty"`
}

func (s *Server) handleEventsRecent(w http.ResponseWriter, r *http.Request) {
	device := r.URL.Query().Get("device")
	limit := 20
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	var samples []store.Sample
	if device == "" || device == "all" {
		samples = s.hist.RecentAll(limit)
		device = "all"
	} else {
		samples = s.hist.RecentN(device, limit)
	}
	events := make([]recentEvent, 0, len(samples))
	for _, smp := range samples {
		events = append(events, recentEvent{
			Time:         smp.Time,
			Device:       smp.Device,
			Level:        smp.Level,
			LifeTimeTypA: smp.LifeTimeTypA,
			LifeTimeTypB: smp.LifeTimeTypB,
			PreEOLInfo:   smp.PreEOLInfo,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"device": device, "events": events})
}

// handleSystem 返回实时主机系统负载、历史负载曲线、温湿度风扇传感器及物理磁盘 SMART 健康度。
func (s *Server) handleSystem(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Demo {
		writeJSON(w, http.StatusOK, demoSystemSnapshot())
		return
	}
	s.sysMu.RLock()
	hasSample := !s.sysLast.GeneratedAt.IsZero()
	info := s.sysLast
	series := make([]health.SystemPoint, len(s.sysSeries))
	copy(series, s.sysSeries)
	s.sysMu.RUnlock()

	if !hasSample {
		s.sampleSystem(true)
		s.sysMu.RLock()
		info = s.sysLast
		series = make([]health.SystemPoint, len(s.sysSeries))
		copy(series, s.sysSeries)
		s.sysMu.RUnlock()
	}
	info.Series = series
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) systemLoop() {
	if s.cfg.Demo {
		return
	}
	smartGap := s.cfg.ScanInterval
	if smartGap < time.Minute {
		smartGap = time.Minute
	}
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for range t.C {
		s.sysMu.RLock()
		withSMART := s.lastSMARTAt.IsZero() || time.Since(s.lastSMARTAt) >= smartGap
		s.sysMu.RUnlock()
		s.sampleSystem(withSMART)
	}
}

func (s *Server) sampleSystem(withSMART bool) {
	if s.sysSampler == nil {
		s.sysSampler = health.NewSampler()
	}
	info := s.sysSampler.Sample(s.cfg.SysRoot, s.cfg.ProcRoot, withSMART)

	s.sysMu.Lock()
	defer s.sysMu.Unlock()
	s.sysLast = info
	if withSMART {
		s.lastSMARTAt = info.GeneratedAt
	}
	pt := health.SystemPoint{
		Time:          info.GeneratedAt,
		CPUPercent:    info.CPU.UsagePercent,
		UserPercent:   info.CPU.UserPercent,
		SystemPercent: info.CPU.SystemPercent,
		IOWaitPercent: info.CPU.IOWaitPercent,
		MemPercent:    info.Memory.UsagePercent,
		RxBps:         info.Network.RxBytesPerSec,
		TxBps:         info.Network.TxBytesPerSec,
		Load1:         info.CPU.Load1,
	}
	s.sysSeries = append(s.sysSeries, pt)
	if len(s.sysSeries) > 120 {
		s.sysSeries = s.sysSeries[len(s.sysSeries)-120:]
	}
}

func demoSystemSnapshot() health.SystemInfo {
	base := health.DemoSystemInfo()
	now := time.Now()
	const n = 90
	series := make([]health.SystemPoint, 0, n)

	for i := n - 1; i >= 0; i-- {
		t := now.Add(-time.Duration(i*2) * time.Second)
		phase := float64(t.Unix()) / 13.0
		user := 15.2 + 5.6*math.Sin(phase) + 2.4*math.Cos(phase*2.1)
		sys := 4.8 + 1.5*math.Cos(phase*1.7)
		ioW := 3.6 + 2.8*math.Max(0, math.Sin(phase*1.3+0.9))
		if user < 3 {
			user = 3
		}
		if sys < 1.5 {
			sys = 1.5
		}
		totalCPU := math.Min(96, user+sys+ioW)
		mem := 44.2 + 1.8*math.Sin(phase*0.45) + 0.6*math.Cos(phase*1.9)
		rx := 2.6*1024*1024 + 1.4*1024*1024*math.Sin(phase*1.1+0.4)
		tx := 7.8*1024*1024 + 3.2*1024*1024*math.Cos(phase*0.85)
		if rx < 120*1024 {
			rx = 120 * 1024
		}
		if tx < 250*1024 {
			tx = 250 * 1024
		}
		load1 := math.Max(0.15, 0.62+0.28*math.Sin(phase*0.7))

		series = append(series, health.SystemPoint{
			Time:          t,
			CPUPercent:    math.Round(totalCPU*10) / 10,
			UserPercent:   math.Round(user*10) / 10,
			SystemPercent: math.Round(sys*10) / 10,
			IOWaitPercent: math.Round(ioW*10) / 10,
			MemPercent:    math.Round(mem*10) / 10,
			RxBps:         math.Round(rx),
			TxBps:         math.Round(tx),
			Load1:         math.Round(load1*100) / 100,
		})
	}

	if len(series) > 0 {
		last := series[len(series)-1]
		base.GeneratedAt = now
		base.UptimeSeconds = 18*86400 + 6*3600 + now.Unix()%3600
		base.CPU.UsagePercent = last.CPUPercent
		base.CPU.UserPercent = last.UserPercent
		base.CPU.SystemPercent = last.SystemPercent
		base.CPU.IOWaitPercent = last.IOWaitPercent
		base.CPU.Load1 = last.Load1
		base.CPU.Load5 = math.Round((last.Load1*0.86)*100) / 100
		base.CPU.Load15 = math.Round((last.Load1*0.78)*100) / 100

		base.Memory.UsagePercent = last.MemPercent
		base.Memory.UsedMB = int64(float64(base.Memory.TotalMB) * last.MemPercent / 100.0)
		base.Memory.AvailableMB = base.Memory.TotalMB - base.Memory.UsedMB

		base.Network.RxBytesPerSec = last.RxBps
		base.Network.TxBytesPerSec = last.TxBps
		if len(base.Network.Interfaces) > 0 {
			base.Network.Interfaces[0].RxBps = last.RxBps
			base.Network.Interfaces[0].TxBps = last.TxBps
		}

		// 让物理硬盘实时读写也在演示中轻微波动
		phaseNow := float64(now.Unix()) / 9.0
		for i := range base.Disks {
			mult := 0.82 + 0.28*math.Sin(phaseNow+float64(i)*1.3)
			base.Disks[i].ReadBytesPerSec = math.Round(base.Disks[i].ReadBytesPerSec * mult)
			base.Disks[i].WriteBytesPerSec = math.Round(base.Disks[i].WriteBytesPerSec * (0.85 + 0.25*math.Cos(phaseNow+float64(i))))
			base.Disks[i].IOPS = math.Round(base.Disks[i].IOPS*mult*10) / 10
		}
	}
	base.Series = series
	return base
}

// seedDemoHistory 为演示模式的虚构设备写入 90 天的历史样本，这样热力图/月度趋势/最近事件
// 在演示模式下打开就能看到完整效果，而不是一片空白。只在该设备尚无历史数据时写入一次，
// 避免每次重启服务都重复追加。
func (s *Server) seedDemoHistory() {
	now := time.Now()
	seed := func(device string, days int, typAFn, typBFn func(idx int) int) {
		if len(s.hist.Recent(device, 100000*time.Hour)) > 0 {
			return
		}
		for idx := 0; idx < days; idx++ {
			t := now.AddDate(0, 0, -(days - 1 - idx))
			typA := typAFn(idx)
			typB := typBFn(idx)
			worst := typA
			if typB > worst {
				worst = typB
			}
			lvl := "ok"
			preEOL := 1
			switch {
			case worst >= 11:
				lvl = "crit"
				preEOL = 2
			case worst >= 9:
				lvl = "warn"
				preEOL = 2
			case worst == 0:
				lvl = "unknown"
			}
			_ = s.hist.Append(store.Sample{Time: t, Device: device, LifeTimeTypA: typA, LifeTimeTypB: typB, PreEOLInfo: preEOL, Level: lvl})
		}
	}
	// mmcblk0：近 90 天缓慢磨损至 A=3、B=4。
	seed("mmcblk0（演示数据）", 90,
		func(idx int) int { return 2 + idx/55 },
		func(idx int) int { return 2 + idx/40 },
	)
	// mmcblk1：近 90 天 A 升至 9 档、B 加速升至 11 档（超出上限）。
	seed("mmcblk1（演示数据）", 90,
		func(idx int) int { return 2 + idx*7/89 },
		func(idx int) int { return 3 + idx*8/89 },
	)
}

// ---------- 实时写入统计（/proc/diskstats） ----------

// diskIOLoop 周期性采样 /proc/diskstats，计算写入速率/IOPS 增量。演示模式下数据是即时生成的，不需要真实采样循环。
func (s *Server) diskIOLoop() {
	if s.cfg.Demo {
		return
	}
	s.sampleDiskIO()
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for range t.C {
		s.sampleDiskIO()
	}
}

func diffUint64(cur, prev uint64) uint64 {
	if cur < prev {
		return 0
	}
	return cur - prev
}

func (s *Server) sampleDiskIO() {
	raw, err := diskstats.ReadRaw(s.cfg.ProcRoot)
	if err != nil {
		log.Printf("读取 /proc/diskstats 失败：%v", err)
		return
	}

	s.mu.RLock()
	mainDevices := make([]string, 0, len(s.last))
	for _, d := range s.last {
		mainDevices = append(mainDevices, d.Name)
	}
	s.mu.RUnlock()

	now := time.Now()
	s.ioMu.Lock()
	defer s.ioMu.Unlock()

	for name, cur := range raw {
		interested := false
		for _, md := range mainDevices {
			if name == md || strings.HasPrefix(name, md+"p") {
				interested = true
				break
			}
		}
		if !interested {
			continue
		}

		if prev, ok := s.ioLastRaw[name]; ok && !s.ioLastAt.IsZero() {
			dt := now.Sub(s.ioLastAt).Seconds()
			if dt > 0 {
				dw := diffUint64(cur.WritesCompleted, prev.WritesCompleted)
				ds := diffUint64(cur.SectorsWritten, prev.SectorsWritten)
				bps := float64(ds*512) / dt
				iops := float64(dw) / dt
				s.ioSeries[name] = append(s.ioSeries[name], ioPoint{Time: now, Bps: bps, Iops: iops})
				if len(s.ioSeries[name]) > 360 {
					s.ioSeries[name] = s.ioSeries[name][len(s.ioSeries[name])-360:]
				}
			}
		}

		s.ioCum[name] = append(s.ioCum[name], cumPoint{Time: now, Bytes: cur.SectorsWritten * 512})
		cutoff := now.Add(-24 * time.Hour)
		cum := s.ioCum[name]
		i := 0
		for i < len(cum) && cum[i].Time.Before(cutoff) {
			i++
		}
		if i > 0 {
			s.ioCum[name] = cum[i:]
		}

		s.ioLastRaw[name] = cur
	}
	s.ioLastAt = now
}

type diskIOPoint struct {
	Time time.Time `json:"t"`
	Bps  float64   `json:"bps"`
	Iops float64   `json:"iops"`
}

type diskIODevice struct {
	Device              string        `json:"device"`
	Label               string        `json:"label"`
	Kind                string        `json:"kind"`
	WriteBps            float64       `json:"write_bytes_per_sec"`
	IOPS                float64       `json:"iops"`
	Write24hMiB         float64       `json:"write_mib_24h"`
	SampleWindowSeconds float64       `json:"sample_window_seconds"`
	DWPD24h             *float64      `json:"dwpd_24h,omitempty"`
	Series              []diskIOPoint `json:"series"`
}

func labelFor(name, main string) string {
	if name == main {
		return "整盘 " + name
	}
	return "分区 " + name
}

func containsStr(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

func (s *Server) handleDiskIO(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Demo {
		writeJSON(w, http.StatusOK, demoDiskIO())
		return
	}

	s.mu.RLock()
	mainDevices := make([]string, 0, len(s.last))
	capacity := map[string]int64{}
	for _, d := range s.last {
		mainDevices = append(mainDevices, d.Name)
		capacity[d.Name] = d.SizeBytes
	}
	s.mu.RUnlock()

	s.ioMu.Lock()
	defer s.ioMu.Unlock()

	devices := make([]diskIODevice, 0)
	for _, main := range mainDevices {
		parts := make([]string, 0)
		for name := range s.ioSeries {
			if strings.HasPrefix(name, main+"p") && !containsStr(parts, name) {
				parts = append(parts, name)
			}
		}
		for name := range s.ioCum {
			if strings.HasPrefix(name, main+"p") && !containsStr(parts, name) {
				parts = append(parts, name)
			}
		}
		sort.Strings(parts)
		names := append([]string{main}, parts...)

		for _, name := range names {
			kind := "partition"
			if name == main {
				kind = "disk"
			}

			var lastBps, lastIops float64
			series := make([]diskIOPoint, 0)
			if pts := s.ioSeries[name]; len(pts) > 0 {
				last := pts[len(pts)-1]
				lastBps, lastIops = last.Bps, last.Iops
				start := 0
				if len(pts) > 120 {
					start = len(pts) - 120
				}
				for _, p := range pts[start:] {
					series = append(series, diskIOPoint{Time: p.Time, Bps: p.Bps, Iops: p.Iops})
				}
			}

			var write24hMiB float64
			var winSec float64
			if cum := s.ioCum[name]; len(cum) >= 2 {
				delta := cum[len(cum)-1].Bytes - cum[0].Bytes
				write24hMiB = float64(delta) / (1024 * 1024)
				winSec = cum[len(cum)-1].Time.Sub(cum[0].Time).Seconds()
			}

			dev := diskIODevice{
				Device: name, Label: labelFor(name, main), Kind: kind,
				WriteBps: lastBps, IOPS: lastIops, Write24hMiB: write24hMiB, SampleWindowSeconds: winSec, Series: series,
			}
			if kind == "disk" {
				if capVal := capacity[main]; capVal > 0 {
					dwpd := (write24hMiB * 1024 * 1024) / float64(capVal)
					dev.DWPD24h = &dwpd
				}
			}
			devices = append(devices, dev)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"generated_at": time.Now(), "devices": devices})
}

// demoDiskIO 为演示模式即时生成一组看起来会"实时波动"的虚构写入数据，不依赖后台采样状态，
// 每次请求都基于当前时间重新计算，所以轮询时数值会持续变化，视觉上和真实数据无异。
func demoDiskIO() map[string]any {
	now := time.Now()
	mkSeries := func(baseBps, baseIops, amp, shift float64, n int) []diskIOPoint {
		pts := make([]diskIOPoint, 0, n)
		for i := n - 1; i >= 0; i-- {
			t := now.Add(-time.Duration(i*2) * time.Second)
			phase := float64(t.Unix())/11.0 + shift
			wave := 0.55*math.Sin(phase) + 0.30*math.Cos(phase*2.3+shift) + 0.15*math.Sin(phase*5.1)
			bps := baseBps + amp*wave
			if bps < 0 {
				bps = 0
			}
			iopsWave := 0.55*math.Sin(phase+0.8) + 0.30*math.Cos(phase*2.7) + 0.15*math.Sin(phase*4.3)
			iops := baseIops + (baseIops*0.42)*iopsWave
			if iops < 0 {
				iops = 0
			}
			pts = append(pts, diskIOPoint{Time: t, Bps: bps, Iops: iops})
		}
		return pts
	}

	mk := func(device, label, kind string, baseBps, baseIops, amp, shift, write24h, capBytes float64, withDwpd bool) diskIODevice {
		d := diskIODevice{Device: device, Label: label, Kind: kind, Series: mkSeries(baseBps, baseIops, amp, shift, 120), Write24hMiB: write24h, SampleWindowSeconds: 86400}
		if len(d.Series) > 0 {
			last := d.Series[len(d.Series)-1]
			d.WriteBps, d.IOPS = last.Bps, last.Iops
		}
		if withDwpd && capBytes > 0 {
			dwpd := write24h * 1024 * 1024 / capBytes
			d.DWPD24h = &dwpd
		}
		return d
	}

	devices := []diskIODevice{
		mk("mmcblk0（演示数据）", "整盘 mmcblk0（演示数据）", "disk", 24800, 2.6, 8600, 0.0, 107.9, 32*1e9, true),
		mk("mmcblk0p1（演示数据）", "分区 mmcblk0p1（演示数据）", "partition", 0, 0.0, 0, 0.4, 0.0, 32*1e9, false),
		mk("mmcblk0p2（演示数据）", "分区 mmcblk0p2（演示数据）", "partition", 0, 0.0, 0, 0.8, 0.0, 32*1e9, false),
		mk("mmcblk0p3（演示数据）", "分区 mmcblk0p3（演示数据）", "partition", 2100, 0.4, 950, 1.3, 6.39, 32*1e9, false),
		mk("mmcblk0p4（演示数据）", "分区 mmcblk0p4（演示数据）", "partition", 9400, 1.2, 4100, 2.1, 26.56, 32*1e9, false),
		mk("mmcblk0p5（演示数据）", "分区 mmcblk0p5（演示数据）", "partition", 13300, 1.0, 4800, 3.4, 42.58, 32*1e9, false),
		mk("mmcblk0p6（演示数据）", "分区 mmcblk0p6（演示数据）", "partition", 0, 0.0, 0, 4.0, 0.0, 32*1e9, false),
		mk("mmcblk1（演示数据）", "整盘 mmcblk1（演示数据）", "disk", 680000, 28.4, 240000, 0.5, 6144.0, 16*1e9, true),
		mk("mmcblk1p1（演示数据）", "分区 mmcblk1p1（演示数据）", "partition", 180000, 7.2, 65000, 1.7, 1520.0, 16*1e9, false),
		mk("mmcblk1p2（演示数据）", "分区 mmcblk1p2（演示数据）", "partition", 420000, 18.0, 155000, 2.9, 3920.0, 16*1e9, false),
		mk("mmcblk1p3（演示数据）", "分区 mmcblk1p3（演示数据）", "partition", 80000, 3.2, 32000, 4.1, 704.0, 16*1e9, false),
	}
	return map[string]any{"generated_at": now, "devices": devices}
}

// EmbeddedWebFS 由 cmd/emmcguard 包传入真正的 embed.FS；这里只是类型别名方便引用。
var _ = embed.FS{}
