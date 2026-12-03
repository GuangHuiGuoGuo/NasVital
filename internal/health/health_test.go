package health

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFixture(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestSamplerWithCustomProcAndSysRoots(t *testing.T) {
	sysRoot := t.TempDir()
	procRoot := t.TempDir()

	writeFixture(t, procRoot, "stat", ""+
		"cpu  1000 100 300 4000 200 10 20 0 0 0\n"+
		"cpu0 250 25 75 1000 50 2 5 0 0 0\n"+
		"cpu1 250 25 75 1000 50 2 5 0 0 0\n"+
		"cpu2 250 25 75 1000 50 3 5 0 0 0\n"+
		"cpu3 250 25 75 1000 50 3 5 0 0 0\n")
	writeFixture(t, procRoot, "loadavg", "0.75 0.62 0.48 2/184 4321\n")
	writeFixture(t, procRoot, "uptime", "123456.78 234567.89\n")
	writeFixture(t, procRoot, "meminfo", ""+
		"MemTotal:        8388608 kB\n"+
		"MemFree:         2097152 kB\n"+
		"MemAvailable:    4194304 kB\n"+
		"Buffers:          262144 kB\n"+
		"Cached:          1572864 kB\n"+
		"SwapTotal:       2097152 kB\n"+
		"SwapFree:        1966080 kB\n"+
		"SReclaimable:     262144 kB\n")
	writeFixture(t, procRoot, "net/dev", ""+
		"Inter-|   Receive                                                |  Transmit\n"+
		" face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets\n"+
		"    lo: 100000 10 0 0 0 0 0 0 100000 10\n"+
		"  eth0: 10485760 100 0 0 0 0 0 0 20971520 200\n"+
		"veth12: 99999999 50 0 0 0 0 0 0 99999999 50\n")
	writeFixture(t, procRoot, "diskstats", ""+
		"   8       0 sda 100 0 2048 10 200 0 4096 20 0 10 30\n")

	writeFixture(t, sysRoot, "class/thermal/thermal_zone0/type", "x86_pkg_temp\n")
	writeFixture(t, sysRoot, "class/thermal/thermal_zone0/temp", "51200\n")
	writeFixture(t, sysRoot, "class/hwmon/hwmon0/name", "nct6775\n")
	writeFixture(t, sysRoot, "class/hwmon/hwmon0/temp1_label", "SYSTIN\n")
	writeFixture(t, sysRoot, "class/hwmon/hwmon0/temp1_input", "39500\n")
	writeFixture(t, sysRoot, "class/hwmon/hwmon0/fan1_label", "SYSFAN1\n")
	writeFixture(t, sysRoot, "class/hwmon/hwmon0/fan1_input", "1380\n")
	writeFixture(t, sysRoot, "block/sda/size", "7814037168\n")
	writeFixture(t, sysRoot, "block/sda/queue/rotational", "1\n")
	writeFixture(t, sysRoot, "block/sda/device/model", "ST4000VN008\n")

	smp := NewSampler()
	info1 := smp.Sample(sysRoot, procRoot, false)
	if !info1.CPU.Available || info1.CPU.Cores != 4 || info1.CPU.Load1 != 0.75 {
		t.Fatalf("unexpected CPU info: %+v", info1.CPU)
	}
	if info1.UptimeSeconds != 123456 {
		t.Fatalf("expected uptime 123456, got %d", info1.UptimeSeconds)
	}
	if !info1.Memory.Available || info1.Memory.TotalMB != 8192 || info1.Memory.UsedMB != 4096 || info1.Memory.CachedMB != 2048 || info1.Memory.SwapUsedMB != 128 {
		t.Fatalf("unexpected memory info: %+v", info1.Memory)
	}
	if !info1.Thermal.Available || len(info1.Thermal.Zones) != 2 || len(info1.Thermal.Fans) != 1 || info1.Thermal.Fans[0].RPM != 1380 {
		t.Fatalf("unexpected thermal info: %+v", info1.Thermal)
	}
	if len(info1.Network.Interfaces) != 1 || info1.Network.Interfaces[0].Name != "eth0" {
		t.Fatalf("expected physical interface eth0 only, got %+v", info1.Network)
	}

	// 模拟下一次增量写入和 CPU 变化
	writeFixture(t, procRoot, "stat", ""+
		"cpu  1200 100 350 4500 250 10 20 0 0 0\n"+
		"cpu0 300 25 87 1125 62 2 5 0 0 0\n"+
		"cpu1 300 25 87 1125 62 2 5 0 0 0\n"+
		"cpu2 300 25 88 1125 63 3 5 0 0 0\n"+
		"cpu3 300 25 88 1125 63 3 5 0 0 0\n")
	writeFixture(t, procRoot, "net/dev", ""+
		"    lo: 200000 20 0 0 0 0 0 0 200000 20\n"+
		"  eth0: 11534336 110 0 0 0 0 0 0 23068672 220\n")

	info2 := smp.Sample(sysRoot, procRoot, false)
	if info2.CPU.UserPercent <= 0 || info2.CPU.IOWaitPercent <= 0 {
		t.Fatalf("expected non-zero user/iowait percentages on delta sample, got %+v", info2.CPU)
	}
	if info2.Network.RxBytesPerSec <= 0 || info2.Network.TxBytesPerSec <= 0 {
		t.Fatalf("expected positive network throughput on delta sample, got %+v", info2.Network)
	}
}

func TestParseSmartJSON_NVMeAndSATA(t *testing.T) {
	nvmeRaw := []byte(`{
		"model_name": "Samsung SSD 980 PRO 1TB",
		"user_capacity": { "bytes": 1000204886016 },
		"smart_status": { "passed": true },
		"nvme_smart_health_information_log": {
			"critical_warning": 0,
			"temperature": 44,
			"available_spare": 100,
			"percentage_used": 12,
			"data_units_written": 42000000,
			"power_on_hours": 3210,
			"media_errors": 0
		}
	}`)
	nvme, err := ParseSmartJSON(DiskSMART{Device: "/dev/nvme0n1"}, nvmeRaw)
	if err != nil {
		t.Fatalf("ParseSmartJSON nvme error: %v", err)
	}
	if !nvme.Available || nvme.Kind != "NVMe SSD" || nvme.HealthLevel != "ok" {
		t.Fatalf("unexpected nvme parsed: %+v", nvme)
	}
	if nvme.UsedPercent == nil || *nvme.UsedPercent != 12 || nvme.AvailableSpare == nil || *nvme.AvailableSpare != 100 {
		t.Fatalf("unexpected nvme wear fields: %+v", nvme)
	}
	if nvme.EstRemainDays == nil || *nvme.EstRemainDays <= 0 || nvme.EstTotalTBW == nil || *nvme.EstTotalTBW <= 0 {
		t.Fatalf("expected NVMe lifespan estimate and TBW, got remain=%v tbw=%v", nvme.EstRemainDays, nvme.EstTotalTBW)
	}

	sataWarnRaw := []byte(`{
		"model_name": "WDC WD40EFZX-68AWUN0",
		"rotation_rate": 5400,
		"user_capacity": { "bytes": 4000787030016 },
		"smart_status": { "passed": true },
		"temperature": { "current": 41 },
		"power_on_time": { "hours": 15000 },
		"ata_smart_attributes": {
			"table": [
				{ "id": 4, "name": "Start_Stop_Count", "value": 100, "raw": { "value": 520 } },
				{ "id": 5, "name": "Reallocated_Sector_Ct", "value": 100, "raw": { "value": 3 } },
				{ "id": 12, "name": "Power_Cycle_Count", "value": 100, "raw": { "value": 98 } },
				{ "id": 193, "name": "Load_Cycle_Count", "value": 100, "raw": { "value": 12800 } },
				{ "id": 197, "name": "Current_Pending_Sector", "value": 100, "raw": { "value": 1 } },
				{ "id": 199, "name": "UDMA_CRC_Error_Count", "value": 200, "raw": { "value": 2 } }
			]
		}
	}`)
	hdd, err := ParseSmartJSON(DiskSMART{Device: "/dev/sdb"}, sataWarnRaw)
	if err != nil {
		t.Fatalf("ParseSmartJSON sata error: %v", err)
	}
	if hdd.Kind != "HDD" || hdd.RPM != 5400 || hdd.HealthLevel != "warn" || hdd.ReallocatedSectorCt != 3 || hdd.PendingSectorCt != 1 {
		t.Fatalf("unexpected sata hdd warn fields: %+v", hdd)
	}
	if hdd.StartStopCount != 520 || hdd.PowerCycleCount != 98 || hdd.LoadCycleCount != 12800 || hdd.UDMACRCErrorCt != 2 {
		t.Fatalf("expected HDD spin/load/CRC counters, got %+v", hdd)
	}
	if hdd.EstRemainDays != nil || hdd.LifespanSummary == "" {
		t.Fatalf("HDD must not fabricate EstRemainDays and should expose service age summary, got %+v", hdd)
	}

	standbyRaw := []byte(`{
		"smartctl": { "exit_status": 2, "messages": [{ "string": "Device is in STANDBY mode, exit(2)" }] }
	}`)
	standby, err := ParseSmartJSON(DiskSMART{Device: "/dev/sdc", Kind: "HDD", CapacityBytes: 8000000000000}, standbyRaw)
	if err != nil {
		t.Fatalf("ParseSmartJSON standby error: %v", err)
	}
	if standby.Available || standby.HealthLevel != "unknown" {
		t.Fatalf("expected standby disk to be skipped gently, got %+v", standby)
	}

	// 不支持 SAT 透传的 USB 硬盘盒不应误报绿色 ok
	usbUnsupported := []byte(`{
		"smartctl": { "exit_status": 2, "messages": [{ "string": "Unknown USB bridge [0x1234:0x5678]" }] }
	}`)
	usbDisk, err := ParseSmartJSON(DiskSMART{Device: "/dev/sdd", Kind: "HDD"}, usbUnsupported)
	if err != nil {
		t.Fatalf("ParseSmartJSON usb error: %v", err)
	}
	if usbDisk.Available || usbDisk.HealthLevel != "unknown" {
		t.Fatalf("unsupported USB bridge must degrade to available=false/unknown, got %+v", usbDisk)
	}

	// SATA SSD ID 241 Host_Writes_32MiB + ID 9 + ID 194 回退解析
	sataSSDRaw := []byte(`{
		"model_name": "Intel SSDSC2KB480G8",
		"user_capacity": { "bytes": 480103981056 },
		"smart_status": { "passed": true },
		"ata_smart_attributes": {
			"table": [
				{ "id": 9, "name": "Power_On_Hours", "value": 100, "raw": { "value": 9120 } },
				{ "id": 194, "name": "Temperature_Celsius", "value": 64, "raw": { "value": 180388626468 } },
				{ "id": 233, "name": "Media_Wearout_Indicator", "value": 92, "raw": { "value": 0 } },
				{ "id": 241, "name": "Host_Writes_32MiB", "value": 100, "raw": { "value": 1000000 } }
			]
		}
	}`)
	sataSSD, err := ParseSmartJSON(DiskSMART{Device: "/dev/sde", Kind: "SATA SSD"}, sataSSDRaw)
	if err != nil {
		t.Fatalf("ParseSmartJSON sata ssd error: %v", err)
	}
	// 180388626468 & 0xFF == 36 °C, 1,000,000 * 32MiB == 33,554,432,000,000 bytes (~33.55 TB)
	if sataSSD.PowerOnHours != 9120 || sataSSD.TempC != 36 || sataSSD.TotalWrittenBytes != 1000000*32*1024*1024 {
		t.Fatalf("unexpected SATA SSD fallback attrs: hours=%d temp=%.1f written=%d", sataSSD.PowerOnHours, sataSSD.TempC, sataSSD.TotalWrittenBytes)
	}
	if sataSSD.UsedPercent == nil || *sataSSD.UsedPercent != 8 {
		t.Fatalf("expected SATA SSD used=8%%, got %v", sataSSD.UsedPercent)
	}

	// NVMe 盘名正则：接受 nvme10n1，拒绝多路径子设备 nvme0c0n1 与分区 nvme0n1p1
	if !isPhysicalDiskName("nvme10n1") || isPhysicalDiskName("nvme0c0n1") || isPhysicalDiskName("nvme0n1p1") {
		t.Fatalf("isPhysicalDiskName NVMe matching failed")
	}
	if !isVirtualOrLoopbackNIC("vnet0") || !isVirtualOrLoopbackNIC("tailscale0") || isVirtualOrLoopbackNIC("enp2s0") || isVirtualOrLoopbackNIC("bond0") {
		t.Fatalf("isVirtualOrLoopbackNIC filtering failed")
	}
}

func TestBayHubSMARTDoesNotInventJEDECLifetime(t *testing.T) {
	raw := []byte(`{"model_name":"BAYHUB Samsung-BJTD4R-0x0003-32GB","smart_status":{"passed":true},"nvme_smart_health_information_log":{"percentage_used":5,"available_spare":100,"power_on_hours":11729,"data_units_written":33173828}}`)
	disk, err := ParseSmartJSON(DiskSMART{Device: "/dev/nvme1n1"}, raw)
	if err != nil {
		t.Fatal(err)
	}
	if disk.UsedPercent == nil || *disk.UsedPercent != 5 {
		t.Fatalf("bridge percentage changed: %+v", disk)
	}
	if disk.WearSource != "桥接层 NVMe SMART percentage_used" {
		t.Fatalf("missing source: %+v", disk)
	}
	if disk.EstRemainDays != nil || disk.EstTotalTBW != nil {
		t.Fatalf("unverified bridge must not extrapolate endurance: %+v", disk)
	}
}

func TestNVMeMissingWearIsNotZero(t *testing.T) {
	for _, raw := range []string{`{"nvme_smart_health_information_log":{}}`, `{"nvme_smart_health_information_log":{"percentage_used":null}}`} {
		d, err := ParseSmartJSON(DiskSMART{Device: "/dev/nvme1n1"}, []byte(raw))
		if err != nil || d.UsedPercent != nil {
			t.Fatalf("missing percentage: %+v %v", d, err)
		}
	}
	d, err := ParseSmartJSON(DiskSMART{Device: "/dev/nvme1n1"}, []byte(`{"nvme_smart_health_information_log":{"percentage_used":0}}`))
	if err != nil || d.UsedPercent == nil || *d.UsedPercent != 0 {
		t.Fatalf("zero percentage: %+v %v", d, err)
	}
}
