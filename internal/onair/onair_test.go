package onair

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VibiumDev/station"
)

func TestHistoryCountsTodayAcrossRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	old := `{"t":"2000-01-01T10:00:00Z","kind":"usb_drop"}` + "\n"
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	h := OpenHistory(path)
	h.Add("usb_drop", "")
	h.Add("usb_drop", "")
	h.Add("hold_start", "hld_1")
	if n := h.Today("usb_drop"); n != 2 {
		t.Errorf("today's drops: %d, want 2 (yesterday's doesn't count)", n)
	}
	if what, at := h.LastIssue(); what != "dropped off USB" || at.IsZero() {
		t.Errorf("last issue: %q %v", what, at)
	}
	again := OpenHistory(path) // a restart
	if what, _ := again.LastIssue(); what != "dropped off USB" {
		t.Errorf("last issue after a restart: %q", what)
	}
	if n := again.Today("usb_drop"); n != 2 || again.Today("hold_start") != 1 {
		t.Errorf("after a restart: drops %d holds %d", n, again.Today("hold_start"))
	}
	b, _ := os.ReadFile(path)
	if strings.Count(string(b), "\n") != 4 || !strings.Contains(string(b), `"detail":"hld_1"`) {
		t.Errorf("file:\n%s", b)
	}
}

func TestReporterStates(t *testing.T) {
	usb, audio, video := "configured", "ok", "ok"
	hold := ""
	r := &Reporter{Src: Sources{Device: "phone",
		USB: func() string { return usb }, Audio: func() string { return audio }, Video: func() string { return video },
		Hold: func() (string, bool) { return hold, hold != "" }},
		History: OpenHistory(filepath.Join(t.TempDir(), "e.jsonl"))}
	var sent []station.RigStatus
	r.Send = func(st station.RigStatus) { sent = append(sent, st) }
	t0 := time.Now()
	now := t0
	r.now, r.Every = func() time.Time { return now }, 5*time.Second
	state := func() station.DeviceStatus { r.step(); return sent[len(sent)-1].Devices[0] }

	if d := state(); d.State != station.DeviceOnAir {
		t.Fatalf("working phone: %+v", d)
	}
	n := len(sent)
	now = now.Add(time.Second)
	r.step()
	if len(sent) != n {
		t.Error("sent again with nothing changed")
	}
	now = now.Add(5 * time.Second)
	r.step()
	if len(sent) != n+1 {
		t.Error("no keep-alive report after 5 s")
	}

	usb = "not attached"
	now = now.Add(time.Second)
	if d := state(); d.State != station.DeviceDeadAir || !d.Since.Equal(now) || !strings.Contains(d.Note, "off USB") {
		t.Errorf("off USB: %+v", d)
	}
	usb, audio = "configured", "missing"
	if d := state(); d.State != station.DeviceDeadAir || !strings.Contains(d.Note, "mic and speaker") {
		t.Errorf("no audio: %+v", d)
	}
	audio = "ok"
	usb = "suspended"
	if d := state(); d.State != station.DeviceAsleep {
		t.Errorf("asleep: %+v", d)
	}
	usb = "configured"
	video = "disconnected"
	if d := state(); d.State != station.DeviceDeadAir || !strings.Contains(d.Note, "video") {
		t.Errorf("no capture: %+v", d)
	}
	now = now.Add(videoOutAfter)
	r.step() // gone 10 s: an outage
	video = "ok"
	hold = "hld_9"
	r.step()
	video = "disconnected"
	r.step()
	video = "ok"
	r.step() // a two-second blip: not one
	if what, _ := r.History.LastIssue(); what != "video capture disconnected" {
		t.Errorf("last issue: %q", what)
	}
	hold = ""
	r.step()
	if r.History.Today("video_lost") != 1 || r.History.Today("hold_start") != 1 || r.History.Today("hold_end") != 1 {
		t.Errorf("history: video %d holds %d/%d", r.History.Today("video_lost"), r.History.Today("hold_start"), r.History.Today("hold_end"))
	}
}

func TestDescribeThrottled(t *testing.T) {
	for in, want := range map[string]string{
		"throttled=0x0":     "",
		"throttled=0x50005": "under-voltage, throttled now",
		"throttled=0x50000": "under-voltage, throttled since boot",
		"throttled=0x80008": "temperature limit now",
	} {
		if got := describeThrottled(in); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

func TestVideoDropsLastHour(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	now := time.Now()
	h := OpenHistory(path)
	h.now = func() time.Time { return now }
	r := &Reporter{Src: Sources{Device: "phone", Video: func() string { return "ok" }}, History: h}
	drops := func(st station.RigStatus) float64 {
		for _, m := range st.Metrics {
			if m.Name == "Video drops" {
				return m.Value
			}
		}
		return -1
	}
	h.Add("video_drop", "")
	h.Add("video_drop", "")
	if st := r.Status(now); drops(st) != 2 || st.Devices[0].Warn != "" {
		t.Errorf("two drops: %v, warn %q", drops(st), st.Devices[0].Warn)
	}
	h.Add("video_drop", "")
	st := r.Status(now)
	if drops(st) != 3 || st.Devices[0].Warn != "video dropped 3 times in the last hour" {
		t.Errorf("three drops: %v, warn %q", drops(st), st.Devices[0].Warn)
	}
	// A restart keeps the hour's drops.
	again := OpenHistory(path)
	again.now = func() time.Time { return now }
	if n := again.LastHour("video_drop"); n != 3 {
		t.Errorf("after a restart: %d drops in the last hour", n)
	}
	// An hour on, they no longer count, but today's total still does.
	now = now.Add(time.Hour + time.Second)
	if st := r.Status(now); drops(st) != 0 || st.Devices[0].Warn != "" {
		t.Errorf("an hour later: %v, warn %q", drops(st), st.Devices[0].Warn)
	}
	if n := h.Today("video_drop"); n != 3 && now.Format(time.DateOnly) == time.Now().Format(time.DateOnly) {
		t.Errorf("today: %d", n)
	}
}
