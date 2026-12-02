//go:build !nodiskstats
// +build !nodiskstats

package collector

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func writeSysBlockFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(root, "block", name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func useSysPath(t *testing.T, path string) {
	t.Helper()
	orig := *sysPath
	*sysPath = path
	t.Cleanup(func() { *sysPath = orig })
}

// linkSysBlockDevice creates /sys/block/<dev>/device as a symlink into
// /sys/devices, like the kernel does.
func linkSysBlockDevice(t *testing.T, root, dev, devicePath string) {
	t.Helper()
	target := filepath.Join(root, "devices", devicePath)
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "block", dev), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "block", dev, "device")); err != nil {
		t.Fatal(err)
	}
}

func TestIsPhysicalDisk(t *testing.T) {
	root := t.TempDir()
	useSysPath(t, root)
	linkSysBlockDevice(t, root, "sda", "pci0000:00/0000:00:17.0/ata1/host0/target0:0:0/0:0:0:0")
	linkSysBlockDevice(t, root, "sdb", "pci0000:00/0000:00:14.0/usb2/2-1/2-1:1.0/host6/target6:0:0/6:0:0:0")
	linkSysBlockDevice(t, root, "nvme0n1", "pci0000:00/0000:00:1d.0/0000:3d:00.0/nvme/nvme0")
	linkSysBlockDevice(t, root, "vda", "pci0000:00/0000:00:06.0/virtio2")
	linkSysBlockDevice(t, root, "sdc", "pci0000:00/0000:00:05.0/virtio1/host2/target2:0:0/2:0:0:0")
	linkSysBlockDevice(t, root, "xvda", "vbd-51712")
	linkSysBlockDevice(t, root, "sdd", "LNXSYSTM:00/LNXSYBUS:00/ACPI0004:00/VMBUS:00/f8b3781a-1e82-4818-a1c3-63d806ec15bb/host0/target0:0:0/0:0:0:0")
	linkSysBlockDevice(t, root, "sde", "pci0000:00/0000:00:10.0/host32/target32:0:0/32:0:0:0")
	linkSysBlockDevice(t, root, "sdf", "pci0000:00/0000:00:0d.0/ata3/host2/target2:0:0/2:0:0:0")
	linkSysBlockDevice(t, root, "sr0", "pci0000:00/0000:00:17.0/ata2/host1/target1:0:0/1:0:0:0")
	linkSysBlockDevice(t, root, "mmcblk0", "platform/fe340000.mmc/mmc_host/mmc0/mmc0:0001")
	linkSysBlockDevice(t, root, "sdg", "pci0000:00/0000:00:14.0/usb1/1-4/1-4:1.0/host7/target7:0:0/7:0:0:0")
	files := map[string]string{
		"sda/device/vendor": "ATA",
		"sdb/device/vendor": "WD",
		"sde/device/vendor": "VMware",
		"sde/device/model":  "Virtual disk",
		"sdg/device/vendor": "Generic",
		"sdg/device/model":  "Mass-Storage",
		"sdg/size":          "0",
	}
	for _, dev := range []string{"sda", "sdb", "nvme0n1", "vda", "sdc", "xvda", "sdd", "sde", "sdf", "sr0", "mmcblk0", "dm-0"} {
		files[dev+"/size"] = "1953525168"
	}
	writeSysBlockFiles(t, root, files)
	udev := map[string]udevInfo{
		"sdf": {udevIDModel: "VBOX_HARDDISK"},
	}

	for dev, want := range map[string]bool{
		"sda":     true,
		"sdb":     true,
		"nvme0n1": true,
		"vda":     false,
		"sdc":     false,
		"xvda":    false,
		"sdd":     false,
		"sde":     false,
		"sdf":     false,
		"sr0":     false,
		"mmcblk0": false,
		"sdg":     false,
		"dm-0":    false,
	} {
		if got := isPhysicalDisk(dev, udev[dev]); got != want {
			t.Errorf("isPhysicalDisk(%q) = %v, want %v", dev, got, want)
		}
	}
}

