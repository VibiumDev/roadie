package onair

import (
	"bufio"
	"bytes"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/VibiumDev/station"
)

// hostSampler reads host numbers from /proc, /sys and statfs; what the host can't give is left out.
type hostSampler struct {
	proc, sys, root string // "/proc", "/sys" and "/" outside tests

	at            time.Time // the previous sample, for the rates
	written       uint64
	iface         string
	rx, tx        uint64
	haveDisk, net bool
}

func newHostSampler() *hostSampler {
	return &hostSampler{proc: "/proc", sys: "/sys", root: "/"}
}

// sample is the host's numbers now. Rates need a previous sample.
func (h *hostSampler) sample(now time.Time) []station.StatusMetric {
	var out []station.StatusMetric
	add := func(name string, v float64, unit string) {
		out = append(out, station.StatusMetric{Name: name, Value: v, Unit: unit})
	}
	if b, err := os.ReadFile(filepath.Join(h.proc, "meminfo")); err == nil {
		m := parseKB(b)
		if total, avail := m["MemTotal"], m["MemAvailable"]; total > 0 && avail <= total {
			add("Memory", mb(total-avail), "MB")
		}
		if total, free := m["SwapTotal"], m["SwapFree"]; total > 0 && free <= total {
			add("Swap", mb(total-free), "MB")
		}
	}
	if b, err := os.ReadFile(filepath.Join(h.proc, "self", "status")); err == nil {
		if rss := parseKB(b)["VmRSS"]; rss > 0 {
			add("Roadie memory", mb(rss), "MB")
		}
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(h.root, &fs); err == nil && fs.Blocks > 0 {
		used := float64(fs.Blocks-fs.Bfree) * float64(fs.Bsize)
		add("Storage", math.Round(used/(1<<30)*10)/10, "GB")
	}
	secs := now.Sub(h.at).Seconds()
	rated := !h.at.IsZero() && secs > 0
	if w, ok := sectorsWritten(filepath.Join(h.sys, "block")); ok {
		if rated && h.haveDisk && w >= h.written {
			add("Disk writes", kbps((w-h.written)*512, secs), "KB/s")
		}
		h.written, h.haveDisk = w, true
	} else {
		h.haveDisk = false
	}
	iface := ""
	if b, err := os.ReadFile(filepath.Join(h.proc, "net", "route")); err == nil {
		iface = defaultIface(b)
	}
	rx, okRx := readUint(filepath.Join(h.sys, "class", "net", iface, "statistics", "rx_bytes"))
	tx, okTx := readUint(filepath.Join(h.sys, "class", "net", iface, "statistics", "tx_bytes"))
	if iface != "" && okRx && okTx {
		if rated && h.net && iface == h.iface && rx >= h.rx && tx >= h.tx {
			add("Uplink in", kbps(rx-h.rx, secs), "KB/s")
			add("Uplink out", kbps(tx-h.tx, secs), "KB/s")
		}
		h.iface, h.rx, h.tx, h.net = iface, rx, tx, true
	} else {
		h.net = false
	}
	h.at = now
	return out
}

func mb(kb uint64) float64 { return math.Round(float64(kb) / 1024) }

func kbps(n uint64, secs float64) float64 {
	return math.Round(float64(n)/1024/secs*10) / 10
}

// parseKB reads the "Name:   123 kB" lines of meminfo and status files.
func parseKB(b []byte) map[string]uint64 {
	out := map[string]uint64{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		f := strings.Fields(rest)
		if !ok || len(f) != 2 || f[1] != "kB" {
			continue
		}
		if v, err := strconv.ParseUint(f[0], 10, 64); err == nil {
			out[name] = v
		}
	}
	return out
}

// defaultIface is the lowest-metric default route's interface, or "".
func defaultIface(b []byte) string {
	best, bestMetric := "", uint64(math.MaxUint64)
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		if m, err := strconv.ParseUint(f[6], 10, 64); err == nil && m < bestMetric {
			best, bestMetric = f[0], m
		}
	}
	return best
}

// sectorsWritten sums sectors written to disks backed by a device (not loop, RAM or dm).
func sectorsWritten(dir string) (uint64, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, false
	}
	var total uint64
	found := false
	for _, e := range entries {
		if _, err := os.Stat(filepath.Join(dir, e.Name(), "device")); err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name(), "stat"))
		if err != nil {
			continue
		}
		// Field 7 of the block stat file is sectors written, 512 bytes each.
		f := strings.Fields(string(b))
		if len(f) < 7 {
			continue
		}
		if v, err := strconv.ParseUint(f[6], 10, 64); err == nil {
			total += v
			found = true
		}
	}
	return total, found
}

func readUint(path string) (uint64, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	v, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	return v, err == nil
}
