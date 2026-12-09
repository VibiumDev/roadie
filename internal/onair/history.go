// Package onair keeps Roadie's event history and reports the rig's health
// to its stations for their On air page.
package onair

import (
	"bufio"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// historyMax is the size at which the history file is rotated: the old one
// is kept as events.jsonl.1, so about twice this is kept in all.
const historyMax = 5 << 20

// An Event is one line of the history.
type Event struct {
	T      time.Time `json:"t"`
	Kind   string    `json:"kind"`
	Detail string    `json:"detail,omitempty"`
}

// History appends events to a JSON-lines file that survives restarts and
// reboots, and counts today's by kind. Query it with jq, for example
//
//	jq -r 'select(.kind=="usb_drop") | .t' ~/.local/state/roadie/events.jsonl
type History struct {
	path string
	now  func() time.Time

	mu     sync.Mutex
	day    string
	today  map[string]int
	recent map[string][]time.Time // each kind's events in the last hour, oldest first
	issue  Event                  // the latest event that is a problem (issues)
}

// issues are the event kinds that are a problem with the device, in the
// words the On air page shows.
var issues = map[string]string{
	"usb_drop":         "dropped off USB",
	"usb_audio_replug": "came back without audio",
	"video_lost":       "lost video",
}

// OpenHistory opens (or starts) the history at path and counts the events
// already there from today.
func OpenHistory(path string) *History {
	h := &History{path: path, now: time.Now, today: map[string]int{}, recent: map[string][]time.Time{}}
	h.day = h.now().Format(time.DateOnly)
	f, err := os.Open(path)
	if err != nil {
		return h
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		if e.T.Local().Format(time.DateOnly) == h.day {
			h.today[e.Kind]++
		}
		if h.now().Sub(e.T) < time.Hour {
			h.recent[e.Kind] = append(h.recent[e.Kind], e.T)
		}
		if _, ok := issues[e.Kind]; ok && !e.T.Before(h.issue.T) {
			h.issue = e
		}
	}
	return h
}

// DefaultHistoryPath is $XDG_STATE_HOME/roadie/events.jsonl, else
// ~/.local/state/roadie/events.jsonl.
func DefaultHistoryPath() string {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "roadie", "events.jsonl")
}

// Add records an event now.
func (h *History) Add(kind, detail string) {
	if h == nil {
		return
	}
	e := Event{T: h.now().Truncate(time.Millisecond), Kind: kind, Detail: detail}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rollDay(e.T)
	h.today[kind]++
	h.recent[kind] = append(h.recent[kind], e.T)
	if _, ok := issues[kind]; ok {
		h.issue = e
	}
	if h.path == "" {
		return
	}
	line, _ := json.Marshal(e)
	if err := os.MkdirAll(filepath.Dir(h.path), 0o755); err != nil {
		log.Printf("event history: %v", err)
		return
	}
	if fi, err := os.Stat(h.path); err == nil && fi.Size() > historyMax {
		os.Rename(h.path, h.path+".1")
	}
	f, err := os.OpenFile(h.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		log.Printf("event history: %v", err)
		return
	}
	f.Write(append(line, '\n'))
	f.Close()
}

// LastIssue is the most recent problem on record, in a few words, and
// when; empty when there is none.
func (h *History) LastIssue() (string, time.Time) {
	if h == nil {
		return "", time.Time{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.issue.Kind == "" {
		return "", time.Time{}
	}
	what := issues[h.issue.Kind]
	if h.issue.Kind == "video_lost" && h.issue.Detail == "disconnected" {
		what = "video capture disconnected"
	}
	return what, h.issue.T
}

// Today says how many events of a kind happened today, local time.
func (h *History) Today(kind string) int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rollDay(h.now())
	return h.today[kind]
}

// LastHour says how many events of a kind happened in the last hour.
func (h *History) LastHour(kind string) int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	ts := h.recent[kind]
	cut := h.now().Add(-time.Hour)
	i := 0
	for i < len(ts) && !ts[i].After(cut) {
		i++
	}
	h.recent[kind] = ts[i:]
	return len(ts) - i
}

func (h *History) rollDay(t time.Time) {
	if d := t.Format(time.DateOnly); d != h.day {
		h.day, h.today = d, map[string]int{}
	}
}
