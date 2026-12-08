package gadget

import (
	"context"
	"errors"
	"fmt"
	"github.com/VibiumDev/roadie/internal/devices"
	"github.com/VibiumDev/roadie/internal/hid"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The linux-gadget HID backend: Roadie's input commands written as HID
// reports straight to the /dev/hidgN nodes of the "roadie" configfs gadget,
// which gadget/roadie-gadget creates at boot. Roadie never creates, binds or
// removes the gadget itself, so restarting it never re-enumerates the phone.
// It does drop and restore the pull-up (soft_connect) when asked, and on its
// own when a phone has been off USB too long (see watchAttach).

const GadgetName = "roadie"

const (
	// How long a command waits for the phone to collect the report ahead of
	// its own. f_hid holds one report per device; at USB high speed the
	// phone polls every millisecond, so waiting this long means it is not
	// polling at all.
	hidWriteTimeout = 200 * time.Millisecond
	// The monitor's resend of a state that did not land: short, because it
	// runs again soon.
	hidRetryTimeout = 20 * time.Millisecond
	// Shutdown's release of anything still held.
	hidReleaseTimeout = 100 * time.Millisecond

	gadgetPollInterval  = time.Second
	gadgetDirtyInterval = 100 * time.Millisecond
	gadgetShutdownWait  = 2 * time.Second
	softConnectGap      = time.Second
)

// reattachWaits is how long the phone may stay off USB before Roadie
// re-enumerates the gadget, then between tries. A phone that drops USB
// (an eSIM install, a reboot) can retry for a few seconds and then give up
// for good, leaving touch and keyboard dead until someone resets the gadget.
// Re-enumerating with nothing attached is harmless, so tries go on, slowly.
var reattachWaits = []time.Duration{3 * time.Second, 30 * time.Second, time.Minute, 5 * time.Minute}

// reattachLogEvery: once tries are reattachWaits' last apart, log one in
// this many (hourly) rather than every one.
const reattachLogEvery = 12

// After a fresh enumeration an Android phone checks the gadget's audio
// within about 3 s. A phone that resets its USB link on its own sometimes
// sets up only the input devices on the way back, and then never uses the
// Pi's microphone or speaker until a real unplug. audioSetupWait is how long
// Roadie waits for that check before replugging; audioReplugEvery keeps it
// from replugging over and over a phone that never checks.
const (
	audioSetupWait   = 10 * time.Second
	audioReplugEvery = 2 * time.Minute
)

var (
	// ESHUTDOWN from f_hid: no host has selected our configuration.
	errUSBNotConfigured = errors.New("no phone has enumerated the USB gadget (is it plugged in?)")
	// EAGAIN past the timeout: the host has stopped collecting reports.
	errHostNotReading = errors.New("the phone is not collecting input reports (USB suspended or asleep?)")
)

// reportDevice is one open /dev/hidgN.
type reportDevice interface {
	// WriteReport queues one report, waiting up to timeout for the previous
	// one to be collected.
	WriteReport(report []byte, timeout time.Duration) error
	// Stale reports that the node this was opened from has gone or been
	// replaced, as it is when the gadget is rebuilt.
	Stale() bool
	Close() error
}

// gadgetPaths finds the gadget in sysfs and configfs. Tests point sys and
// dev at a temporary tree.
type gadgetPaths struct {
	sys string // normally /sys
	dev string // normally /dev
}

func DefaultGadgetPaths() gadgetPaths { return gadgetPaths{sys: "/sys", dev: "/dev"} }

func (p gadgetPaths) gadget() string {
	return filepath.Join(p.sys, "kernel/config/usb_gadget", GadgetName)
}

func (p gadgetPaths) function(fn string) string {
	return filepath.Join(p.gadget(), "functions", fn)
}

func (p gadgetPaths) udcAttr(udc, attr string) string {
	return filepath.Join(p.sys, "class/udc", udc, attr)
}

// boundUDC is the controller the gadget is bound to; empty if it exists but
// is unbound.
func (p gadgetPaths) boundUDC() (string, error) {
	return devices.ReadTrim(filepath.Join(p.gadget(), "UDC"))
}

// carrierDowns reads how many times the gadget's Ethernet function has lost
// carrier. It drops on every disconnect and host reset, never on a suspend,
// so it counts enumerations. False when the gadget has no network function.
func (p gadgetPaths) carrierDowns() (int, bool) {
	for _, fn := range []string{"ecm.phone", "ncm.phone", "rndis.phone"} {
		name, err := devices.ReadTrim(filepath.Join(p.function(fn), "ifname"))
		if err != nil || name == "" || strings.Contains(name, "%") {
			continue
		}
		v, err := devices.ReadTrim(filepath.Join(p.sys, "class/net", name, "carrier_down_count"))
		if err != nil {
			return 0, false
		}
		n, err := strconv.Atoi(v)
		return n, err == nil
	}
	return 0, false
}

// hidgNode resolves a HID function to its device node through the
// function's major:minor -- never by assuming /dev/hidg0 is the keyboard.
func (p gadgetPaths) hidgNode(fn string) (string, error) {
	devnum, err := devices.ReadTrim(filepath.Join(p.function(fn), "dev"))
	if err != nil {
		return "", err
	}
	uevent, err := os.ReadFile(filepath.Join(p.sys, "dev/char", devnum, "uevent"))
	if err != nil {
		return "", fmt.Errorf("%s (%s) has no device yet: %w", fn, devnum, err)
	}
	for _, line := range strings.Split(string(uevent), "\n") {
		if name, ok := strings.CutPrefix(line, "DEVNAME="); ok {
			return filepath.Join(p.dev, name), nil
		}
	}
	return "", fmt.Errorf("%s (%s): no DEVNAME in uevent", fn, devnum)
}

// hidFunction is one HID function of the gadget and its open device node.
// mu guards everything here and the matching input state on GadgetHID.
type hidFunction struct {
	name      string // keyboard, mouse, touch
	reportLen int

	mu      sync.Mutex
	present bool   // the gadget has this function
	problem string // why it cannot be used, if it cannot
	dev     reportDevice
	path    string
	// dirty means the phone has not been sent the current state: the last
	// call failed part-way. The monitor resends state until it lands, so a
	// press is never left standing after its release failed.
	dirty bool
	state []byte // the report for the current state
	// closed is set by Shutdown once it has let go: nothing is sent after.
	closed bool
}

func (f *hidFunction) configfsName() string { return "hid." + f.name }

// GadgetHID is the linux-gadget HIDBackend.
type GadgetHID struct {
	paths gadgetPaths
	open  func(path string) (reportDevice, error)

	kbd, mouse, touch *hidFunction
	kstate            hid.KeyboardState  // guarded by kbd.mu
	mstate            hid.MouseState     // guarded by mouse.mu
	tstate            []hid.TouchContact // guarded by touch.mu

	micMu sync.Mutex
	mic   micSink // the gadget microphone; nil if it has none

	status   atomic.Value // HIDStatus
	usbState atomic.Value // string: the UDC's state, "configured" when attached
	udc      atomic.Value // string
	serial   atomic.Value // string

	logMu   sync.Mutex
	lastLog map[string]string

	// Monitor-only. observed: the UDC state has been read at least once.
	// cleanPending: roadie started while a phone may already have been
	// attached, so whatever a previous roadie left held must be released.
	observed     bool
	cleanPending bool
	carrierDowns int // last carrier_down_count of the gadget's netdev; -1 unknown

	// Monitor-only: the phone off USB (see watchAttach). offSince is zero
	// while it is attached or merely suspended.
	offSince   time.Time
	lastTry    time.Time
	reattaches int

	// Monitor-only: the audio check (see checkAudio). audioWait is when a
	// fresh enumeration started the wait; zero when not waiting.
	audioSeen       func() time.Time // when the phone last touched the audio; nil: no check
	audioWait       time.Time
	lastAudioReplug time.Time
	audioReplugged  bool

	now     func() time.Time
	softGap time.Duration // between dropping and restoring the pull-up

	// OnEvent hears what happens on the link, for the event history and
	// the station's On air page: "usb_drop" (the phone left USB or reset
	// it on its own), "usb_reconnect_auto", "usb_audio_replug" and
	// "usb_reset_manual". Set it before Run; it must not block.
	OnEvent  func(kind string)
	ownReset atomic.Int64 // unix nanoseconds of Roadie's last re-enumeration
	audio    atomic.Value // string: AudioStatus

	// reenumerated: evidence the phone has enumerated us afresh since we
	// last saw it configured -- the Ethernet function lost carrier, or a
	// write found no host. A replug can complete between two polls and
	// look like configured -> configured, or like a resume; this tells.
	reenumerated atomic.Bool

	started atomic.Bool

	wake   chan struct{}
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

// micSink takes the browser's 16 kHz mono PCM for the gadget microphone.
type micSink interface {
	Write(pcm []byte) error
}

// NewGadgetHID returns the backend for the "roadie" gadget. Call Run.
func NewGadgetHID() *GadgetHID {
	return newGadgetHID(DefaultGadgetPaths(), openHIDGadget)
}

func newGadgetHID(paths gadgetPaths, open func(string) (reportDevice, error)) *GadgetHID {
	ctx, cancel := context.WithCancel(context.Background())
	g := &GadgetHID{
		paths:   paths,
		open:    open,
		kbd:     &hidFunction{name: "keyboard", reportLen: hid.KeyboardReportLen},
		mouse:   &hidFunction{name: "mouse", reportLen: hid.MouseReportLen},
		touch:   &hidFunction{name: "touch", reportLen: hid.TouchReportLen},
		lastLog: map[string]string{},
		wake:    make(chan struct{}, 1),

		cleanPending: true,
		carrierDowns: -1,
		now:          time.Now,
		softGap:      softConnectGap,
		ctx:          ctx,
		cancel:       cancel,
		done:         make(chan struct{}),
	}
	g.status.Store(hid.HIDDisconnected)
	g.audio.Store("")
	g.usbState.Store("")
	g.udc.Store("")
	g.serial.Store("")
	return g
}

// SetAudioCheck has Roadie replug the gadget when a phone comes back from a
// reconnect without setting up its audio. seen says when the phone last
// opened, closed or checked the gadget's audio (GadgetAudio.PhoneAudioAt).
// For Android, which always checks a USB audio device it sets up. Call it
// before Run.
func (g *GadgetHID) SetAudioCheck(seen func() time.Time) { g.audioSeen = seen }

// AudioStatus says whether the phone set up the gadget's audio after it
// last enumerated: "ok", "pending" (waiting for it), "missing" (it didn't),
// or "" when Roadie doesn't check (SetAudioCheck) or hasn't seen an
// enumeration since it started.
func (g *GadgetHID) AudioStatus() string { s, _ := g.audio.Load().(string); return s }

func (g *GadgetHID) event(kind string) {
	if g.OnEvent != nil {
		g.OnEvent(kind)
	}
}

// ownDoing says whether a change of state follows Roadie's own
// re-enumeration, rather than the phone's doing.
func (g *GadgetHID) ownDoing() bool {
	t := g.ownReset.Load()
	return t != 0 && g.now().Sub(time.Unix(0, t)) < 5*time.Second
}

// SetMic connects the gadget microphone that SendAudio feeds.
func (g *GadgetHID) SetMic(m micSink) {
	g.micMu.Lock()
	g.mic = m
	g.micMu.Unlock()
}

func (g *GadgetHID) functions() []*hidFunction { return []*hidFunction{g.kbd, g.mouse, g.touch} }

// logChange logs msg under key unless it is what was last logged there, so a
// condition that persists is reported once rather than every second.
func (g *GadgetHID) logChange(key, msg string) {
	g.logMu.Lock()
	defer g.logMu.Unlock()
	if g.lastLog[key] == msg {
		return
	}
	g.lastLog[key] = msg
	if msg != "" {
		log.Print(msg)
	}
}

func (g *GadgetHID) nudge() {
	select {
	case g.wake <- struct{}{}:
	default:
	}
}

// ---- monitor ---------------------------------------------------------------

// Run watches the gadget until Shutdown: opens device nodes as they appear,
// follows the phone attaching and detaching, and resends any state that did
// not land.
func (g *GadgetHID) Run() {
	g.started.Store(true)
	defer close(g.done)
	for {
		g.Refresh()
		interval := gadgetPollInterval
		if g.anyDirty() {
			interval = gadgetDirtyInterval
		}
		select {
		case <-g.ctx.Done():
			return
		case <-g.wake:
		case <-time.After(interval):
		}
	}
}

func (g *GadgetHID) anyDirty() bool {
	for _, f := range g.functions() {
		f.mu.Lock()
		d := f.dirty && f.dev != nil
		f.mu.Unlock()
		if d {
			return true
		}
	}
	return false
}

func (g *GadgetHID) Refresh() {
	if _, err := os.Stat(g.paths.gadget()); err != nil {
		g.logChange("gadget", fmt.Sprintf("USB gadget %q is not configured: start it with "+
			"'sudo systemctl start roadie-gadget' (see 'roadie-gadget status')", GadgetName))
		for _, f := range g.functions() {
			f.mu.Lock()
			f.present = false
			f.closeLocked()
			f.mu.Unlock()
		}
		g.udc.Store("")
		g.setUSBState("")
		g.status.Store(hid.HIDDisconnected)
		return
	}
	udc, _ := g.paths.boundUDC()
	g.udc.Store(udc)
	if s, err := devices.ReadTrim(filepath.Join(g.paths.gadget(), "strings/0x409/serialnumber")); err == nil {
		g.serial.Store(s)
	}
	if udc == "" {
		g.logChange("gadget", fmt.Sprintf("USB gadget %q exists but is not bound to a controller "+
			"(sudo roadie-gadget up)", GadgetName))
	} else {
		g.logChange("gadget", fmt.Sprintf("USB gadget %q is bound to %s", GadgetName, udc))
	}

	state := "unbound"
	if udc != "" {
		state, _ = devices.ReadTrim(g.paths.udcAttr(udc, "state"))
	}

	open, want := 0, 0
	for _, f := range g.functions() {
		if g.syncFunction(f) {
			want++
			f.mu.Lock()
			if f.dev != nil {
				open++
			}
			f.mu.Unlock()
		}
	}
	switch {
	case want > 0 && open == want:
		g.status.Store(hid.HIDConnected)
	case want == 0:
		g.logChange("functions", fmt.Sprintf("USB gadget %q has no HID functions", GadgetName))
		g.status.Store(hid.HIDDisconnected)
	default:
		g.status.Store(hid.HIDConnecting)
	}

	if n, ok := g.paths.carrierDowns(); ok {
		if g.carrierDowns >= 0 && n != g.carrierDowns {
			g.reenumerated.Store(true)
		}
		g.carrierDowns = n
	}

	g.setUSBState(state)
	g.watchAttach(udc, state)
	g.checkAudio(udc, state)
	if state == "configured" {
		if g.cleanPending && open == want {
			// Whatever was held when the last roadie stopped -- killed in
			// the middle of a drag, say -- is still held on the phone. What
			// cannot be sent now is left dirty, and retried below.
			g.releaseAll(hidRetryTimeout, true)
			g.cleanPending = false
		}
		g.retryDirty()
	}
}

// setUSBState follows the phone attaching and detaching. A phone that has
// just enumerated starts with nothing pressed, so neither do we -- and there
// is nothing a previous roadie could have left held on it.
func (g *GadgetHID) setUSBState(state string) {
	first := !g.observed
	g.observed = true
	prev, _ := g.usbState.Swap(state).(string)
	fresh := state == "configured" && g.reenumerated.Load()
	if prev == state && !first && !fresh {
		return
	}
	switch {
	case state == "configured" && first:
		g.reenumerated.Store(false)
		log.Printf("USB gadget: phone is attached")
	case state == "configured" && prev == "suspended" && !fresh:
		// A resume, not a new enumeration: the phone still holds whatever
		// it held, and a release that could not be sent while it slept is
		// still owed to it.
		log.Printf("USB gadget: phone resumed")
	case state == "configured":
		g.reenumerated.Store(false)
		log.Printf("USB gadget: phone attached (enumerated)")
		if prev == "configured" && !g.ownDoing() {
			g.event("usb_drop") // reset and back between two looks
		}
		if g.audioSeen != nil {
			g.audio.Store("pending")
		}
		g.resetInputState()
		g.cleanPending = false
		if g.audioSeen != nil {
			// The enumeration happened up to a poll ago.
			g.audioWait = g.now().Add(-gadgetPollInterval)
		}
	case first:
		log.Printf("USB gadget: no phone attached yet (state: %s)", orGone(state))
	case state == "suspended":
		log.Printf("USB gadget: phone suspended the bus (asleep?)")
	case prev == "configured":
		log.Printf("USB gadget: phone no longer attached (state: %s)", orGone(state))
		if !g.ownDoing() {
			g.event("usb_drop")
		}
	}
}

func orGone(state string) string {
	if state == "" {
		return "gadget gone"
	}
	return state
}

// syncFunction brings one function's device up to date with the gadget and
// reports whether the gadget has it.
func (g *GadgetHID) syncFunction(f *hidFunction) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := "fn:" + f.name
	dir := g.paths.function(f.configfsName())
	if _, err := os.Stat(dir); err != nil {
		f.present = false
		f.closeLocked()
		g.logChange(key, fmt.Sprintf("USB gadget has no %s function", f.name))
		return false
	}
	f.present = true

	// The descriptor and roadie's encoder must agree on the report size, or
	// every report would be garbled input on the phone.
	lenStr, err := devices.ReadTrim(filepath.Join(dir, "report_length"))
	n, _ := strconv.Atoi(lenStr)
	if err != nil || n != f.reportLen {
		f.problem = fmt.Sprintf("%s: gadget report_length is %q but roadie sends %d-byte "+
			"reports; gadget/hid/%s.desc and roadie are out of step", f.name, lenStr, f.reportLen, f.name)
		f.closeLocked()
		g.logChange(key, "USB gadget "+f.problem)
		return true
	}

	if f.dev != nil && f.dev.Stale() {
		g.logChange(key, fmt.Sprintf("USB gadget %s node %s was replaced; reopening", f.name, f.path))
		f.closeLocked()
	}
	if f.dev != nil {
		return true
	}
	path, err := g.paths.hidgNode(f.configfsName())
	if err == nil {
		var dev reportDevice
		if dev, err = g.open(path); err == nil {
			f.dev, f.path, f.problem = dev, path, ""
			g.logChange(key, fmt.Sprintf("USB gadget %s -> %s", f.name, path))
			return true
		}
		if errors.Is(err, os.ErrPermission) {
			err = fmt.Errorf("%w (roadie's user needs to be in the roadie group; see gadget/install)", err)
		}
	}
	f.problem = fmt.Sprintf("%s: %v", f.name, err)
	g.logChange(key, "USB gadget cannot open "+f.problem)
	return true
}

func (f *hidFunction) closeLocked() {
	if f.dev != nil {
		f.dev.Close()
		f.dev = nil
	}
}

// resetInputState forgets everything held: what the phone sees after it
// enumerates us again.
func (g *GadgetHID) resetInputState() {
	g.kbd.mu.Lock()
	g.kstate = hid.KeyboardState{}
	g.kbd.dirty, g.kbd.state = false, nil
	g.kbd.mu.Unlock()
	g.mouse.mu.Lock()
	g.mstate = hid.MouseState{}
	g.mouse.dirty, g.mouse.state = false, nil
	g.mouse.mu.Unlock()
	g.touch.mu.Lock()
	g.tstate = nil
	g.touch.dirty, g.touch.state = false, nil
	g.touch.mu.Unlock()
}

func (g *GadgetHID) retryDirty() {
	for _, f := range g.functions() {
		f.mu.Lock()
		if f.dirty && f.dev != nil && f.state != nil {
			if err := g.writeLocked(f, f.state, hidRetryTimeout); err == nil {
				f.dirty = false
				g.logChange("dirty:"+f.name, "")
				log.Printf("USB gadget %s: state delivered after an earlier failure", f.name)
			}
		}
		f.mu.Unlock()
	}
}

// ---- writing ---------------------------------------------------------------

// writeLocked sends one report. Errors from the node itself (as opposed to
// the phone not reading) close it for the monitor to reopen.
func (g *GadgetHID) writeLocked(f *hidFunction, report []byte, timeout time.Duration) error {
	if f.closed {
		return errors.New("roadie is shutting down")
	}
	if !f.present {
		return fmt.Errorf("the USB gadget has no %s (check /etc/roadie/gadget.conf)", f.name)
	}
	if f.dev == nil {
		if f.problem != "" {
			return errors.New(f.problem)
		}
		return fmt.Errorf("%s device is not open yet", f.name)
	}
	if g.USBState() == "suspended" {
		// Nothing can be queued until the phone wakes; don't hold callers.
		timeout = min(timeout, hidRetryTimeout)
	}
	err := f.dev.WriteReport(report, timeout)
	if errors.Is(err, errUSBNotConfigured) {
		g.reenumerated.Store(true)
	}
	if err == nil || errors.Is(err, errUSBNotConfigured) || errors.Is(err, errHostNotReading) {
		return err
	}
	f.closeLocked()
	g.status.Store(hid.HIDConnecting)
	g.nudge()
	return fmt.Errorf("%s: %w", f.path, err)
}

// sendLocked delivers reports in order. If one fails, the device is marked
// dirty with safe, the state the monitor then makes the phone match until
// it lands. Callers pass as safe only what was held both before and after
// the call: a failed press is never delivered later (its caller was told it
// failed and will not release it), and a failed release still is.
func (g *GadgetHID) sendLocked(f *hidFunction, reports [][]byte, safe []byte) error {
	if len(reports) == 0 {
		return nil // nothing sent: whatever is owed is still owed
	}
	for i, r := range reports {
		if err := g.writeLocked(f, r, hidWriteTimeout); err != nil {
			// Owed: anything already sent, or a state still owed from
			// before. A first report refused for want of a host owes
			// nothing -- a phone that enumerates later starts clean.
			if f.dirty || i > 0 || !errors.Is(err, errUSBNotConfigured) {
				f.dirty, f.state = true, safe
				g.nudge()
			}
			if i > 0 {
				return fmt.Errorf("%d of %d reports sent, then: %w", i, len(reports), err)
			}
			return err
		}
	}
	f.dirty = false
	if len(reports) > 0 {
		f.state = reports[len(reports)-1]
	}
	return nil
}

func anyTip(contacts []hid.TouchContact) bool {
	for _, c := range contacts {
		if c.Tip {
			return true
		}
	}
	return false
}

func touchesAnd(a, b []hid.TouchContact) []hid.TouchContact {
	var out []hid.TouchContact
	for _, c := range a {
		for _, d := range b {
			if c.ID == d.ID && c.Tip && d.Tip {
				out = append(out, c)
			}
		}
	}
	return out
}

// ---- HIDBackend ------------------------------------------------------------

func (g *GadgetHID) Backend() string { return hid.BackendLinuxGadget }

func (g *GadgetHID) Status() hid.HIDStatus { return g.status.Load().(hid.HIDStatus) }

// BoardResponding is true when a phone has enumerated the gadget. False
// means nothing is attached, or the phone has suspended the bus.
func (g *GadgetHID) BoardResponding() bool { return g.USBState() == "configured" }

// USBState is the controller's state: "configured" once a phone has
// enumerated us, "not attached", "suspended", and so on.
func (g *GadgetHID) USBState() string { s, _ := g.usbState.Load().(string); return s }

// Port is the USB device controller the gadget is bound to.
func (g *GadgetHID) Port() string { s, _ := g.udc.Load().(string); return s }

// Serial is the gadget's USB serial number, which the phone sees.
func (g *GadgetHID) Serial() string { s, _ := g.serial.Load().(string); return s }

func (g *GadgetHID) KeyPress(keycode int) error {
	return g.keyboardChange(func(k *hid.KeyboardState) error { return k.Press(keycode) })
}

// absent: the gadget has no such function. Releasing on it is then a no-op
// rather than an error, so /api/hid/release works on a gadget without, say,
// a touchscreen.
func (g *GadgetHID) absent(f *hidFunction) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.present
}

