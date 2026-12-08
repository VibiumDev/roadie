package remote

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"fiatjaf.com/nostr"

	"github.com/VibiumDev/roadie/internal/platform"
	"github.com/VibiumDev/station"
	"github.com/VibiumDev/station/enroll"
	"github.com/VibiumDev/station/rig"
)

// Roadie as a rig: enrolled with a Vibium Station, it keeps a tunnel to
// the station and serves the endpoints the station may reach behind the
// rig library's gate. The files live next to the local token:
// rig.key (the rig's key), rig.json (the policy: stations and what each
// may do) and rig-state.json (the hold state).

func RigPath(name string) (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "roadie", name), nil
}

// rigAllowlist is what a station may reach on this Roadie, by scope, with
// how many connections one hold may keep open on each. Everything else is
// refused through the tunnel. The admin endpoints need the admin scope,
// which the rig policy grants or not (`roadie enroll --admin`). The video
// and USB resets need only input: whoever drives the device may unstick it.
// The shell-like pages and the local login never appear here.
// The MJPEG stream is capped for relayed viewers (--relay-fps).
var rigAllowlist = rig.Allowlist{
	{Path: "/api/webrtc/signal", Scope: station.ScopeView, FirstMessage: true},
	{Method: http.MethodGet, Path: "/health", Scope: station.ScopeView},
	{Method: http.MethodGet, Path: "/viewer/extras.js", Scope: station.ScopeView},
	{Method: http.MethodGet, Path: "/stream", Scope: station.ScopeView, Max: 2}, // two: a page reloading while its old stream closes
	{Method: http.MethodGet, Path: "/snapshot", Scope: station.ScopeView},
	{Path: "/api/hid/ws", Scope: station.ScopeInput, Max: 2},
	{Path: "/audio", Scope: station.ScopeView, Max: 1},
	{Path: "/api/mic", Scope: station.ScopeInput, Max: 1},
	{Path: "/session", Scope: station.ScopeBidi, Max: 2}, // two: one closing while the next opens
	{Method: http.MethodGet, Path: "/api/hid/status", Scope: station.ScopeView},
	{Path: "/api/hid/", Scope: station.ScopeInput},
	{Path: "/api/settings", Scope: station.ScopeAdmin},
	{Path: "/api/crop", Scope: station.ScopeAdmin},
	{Path: "/api/rotate", Scope: station.ScopeInput},        // turning the screen is a controller's move
	{Path: "/api/capture/reset", Scope: station.ScopeInput}, // unsticking the device is a controller's move
	{Path: "/api/usb/reset", Scope: station.ScopeInput},
	{Path: "/api/relay/reset", Scope: station.ScopeAdmin},
}

// defaultDeviceName names the device in its station address when
// --device-name says nothing.
const DefaultDeviceName = "phone"

// checkDeviceName accepts a name that can live in a station address and a
// URL: a lowercase word of up to 32 letters, digits, _ or -, starting
// with a letter.
func CheckDeviceName(name string) error {
	if name == "" || len(name) > 32 {
		return fmt.Errorf("--device-name %q: a word of 1 to 32 characters", name)
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z':
		case i > 0 && (r >= '0' && r <= '9' || r == '_' || r == '-'):
		default:
			return fmt.Errorf("--device-name %q: lowercase letters, digits, _ or -, starting with a letter", name)
		}
	}
	return nil
}

