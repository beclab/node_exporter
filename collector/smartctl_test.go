package collector

import (
	"encoding/json"
	"os"
	"os/exec"
	"testing"
)

func TestClassifySmartctlResult(t *testing.T) {
	sleep, err := os.ReadFile("fixtures/smartctl/sat_sleep.json")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		json string
		want smartStatus
	}{
		{
			name: "sat sleeping disk",
			json: string(sleep),
			want: smartStatusStandby,
		},
		{
			name: "sat ok",
			json: `{"smartctl":{"exit_status":0},"device":{"name":"/dev/sda","type":"sat","protocol":"ATA"},
				"model_name":"WDC WD40EFRX","serial_number":"WD-1","user_capacity":{"bytes":4000787030016},
				"rotation_rate":5400,"smart_status":{"passed":true},"power_on_time":{"hours":100}}`,
			want: smartStatusOK,
		},
		{
			name: "nvme ok",
			json: `{"smartctl":{"exit_status":0},"device":{"name":"/dev/nvme0","type":"nvme","protocol":"NVMe"},
				"model_name":"Samsung SSD 980","serial_number":"S1","smart_status":{"passed":true}}`,
			want: smartStatusOK,
		},
		{
			name: "identify failed behind uas bridge",
			json: `{"smartctl":{"exit_status":2,"messages":[{"string":"Read Device Identity failed: scsi error unsupported field in scsi command","severity":"error"}]},
				"device":{"name":"/dev/sda","type":"sat","protocol":"ATA"}}`,
			want: smartStatusUnsupported,
		},
		{
			name: "exit 0 without identity fields",
			json: `{"smartctl":{"exit_status":0},"device":{"name":"/dev/sda","type":"sat","protocol":"ATA"}}`,
			want: smartStatusUnsupported,
		},
		{
			name: "smart failing disk still has valid data",
			json: `{"smartctl":{"exit_status":8},"device":{"name":"/dev/sda","type":"sat","protocol":"ATA"},
				"model_name":"WDC WD40EFRX","serial_number":"WD-1","smart_status":{"passed":false}}`,
			want: smartStatusOK,
		},
		{
			name: "error log entries still has valid data",
			json: `{"smartctl":{"exit_status":64},"device":{"name":"/dev/sda","type":"sat","protocol":"ATA"},
				"model_name":"WDC WD40EFRX","serial_number":"WD-1","smart_status":{"passed":true}}`,
			want: smartStatusOK,
		},
		{
			name: "command line error",
			json: `{"smartctl":{"exit_status":1,"messages":[{"string":"Unknown device type","severity":"error"}]}}`,
			want: smartStatusError,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var device smartctlDeviceJSON
			if err := json.Unmarshal([]byte(tc.json), &device); err != nil {
				t.Fatal(err)
			}
			if got := classifySmartctlResult(&device); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func stubSmartctl(t *testing.T, script string) {
	t.Helper()
	orig := execCommand
	execCommand = func(string, ...string) *exec.Cmd {
		return exec.Command("sh", "-c", script)
	}
	t.Cleanup(func() { execCommand = orig })
}

func TestSmartctlScanDevice(t *testing.T) {
	s := SmartctlNew()

	t.Run("sleeping disk keeps device probe fields", func(t *testing.T) {
		stubSmartctl(t, "cat fixtures/smartctl/sat_sleep.json; exit 2")
		device, status, err := s.scanDevice("/dev/sda", "sat")
		if status != smartStatusStandby || err == nil {
			t.Fatalf("got status %q, err %v; want standby with error", status, err)
		}
		if device == nil || device.Device.Type != "sat" || device.Device.Protocol != "ATA" {
			t.Fatalf("expected device probe fields, got %+v", device)
		}
	})

	t.Run("stderr does not break json parsing", func(t *testing.T) {
		stubSmartctl(t, `echo warning >&2; echo '{"smartctl":{"exit_status":0},"model_name":"M","serial_number":"S"}'`)
		_, status, err := s.scanDevice("/dev/sda", "sat")
		if status != smartStatusOK || err != nil {
			t.Fatalf("got status %q, err %v; want ok", status, err)
		}
	})

	t.Run("non json output", func(t *testing.T) {
		stubSmartctl(t, "echo garbage; exit 2")
		device, status, err := s.scanDevice("/dev/sda", "sat")
		if status != smartStatusError || err == nil || device != nil {
			t.Fatalf("got device %v, status %q, err %v; want error", device, status, err)
		}
	})
}