func (g *GadgetHID) KeyRelease(keycode int) error {
	if g.absent(g.kbd) {
		return nil
	}
	return g.keyboardChange(func(k *hid.KeyboardState) error { k.Release(keycode); return nil })
}

func (g *GadgetHID) keyboardChange(change func(*hid.KeyboardState) error) error {
	f := g.kbd
	f.mu.Lock()
	defer f.mu.Unlock()
	next := g.kstate
	if err := change(&next); err != nil {
		return err
	}
	safe := g.kstate.And(next)
	if err := g.sendLocked(f, [][]byte{next.Report()}, safe.Report()); err != nil {
		g.kstate = safe
		return err
	}
	g.kstate = next
	return nil
}

// Type types text with a US layout, character by character, as the HID
// board does. Every character ends with all keys up, so a failure part-way
// leaves nothing held.
func (g *GadgetHID) Type(text string) error {
	f := g.kbd
	f.mu.Lock()
	defer f.mu.Unlock()
	reports, err := hid.TypeReports(g.kstate, text)
	if err != nil {
		return err
	}
	if len(reports) == 0 {
		return nil
	}
	err = g.sendLocked(f, reports, hid.KeyboardState{}.Report())
	g.kstate = hid.KeyboardState{}
	return err
}

func (g *GadgetHID) MouseMove(x, y int) error {
	f := g.mouse
	f.mu.Lock()
	defer f.mu.Unlock()
	reports, next := g.mstate.MoveReports(x, y)
	if err := g.sendLocked(f, reports, g.mstate.Report()); err != nil {
		return err
	}
	g.mstate = next
	return nil
}