// deviceOffer describes the target as a device for the station: its name
// in the station's address (--device-name), its kind, what this Roadie
// can do with it, the pointer mode viewers should start in (--input, else
// the platform's), and the toolbar buttons the shared viewer should show,
// as the keyboard shortcuts the target takes.
func DeviceOffer(name string, plat platform.Platform, hasHID, hasAudio bool, input string, label, model, osVersion string) enroll.Offer {
	if name == "" {
		name = DefaultDeviceName
	}
	o := enroll.Offer{Name: name, Kind: "phone", Caps: []string{station.CapVideo, station.CapBidi, station.CapMJPEG}, Input: input, Extras: "/viewer/extras.js",
		Label: strings.TrimSpace(label), Model: strings.TrimSpace(model), OSVersion: strings.TrimSpace(osVersion)}
	switch plat {
	case platform.PlatformIOS, platform.PlatformAndroid, platform.PlatformMac, platform.PlatformWindows, platform.PlatformLinux:
		o.Platform = string(plat)
	}
	if hasAudio {
		o.Caps = append(o.Caps, station.CapAudio)
	}
	if hasHID {
		o.Caps = append(o.Caps, station.CapHID)
	}
	switch plat {
	case platform.PlatformIOS:
		o.Shortcuts = []station.Shortcut{{Label: "Home", Keys: "GUI+h"}, {Label: "Lock", Keys: "Ctrl+GUI+q"}, {Label: "Wake", Keys: "Shift"}}
	case platform.PlatformAndroid:
		o.Shortcuts = []station.Shortcut{{Label: "Home", Keys: "GUI+h"}, {Label: "Back", Keys: "Escape"}, {Label: "Recents", Keys: "Alt+Tab"},
			{Label: "Vol +", Keys: "128"}, {Label: "Vol -", Keys: "129"}, {Label: "Power", Keys: "102"}}
	default:
		o.Name, o.Kind = "computer", "computer"
	}
	return o
}

// rigRunner is the running rig, for /health and shutdown.
type RigRunner struct {
	Rig    *rig.Rig
	cancel context.CancelFunc
	done   chan struct{}
}

// startRig connects to the stations in the policy, if any. handler is the
// server's mux without the local login, which the gate replaces.
func StartRig(handler http.Handler, offer enroll.Offer, onEnd func(deviceID, holdID string)) (*RigRunner, error) {
	policyPath, err := RigPath("rig.json")
	if err != nil {
		return nil, err
	}
	policy, err := rig.LoadPolicy(policyPath)
	if err != nil {
		return nil, err
	}
	if len(policy.Stations) == 0 {
		return nil, nil
	}
	keyPath, _ := RigPath("rig.key")
	key, _, err := rig.LoadOrCreateKey(keyPath)
	if err != nil {
		return nil, err
	}
	statePath, _ := RigPath("rig-state.json")
	r := &rig.Rig{Key: key, Policy: policy, Devices: []enroll.Offer{offer}, Handler: handler, Allow: rigAllowlist,
		StatePath: statePath, Logf: log.Printf,
		Gate: &rig.Gate{Policy: policy, Key: key.Public(), StatePath: statePath, OnEnd: onEnd, Logf: log.Printf}}
	ctx, cancel := context.WithCancel(context.Background())
	rr := &RigRunner{Rig: r, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(rr.done)
		r.Run(ctx)
	}()
	var names []string
	for _, e := range policy.Stations {
		names = append(names, e.Name)
	}
	fmt.Printf("📡 Station: rig %s, connecting to %s\n", rig.Npub(key.Public()), strings.Join(names, ", "))
	return rr, nil
}

// status is the station block of /health.
func (rr *RigRunner) Status() map[string]any {
	online := rr.Rig.Online()
	if online == nil {
		online = []string{}
	}
	var stations []map[string]any
	for _, e := range rr.Rig.Policy.Stations {
		up := false
		for _, n := range online {
			if n == e.Name {
				up = true
			}
		}
		st := map[string]any{"name": e.Name, "url": e.URL, "rig": e.RigID, "online": up, "record": e.Record}
		for _, d := range rr.Rig.Devices {
			if hold, held := rr.Rig.Gate.Current(station.DeviceID(e.RigID, d.Name)); held {
				st["hold"] = hold
			}
		}
		stations = append(stations, st)
	}
	return map[string]any{"npub": rig.Npub(rr.Rig.Key.Public()), "stations": stations}
}