func TestSystemDiskInfoAndMerge(t *testing.T) {
	root := t.TempDir()
	useSysPath(t, root)
	writeSysBlockFiles(t, root, map[string]string{
		"sda/device/vendor":             "WD",
		"sda/device/model":              "Elements 25A3",
		"sda/device/rev":                "1021",
		"sda/size":                      "7814037168",
		"sda/queue/logical_block_size":  "512",
		"sda/queue/physical_block_size": "4096",
	})
	info := udevInfo{udevIDSerialShort: "575836314142", udevIDBus: "usb"}

	sys := systemDiskInfo("sda", info, 1)
	want := diskInfo{
		name:              "/dev/sda",
		serial:            "575836314142",
		model:             "Elements 25A3",
		vendor:            "WD",
		firmware:          "1021",
		capacity:          7814037168 * 512,
		logicalBlockSize:  512,
		physicalBlockSize: 4096,
		rotational:        "1",
	}
	if sys != want {
		t.Fatalf("systemDiskInfo:\n got %+v\nwant %+v", sys, want)
	}

	t.Run("sleeping disk keeps system info and probe fields", func(t *testing.T) {
		sleep, err := os.ReadFile("fixtures/smartctl/sat_sleep.json")
		if err != nil {
			t.Fatal(err)
		}
		var smart smartctlDeviceJSON
		if err := json.Unmarshal(sleep, &smart); err != nil {
			t.Fatal(err)
		}
		got := mergeDiskInfo(sys, &smart, classifySmartctlResult(&smart))
		want := sys
		want.deviceType = "sat"
		want.protocol = "ATA"
		if got != want {
			t.Fatalf("got %+v\nwant %+v", got, want)
		}
	})

	t.Run("successful read overrides system info", func(t *testing.T) {
		var smart smartctlDeviceJSON
		if err := json.Unmarshal([]byte(`{"smartctl":{"exit_status":0},
			"device":{"name":"/dev/sda","type":"sat","protocol":"ATA"},
			"model_name":"WDC WD40EDAZ","serial_number":"WD-ABC","firmware_version":"80.00A80",
			"user_capacity":{"bytes":4000787030016},"logical_block_size":512,"physical_block_size":4096,
			"rotation_rate":0,"smart_status":{"passed":true},
			"sata_version":{"string":"SATA 3.3"},"interface_speed":{"current":{"string":"6.0 Gb/s"}}}`), &smart); err != nil {
			t.Fatal(err)
		}
		got := mergeDiskInfo(sys, &smart, classifySmartctlResult(&smart))
		want := diskInfo{
			name:              "/dev/sda",
			deviceType:        "sat",
			protocol:          "ATA",
			serial:            "WD-ABC",
			model:             "WDC WD40EDAZ",
			vendor:            "WD",
			healthOK:          "true",
			firmware:          "80.00A80",
			capacity:          4000787030016,
			logicalBlockSize:  512,
			physicalBlockSize: 4096,
			rotational:        "0",
			sataVersion:       "SATA 3.3, 6.0 Gb/s",
		}
		if got != want {
			t.Fatalf("got %+v\nwant %+v", got, want)
		}
	})

	t.Run("health_ok follows smart_status.passed only when reported", func(t *testing.T) {
		for _, tc := range []struct {
			name, smartStatus, want string
		}{
			{"passed", `"smart_status":{"passed":true},`, "true"},
			{"failed", `"smart_status":{"passed":false},`, "false"},
			{"not reported", ``, ""},
		} {
			var smart smartctlDeviceJSON
			if err := json.Unmarshal([]byte(`{"smartctl":{"exit_status":0},`+tc.smartStatus+
				`"device":{"name":"/dev/sda","type":"scsi","protocol":"SCSI"},"model_name":"M","serial_number":"S"}`), &smart); err != nil {
				t.Fatal(err)
			}
			got := mergeDiskInfo(sys, &smart, classifySmartctlResult(&smart))
			if got.healthOK != tc.want {
				t.Errorf("%s: healthOK = %q, want %q", tc.name, got.healthOK, tc.want)
			}
		}
	})

	t.Run("smartctl not runnable", func(t *testing.T) {
		if got := mergeDiskInfo(sys, nil, smartStatusError); got != sys {
			t.Fatalf("got %+v, want %+v", got, sys)
		}
	})
}

func TestSmartctlTarget(t *testing.T) {
	hints := map[string]scanDevice{
		"sda":   {Name: "/dev/sda", Type: "sat"},
		"nvme0": {Name: "/dev/nvme0", Type: "nvme"},
	}
	for _, tc := range []struct {
		dev, bus, wantName, wantType string
	}{
		{"sda", "ata", "/dev/sda", "sat"},
		{"nvme0n1", "", "/dev/nvme0", "nvme"},
		{"sdb", "usb", "/dev/sdb", "sat"},
		{"sdaa", "ata", "/dev/sdaa", "auto"},
	} {
		name, typ := smartctlTarget(tc.dev, udevInfo{udevIDBus: tc.bus}, hints)
		if name != tc.wantName || typ != tc.wantType {
			t.Errorf("smartctlTarget(%q) = %q, %q; want %q, %q", tc.dev, name, typ, tc.wantName, tc.wantType)
		}
	}
}