// mouseChange sends the reports for a button change; final is the state
// after them.
func (g *GadgetHID) mouseChange(reports [][]byte, final hid.MouseState) error {
	safe := g.mstate
	safe.Buttons &= final.Buttons
	if err := g.sendLocked(g.mouse, reports, safe.Report()); err != nil {
		g.mstate = safe
		return err
	}
	g.mstate = final
	return nil
}

func (g *GadgetHID) MousePress(buttons int) error {
	g.mouse.mu.Lock()
	defer g.mouse.mu.Unlock()
	next := g.mstate
	next.Buttons |= byte(buttons)
	return g.mouseChange([][]byte{next.Report()}, next)
}

func (g *GadgetHID) MouseRelease(buttons int) error {
	if g.absent(g.mouse) {
		return nil
	}
	g.mouse.mu.Lock()
	defer g.mouse.mu.Unlock()
	next := g.mstate
	next.Buttons &^= byte(buttons)
	return g.mouseChange([][]byte{next.Report()}, next)
}

// MouseClick presses and releases, as two reports. If the release fails the
// monitor still delivers it: the button is never left down.
func (g *GadgetHID) MouseClick(buttons int) error {
	g.mouse.mu.Lock()
	defer g.mouse.mu.Unlock()
	down := g.mstate
	down.Buttons |= byte(buttons)
	up := down
	up.Buttons &^= byte(buttons)
	return g.mouseChange([][]byte{down.Report(), up.Report()}, up)
}

