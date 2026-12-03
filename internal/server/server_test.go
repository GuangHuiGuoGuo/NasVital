package server

import (
	"emmcguard/internal/emmc"
	"emmcguard/internal/health"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	webui "emmcguard/web"
)

func newTestServer(t *testing.T) *Server {
	t.Helper()
	s, err := New(Config{
		Listen:       ":0",
		DataDir:      t.TempDir(),
		ScanInterval: time.Minute,
		Retain:       30 * 24 * time.Hour,
		MinGap:       time.Hour,
		WebFS:        webui.Files,
		Version:      "test",
		Demo:         true,
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	return s
}

func TestHandleEventsRecentAllAndScan(t *testing.T) {
	s := newTestServer(t)

	req := httptest.NewRequest(http.MethodGet, "/api/events/recent?device=all&limit=10", nil)
	rec := httptest.NewRecorder()
	s.handleEventsRecent(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("events status = %d", rec.Code)
	}
	var payload struct {
		Device string        `json:"device"`
		Events []recentEvent `json:"events"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode events: %v", err)
	}
	if payload.Device != "all" || len(payload.Events) == 0 {
		t.Fatalf("unexpected events payload: %+v", payload)
	}

	scanReq := httptest.NewRequest(http.MethodPost, "/api/scan", nil)
	scanRec := httptest.NewRecorder()
	s.handleScan(scanRec, scanReq)
	if scanRec.Code != http.StatusOK {
		t.Fatalf("scan status = %d", scanRec.Code)
	}
	var hResp healthResponse
	if err := json.Unmarshal(scanRec.Body.Bytes(), &hResp); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	if len(hResp.Devices) != 2 || hResp.Overall != "crit" {
		t.Fatalf("unexpected health response: %+v", hResp)
	}

	histReq := httptest.NewRequest(http.MethodGet, "/api/history?device="+url.QueryEscape("mmcblk1（演示数据）")+"&days=7", nil)
	histRec := httptest.NewRecorder()
	s.handleHistory(histRec, histReq)
	if histRec.Code != http.StatusOK {
		t.Fatalf("history status = %d", histRec.Code)
	}
	var histPayload struct {
		Samples []json.RawMessage `json:"samples"`
	}
	if err := json.Unmarshal(histRec.Body.Bytes(), &histPayload); err != nil {
		t.Fatalf("decode history: %v", err)
	}
	if len(histPayload.Samples) < 6 {
		t.Fatalf("expected >= 6 daily samples for days=7, got %d", len(histPayload.Samples))
	}
}

func TestHandleConsentPersistence(t *testing.T) {
	s := newTestServer(t)

	get1 := httptest.NewRequest(http.MethodGet, "/api/consent", nil)
	rec1 := httptest.NewRecorder()
	s.handleConsent(rec1, get1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("get1 status = %d", rec1.Code)
	}
	var st1 consentState
	if err := json.Unmarshal(rec1.Body.Bytes(), &st1); err != nil {
		t.Fatalf("decode st1: %v", err)
	}
	if st1.Accepted {
		t.Fatalf("expected initial consent accepted=false")
	}

	postReq := httptest.NewRequest(http.MethodPost, "/api/consent", nil)
	postRec := httptest.NewRecorder()
	s.handleConsent(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("post status = %d", postRec.Code)
	}

	get2 := httptest.NewRequest(http.MethodGet, "/api/consent", nil)
	rec2 := httptest.NewRecorder()
	s.handleConsent(rec2, get2)
	var st2 consentState
	if err := json.Unmarshal(rec2.Body.Bytes(), &st2); err != nil {
		t.Fatalf("decode st2: %v", err)
	}
	if !st2.Accepted || st2.AcceptedAt == "" {
		t.Fatalf("expected persisted consent accepted=true, got %+v", st2)
	}
}

func TestHandleSystemDemoPayload(t *testing.T) {
	s := newTestServer(t)

	req := httptest.NewRequest(http.MethodGet, "/api/system", nil)
	rec := httptest.NewRecorder()
	s.handleSystem(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("system status = %d", rec.Code)
	}

	var payload struct {
		UptimeSeconds int64 `json:"uptime_seconds"`
		CPU           struct {
			Cores         int     `json:"cores"`
			IOWaitPercent float64 `json:"iowait_percent"`
			Load1         float64 `json:"load_1"`
			Available     bool    `json:"available"`
		} `json:"cpu"`
		Network struct {
			Available bool `json:"available"`
		} `json:"network"`
		Disks  []json.RawMessage `json:"disks"`
		Series []json.RawMessage `json:"series"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode system payload: %v", err)
	}
	if !payload.CPU.Available || payload.CPU.Cores <= 0 || payload.UptimeSeconds <= 0 {
		t.Fatalf("unexpected CPU/uptime payload: %+v", payload)
	}
	if !payload.Network.Available || len(payload.Disks) < 3 || len(payload.Series) < 60 {
		t.Fatalf("expected network, >=3 disks, >=60 series points, got disks=%d series=%d", len(payload.Disks), len(payload.Series))
	}
}

func TestV030EndpointsDailyIOWritersSettingsReport(t *testing.T) {
	s := newTestServer(t)

	// 1. /api/daily-io
	dioReq := httptest.NewRequest(http.MethodGet, "/api/daily-io?device="+url.QueryEscape("mmcblk0（演示数据）")+"&days=30", nil)
	dioRec := httptest.NewRecorder()
	s.handleDailyIO(dioRec, dioReq)
	if dioRec.Code != http.StatusOK {
		t.Fatalf("daily-io status = %d", dioRec.Code)
	}
	var dioResp struct {
		TrackedDays      int     `json:"tracked_days"`
		StableDailyBytes float64 `json:"stable_daily_bytes"`
		Confidence       string  `json:"confidence"`
		Days             []any   `json:"days"`
	}
	if err := json.Unmarshal(dioRec.Body.Bytes(), &dioResp); err != nil {
		t.Fatalf("decode daily-io: %v", err)
	}
	if dioResp.TrackedDays < 20 || dioResp.StableDailyBytes <= 0 || dioResp.Confidence != "high" || len(dioResp.Days) != 30 {
		t.Fatalf("unexpected daily-io summary: %+v", dioResp)
	}

	// 2. /api/writers
	wReq := httptest.NewRequest(http.MethodGet, "/api/writers", nil)
	wRec := httptest.NewRecorder()
	s.handleWriters(wRec, wReq)
	if wRec.Code != http.StatusOK {
		t.Fatalf("writers status = %d", wRec.Code)
	}
	var wResp struct {
		Available bool `json:"available"`
		Writers   []struct {
			Name        string   `json:"name"`
			ActiveFiles []string `json:"active_files"`
		} `json:"writers"`
	}
	if err := json.Unmarshal(wRec.Body.Bytes(), &wResp); err != nil {
		t.Fatalf("decode writers: %v", err)
	}
	if !wResp.Available || len(wResp.Writers) < 3 || len(wResp.Writers[0].ActiveFiles) == 0 {
		t.Fatalf("unexpected writers payload: %+v", wResp)
	}

	// 3. /api/settings GET & POST
	postBody := strings.NewReader(`{"endurance_factor":3000,"temp_warn_hdd":50,"respect_standby":false}`)
	stPost := httptest.NewRequest(http.MethodPost, "/api/settings", postBody)
	stRec := httptest.NewRecorder()
	s.handleSettings(stRec, stPost)
	if stRec.Code != http.StatusOK {
		t.Fatalf("settings POST status = %d", stRec.Code)
	}
	stGet := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	stRec2 := httptest.NewRecorder()
	s.handleSettings(stRec2, stGet)
	if !strings.Contains(stRec2.Body.String(), `"endurance_factor":3000`) {
		t.Fatalf("expected persisted endurance_factor=3000, got %s", stRec2.Body.String())
	}

	// 4. /api/report & sanitization
	repReq := httptest.NewRequest(http.MethodGet, "/api/report?mask_model=1", nil)
	repRec := httptest.NewRecorder()
	s.handleReport(repRec, repReq)
	if repRec.Code != http.StatusOK {
		t.Fatalf("report status = %d", repRec.Code)
	}
	var rep SanitizedReport
	if err := json.Unmarshal(repRec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	if len(rep.EMMC) == 0 || len(rep.Disks) == 0 || len(rep.TopWriters) == 0 || rep.DailyIO.TrackedDays < 20 {
		t.Fatalf("incomplete report: emmc=%d disks=%d writers=%d tracked=%d", len(rep.EMMC), len(rep.Disks), len(rep.TopWriters), rep.DailyIO.TrackedDays)
	}
	if sanitized := sanitizeText("IP 192.168.1.20 /tmp/zfsv3/nvme12/13800138000/data Z999000012345"); strings.Contains(sanitized, "13800138000") || strings.Contains(sanitized, "192.168.1.20") || strings.Contains(sanitized, "Z999000012345") {
		t.Fatalf("sanitizeText leaked PII: %q", sanitized)
	}

	// 5. Physical disk multi-month daily-io (/dev/nvme0n1 & days=180)
	nvmeReq := httptest.NewRequest(http.MethodGet, "/api/daily-io?device=/dev/nvme0n1&days=180", nil)
	nvmeRec := httptest.NewRecorder()
	s.handleDailyIO(nvmeRec, nvmeReq)
	if nvmeRec.Code != http.StatusOK {
		t.Fatalf("nvme daily-io status = %d", nvmeRec.Code)
	}
	var nvmeDio struct {
		TrackedDays int   `json:"tracked_days"`
		Days        []any `json:"days"`
	}
	if err := json.Unmarshal(nvmeRec.Body.Bytes(), &nvmeDio); err != nil {
		t.Fatalf("decode nvme daily-io: %v", err)
	}
	if nvmeDio.TrackedDays < 150 || len(nvmeDio.Days) != 180 {
		t.Fatalf("expected 180-day seeded nvme daily-io, got tracked=%d len=%d", nvmeDio.TrackedDays, len(nvmeDio.Days))
	}

	// 6. /api/runtime & /api/maintenance/prune & retention shrink + enable_process_io=false
	rtReq := httptest.NewRequest(http.MethodGet, "/api/runtime", nil)
	rtRec := httptest.NewRecorder()
	s.handleRuntime(rtRec, rtReq)
	if rtRec.Code != http.StatusOK || !strings.Contains(rtRec.Body.String(), `"heap_alloc_bytes"`) {
		t.Fatalf("unexpected runtime response: code=%d body=%s", rtRec.Code, rtRec.Body.String())
	}

	pruneReq := httptest.NewRequest(http.MethodPost, "/api/maintenance/prune", nil)
	pruneRec := httptest.NewRecorder()
	s.handleMaintenancePrune(pruneRec, pruneReq)
	if pruneRec.Code != http.StatusOK {
		t.Fatalf("prune status = %d", pruneRec.Code)
	}

	offBody := strings.NewReader(`{"retention_days":90,"flush_interval_min":15,"enable_process_io":false,"idle_power_save":true,"quiet_access_log":true}`)
	offPost := httptest.NewRequest(http.MethodPost, "/api/settings", offBody)
	offRec := httptest.NewRecorder()
	s.handleSettings(offRec, offPost)
	if offRec.Code != http.StatusOK || !strings.Contains(offRec.Body.String(), `"retention_days":90`) {
		t.Fatalf("settings retention save failed: %s", offRec.Body.String())
	}
	wOffRec := httptest.NewRecorder()
	s.handleWriters(wOffRec, httptest.NewRequest(http.MethodGet, "/api/writers", nil))
	if !strings.Contains(wOffRec.Body.String(), `"available":false`) {
		t.Fatalf("expected writers disabled when enable_process_io=false, got %s", wOffRec.Body.String())
	}
}

func TestDiffUint64NoUnderflow(t *testing.T) {
	if got := diffUint64(100, 200); got != 0 {
		t.Fatalf("expected 0 on counter wrap/reboot, got %d", got)
	}
	if got := diffUint64(500, 120); got != 380 {
		t.Fatalf("expected 380, got %d", got)
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestRealModeSampleDiskIO24hAndDWPD 验证真实（非演示）模式下 /proc/diskstats 采样、
// 1 分钟压缩窗口不会覆盖锚点、24h 写入量与 DWPD 绝不恒为 0、以及容器重启后接续当日累计。
func TestRealModeSampleDiskIO24hAndDWPD(t *testing.T) {
	sysRoot := t.TempDir()
	procRoot := t.TempDir()
	dataDir := t.TempDir()

	// 构造真实 32GB eMMC sysfs（62500000 扇区 = 32,000,000,000 字节）
	writeTestFile(t, filepath.Join(sysRoot, "block/mmcblk0/size"), "62500000\n")
	writeTestFile(t, filepath.Join(sysRoot, "block/mmcblk0/device/name"), "EMMC32G\n")
	writeTestFile(t, filepath.Join(sysRoot, "block/mmcblk0/device/life_time"), "0x08 0x08\n")
	writeTestFile(t, filepath.Join(sysRoot, "block/mmcblk0/device/pre_eol_info"), "0x01\n")

	setDiskstats := func(mainSectors, partSectors uint64) {
		body := fmt.Sprintf(
			"179 0 mmcblk0 100 0 2048 10 500 0 %d 20 0 10 30\n"+
				"179 1 mmcblk0p1 50 0 1024 5 250 0 %d 10 0 5 15\n",
			mainSectors, partSectors,
		)
		writeTestFile(t, filepath.Join(procRoot, "diskstats"), body)
	}
	setDiskstats(100000, 50000)

	s, err := New(Config{
		Listen:       ":0",
		SysRoot:      sysRoot,
		ProcRoot:     procRoot,
		DataDir:      dataDir,
		ScanInterval: time.Minute,
		Retain:       30 * 24 * time.Hour,
		MinGap:       time.Hour,
		WebFS:        webui.Files,
		Version:      "test-real",
		Demo:         false,
	})
	if err != nil {
		t.Fatalf("new real server: %v", err)
	}
	defer s.Close()

	// Tick 1：建立起点锚点
	s.sampleDiskIO()

	// Tick 2：模拟 2 秒后写入 +4096 扇区（2 MiB）
	s.ioMu.Lock()
	s.ioLastAt = time.Now().Add(-2 * time.Second)
	s.ioCum["mmcblk0"][0].Time = time.Now().Add(-2 * time.Second)
	s.ioCum["mmcblk0p1"][0].Time = time.Now().Add(-2 * time.Second)
	s.ioMu.Unlock()
	setDiskstats(104096, 52048)
	s.sampleDiskIO()

	// Tick 3：再过 2 秒写入 +4096 扇区（共 4 MiB），仍在同一分钟内，验证锚点未被覆盖
	s.ioMu.Lock()
	s.ioLastAt = time.Now().Add(-2 * time.Second)
	s.ioMu.Unlock()
	setDiskstats(108192, 54096)
	s.sampleDiskIO()

	// Tick 4：跨过 1 分钟边界后再写 +8192 扇区（总计 16384 扇区 = 8 MiB）
	s.ioMu.Lock()
	s.ioLastAt = time.Now().Add(-65 * time.Second)
	s.ioCum["mmcblk0"][0].Time = time.Now().Add(-70 * time.Second)
	s.ioCum["mmcblk0p1"][0].Time = time.Now().Add(-70 * time.Second)
	s.ioMu.Unlock()
	setDiskstats(116384, 58192)
	s.sampleDiskIO()

	rec := httptest.NewRecorder()
	s.handleDiskIO(rec, httptest.NewRequest(http.MethodGet, "/api/diskio", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("diskio status = %d", rec.Code)
	}
	var resp struct {
		Devices []diskIODevice `json:"devices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode diskio: %v", err)
	}
	if len(resp.Devices) < 2 {
		t.Fatalf("expected main disk + partition, got %+v", resp.Devices)
	}
	mainDev := resp.Devices[0]
	partDev := resp.Devices[1]
	// 16384 扇区 * 512 = 8 MiB
	if mainDev.Write24hMiB < 7.9 || mainDev.Write24hMiB > 8.1 {
		t.Fatalf("expected main Write24hMiB ~8.0 MiB, got %.3f MiB", mainDev.Write24hMiB)
	}
	if partDev.Write24hMiB < 3.9 || partDev.Write24hMiB > 4.1 {
		t.Fatalf("expected partition Write24hMiB ~4.0 MiB, got %.3f MiB", partDev.Write24hMiB)
	}
	if mainDev.DWPD24h == nil || *mainDev.DWPD24h <= 0 || !mainDev.DWPDExtrapolated {
		t.Fatalf("expected non-zero extrapolated DWPD24h, got dwpd=%v extrap=%v", mainDev.DWPD24h, mainDev.DWPDExtrapolated)
	}

	// 验证落盘后重启容器：新建 Server 仍从 daily_io.json 接续今日 8 MiB 而不归零
	s.Close()
	s2, err := New(Config{
		Listen:       ":0",
		SysRoot:      sysRoot,
		ProcRoot:     procRoot,
		DataDir:      dataDir,
		ScanInterval: time.Minute,
		Retain:       30 * 24 * time.Hour,
		MinGap:       time.Hour,
		WebFS:        webui.Files,
		Version:      "test-real",
		Demo:         false,
	})
	if err != nil {
		t.Fatalf("reopen real server: %v", err)
	}
	defer s2.Close()
	s2.sampleDiskIO()
	rec2 := httptest.NewRecorder()
	s2.handleDiskIO(rec2, httptest.NewRequest(http.MethodGet, "/api/diskio", nil))
	var resp2 struct {
		Devices []diskIODevice `json:"devices"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &resp2)
	if len(resp2.Devices) == 0 || resp2.Devices[0].Write24hMiB < 7.9 {
		t.Fatalf("expected persisted >=8 MiB after restart, got %+v", resp2.Devices)
	}
}

// TestRealModeWritersMultiPeriod 验证真实 /proc/<pid>/io 采样下实时/今日/本月/总累计排行。
func TestRealModeWritersMultiPeriod(t *testing.T) {
	sysRoot := t.TempDir()
	procRoot := t.TempDir()
	dataDir := t.TempDir()

	writeTestFile(t, filepath.Join(procRoot, "1/comm"), "init\n")
	writeTestFile(t, filepath.Join(procRoot, "200/comm"), "zfsv3\n")
	writeTestFile(t, filepath.Join(procRoot, "200/cmdline"), "/usr/bin/zfsv3\x00")
	writeTestFile(t, filepath.Join(procRoot, "200/cgroup"), "0::/system.slice/nas-service.service\n")
	writeTestFile(t, filepath.Join(procRoot, "200/io"), "write_bytes: 500000000000\ncancelled_write_bytes: 0\n")

	s, err := New(Config{
		Listen:       ":0",
		SysRoot:      sysRoot,
		ProcRoot:     procRoot,
		DataDir:      dataDir,
		ScanInterval: time.Minute,
		Retain:       30 * 24 * time.Hour,
		MinGap:       time.Hour,
		WebFS:        webui.Files,
		Version:      "test-real",
		Demo:         false,
	})
	if err != nil {
		t.Fatalf("new real server: %v", err)
	}
	defer s.Close()

	// 第 1 次采样：建立 500GB 基线，不污染「今日」
	s.sampleWritersAndRecord(false)
	time.Sleep(150 * time.Millisecond)

	// 第 2 次采样：+10MB 真实增量
	writeTestFile(t, filepath.Join(procRoot, "200/io"), "write_bytes: 500010000000\ncancelled_write_bytes: 0\n")
	s.sampleWritersAndRecord(true)

	for _, period := range []string{"live", "day", "month", "total"} {
		rec := httptest.NewRecorder()
		s.handleWriters(rec, httptest.NewRequest(http.MethodGet, "/api/writers?period="+period, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("writers period=%s status=%d", period, rec.Code)
		}
		var snap struct {
			Available bool   `json:"available"`
			Period    string `json:"period"`
			Writers   []struct {
				Name             string  `json:"name"`
				WriteBytesPerSec float64 `json:"write_bytes_per_sec"`
				PeriodWriteBytes uint64  `json:"period_write_bytes"`
				TotalWriteBytes  uint64  `json:"total_write_bytes"`
			} `json:"writers"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
			t.Fatalf("decode writers period=%s: %v", period, err)
		}
		if !snap.Available || len(snap.Writers) == 0 || snap.Writers[0].Name != "zfsv3" {
			t.Fatalf("unexpected writers period=%s: %+v", period, snap)
		}
		switch period {
		case "live":
			if snap.Writers[0].WriteBytesPerSec <= 0 {
				t.Fatalf("expected live bps > 0, got %+v", snap.Writers[0])
			}
		case "day", "month":
			if snap.Writers[0].PeriodWriteBytes != 10_000_000 {
				t.Fatalf("period=%s expected exact 10MB delta (not 500GB boot total), got %d", period, snap.Writers[0].PeriodWriteBytes)
			}
		case "total":
			if snap.Writers[0].PeriodWriteBytes < 500_010_000_000 {
				t.Fatalf("period=total expected >= 500.01GB, got %d", snap.Writers[0].PeriodWriteBytes)
			}
		}
	}
}

func TestBayHubSystemDiskAndPartitionIO(t *testing.T) {
	sysRoot, procRoot := t.TempDir(), t.TempDir()
	writeTestFile(t, filepath.Join(sysRoot, "block/nvme1n1/device/model"), "BAYHUB Samsung-BJTD4R-0x0003-32GB\n")
	writeTestFile(t, filepath.Join(sysRoot, "block/nvme1n1/size"), "61071360\n")
	// An ordinary NVMe data disk must not become an eMMC system disk.
	writeTestFile(t, filepath.Join(sysRoot, "block/nvme0n1/device/model"), "ZHITAI TiPlus7100 1TB\n")
	setStats := func(sectors int) {
		writeTestFile(t, filepath.Join(procRoot, "diskstats"), fmt.Sprintf("259 0 nvme1n1 0 0 0 0 100 0 %d 0 0 0 0\n259 4 nvme1n1p4 0 0 0 0 50 0 %d 0 0 0 0\n", sectors, sectors/2))
	}
	setStats(1000)
	s, err := New(Config{SysRoot: sysRoot, ProcRoot: procRoot, DataDir: t.TempDir(), ScanInterval: time.Minute, Retain: 24 * time.Hour, MinGap: time.Hour, WebFS: webui.Files})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(s.last) != 1 || !s.last[0].Bridge || s.last[0].Name != "nvme1n1" {
		t.Fatalf("bridge recognition: %+v", s.last)
	}
	if s.last[0].LifeTimeTypA != -1 || s.last[0].Health.UsedPercent != -1 {
		t.Fatalf("fabricated JEDEC wear: %+v", s.last[0])
	}
	s.sampleDiskIO()
	s.ioMu.Lock()
	s.ioLastAt = time.Now().Add(-2 * time.Second)
	s.ioMu.Unlock()
	setStats(5096)
	s.sampleDiskIO()
	recorder := httptest.NewRecorder()
	s.handleDiskIO(recorder, httptest.NewRequest(http.MethodGet, "/api/diskio", nil))
	var response struct {
		Devices []diskIODevice `json:"devices"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Devices) != 2 {
		t.Fatalf("missing system disk or partition: %s", recorder.Body.String())
	}
	for _, disk := range response.Devices {
		if disk.WriteBps <= 0 {
			t.Fatalf("missing live write rate: %+v", disk)
		}
	}
}

func TestBridgeHealthRefreshAndScanReset(t *testing.T) {
	five := 5
	s := &Server{last: []emmc.Device{{Name: "nvme1n1", Model: "BAYHUB Samsung", Bridge: true}}}
	disks := []health.DiskSMART{{Device: "/dev/nvme1n1", Model: "BAYHUB Samsung", Available: true, UsedPercent: &five}}
	s.refreshBridgeHealth(disks)
	previous := s.last
	if previous[0].Health.UsedPercent != 5 {
		t.Fatal(previous)
	}
	rebuilt := []emmc.Device{{Name: "nvme1n1", Model: "BAYHUB Samsung", Bridge: true}}
	s.mu.Lock()
	s.applyBridgeLocked(rebuilt)
	s.mu.Unlock()
	if rebuilt[0].Health.UsedPercent != 5 {
		t.Fatal(rebuilt)
	}
	// A full failed sample must clear the previous conclusion without mutating HTTP snapshots.
	s.refreshBridgeHealth(nil)
	if s.last[0].Health.UsedPercent != -1 || previous[0].Health.UsedPercent != 5 {
		t.Fatalf("invalid cache reset: %+v %+v", s.last, previous)
	}
	// Identical models on another disk cannot inherit the first disk's wear.
	disks[0].Device = "/dev/nvme2n1"
	s.refreshBridgeHealth(disks)
	if s.last[0].Health.UsedPercent != -1 {
		t.Fatal(s.last)
	}
}
