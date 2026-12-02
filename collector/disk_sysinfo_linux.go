//go:build !nodiskstats
// +build !nodiskstats

package collector

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const udevIDVendor = "ID_VENDOR"

var nvmeNamespaceRe = regexp.MustCompile(`^(nvme\d+)n\d+$`)

// diskInfo holds the label values of node_disk_smartctl_info.
type diskInfo struct {
	name              string
	deviceType        string
	protocol          string
	serial            string
	model             string
	vendor            string
	healthOK          string
	firmware          string
	capacity          int64
	logicalBlockSize  int64
	physicalBlockSize int64
	rotational        string
	sataVersion       string
}

func readSysBlockAttr(dev, attr string) string {
	data, err := os.ReadFile(sysFilePath("block/" + dev + "/" + attr))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func readSysBlockInt(dev, attr string) int64 {
	v, err := strconv.ParseInt(readSysBlockAttr(dev, attr), 10, 64)
	if err != nil {
		return 0
	}
	return v
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

var (
	// Buses used by hypervisors to attach paravirtualized disks
	// (virtio-blk/virtio-scsi, Xen blkfront, Hyper-V storvsc).
	virtualDiskBusRe = regexp.MustCompile(`(?i)/(virtio\d+|xen|vbd-\d+|vmbus:\d+)(/|$)`)
	// Vendor or model strings of disks emulated by hypervisors.
	virtualDiskIDRe = regexp.MustCompile(`(?i)qemu|vmware|vbox|virtual`)
)

// isPhysicalDisk reports whether dev is backed by real hardware, excluding
// device-mapper, md, loop and similar devices (which have no
// /sys/block/<dev>/device), optical drives, SD/eMMC cards, devices without
// media (e.g. empty card readers report size 0) and hypervisor virtual disks.
func isPhysicalDisk(dev string, info udevInfo) bool {
	if strings.HasPrefix(dev, "sr") || strings.HasPrefix(dev, "mmcblk") {
		return false
	}
	if readSysBlockInt(dev, "size") == 0 {
		return false
	}
	devicePath, err := filepath.EvalSymlinks(sysFilePath("block/" + dev + "/device"))
	if err != nil {
		return false
	}
	if virtualDiskBusRe.MatchString(filepath.ToSlash(devicePath)) {
		return false
	}
	for _, id := range []string{
		readSysBlockAttr(dev, "device/vendor"),
		readSysBlockAttr(dev, "device/model"),
		info[udevIDVendor],
		info[udevIDModel],
	} {
		if virtualDiskIDRe.MatchString(id) {
			return false
		}
	}
	return true
}

// systemDiskInfo builds disk info from sysfs and udev, which is available
// without talking to the disk, so it works for sleeping disks and for disks
// whose SMART data cannot be read.
func systemDiskInfo(dev string, info udevInfo, rotational uint64) diskInfo {
	vendor := firstNonEmpty(readSysBlockAttr(dev, "device/vendor"), info[udevIDVendor])
	// SCSI emulation of SATA disks reports the literal vendor "ATA".
	if vendor == "ATA" {
		vendor = ""
	}
	protocol := ""
	switch {
	case nvmeNamespaceRe.MatchString(dev):
		protocol = "NVMe"
	case info[udevIDBus] == "ata":
		protocol = "ATA"
	}
	return diskInfo{
		name:              "/dev/" + dev,
		protocol:          protocol,
		serial:            firstNonEmpty(info[udevSCSIIdentSerial], info[udevIDSerialShort], readSysBlockAttr(dev, "device/serial")),
		model:             firstNonEmpty(readSysBlockAttr(dev, "device/model"), info[udevIDModel]),
		vendor:            vendor,
		firmware:          firstNonEmpty(readSysBlockAttr(dev, "device/rev"), readSysBlockAttr(dev, "device/firmware_rev"), info[udevIDRevision]),
		capacity:          readSysBlockInt(dev, "size") * unixSectorSize,
		logicalBlockSize:  readSysBlockInt(dev, "queue/logical_block_size"),
		physicalBlockSize: readSysBlockInt(dev, "queue/physical_block_size"),
		rotational:        strconv.FormatUint(rotational, 10),
	}
}

// mergeDiskInfo overlays non-empty smartctl fields onto the system info.
// health_ok and sata_version are only taken from a fully successful read.
func mergeDiskInfo(sys diskInfo, smart *smartctlDeviceJSON, status smartStatus) diskInfo {
	if smart == nil {
		return sys
	}
	merged := sys
	merged.name = firstNonEmpty(smart.Device.Name, sys.name)
	merged.deviceType = firstNonEmpty(smart.Device.Type, sys.deviceType)
	merged.protocol = firstNonEmpty(smart.Device.Protocol, sys.protocol)
	merged.serial = firstNonEmpty(smart.SerialNumber, sys.serial)
	merged.model = firstNonEmpty(smart.ModelName, sys.model)
	merged.vendor = firstNonEmpty(smart.Vendor, sys.vendor)
	merged.firmware = firstNonEmpty(smart.FirmwareVersion, sys.firmware)
	if smart.UserCapacity.Bytes > 0 {
		merged.capacity = smart.UserCapacity.Bytes
	}
	if smart.LogicalBlockSize > 0 {
		merged.logicalBlockSize = int64(smart.LogicalBlockSize)
	}
	if smart.PhysicalBlockSize > 0 {
		merged.physicalBlockSize = int64(smart.PhysicalBlockSize)
	}
	// USB bridges often misreport queue/rotational, so prefer the disk's own
	// rotation_rate whenever smartctl got it (0 means solid state).
	if smart.RotationRate != nil {
		merged.rotational = "0"
		if *smart.RotationRate > 0 {
			merged.rotational = "1"
		}
	}
	if status == smartStatusOK {
		if smart.SmartStatus.Passed != nil {
			merged.healthOK = strconv.FormatBool(*smart.SmartStatus.Passed)
		}
		if smart.Device.Type == "sat" {
			merged.sataVersion = fmt.Sprintf("%s, %s", smart.SataVersion.Name, smart.SataInterfaceSpeed.Current.String)
		}
	}
	return merged
}

// smartctlTarget picks the device path and type to query with smartctl.
// Devices found by --scan-open use smartctl's own type detection; other USB
// disks (bridges missing from drivedb) are tried with SAT, which most bridges
// support.
func smartctlTarget(dev string, info udevInfo, hints map[string]scanDevice) (string, string) {
	if h, ok := hints[dev]; ok {
		return h.Name, h.Type
	}
	if m := nvmeNamespaceRe.FindStringSubmatch(dev); m != nil {
		if h, ok := hints[m[1]]; ok {
			return h.Name, h.Type
		}
	}
	if strings.EqualFold(info[udevIDBus], "usb") {
		return "/dev/" + dev, "sat"
	}
	return "/dev/" + dev, "auto"
}