// maxScroll bounds one scroll call (100 reports of 127).
const maxScroll = 100 * 127

func (g *GadgetHID) MouseScroll(amount int) error {
	f := g.mouse
	f.mu.Lock()
	defer f.mu.Unlock()
	amount = max(min(amount, maxScroll), -maxScroll)
	return g.sendLocked(f, g.mstate.ScrollReports(amount), g.mstate.Report())
}

func (g *GadgetHID) Touch(contacts []hid.TouchContact) error {
	f := g.touch
	if g.absent(f) && !anyTip(contacts) {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	report, err := hid.TouchReport(contacts)
	if err != nil {
		return err
	}
	safe := touchesAnd(g.tstate, contacts)
	safeReport, _ := hid.TouchReport(safe)
	if err := g.sendLocked(f, [][]byte{report}, safeReport); err != nil {
		g.tstate = safe
		return err
	}
	g.tstate = nil
	for _, c := range contacts {
		if c.Tip {
			g.tstate = append(g.tstate, c)
		}
	}
	return nil
}

// SendAudio feeds the gadget microphone.
func (g *GadgetHID) SendAudio(pcm []byte) error {
	g.micMu.Lock()
	m := g.mic
	g.micMu.Unlock()
	if m == nil {
		return errors.New("the USB gadget has no microphone (AUDIO_MIC in /etc/roadie/gadget.conf)")
	}
	return m.Write(pcm)
}

// releaseAll lets go of every key, button and finger. force sends neutral
// reports even where roadie believes nothing is held, which is the only way
// to clear what a previous, killed roadie left held. The mouse is only
// touched when a button may be down: its report also moves the pointer.
// A report that cannot be sent is left owed, for the monitor to retry.
func (g *GadgetHID) releaseAll(timeout time.Duration, force bool) {
	for _, f := range g.functions() {
		f.mu.Lock()
		g.releaseLocked(f, timeout, force)
		f.mu.Unlock()
	}
}

func (g *GadgetHID) releaseLocked(f *hidFunction, timeout time.Duration, force bool) {
	if f.dev == nil {
		return
	}
	var report []byte
	switch f {
	case g.kbd:
		if !force && !g.kstate.Held() {
			return
		}
		g.kstate = hid.KeyboardState{}
		report = g.kstate.Report()
	case g.touch:
		if !force && len(g.tstate) == 0 {
			return
		}
		g.tstate = nil
		report, _ = hid.TouchReport(nil)
	case g.mouse:
		if !force && g.mstate.Buttons == 0 {
			return
		}
		g.mstate.Buttons = 0
		report = g.mstate.Report()
	}
	if g.writeLocked(f, report, timeout) == nil {
		f.dirty = false
	} else {
		f.dirty, f.state = true, report
	}
}

// ResetHID makes the phone see the whole gadget unplugged and plugged back
// in, by dropping and restoring the controller's pull-up. Device nodes, the
// sound card and the network interface all survive. It runs when asked
// (POST /api/usb/reset); watchAttach does the same on its own.
func (g *GadgetHID) ResetHID() error {
	udc := g.Port()
	if udc == "" {
		return errors.New("the USB gadget is not bound to a controller (sudo roadie-gadget up)")
	}
	return g.reenumerate(udc, "requested", true, "usb_reset_manual")
}

func (g *GadgetHID) reenumerate(udc, why string, logIt bool, kind string) error {
	g.ownReset.Store(g.now().UnixNano())
	g.event(kind)
	path := g.paths.udcAttr(udc, "soft_connect")
	if err := os.WriteFile(path, []byte("disconnect"), 0); err != nil {
		return fmt.Errorf("re-enumerate: %w (roadie's user needs the roadie group, "+
			"or run: sudo roadie-gadget reset)", err)
	}
	if logIt {
		log.Printf("USB gadget: re-enumerating on %s (%s)", udc, why)
	}
	time.Sleep(g.softGap)
	if err := os.WriteFile(path, []byte("connect"), 0); err != nil {
		return fmt.Errorf("reconnect after re-enumerate: %w", err)
	}
	g.resetInputState()
	g.nudge()
	return nil
}

// checkAudio replugs the gadget once when a phone that has just enumerated
// doesn't check its audio within audioSetupWait: it came back with input but
// without the Pi's microphone and speaker. A clean unplug and replug makes it
// set everything up again.
func (g *GadgetHID) checkAudio(udc, state string) {
	if g.audioWait.IsZero() {
		return
	}
	if state != "configured" {
		g.audioWait = time.Time{} // gone again: the next enumeration starts over
		return
	}
	now := g.now()
	if seen := g.audioSeen(); !seen.Before(g.audioWait) {
		g.audio.Store("ok")
		if g.audioReplugged {
			log.Printf("USB gadget: phone set up audio after the replug")
			g.audioReplugged = false
		}
		g.audioWait = time.Time{}
		return
	}
	if now.Sub(g.audioWait) < audioSetupWait {
		return
	}
	g.audioWait = time.Time{}
	g.audio.Store("missing")
	if !g.lastAudioReplug.IsZero() && now.Sub(g.lastAudioReplug) < audioReplugEvery {
		log.Printf("USB gadget: phone set up input but not audio again; not replugging again until %s (USB reset does it now)",
			g.lastAudioReplug.Add(audioReplugEvery).Format("15:04:05"))
		g.audioReplugged = false
		return
	}
	g.lastAudioReplug = now
	g.audioReplugged = true
	if err := g.reenumerate(udc, fmt.Sprintf("phone set up input but not audio within %s", audioSetupWait), true, "usb_audio_replug"); err != nil {
		log.Printf("USB gadget: replug for audio failed: %v", err)
	}
}

// watchAttach re-enumerates the gadget when the phone has been off USB for
// reattachWaits[0], and again after each later wait, until it attaches.
// Suspended is not off: the phone is asleep and still holds us.
func (g *GadgetHID) watchAttach(udc, state string) {
	if udc == "" || state == "configured" || state == "suspended" {
		if state == "configured" && g.reattaches > 0 {
			log.Printf("USB gadget: phone back after %d automatic re-enumeration(s), %s off USB",
				g.reattaches, g.now().Sub(g.offSince).Round(time.Second))
		}
		g.offSince, g.lastTry, g.reattaches = time.Time{}, time.Time{}, 0
		return
	}
	now := g.now()
	if g.offSince.IsZero() {
		g.offSince = now
		return
	}
	since := g.offSince
	if !g.lastTry.IsZero() {
		since = g.lastTry
	}
	if now.Sub(since) < reattachWaits[min(g.reattaches, len(reattachWaits)-1)] {
		return
	}
	g.reattaches++
	g.lastTry = now
	n := g.reattaches
	logIt := n <= len(reattachWaits) || n%reattachLogEvery == 0
	why := fmt.Sprintf("phone off USB for %s, state %q; automatic try %d",
		now.Sub(g.offSince).Round(time.Second), state, n)
	if n == len(reattachWaits) {
		why += fmt.Sprintf("; retrying every %s, logged hourly", reattachWaits[len(reattachWaits)-1])
	}
	if err := g.reenumerate(udc, why, logIt, "usb_reconnect_auto"); err != nil {
		g.logChange("reattach", "USB gadget: automatic re-enumerate failed: "+err.Error())
		return
	}
	g.logChange("reattach", "")
}

// USBDevices names what the gadget presents to the phone, as a reset
// replugs them, from the functions in its configuration: a gadget set up
// without audio or network doesn't claim them.
func (g *GadgetHID) USBDevices() []string {
	entries, err := os.ReadDir(filepath.Join(g.paths.gadget(), "configs", "c.1"))
	if err != nil {
		return nil
	}
	has := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		switch kind, _, _ := strings.Cut(name, "."); kind {
		case "hid":
			has[strings.TrimPrefix(name, "hid.")] = true
		case "uac1", "uac2":
			on := func(attr string) bool {
				b, err := os.ReadFile(filepath.Join(g.paths.function(name), attr))
				v := strings.TrimSpace(string(b))
				return err == nil && v != "" && v != "0"
			}
			has["microphone"] = has["microphone"] || on("p_chmask")
			has["speaker"] = has["speaker"] || on("c_chmask")
		case "ecm", "ncm", "rndis":
			has["network"] = true
		}
	}
	var out []string
	for _, d := range []string{"keyboard", "mouse", "touch", "microphone", "speaker", "network"} {
		if has[d] {
			out = append(out, d)
		}
	}
	return out
}

