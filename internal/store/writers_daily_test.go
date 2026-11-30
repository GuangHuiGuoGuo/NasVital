package store

import (
	"testing"
	"time"
)

func TestWritersDailyStorePeriodsAndPersistence(t *testing.T) {
	dir := t.TempDir()
	ws, err := OpenWritersDaily(dir, 90)
	if err != nil {
		t.Fatalf("open writers store: %v", err)
	}

	now := time.Now()
	yesterday := now.AddDate(0, 0, -1)

	// 1. 昨日增量
	ws.RecordDeltas(yesterday, []WriterDelta{
		{Key: "zfsv3|nas-service", Name: "zfsv3", Container: "nas-service", Category: "system", DeltaBytes: 40_000_000_000, BootTotal: 400_000_000_000},
		{Key: "dockerd|Docker 引擎", Name: "dockerd", Container: "Docker 引擎", Category: "docker", DeltaBytes: 5_000_000_000, BootTotal: 20_000_000_000},
	})
	// 2. 今日基线（DeltaBytes=0，BootTotal=520GB 不应污染今日）
	ws.RecordDeltas(now, []WriterDelta{
		{Key: "zfsv3|nas-service", Name: "zfsv3", Container: "nas-service", Category: "system", DeltaBytes: 0, BootTotal: 520_000_000_000},
	})
	// 3. 今日真实新增（+2GB zfsv3，+3GB qemu）
	ws.RecordDeltas(now, []WriterDelta{
		{Key: "zfsv3|nas-service", Name: "zfsv3", Container: "nas-service", Category: "system", DeltaBytes: 2_000_000_000, BootTotal: 522_000_000_000},
		{Key: "qemu-system-x86|宿主机进程", Name: "qemu-system-x86", Container: "宿主机进程", Category: "app", DeltaBytes: 3_000_000_000, BootTotal: 200_000_000_000},
	})
	if err := ws.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	// 重启后重新打开验证持久化
	ws2, err := OpenWritersDaily(dir, 90)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}

	dayTop, _, _ := ws2.Top("day", now, nil, 10)
	if len(dayTop) != 2 {
		t.Fatalf("expected 2 entries in day top, got %+v", dayTop)
	}
	if dayTop[0].Name != "qemu-system-x86" || dayTop[0].PeriodBytes != 3_000_000_000 {
		t.Fatalf("expected qemu top #1 today with 3GB, got %+v", dayTop[0])
	}
	if dayTop[1].Name != "zfsv3" || dayTop[1].PeriodBytes != 2_000_000_000 {
		t.Fatalf("expected zfsv3 #2 today with 2GB (not polluted by 520GB boot total), got %+v", dayTop[1])
	}

	totalTop, _, _ := ws2.Top("total", now, nil, 10)
	if len(totalTop) < 3 || totalTop[0].Name != "zfsv3" || totalTop[0].PeriodBytes < 522_000_000_000 {
		t.Fatalf("expected zfsv3 #1 all-time >= 522GB, got %+v", totalTop)
	}

	// 验证同月聚合（若昨日与今日同月则 zfsv3 本月应为 42GB，跨月首日则为 2GB）
	monthTop, _, _ := ws2.Top("month", now, nil, 10)
	if len(monthTop) == 0 {
		t.Fatalf("expected non-empty month top")
	}
	if yesterday.Local().Format("2006-01") == now.Local().Format("2006-01") {
		if monthTop[0].Name != "zfsv3" || monthTop[0].PeriodBytes != 42_000_000_000 {
			t.Fatalf("expected zfsv3 #1 this month with 42GB, got %+v", monthTop[0])
		}
	}
}
