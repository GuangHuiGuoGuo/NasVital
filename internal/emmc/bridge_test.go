package emmc

import "testing"

func TestApplyBridgeSmart(t *testing.T) {
	for _, tc := range []struct {
		used  int
		level string
	}{{0, "ok"}, {5, "ok"}, {80, "warn"}, {94, "warn"}, {95, "crit"}, {120, "crit"}} {
		d := Device{Bridge: true, LifeTimeTypA: -1, LifeTimeTypB: -1, PreEOLInfo: -1}
		d.ApplyBridgeSmart(&tc.used)
		if d.Health.UsedPercent != tc.used || d.Health.Level != tc.level || d.Health.Source != SourceBridgeSmart || d.LifeTimeTypA != -1 {
			t.Fatalf("used=%d: %+v", tc.used, d)
		}
	}
	d := Device{Bridge: true, Health: Health{UsedPercent: -1, Source: "nvme_bridge"}}
	negative := -1
	d.ApplyBridgeSmart(nil)
	d.ApplyBridgeSmart(&negative)
	if d.Health.UsedPercent != -1 {
		t.Fatal(d.Health)
	}
	native := Device{Health: Health{Source: "life_time"}}
	five := 5
	native.ApplyBridgeSmart(&five)
	if native.Health.Source != "life_time" {
		t.Fatal(native.Health)
	}
}
