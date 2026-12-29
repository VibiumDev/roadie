package onair

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/VibiumDev/station"
)

// videoOutAfter is how long the capture must be gone to count as an
// outage in the history.
const videoOutAfter = 10 * time.Second

// videoDropsWarn is how many times in an hour the capture may drop before
// the device is a warning on On air. Each drop is a blackout of a couple
// of seconds; a good dongle has none for days.
const videoDropsWarn = 3

// Sources is what the reporter looks at, each optional.
type Sources struct {
	Device string                // the device's name, as in its station id
	USB    func() string         // the USB gadget's UDC state; nil without one
	Audio  func() string         // the gadget's AudioStatus; nil when not checked
	Video  func() string         // "ok", "no_signal", "connecting" or "disconnected"
	Hold   func() (string, bool) // the hold on the device, if any
	Frames func() uint64         // frames captured so far, for the rate
}

// Reporter samples the rig every second, records what changed in the
// history, and sends a report whenever it changes, and at least every
// Every so the station knows the rig is still reporting.
type Reporter struct {
	Src     Sources
	History *History
	Send    func(station.RigStatus)
	Every   time.Duration // default 5 s

	now                  func() time.Time
	usb, video, hold     string
	usbSince, videoSince time.Time
	sampled              bool
	videoOut             bool // a video outage is on record and not over
	last                 []byte
	lastAt               time.Time
	host                 station.HostStatus
	hostAt, tempAt       time.Time
	frames               uint64 // the frame count at framesAt, for the rate
	framesAt             time.Time
	fps                  float64
	version              string
	hostSampler          *hostSampler
	hostMetrics          []station.StatusMetric
	metricsAt            time.Time
}

// Run reports until ctx ends.
func (r *Reporter) Run(ctx context.Context) {
	if r.now == nil {
		r.now = time.Now
	}
	if r.Every == 0 {
		r.Every = 5 * time.Second
	}
	r.version = Version()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		r.step()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (r *Reporter) step() {
	now := r.now()
	if r.Src.USB != nil {
		if u := r.Src.USB(); u != r.usb || !r.sampled {
			r.usb, r.usbSince = u, now
		}
	}
	if r.Src.Video != nil {
		v := r.Src.Video()
		if v != r.video || !r.sampled {
			if r.videoOut && v != "disconnected" && v != "connecting" {
				r.History.Add("video_back", "")
				r.videoOut = false
			}
			r.video, r.videoSince = v, now
		}
		// The capture gone for a while is an outage; the dongle's own
		// two-second resets, and a black screen, are not.
		if (r.video == "disconnected" || r.video == "connecting") && !r.videoOut && now.Sub(r.videoSince) >= videoOutAfter {
			r.History.Add("video_lost", "disconnected")
			r.videoOut = true
		}
	}
	if r.Src.Hold != nil {
		h, _ := r.Src.Hold()
		if h != r.hold {
			if r.hold != "" {
				r.History.Add("hold_end", r.hold)
			}
			if h != "" {
				r.History.Add("hold_start", h)
			}
			r.hold = h
		}
	}
	r.sampled = true
	if now.Sub(r.hostAt) >= 30*time.Second {
		r.host, r.hostAt = readHost(), now
	} else if now.Sub(r.tempAt) >= 5*time.Second {
		r.host.TempC, r.tempAt = readTemp(), now
	}
	if now.Sub(r.metricsAt) >= 5*time.Second {
		if r.hostSampler == nil {
			r.hostSampler = newHostSampler()
		}
		r.hostMetrics, r.metricsAt = r.hostSampler.sample(now), now
	}
	st := r.Status(now)
	// Uptime, temperature and the charted numbers move all the time; they
	// ride along with the next report rather than cause one.
	cmp := st
	cmp.Host.UptimeS, cmp.Host.TempC, cmp.Metrics = 0, 0, nil
	data, _ := json.Marshal(cmp)
	if r.Send != nil && (!bytes.Equal(data, r.last) || now.Sub(r.lastAt) >= r.Every) {
		r.Send(st)
		r.last, r.lastAt = data, now
	}
}

// Status is the rig's report as of now.
func (r *Reporter) Status(now time.Time) station.RigStatus {
	host := r.host
	host.UptimeS = uptime()
	d := station.DeviceStatus{Name: r.Src.Device, State: station.DeviceOnAir}
	gadget := r.Src.USB != nil
	audio := ""
	if r.Src.Audio != nil {
		audio = r.Src.Audio()
	}
	if gadget {
		switch r.usb {
		case "configured":
			d.Checks = append(d.Checks, station.StatusCheck{Name: "USB", OK: true, Detail: "connected"})
			if audio == "missing" {
				d.State, d.Since = station.DeviceDeadAir, r.usbSince
				d.Note = "Touch works, but the phone hasn't set up Roadie's mic and speaker; Roadie replugs it, or USB reset does."
			}
		case "suspended":
			d.State, d.Since = station.DeviceAsleep, r.usbSince
			d.Checks = append(d.Checks, station.StatusCheck{Name: "USB", OK: true, Detail: "asleep"})
		default:
			d.State, d.Since = station.DeviceDeadAir, r.usbSince
			d.Note = "The phone is off USB (" + orNone(r.usb) + "); Roadie reconnects it."
			d.Checks = append(d.Checks, station.StatusCheck{Name: "USB", OK: false, Detail: orNone(r.usb)})
		}
		if r.Src.Audio != nil {
			detail := map[string]string{"ok": "set up", "pending": "waiting for the phone", "missing": "not set up", "": "not seen since Roadie started"}[audio]
			d.Checks = append(d.Checks, station.StatusCheck{Name: "Audio", OK: audio != "missing", Detail: detail})
		}
	}
	if r.Src.Video != nil {
		// No signal is usually the phone's screen asleep: not a fault.
		detail := map[string]string{"ok": "picture", "no_signal": "no picture (screen asleep?)", "connecting": "starting", "disconnected": "capture disconnected"}[r.video]
		d.Checks = append(d.Checks, station.StatusCheck{Name: "Video", OK: r.video == "ok" || r.video == "no_signal", Detail: detail})
		if r.video == "disconnected" && d.State != station.DeviceDeadAir {
			d.State, d.Since, d.Note = station.DeviceDeadAir, r.videoSince, "The video capture is disconnected; Roadie retries it."
		}
	}
	for _, c := range []struct{ name, kind string }{
		{"USB drops", "usb_drop"}, {"auto reconnects", "usb_reconnect_auto"}, {"audio replugs", "usb_audio_replug"},
		{"USB resets", "usb_reset_manual"}, {"video drops", "video_drop"}, {"video outages", "video_lost"},
		{"video resets", "video_reset_auto"}, {"holds", "hold_start"},
	} {
		d.Counts = append(d.Counts, station.StatusCount{Name: c.name, N: r.History.Today(c.kind)})
	}
	d.LastIssue, d.LastIssueAt = r.History.LastIssue()
	d.LastIssueAt = d.LastIssueAt.Truncate(time.Second)
	var metrics []station.StatusMetric
	if r.Src.Video != nil {
		// Brief capture drops: the dongle stops giving frames and is
		// reopened. Counted over the last hour, charted, and a warning when
		// they come often.
		n := r.History.LastHour("video_drop")
		metrics = append(metrics, station.StatusMetric{Name: "Video drops", Value: float64(n), Unit: "/h"})
		if n >= videoDropsWarn {
			d.Warn = fmt.Sprintf("video dropped %d times in the last hour", n)
		}
	}
	if l, ok := load1(); ok {
		// The one-minute load as a share of the cores: 100% is every core busy.
		metrics = append(metrics, station.StatusMetric{Name: "CPU", Value: math.Round(l / float64(runtime.NumCPU()) * 100), Unit: "%"})
	}
	if r.Src.Frames != nil {
		if n := r.Src.Frames(); r.framesAt.IsZero() || n < r.frames {
			r.frames, r.framesAt = n, now
		} else if dt := now.Sub(r.framesAt); dt >= 5*time.Second {
			r.fps = float64(n-r.frames) / dt.Seconds()
			r.frames, r.framesAt = n, now
		}
		if !r.framesAt.Equal(now) || r.fps > 0 {
			metrics = append(metrics, station.StatusMetric{Name: "Video", Value: math.Round(r.fps*10) / 10, Unit: "fps"})
		}
	}
	metrics = append(metrics, r.hostMetrics...)
	return station.RigStatus{Version: r.version, Host: host, Devices: []station.DeviceStatus{d}, Metrics: metrics}
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// Version is this build's commit, short, with "+dirty" for local changes.
func Version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	rev, dirty := "", false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	if dirty {
		rev += "+dirty"
	}
	return rev
}

func uptime() int64 {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	f, _ := strconv.ParseFloat(strings.Fields(string(b) + " 0")[0], 64)
	return int64(f)
}

// load1 is the one-minute load average.
func load1() (float64, bool) {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0, false
	}
	f, err := strconv.ParseFloat(strings.Fields(string(b) + " x")[0], 64)
	return f, err == nil
}

