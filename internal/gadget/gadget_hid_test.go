package gadget

import (
	"bytes"
	"errors"
	"github.com/VibiumDev/roadie/internal/alsa"
	"github.com/VibiumDev/roadie/internal/hid"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestGadgetMapsFunctionsByDeviceNumber(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	if g.Status() != hid.HIDConnected {
		t.Fatalf("status %s, want connected", g.Status())
	}
	if !g.BoardResponding() || g.USBState() != "configured" {
		t.Errorf("phone attached but BoardResponding=%v state=%q", g.BoardResponding(), g.USBState())
	}
	if g.Port() != FakeUDC || g.Serial() != "10000000ff2137f1" {
		t.Errorf("port %q serial %q", g.Port(), g.Serial())
	}
	if err := g.KeyPress(4); err != nil {
		t.Fatal(err)
	}
	if got := fg.Host.Got(fg.Nodes["keyboard"]); len(got) != 1 || !strings.HasSuffix(fg.Nodes["keyboard"], "hidg1") {
		t.Errorf("keyboard report went to the wrong node: %v", fg.Host.reports)
	}
}

func TestGadgetNotAttached(t *testing.T) {
	g, fg := NewTestGadgetHID(t, false)
	if g.Status() != hid.HIDConnected || g.BoardResponding() {
		t.Fatalf("status %s responding %v; want connected, not responding", g.Status(), g.BoardResponding())
	}
	fg.Host.setFail(fg.Nodes["keyboard"], errUSBNotConfigured)
	if err := g.KeyPress(4); !errors.Is(err, errUSBNotConfigured) {
		t.Errorf("KeyPress with no phone: %v", err)
	}
	// Nothing to resend: a phone that enumerates later starts clean.
	if g.anyDirty() {
		t.Error("a first write refused for want of a phone left the device dirty")
	}
}

func TestGadgetReportLengthMismatch(t *testing.T) {
	fg := newFakeGadget(t)
	fg.write(filepath.Join(fg.paths.function("hid.mouse"), "report_length"), "7\n")
	fg.SetState("configured")
	g := newGadgetHID(fg.paths, fg.Host.open)
	g.Refresh()
	if g.Status() != hid.HIDConnecting {
		t.Errorf("status %s with an unusable mouse, want connecting", g.Status())
	}
	err := g.MouseMove(1, 1)
	if err == nil || !strings.Contains(err.Error(), "report_length") {
		t.Errorf("MouseMove on a mismatched mouse: %v", err)
	}
	if g.KeyPress(4) != nil {
		t.Error("the keyboard should still work")
	}
}

// A release that cannot be delivered right away must still be delivered:
// the caller hears about the failure, and the button does not stay down.
func TestGadgetFailedReleaseIsRetried(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	mouse := fg.Nodes["mouse"]
	if err := g.MousePress(1); err != nil {
		t.Fatal(err)
	}
	fg.Host.setFail(mouse, errHostNotReading)
	if err := g.MouseRelease(1); !errors.Is(err, errHostNotReading) {
		t.Fatalf("release while the phone is not reading: %v", err)
	}
	if !g.anyDirty() {
		t.Fatal("failed release did not mark the mouse dirty")
	}
	g.Refresh() // still failing: stays dirty
	fg.Host.setFail(mouse, nil)
	g.Refresh()
	if g.anyDirty() {
		t.Error("still dirty after the phone started reading again")
	}
	if last := fg.Host.Last(mouse); last[0] != 0 {
		t.Errorf("last mouse report % x leaves a button down", last)
	}
}

// A press whose caller was told it failed must never land later.
func TestGadgetFailedPressIsRolledBack(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	kbd := fg.Nodes["keyboard"]
	fg.Host.setFail(kbd, errHostNotReading)
	if err := g.KeyPress(0x04); err == nil {
		t.Fatal("press succeeded with the phone not reading")
	}
	fg.Host.setFail(kbd, nil)
	g.Refresh()
	if err := g.KeyPress(0x05); err != nil {
		t.Fatal(err)
	}
	for _, r := range fg.Host.Got(kbd) {
		if bytes.Contains(r[2:], []byte{0x04}) {
			t.Errorf("report % x carries the key whose press failed", r)
		}
	}
}

func TestGadgetClickReleaseRetried(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	mouse := fg.Nodes["mouse"]
	// Let the press through and refuse the release, as f_hid does when the
	// phone stops polling between the two.
	calls := 0
	g.mouse.mu.Lock()
	g.mouse.dev = &scriptedDev{fn: func(r []byte) error {
		calls++
		if calls == 2 {
			return errHostNotReading
		}
		return fg.Host.devWrite(mouse, r)
	}}
	g.mouse.mu.Unlock()
	if err := g.MouseClick(1); err == nil {
		t.Fatal("click reported success with its release refused")
	}
	g.Refresh()
	got := fg.Host.Got(mouse)
	if len(got) != 2 || got[0][0] != 1 || got[1][0] != 0 {
		t.Errorf("phone saw % x; want press then (resent) release", got)
	}
}

type scriptedDev struct{ fn func([]byte) error }

func (s *scriptedDev) WriteReport(r []byte, _ time.Duration) error { return s.fn(r) }
func (s *scriptedDev) Stale() bool                                 { return false }
func (s *scriptedDev) Close() error                                { return nil }

func (h *fakeHost) devWrite(path string, r []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reports[path] = append(h.reports[path], append([]byte(nil), r...))
	return nil
}

// A phone that re-enumerates has nothing held. Neither may roadie: a key
// held before the replug must not ride along on the next report.
func TestGadgetReconnectForgetsHeldState(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	kbd := fg.Nodes["keyboard"]
	if err := g.KeyPress(0xE1); err != nil { // shift
		t.Fatal(err)
	}
	fg.SetState("not attached")
	g.Refresh()
	if g.BoardResponding() {
		t.Error("still responding after the phone went away")
	}
	fg.SetState("configured")
	g.Refresh()
	fg.Host.reset()
	if err := g.KeyPress(0x04); err != nil {
		t.Fatal(err)
	}
	if r := fg.Host.Last(kbd); r[0] != 0 {
		t.Errorf("shift from before the replug is still in % x", r)
	}
	// And a fresh phone gets no clean-slate reports: the mouse stays put.
	if n := len(fg.Host.Got(fg.Nodes["mouse"])); n != 0 {
		t.Errorf("%d mouse reports sent on a fresh attach", n)
	}
}

// Starting with a phone already attached releases whatever a previous,
// killed roadie may have left held -- once.
func TestGadgetCleanSlateOnStart(t *testing.T) {
	fg := newFakeGadget(t)
	fg.SetState("configured")
	g := newGadgetHID(fg.paths, fg.Host.open)
	g.Refresh()
	for _, fn := range []string{"keyboard", "touch", "mouse"} {
		got := fg.Host.Got(fg.Nodes[fn])
		if len(got) != 1 {
			t.Fatalf("%s: %d clean-slate reports, want 1", fn, len(got))
		}
		for i, b := range got[0] {
			if fn == "touch" && i == 6 {
				continue // slot 1's contact id
			}
			if b != 0 {
				t.Errorf("%s clean-slate report % x is not neutral", fn, got[0])
				break
			}
		}
	}
	fg.Host.reset()
	g.Refresh()
	if len(fg.Host.Got(fg.Nodes["keyboard"])) != 0 {
		t.Error("clean slate sent twice")
	}
}

func TestGadgetShutdownReleasesHeld(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	g.KeyPress(0x04)
	g.MousePress(2)
	g.Touch([]hid.TouchContact{{ID: 0, Tip: true, X: 10, Y: 10}, {ID: 1, Tip: true, X: 20, Y: 20}})
	fg.Host.reset()
	g.Shutdown()
	if r := fg.Host.Last(fg.Nodes["keyboard"]); r == nil || r[2] != 0 {
		t.Errorf("keyboard after shutdown: % x", r)
	}
	if r := fg.Host.Last(fg.Nodes["mouse"]); r == nil || r[0] != 0 {
		t.Errorf("mouse after shutdown: % x", r)
	}
	if r := fg.Host.Last(fg.Nodes["touch"]); r == nil || r[1] != 0 || r[7] != 0 || r[12] != 0 {
		t.Errorf("touch after shutdown: % x", r)
	}
}

func TestGadgetShutdownLeavesIdleMouseAlone(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	g.MouseMove(500, 500)
	fg.Host.reset()
	g.Shutdown()
	if n := len(fg.Host.Got(fg.Nodes["mouse"])); n != 0 {
		t.Errorf("shutdown sent %d mouse reports with no button down", n)
	}
}

func TestGadgetReopensReplacedNode(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	kbd := fg.Nodes["keyboard"]
	fg.Host.mu.Lock()
	fg.Host.stale[kbd] = true
	fg.Host.mu.Unlock()
	g.Refresh()
	if fg.Host.opens[kbd] != 2 {
		t.Errorf("keyboard opened %d times, want a reopen", fg.Host.opens[kbd])
	}
}

func TestGadgetReopensAfterWriteError(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	kbd := fg.Nodes["keyboard"]
	fg.Host.setFail(kbd, syscall.EIO)
	if err := g.KeyPress(4); err == nil {
		t.Fatal("EIO not reported")
	}
	if g.Status() != hid.HIDConnecting {
		t.Errorf("status %s after the node failed, want connecting", g.Status())
	}
	fg.Host.setFail(kbd, nil)
	g.Refresh()
	if g.Status() != hid.HIDConnected || fg.Host.opens[kbd] != 2 {
		t.Errorf("status %s, opens %d; want reconnected", g.Status(), fg.Host.opens[kbd])
	}
}

func TestGadgetMissingThenAppears(t *testing.T) {
	root := t.TempDir()
	paths := gadgetPaths{sys: filepath.Join(root, "sys"), dev: filepath.Join(root, "dev")}
	host := newFakeHost()
	g := newGadgetHID(paths, host.open)
	g.Refresh()
	if g.Status() != hid.HIDDisconnected {
		t.Errorf("status %s with no gadget, want disconnected", g.Status())
	}
	if err := g.KeyPress(4); err == nil || !strings.Contains(err.Error(), "no keyboard") {
		t.Errorf("KeyPress with no gadget: %v", err)
	}
	fg := &fakeGadget{t: t, paths: paths, Host: host, Nodes: map[string]string{}}
	fg.write(filepath.Join(paths.gadget(), "UDC"), FakeUDC)
	fg.SetState("configured")
	fg.addHID("keyboard", 8, "236:0", "hidg0")
	g.Refresh()
	if g.Status() != hid.HIDConnected {
		t.Errorf("status %s once the gadget exists", g.Status())
	}
	if err := g.Touch([]hid.TouchContact{{ID: 0, Tip: true}}); err == nil {
		t.Error("touch accepted by a gadget without a touch function")
	}
	// Letting go of nothing is fine: /api/hid/release must still work.
	if err := g.Touch(nil); err != nil {
		t.Errorf("release on a gadget without touch: %v", err)
	}
	if err := g.MouseRelease(7); err != nil {
		t.Errorf("mouse release on a gadget without a mouse: %v", err)
	}
}

func TestGadgetResetSoftConnect(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	g.KeyPress(0xE1)
	var writes []string
	stop := make(chan struct{})
	done := make(chan struct{})
	path := fg.paths.udcAttr(FakeUDC, "soft_connect")
	go func() { // watch the attribute the way the kernel would see writes
		defer close(done)
		last := ""
		for {
			b, _ := os.ReadFile(path)
			if s := string(b); s != last && s != "" {
				writes = append(writes, s)
				last = s
			}
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	if err := g.ResetHID(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	close(stop)
	<-done
	if strings.Join(writes, ",") != "disconnect,connect" {
		t.Errorf("soft_connect saw %q, want disconnect then connect", writes)
	}
	if g.kstate.Held() {
		t.Error("held keys survived a re-enumeration")
	}
}

func TestGadgetResetRelayReopens(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	if err := g.ResetRelay(); err != nil {
		t.Fatal(err)
	}
	g.Refresh()
	for _, fn := range []string{"keyboard", "mouse", "touch"} {
		if fg.Host.opens[fg.Nodes[fn]] != 2 {
			t.Errorf("%s not reopened", fn)
		}
	}
}

func TestGadgetTypeRejectsWholeText(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	if err := g.Type("abc€"); err == nil {
		t.Fatal("text with € accepted")
	}
	if n := len(fg.Host.Got(fg.Nodes["keyboard"])); n != 0 {
		t.Errorf("%d reports typed before rejecting the text", n)
	}
	if err := g.Type("Hi"); err != nil {
		t.Fatal(err)
	}
	if last := fg.Host.Last(fg.Nodes["keyboard"]); !bytes.Equal(last, make([]byte, 8)) {
		t.Errorf("typing ended with % x held", last)
	}
}

func TestGadgetSendAudio(t *testing.T) {
	g, _ := NewTestGadgetHID(t, true)
	if err := g.SendAudio(make([]byte, 640)); err == nil {
		t.Error("SendAudio succeeded with no microphone")
	}
	m := alsa.NewMicStream(48000, 1)
	g.SetMic(m)
	if err := g.SendAudio(make([]byte, 640)); err != nil {
		t.Fatal(err)
	}
	if n := len(m.Queue); n != 960 {
		t.Errorf("20 ms of 16 kHz queued as %d samples at 48 kHz, want 960", n)
	}
}

// Everything at once, with the monitor running and the phone coming and
// going: for the race detector, and to show nothing deadlocks.
func TestGadgetConcurrentUse(t *testing.T) {
	fg := newFakeGadget(t)
	fg.SetState("configured")
	g := newGadgetHID(fg.paths, fg.Host.open)
	go g.Run()
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				switch (i + w) % 5 {
				case 0:
					g.MouseMove(i*10, i*20)
				case 1:
					g.MouseClick(1)
				case 2:
					g.Touch([]hid.TouchContact{{ID: 0, Tip: i%2 == 0, X: i, Y: i}})
				case 3:
					g.KeyPress(4 + w)
					g.KeyRelease(4 + w)
				case 4:
					g.Status()
					g.BoardResponding()
				}
			}
		}(w)
	}
	for i := 0; i < 5; i++ {
		fg.SetState("suspended")
		g.nudge()
		time.Sleep(2 * time.Millisecond)
		fg.SetState("configured")
		g.nudge()
	}
	wg.Wait()
	g.Shutdown()
}

func TestGadgetFailedLiftIsRetried(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	touch := fg.Nodes["touch"]
	if err := g.Touch([]hid.TouchContact{{ID: 0, Tip: true, X: 100, Y: 100}, {ID: 1, Tip: true, X: 200, Y: 200}}); err != nil {
		t.Fatal(err)
	}
	fg.Host.setFail(touch, errHostNotReading)
	if err := g.Touch([]hid.TouchContact{{ID: 0, Tip: false, X: 100, Y: 100}, {ID: 1, Tip: false, X: 200, Y: 200}}); err == nil {
		t.Fatal("lift reported success while refused")
	}
	fg.Host.setFail(touch, nil)
	g.Refresh()
	if r := fg.Host.Last(touch); r[1] != 0 || r[7] != 0 {
		t.Errorf("fingers still down after the retried lift: % x", r)
	}
}

func TestGadgetFailedTouchDownNeverLands(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	touch := fg.Nodes["touch"]
	fg.Host.setFail(touch, errHostNotReading)
	if err := g.Touch([]hid.TouchContact{{ID: 0, Tip: true, X: 1, Y: 1}}); err == nil {
		t.Fatal("touch-down reported success while refused")
	}
	fg.Host.setFail(touch, nil)
	g.Refresh()
	for _, r := range fg.Host.Got(touch) {
		if r[1] != 0 {
			t.Errorf("a refused touch-down was delivered later: % x", r)
		}
	}
}

func TestGadgetFailedKeyReleaseIsRetried(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	kbd := fg.Nodes["keyboard"]
	g.KeyPress(0xE0)
	g.KeyPress(0x06)
	fg.Host.setFail(kbd, errHostNotReading)
	if err := g.KeyRelease(0x06); err == nil {
		t.Fatal("release reported success while refused")
	}
	fg.Host.setFail(kbd, nil)
	g.Refresh()
	if r := fg.Host.Last(kbd); !bytes.Equal(r, []byte{0x01, 0, 0, 0, 0, 0, 0, 0}) {
		t.Errorf("after the retried release: % x, want ctrl alone", r)
	}
}

// A phone that sleeps and wakes has not re-enumerated: what it holds, it
// still holds, and a release owed to it must still arrive.
func TestGadgetResumeKeepsOwedRelease(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	kbd := fg.Nodes["keyboard"]
	g.KeyPress(0xE1)
	fg.SetState("suspended")
	g.Refresh()
	fg.Host.setFail(kbd, errHostNotReading)
	if err := g.KeyRelease(0xE1); err == nil {
		t.Fatal("release succeeded on a suspended bus")
	}
	g.Refresh() // still suspended: nothing resent yet
	fg.Host.setFail(kbd, nil)
	fg.SetState("configured")
	g.Refresh()
	if r := fg.Host.Last(kbd); r[0] != 0 {
		t.Errorf("after resume the phone was left with % x", r)
	}
	if g.anyDirty() {
		t.Error("owed release still pending after resume")
	}
}

// The gadget's Ethernet function losing carrier means the phone enumerated
// us again, even if every poll saw "configured": held state is forgotten.
func TestGadgetCarrierDropMeansReenumerated(t *testing.T) {
	fg := newFakeGadget(t)
	fg.write(filepath.Join(fg.paths.function("ecm.phone"), "ifname"), "phone0\n")
	counter := filepath.Join(fg.paths.sys, "class/net/phone0/carrier_down_count")
	fg.write(counter, "3\n")
	fg.SetState("configured")
	g := newGadgetHID(fg.paths, fg.Host.open)
	g.Refresh()
	g.KeyPress(0xE1)
	fg.SetState("suspended") // a replug seen only as suspended -> configured
	g.Refresh()
	fg.write(counter, "4\n")
	fg.SetState("configured")
	g.Refresh()
	fg.Host.reset()
	g.KeyPress(0x04)
	if r := fg.Host.Last(fg.Nodes["keyboard"]); r[0] != 0 {
		t.Errorf("shift from before the replug rode along: % x", r)
	}
}

// A write that finds no host is proof of a new enumeration to come.
func TestGadgetNotConfiguredWriteMeansReenumerated(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	kbd := fg.Nodes["keyboard"]
	g.KeyPress(0xE1)
	fg.Host.setFail(kbd, errUSBNotConfigured)
	g.KeyPress(0x05) // the phone is mid-replug
	fg.Host.setFail(kbd, nil)
	g.Refresh() // still "configured" by the time we look
	fg.Host.reset()
	g.KeyPress(0x04)
	if r := fg.Host.Last(kbd); r[0] != 0 {
		t.Errorf("stale shift after a missed replug: % x", r)
	}
}

func TestGadgetScrollZeroKeepsOwedRelease(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	mouse := fg.Nodes["mouse"]
	g.MousePress(1)
	fg.Host.setFail(mouse, errHostNotReading)
	g.MouseRelease(1)
	fg.Host.setFail(mouse, nil)
	if err := g.MouseScroll(0); err != nil {
		t.Fatal(err)
	}
	if !g.anyDirty() {
		t.Fatal("scrolling by zero cleared a release still owed")
	}
	g.Refresh()
	if r := fg.Host.Last(mouse); r[0] != 0 {
		t.Errorf("button left down: % x", r)
	}
	fg.Host.reset()
	g.MouseScroll(1 << 40) // bounded, not billions of reports
	if n := len(fg.Host.Got(mouse)); n != 100 {
		t.Errorf("huge scroll sent %d reports, want 100", n)
	}
}

func TestGadgetCleanSlateRetried(t *testing.T) {
	fg := newFakeGadget(t)
	fg.SetState("configured")
	fg.Host.setFail(fg.Nodes["touch"], errHostNotReading)
	g := newGadgetHID(fg.paths, fg.Host.open)
	g.Refresh() // the clean-slate lift cannot be sent
	fg.Host.setFail(fg.Nodes["touch"], nil)
	g.Refresh()
	if got := fg.Host.Got(fg.Nodes["touch"]); len(got) != 1 || got[0][1] != 0 {
		t.Errorf("clean-slate lift not retried: % x", got)
	}
}

func TestGadgetNothingSentAfterShutdown(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	g.Shutdown()
	fg.Host.reset()
	if err := g.KeyPress(4); err == nil {
		t.Error("a key press was accepted after shutdown")
	}
	if n := len(fg.Host.Got(fg.Nodes["keyboard"])); n != 0 {
		t.Errorf("%d reports sent after shutdown", n)
	}
}

func TestGadgetPartialSendSaysSo(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	calls := 0
	g.mouse.mu.Lock()
	g.mouse.dev = &scriptedDev{fn: func(r []byte) error {
		calls++
		if calls == 2 {
			return errHostNotReading
		}
		return fg.Host.devWrite(fg.Nodes["mouse"], r)
	}}
	g.mouse.mu.Unlock()
	err := g.MouseClick(1)
	if err == nil || !strings.Contains(err.Error(), "1 of 2 reports sent") || !errors.Is(err, errHostNotReading) {
		t.Errorf("partial click error: %v", err)
	}
}

// A USB reset replugs what the gadget's configuration holds, and nothing it
// doesn't: no speaker when the phone's audio stays on HDMI, no network
// when there is none.
func TestGadgetUSBDevices(t *testing.T) {
	for _, tc := range []struct {
		name    string
		links   []string
		cChmask string
		want    []string
	}{
		{"everything", []string{"ecm.phone", "hid.keyboard", "hid.mouse", "hid.touch", "uac2.audio"}, "3",
			[]string{"keyboard", "mouse", "touch", "microphone", "speaker", "network"}},
		{"no speaker, no network", []string{"hid.keyboard", "hid.mouse", "hid.touch", "uac2.audio"}, "0",
			[]string{"keyboard", "mouse", "touch", "microphone"}},
		{"input only", []string{"hid.keyboard", "hid.mouse", "hid.touch"}, "3",
			[]string{"keyboard", "mouse", "touch"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := gadgetPaths{sys: filepath.Join(t.TempDir(), "sys")}
			for _, l := range tc.links {
				if err := os.MkdirAll(filepath.Join(p.gadget(), "configs", "c.1", l), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			audio := p.function("uac2.audio")
			os.MkdirAll(audio, 0o755)
			os.WriteFile(filepath.Join(audio, "p_chmask"), []byte("1\n"), 0o644)
			os.WriteFile(filepath.Join(audio, "c_chmask"), []byte(tc.cChmask+"\n"), 0o644)
			g := &GadgetHID{paths: p}
			if got := g.USBDevices(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestGadgetReattachesAPhoneThatGaveUp(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	g.softGap = 0
	now := time.Unix(1_000_000, 0)
	g.now = func() time.Time { return now }
	path := fg.paths.udcAttr(FakeUDC, "soft_connect")
	tried := func() bool {
		b, _ := os.ReadFile(path)
		fg.write(path, "")
		return string(b) == "connect"
	}
	at := func(d time.Duration) bool {
		now = time.Unix(1_000_000, 0).Add(d)
		g.Refresh()
		return tried()
	}

	fg.SetState("not attached")
	for _, step := range []struct {
		at   time.Duration
		want bool
	}{
		{0, false},
		{2 * time.Second, false},
		{3 * time.Second, true}, // first try after 3 s off USB
		{32 * time.Second, false},
		{33 * time.Second, true}, // then 30 s later
		{92 * time.Second, false},
		{93 * time.Second, true}, // then a minute
		{392 * time.Second, false},
		{393 * time.Second, true}, // then every 5 minutes
		{693 * time.Second, true},
	} {
		if got := at(step.at); got != step.want {
			t.Fatalf("at %s: re-enumerated %v, want %v", step.at, got, step.want)
		}
	}

	fg.SetState("configured")
	if at(694*time.Second) || g.reattaches != 0 || !g.offSince.IsZero() {
		t.Fatalf("after the phone came back: tries %d, offSince %v", g.reattaches, g.offSince)
	}
	// A fresh drop starts the schedule again from 3 s.
	fg.SetState("not attached")
	if at(800*time.Second) || at(802*time.Second) || !at(803*time.Second) {
		t.Error("a second drop did not restart the schedule at 3 s")
	}
}

func TestGadgetLeavesASuspendedPhoneAlone(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	g.softGap = 0
	now := time.Unix(1_000_000, 0)
	g.now = func() time.Time { return now }
	path := fg.paths.udcAttr(FakeUDC, "soft_connect")
	fg.SetState("suspended")
	for i := 0; i <= 3600; i += 10 {
		now = time.Unix(1_000_000, 0).Add(time.Duration(i) * time.Second)
		g.Refresh()
	}
	if b, _ := os.ReadFile(path); len(b) != 0 {
		t.Errorf("re-enumerated a suspended phone: soft_connect %q", b)
	}
}

func TestGadgetReplugsWhenThePhoneSkipsAudio(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	g.softGap = 0
	t0 := time.Unix(1_000_000, 0)
	now := t0
	g.now = func() time.Time { return now }
	var audio time.Time // when the phone last touched the audio
	g.SetAudioCheck(func() time.Time { return audio })
	path := fg.paths.udcAttr(FakeUDC, "soft_connect")
	replugged := func() bool {
		b, _ := os.ReadFile(path)
		fg.write(path, "")
		return string(b) == "connect"
	}
	at := func(d time.Duration) bool {
		now = t0.Add(d)
		g.Refresh()
		return replugged()
	}
	reconnect := func(d time.Duration) {
		fg.SetState("not attached")
		at(d)
		fg.SetState("configured")
		at(d + time.Second)
	}

	// The phone comes back and checks its audio 3 s later: nothing to do.
	reconnect(0)
	audio = t0.Add(4 * time.Second)
	for _, d := range []time.Duration{4, 8, 12, 20} {
		if at(d * time.Second) {
			t.Fatalf("replugged at %ds although the phone set up audio", d)
		}
	}

	// It comes back (seen at 101 s, so enumerated from 100 s) without
	// checking: one replug 10 s on, not before.
	reconnect(100 * time.Second)
	if at(109 * time.Second) {
		t.Fatal("replugged before the 10 s wait was up")
	}
	if !at(112 * time.Second) {
		t.Fatal("no replug for a phone that skipped its audio setup")
	}

	// Skips again straight after: no second replug within 2 minutes.
	reconnect(115 * time.Second)
	if at(130*time.Second) || at(140*time.Second) {
		t.Fatal("replugged again within 2 minutes")
	}

	// A drop before the wait is up ends the wait; the next enumeration
	// starts a new one.
	reconnect(400 * time.Second)
	fg.SetState("not attached")
	at(405 * time.Second)
	if !g.audioWait.IsZero() {
		t.Fatal("still waiting for audio from a phone that is off USB")
	}
}

func TestGadgetNoAudioCheckWithoutSetAudioCheck(t *testing.T) {
	g, fg := NewTestGadgetHID(t, true)
	g.softGap = 0
	t0 := time.Unix(1_000_000, 0)
	now := t0
	g.now = func() time.Time { return now }
	path := fg.paths.udcAttr(FakeUDC, "soft_connect")
	fg.SetState("not attached")
	g.Refresh()
	fg.SetState("configured")
	now = t0.Add(time.Second)
	g.Refresh()
	now = t0.Add(time.Minute)
	g.Refresh()
	if b, _ := os.ReadFile(path); len(b) != 0 {
		t.Errorf("replugged with no audio check set: %q", b)
	}
}