// current says who holds one of this rig's devices now, and through
// which station, for the hold recorder.
func (rr *RigRunner) Current() (*rig.StationEntry, string, string, nostr.SecretKey, bool) {
	for _, e := range rr.Rig.Policy.Stations {
		for _, d := range rr.Rig.Devices {
			id := station.DeviceID(e.RigID, d.Name)
			if hold, held := rr.Rig.Gate.Current(id); held {
				return e, id, hold, rr.Rig.Key, true
			}
		}
	}
	return nil, "", "", nostr.SecretKey{}, false
}

func (rr *RigRunner) Shutdown() {
	rr.cancel()
	select {
	case <-rr.done:
	case <-time.After(3 * time.Second):
	}
}

// enrollCommand is `roadie enroll [URL] --code CODE`: it joins a station
// and writes the policy entry; the running service picks it up on its
// next start.
func EnrollCommand(args []string) int {
	fs := flag.NewFlagSet("roadie enroll", flag.ContinueOnError)
	code := fs.String("code", "", "the one-time code from the station (required)")
	name := fs.String("name", "", "this rig's name (default: the host name)")
	platformFlag := fs.String("platform", "", "the target's platform, as for the server: ios, android, mac, windows, linux")
	deviceName := fs.String("device-name", DefaultDeviceName, "the device's name in its station address, as for the server")
	model := fs.String("model", "", "the device's model name, as for the server")
	osVersion := fs.String("os-version", "", "the version of what the device runs, as for the server")
	admin := fs.Bool("admin", false, "accept admin grants from this station (settings, resets)")
	record := fs.Bool("record", false, "record every hold from this station (a screenshot after each burst of input) and upload it to the station's Record Store")
	fs.Usage = func() {
		fmt.Println("usage: roadie enroll [https://station[:port]] --code ABCD-1234-7F3A [--name NAME] [--platform P] [--device-name N] [--model M] [--os-version V] [--admin] [--record]\n" +
			"Without a URL the station is found on this network over mDNS.")
		fs.PrintDefaults()
	}
	var url string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		url, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := CheckDeviceName(*deviceName); err != nil {
		fmt.Fprintln(os.Stderr, "roadie enroll:", err)
		return 2
	}
	if url == "" && fs.NArg() > 0 {
		url = fs.Arg(0)
	}
	if *code == "" {
		fmt.Fprintln(os.Stderr, "roadie enroll: --code is required (the station's Settings page or `station enroll` makes one)")
		return 2
	}
	if *name == "" {
		*name, _ = os.Hostname()
	}
	plat, err := platform.ParsePlatform(*platformFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	keyPath, err := RigPath("rig.key")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	key, created, err := rig.LoadOrCreateKey(keyPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if created {
		fmt.Printf("New rig key: %s\n", rig.Npub(key.Public()))
	}
	policyPath, _ := RigPath("rig.json")
	policy, err := rig.LoadPolicy(policyPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if url == "" {
		fmt.Println("Looking for a station on this network...")
	}
	entry, err := rig.Enroll(context.Background(), rig.EnrollOptions{
		URL: url, Code: *code, Name: *name, Key: key, Admin: *admin,
		Devices: []enroll.Offer{DeviceOffer(*deviceName, plat, true, true, plat.DefaultInputMode(), "", *model, *osVersion)},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "roadie enroll:", err)
		return 1
	}
	entry.Record = *record
	policy.Set(entry)
	if err := policy.Save(policyPath); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	scopes, _ := json.Marshal(entry.Scopes)
	fmt.Printf("Enrolled with %s at %s as %s.\n", entry.Name, entry.URL, entry.RigID)
	fmt.Printf("Policy written to %s: scopes %s, admin %v, record %v, sessions up to %s. Edit it to change what the station may do.\n", policyPath, scopes, entry.Admin, entry.Record, entry.MaxSession)
	fmt.Println("Restart roadie to connect.")
	return 0
}
