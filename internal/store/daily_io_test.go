package store

import (
	"testing"
	"time"
)

func TestDailyIOStoreRecordRebootAndSummary(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenDailyIO(dir, 90)
	if err != nil {
		t.Fatalf("OpenDailyIO: %v", err)
	}

	now := time.Now()
	// 首次建立基线，不应把开机累计 500MB 算成今日写入
	st.Record("mmcblk0", 500_000_000, 2, now)
	// 增量写入 10MB
	st.Record("mmcblk0", 510_000_000, 10, now.Add(10*time.Second))
	// 模拟宿主机重启：内核计数器归零后又写入 4MB
	st.Record("mmcblk0", 4_000_000, 10, now.Add(20*time.Second))

	if err := st.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	// 重新打开验证持久化无损
	st2, err := OpenDailyIO(dir, 90)
	if err != nil {
		t.Fatalf("reopen DailyIO: %v", err)
	}
	sum := st2.Summary("mmcblk0", 30, nil)
	if sum.TodayWrittenBytes != 14_000_000 {
		t.Fatalf("expected 14_000_000 written bytes, got %d", sum.TodayWrittenBytes)
	}
	if sum.Confidence != "low" {
		t.Fatalf("expected low confidence on day 1, got %s", sum.Confidence)
	}

	// 补齐 10 天历史记录（其中 1 天极端 80GB 尖峰），验证高置信度 + 去尖峰稳健日均
	for i := 1; i <= 10; i++ {
		d := now.AddDate(0, 0, -i).Local().Format("2006-01-02")
		bytes := uint64(2_000_000_000) // 2 GB/天
		if i == 3 {
			bytes = 80_000_000_000 // 极端尖峰日
		}
		st2.SeedDay("mmcblk0", d, bytes, 86400)
	}
	sum2 := st2.Summary("mmcblk0", 30, nil)
	if sum2.Confidence != "high" {
		t.Fatalf("expected high confidence with 10 full days, got %s", sum2.Confidence)
	}
	// 剔除 1 天 80GB 尖峰后，剩余 9 天全部是 2GB，日均应精确为 2GB
	if sum2.StableDailyBytes < 1_900_000_000 || sum2.StableDailyBytes > 2_100_000_000 {
		t.Fatalf("expected spike-trimmed daily avg ~2GB, got %.0f", sum2.StableDailyBytes)
	}
}

func TestDiskSmartStoreDelta(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenDiskSmart(dir, 90)
	if err != nil {
		t.Fatalf("OpenDiskSmart: %v", err)
	}

	baseDate := time.Now().AddDate(0, 0, -5).Local().Format("2006-01-02")
	_ = st.Record(DiskSmartDay{
		Date:                baseDate,
		Device:              "/dev/sdb",
		TempMaxC:            39,
		ReallocatedSectorCt: 1,
		PendingSectorCt:     0,
		LoadCycleCount:      1000,
	})
	cur := DiskSmartDay{
		Date:                time.Now().Local().Format("2006-01-02"),
		Device:              "/dev/sdb",
		TempMaxC:            44,
		ReallocatedSectorCt: 3,
		PendingSectorCt:     1,
		LoadCycleCount:      1180,
	}
	_ = st.Record(cur)

	delta := st.Delta("/dev/sdb", cur, 7)
	if delta.ReallocatedDelta != 2 || delta.PendingDelta != 1 || delta.LoadCycleDelta != 180 {
		t.Fatalf("unexpected delta: %+v", delta)
	}
}

func TestSettingsStorePersistenceAndBounds(t *testing.T) {
	dir := t.TempDir()
	ss, err := OpenSettings(dir)
	if err != nil {
		t.Fatalf("OpenSettings: %v", err)
	}
	saved, err := ss.Save(Settings{
		EnduranceFactor:     3000,
		TempWarnHDD:         50,
		TempWarnNVMe:        70,
		SpikeMultiplier:     3.0,
		DailyWriteWarnGB:    35,
		RespectStandby:      false,
		ReportMaskHostname:  false,
		ReportMaskModelTail: true,
	})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if saved.EnduranceFactor != 3000 || saved.RespectStandby != false {
		t.Fatalf("unexpected saved settings: %+v", saved)
	}

	ss2, err := OpenSettings(dir)
	if err != nil {
		t.Fatalf("reopen Settings: %v", err)
	}
	got := ss2.Get()
	if got.EnduranceFactor != 3000 || got.TempWarnHDD != 50 || !got.ReportMaskModelTail {
		t.Fatalf("settings not persisted: %+v", got)
	}

	// 非法越界值应回落默认
	norm := (Settings{EnduranceFactor: 999, TempWarnHDD: 5, SpikeMultiplier: 0}).Normalize()
	if norm.EnduranceFactor != 1000 || norm.TempWarnHDD != 52 || norm.SpikeMultiplier != 2.5 {
		t.Fatalf("unexpected normalize result: %+v", norm)
	}
}
