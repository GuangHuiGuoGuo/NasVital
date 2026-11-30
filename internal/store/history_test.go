package store

import (
	"testing"
	"time"
)

func TestMonthlyStatsDistinctSequentialMonths(t *testing.T) {
	h, err := Open(t.TempDir(), 400*24*time.Hour, time.Hour)
	if err != nil {
		t.Fatalf("open history: %v", err)
	}
	now := time.Now().Local()
	_ = h.Append(Sample{Time: now, Device: "mmcblk0", LifeTimeTypA: 3, LifeTimeTypB: 4, Level: "ok"})

	stats := h.MonthlyStats("mmcblk0", 12)
	if len(stats) != 12 {
		t.Fatalf("expected 12 months, got %d", len(stats))
	}
	seen := map[string]bool{}
	for i, s := range stats {
		if seen[s.Month] {
			t.Fatalf("duplicate month %q at index %d: %+v", s.Month, i, stats)
		}
		seen[s.Month] = true
		if i > 0 && s.Month <= stats[i-1].Month {
			t.Fatalf("months out of order: %q after %q", s.Month, stats[i-1].Month)
		}
	}
}

func TestRecentAllMergesAndSortsNewestFirst(t *testing.T) {
	h, err := Open(t.TempDir(), 30*24*time.Hour, time.Hour)
	if err != nil {
		t.Fatalf("open history: %v", err)
	}
	t0 := time.Now().Add(-3 * time.Hour)
	_ = h.Append(Sample{Time: t0, Device: "mmcblk0", Level: "ok"})
	_ = h.Append(Sample{Time: t0.Add(time.Hour), Device: "mmcblk1", Level: "crit"})
	_ = h.Append(Sample{Time: t0.Add(2 * time.Hour), Device: "mmcblk0", Level: "warn"})

	all := h.RecentAll(2)
	if len(all) != 2 {
		t.Fatalf("expected 2 events, got %d", len(all))
	}
	if all[0].Device != "mmcblk0" || all[0].Level != "warn" {
		t.Fatalf("expected newest event first, got %+v", all[0])
	}
	if all[1].Device != "mmcblk1" || all[1].Level != "crit" {
		t.Fatalf("expected second newest event from mmcblk1, got %+v", all[1])
	}
}
