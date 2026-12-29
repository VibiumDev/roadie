package onair

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/VibiumDev/station"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func metric(ms []station.StatusMetric, name string) (station.StatusMetric, bool) {
	for _, m := range ms {
		if m.Name == name {
			return m, true
		}
	}
	return station.StatusMetric{}, false
}

const testRoutes = "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
	"wlan0\t00000000\t010A010A\t0003\t0\t0\t600\t00000000\t0\t0\t0\n" +
	"eth0\t00000000\t01001E0A\t0003\t0\t0\t100\t00000000\t0\t0\t0\n" +
	"eth0\t00001E0A\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n"

func TestHostSampler(t *testing.T) {
	dir := t.TempDir()
	proc, sys := filepath.Join(dir, "proc"), filepath.Join(dir, "sys")
	writeFile(t, filepath.Join(proc, "meminfo"),
		"MemTotal:        8006308 kB\nMemFree:          600000 kB\nMemAvailable:    6913184 kB\nSwapTotal:       2097148 kB\nSwapFree:        2045948 kB\nHugePages_Total:       0\n")
	writeFile(t, filepath.Join(proc, "self", "status"), "Name:\troadie\nVmHWM:\t  294308 kB\nVmRSS:\t   94820 kB\nThreads:\t17\n")
	writeFile(t, filepath.Join(proc, "net", "route"), testRoutes)
	disk := func(name, sectors string) {
		writeFile(t, filepath.Join(sys, "block", name, "stat"), "29436 13390 1773803 76850 690832 968011 "+sectors+" 11098368 0 1103736 11275279\n")
	}
	disk("mmcblk0", "1000")
	writeFile(t, filepath.Join(sys, "block", "mmcblk0", "device", "name"), "SH32G\n")
	disk("loop0", "999999") // no device behind it: not counted
	net := func(iface, rx, tx string) {
		writeFile(t, filepath.Join(sys, "class", "net", iface, "statistics", "rx_bytes"), rx+"\n")
		writeFile(t, filepath.Join(sys, "class", "net", iface, "statistics", "tx_bytes"), tx+"\n")
	}
	net("eth0", "10240", "0")
	net("wlan0", "5", "5")

	h := &hostSampler{proc: proc, sys: sys, root: dir}
	now := time.Now()
	first := h.sample(now)
	for name, want := range map[string]float64{"Memory": 1068, "Swap": 50, "Roadie memory": 93} {
		if m, ok := metric(first, name); !ok || m.Value != want || m.Unit != "MB" {
			t.Errorf("%s: %+v, want %v MB", name, m, want)
		}
	}
	if m, ok := metric(first, "Storage"); !ok || m.Unit != "GB" {
		t.Errorf("Storage: %+v", m)
	}
	for _, name := range []string{"Disk writes", "Uplink in", "Uplink out"} {
		if _, ok := metric(first, name); ok {
			t.Errorf("%s on the first sample: a rate needs two", name)
		}
	}

	disk("mmcblk0", "1100")      // 100 sectors: 50 KB in 5 s
	net("eth0", "61440", "5120") // 50 KB in, 5 KB out
	second := h.sample(now.Add(5 * time.Second))
	for name, want := range map[string]float64{"Disk writes": 10, "Uplink in": 10, "Uplink out": 1} {
		if m, ok := metric(second, name); !ok || m.Value != want || m.Unit != "KB/s" {
			t.Errorf("%s: %+v, want %v KB/s", name, m, want)
		}
	}

	// A counter that went backwards (the interface came back) gives no rate.
	net("eth0", "100", "100")
	third := h.sample(now.Add(10 * time.Second))
	if _, ok := metric(third, "Uplink in"); ok {
		t.Error("a rate from a counter that went backwards")
	}
	if _, ok := metric(third, "Disk writes"); !ok {
		t.Error("no disk rate on the third sample")
	}
}

func TestHostSamplerWithoutProc(t *testing.T) {
	dir := t.TempDir()
	h := &hostSampler{proc: filepath.Join(dir, "proc"), sys: filepath.Join(dir, "sys"), root: filepath.Join(dir, "missing")}
	if got := h.sample(time.Now()); len(got) != 0 {
		t.Errorf("a host with nothing to read: %+v", got)
	}
}

func TestDefaultIface(t *testing.T) {
	if got := defaultIface([]byte(testRoutes)); got != "eth0" {
		t.Errorf("default interface: %q, want eth0 (the lower metric)", got)
	}
	if got := defaultIface([]byte("Iface\tDestination\n")); got != "" {
		t.Errorf("no default route: %q", got)
	}
}

func TestReporterCarriesHostMetrics(t *testing.T) {
	r := &Reporter{Src: Sources{Device: "phone"}, History: OpenHistory(filepath.Join(t.TempDir(), "e.jsonl"))}
	var sent []station.RigStatus
	r.Send = func(st station.RigStatus) { sent = append(sent, st) }
	now := time.Now()
	r.now, r.Every = func() time.Time { return now }, 5*time.Second
	r.step()
	if _, ok := metric(sent[0].Metrics, "Storage"); !ok {
		t.Errorf("no Storage in the report: %+v", sent[0].Metrics)
	}
	// The numbers move all the time; they must not cause a report.
	now = now.Add(time.Second)
	r.step()
	if len(sent) != 1 {
		t.Error("the host's numbers caused a report")
	}
}
