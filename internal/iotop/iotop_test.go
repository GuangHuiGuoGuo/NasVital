package iotop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseMountInfoAndSanitizePhone(t *testing.T) {
	sample := strings.Join([]string{
		`26 1 179:5 / /var/log rw,relatime shared:12 - ext4 /dev/mmcblk0p5 rw`,
		`31 1 179:4 / /overlay rw,relatime - ext4 /dev/mmcblk0p4 rw`,
		`44 1 8:1 / /tmp/zfsv3/nvme12/13800138000/data rw,relatime - zfs /dev/sda1 rw`,
		`55 1 7:0 / /snap/core ro - squashfs /dev/loop0 ro`,
	}, "\n")

	m := ParseMountInfo(strings.NewReader(sample))
	if m["mmcblk0p5"] != "/var/log" {
		t.Fatalf("expected /var/log for mmcblk0p5, got %q", m["mmcblk0p5"])
	}
	if m["mmcblk0p4"] != "/overlay" {
		t.Fatalf("expected /overlay for mmcblk0p4, got %q", m["mmcblk0p4"])
	}
	if strings.Contains(m["sda1"], "13800138000") {
		t.Fatalf("phone number must be redacted in mount label, got %q", m["sda1"])
	}
	if _, hasLoop := m["loop0"]; hasLoop {
		t.Fatalf("loop devices should be ignored")
	}
}

func TestReadProcWriteBytesCancelledExceedsWrite(t *testing.T) {
	p := filepath.Join(t.TempDir(), "io")
	content := "rchar: 100\nwchar: 200\nwrite_bytes: 4096\ncancelled_write_bytes: 8192\n"
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := readProcWriteBytes(p)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if got != 0 {
		t.Fatalf("expected net write bytes 0 when cancelled >= write, got %d", got)
	}
}