// ResetRelay restarts roadie's side of the link: closes and reopens every
// device node, forgetting held state. The phone sees nothing.
func (g *GadgetHID) ResetRelay() error {
	for _, f := range g.functions() {
		f.mu.Lock()
		f.closeLocked()
		f.mu.Unlock()
	}
	g.resetInputState()
	g.status.Store(hid.HIDConnecting)
	g.nudge()
	return nil
}

// Shutdown releases everything held and closes the device nodes. The gadget
// stays as it is: the phone keeps its keyboard, network and audio while
// roadie restarts.
func (g *GadgetHID) Shutdown() {
	g.cancel()
	if g.started.Load() {
		select {
		case <-g.done:
		case <-time.After(gadgetShutdownWait):
		}
	}
	// Release and close under one lock, then refuse anything else: a
	// command racing the exit must not press what was just released.
	for _, f := range g.functions() {
		f.mu.Lock()
		g.releaseLocked(f, hidReleaseTimeout, false)
		f.closeLocked()
		f.closed = true
		f.mu.Unlock()
	}
}

// describeGadget summarizes the gadget for --list-devices: where it is
// bound, whether a phone is attached, and which node each function has.
// Empty if there is no gadget.
func DescribeGadget(p gadgetPaths) string {
	if _, err := os.Stat(p.gadget()); err != nil {
		return ""
	}
	udc, _ := p.boundUDC()
	state := "unbound"
	if udc != "" {
		state, _ = devices.ReadTrim(p.udcAttr(udc, "state"))
	}
	lines := []string{fmt.Sprintf("  - %s on %s (%s)", GadgetName, orDash(udc), state)}
	for _, fn := range []string{"keyboard", "mouse", "touch"} {
		if _, err := os.Stat(p.function("hid." + fn)); err != nil {
			continue
		}
		node, err := p.hidgNode("hid." + fn)
		if err != nil {
			node = "no node"
		}
		lines = append(lines, fmt.Sprintf("    %-9s %s", fn, node))
	}
	if cfg, err := ReadGadgetAudioConfig(p); err == nil {
		lines = append(lines, fmt.Sprintf("    %-9s %s: microphone %d ch, speaker %d ch",
			"audio", cfg.CardID, cfg.MicChannels, cfg.SpkChannels))
	}
	return strings.Join(lines, "\n")
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