func readTemp() float64 {
	b, err := os.ReadFile("/sys/class/thermal/thermal_zone0/temp")
	if err != nil {
		return 0
	}
	mc, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return 0
	}
	return float64((mc + 500) / 1000)
}

// readHost reads what changes slowly: the temperature (to the degree, so
// small swings aren't news), the OS release, and the Pi firmware's
// throttling flags when vcgencmd can tell.
func readHost() station.HostStatus {
	h := station.HostStatus{TempC: readTemp()}
	if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		h.OS = strings.TrimSpace(string(b))
	}
	h.Throttled = throttled()
	return h
}

// throttled asks the Pi firmware, through vcgencmd, about under-voltage
// and throttling, now or since boot. Empty when all is well or it can't
// tell.
func throttled() string {
	if _, err := exec.LookPath("vcgencmd"); err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "vcgencmd", "get_throttled").Output()
	if err != nil {
		return ""
	}
	return describeThrottled(string(out))
}

func describeThrottled(out string) string {
	v, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(out), "throttled=")), "0x"), 16, 32)
	if err != nil || v == 0 {
		return ""
	}
	var now, past []string
	for _, b := range []struct {
		bit  uint
		what string
	}{{0, "under-voltage"}, {1, "clock capped"}, {2, "throttled"}, {3, "temperature limit"}} {
		if v&(1<<b.bit) != 0 {
			now = append(now, b.what)
		} else if v&(1<<(b.bit+16)) != 0 {
			past = append(past, b.what)
		}
	}
	var parts []string
	if len(now) > 0 {
		parts = append(parts, strings.Join(now, ", ")+" now")
	}
	if len(past) > 0 {
		parts = append(parts, strings.Join(past, ", ")+" since boot")
	}
	return fmt.Sprint(strings.Join(parts, "; "))
}
