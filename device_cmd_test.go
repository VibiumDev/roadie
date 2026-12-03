package main

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSplitArgs(t *testing.T) {
	for in, want := range map[string][]string{
		`--port 8080 --label 'Galaxy S21 #3'`:     {"--port", "8080", "--label", "Galaxy S21 #3"},
		`--label "Samsung Galaxy S21" --fps 10`:   {"--label", "Samsung Galaxy S21", "--fps", "10"},
		`  --a   b  `:                             {"--a", "b"},
		`--model ''`:                              {"--model", ""},
		`--hid-backend=linux-gadget --auth token`: {"--hid-backend=linux-gadget", "--auth", "token"},
	} {
		got, err := splitArgs(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("splitArgs(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := splitArgs(`--label 'open`); err == nil {
		t.Error("an unmatched quote was accepted")
	}
}

func TestWithFlagsReplacesEveryEarlierValue(t *testing.T) {
	args := []string{"--port", "8080", "--label", "Old", "--device-name=old_1", "--fps", "10", "--label", "Older"}
	got := withFlags(args, [][2]string{{"--label", "Galaxy S21 #3"}, {"--device-name", "galaxy_s21_3"}})
	want := []string{"--port", "8080", "--fps", "10", "--label", "Galaxy S21 #3", "--device-name", "galaxy_s21_3"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// runDevice runs `roadie device` on a copy of an arguments file, without
// restarting anything, and returns its exit code, output and the file after.
func runDevice(t *testing.T, file string, args ...string) (int, string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "roadie")
	if err := os.WriteFile(path, []byte(file), 0o644); err != nil {
		t.Fatal(err)
	}
	r, w, _ := os.Pipe()
	stdout := os.Stdout
	os.Stdout = w
	code := deviceCommand(append([]string{"--file", path, "--no-restart"}, args...))
	w.Close()
	os.Stdout = stdout
	out, _ := io.ReadAll(r)
	after, _ := os.ReadFile(path)
	return code, string(out), string(after)
}

const sample = "# Arguments for roadie.service. Edit, then: sudo systemctl restart roadie\n" +
	`ROADIE_ARGS="--hid-backend linux-gadget --platform android --port 8080 --auth token --label \"Samsung Galaxy S21\" --device-name iphone_1 --fps 10"` + "\n"

func TestDeviceSetsTheFlagsAndKeepsTheRest(t *testing.T) {
	code, _, after := runDevice(t, sample, "--label", "Galaxy S21 #3", "--device-name", "galaxy_s21_3", "--model", "Galaxy S21")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	want := "# Arguments for roadie.service. Edit, then: sudo systemctl restart roadie\n" +
		`ROADIE_ARGS="--hid-backend linux-gadget --platform android --port 8080 --auth token --fps 10 --label 'Galaxy S21 #3' --model 'Galaxy S21' --device-name galaxy_s21_3"` + "\n"
	if after != want {
		t.Fatalf("file:\n%s\nwant:\n%s", after, want)
	}
}

func TestDeviceShowsTheDetails(t *testing.T) {
	code, out, after := runDevice(t, sample)
	if code != 0 || after != sample {
		t.Fatalf("exit %d, file changed: %v", code, after != sample)
	}
	for _, line := range []string{"label        Samsung Galaxy S21", "model        (not set)", "device-name  iphone_1", "platform     android"} {
		if !strings.Contains(out, line) {
			t.Errorf("output lacks %q:\n%s", line, out)
		}
	}
}

func TestDeviceRefusesBadValues(t *testing.T) {
	for _, args := range [][]string{
		{"--device-name", "Galaxy_3"},
		{"--device-name", "3galaxy"},
		{"--label", "AT&T"},
		{"--label", "it's"},
		{"--label", ""},
		{"--platform", "palm"},
		{"--label", "Galaxy", "S21"}, // a value with spaces, unquoted
	} {
		code, _, after := runDevice(t, sample, args...)
		if code == 0 || after != sample {
			t.Errorf("%q: exit %d, file changed: %v", args, code, after != sample)
		}
	}
}
