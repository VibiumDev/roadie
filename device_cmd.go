package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/VibiumDev/roadie/internal/platform"
	"github.com/VibiumDev/roadie/internal/remote"
)

// The device flags `roadie device` shows and sets, in the order it shows them.
var deviceFlags = []struct{ name, usage string }{
	{"label", `the device's name for people on a station, such as "Galaxy S21 #3"`},
	{"model", `the device's model, such as "Galaxy S21", shown on a station and told to agents`},
	{"device-name", "the device's station address, rig/NAME: lowercase letters, digits, _ or -, starting with a letter"},
	{"os-version", `the version the device runs, such as "15"`},
	{"platform", "the device's OS: android, ios, mac, windows or linux"},
}

// deviceCommand: `roadie device` shows the device's details from the
// service's arguments; with flags it sets them there and restarts Roadie,
// which tells its stations the new details as it reconnects.
func deviceCommand(args []string) int {
	fs := flag.NewFlagSet("roadie device", flag.ContinueOnError)
	values := map[string]*string{}
	for _, f := range deviceFlags {
		values[f.name] = fs.String(f.name, "", f.usage)
	}
	file := fs.String("file", "/etc/default/roadie", "the service's arguments file")
	noRestart := fs.Bool("no-restart", false, "change the file only; the new details apply when Roadie next starts")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: roadie device                      show the device's details\n"+
			"       sudo roadie device --label TEXT ...   set them and restart Roadie")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "roadie device: unexpected %q; values with spaces go in quotes\n", fs.Arg(0))
		return 2
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	var set [][2]string // in deviceFlags' order, whatever order they were typed in
	for _, f := range deviceFlags {
		if given[f.name] {
			set = append(set, [2]string{"--" + f.name, *values[f.name]})
		}
	}
	raw, err := os.ReadFile(*file)
	if err != nil {
		fmt.Fprintf(os.Stderr, "roadie device: %v\n", err)
		return 1
	}
	lines := strings.Split(string(raw), "\n")
	at := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "ROADIE_ARGS=") {
			at = i
		}
	}
	if at < 0 {
		fmt.Fprintf(os.Stderr, "roadie device: no ROADIE_ARGS line in %s\n", *file)
		return 1
	}
	current, err := splitArgs(envValue(strings.TrimPrefix(lines[at], "ROADIE_ARGS=")))
	if err != nil {
		fmt.Fprintf(os.Stderr, "roadie device: %s: %v\n", *file, err)
		return 1
	}

	if len(set) == 0 {
		for _, f := range deviceFlags {
			v, ok := flagValue(current, "--"+f.name)
			switch {
			case ok:
			case f.name == "device-name":
				v = remote.DefaultDeviceName + "  (default)"
			default:
				v = "(not set)"
			}
			fmt.Printf("%-12s %s\n", f.name, v)
		}
		return 0
	}

	for _, kv := range set {
		if err := checkDeviceValue(kv[0], kv[1]); err != nil {
			fmt.Fprintf(os.Stderr, "roadie device: %v\n", err)
			return 2
		}
	}
	lines[at] = `ROADIE_ARGS="` + joinArgs(withFlags(current, set)) + `"`
	if err := writeKeepingMode(*file, []byte(strings.Join(lines, "\n"))); err != nil {
		fmt.Fprintf(os.Stderr, "roadie device: %v\n", err)
		if os.IsPermission(err) {
			fmt.Fprintln(os.Stderr, "run it with sudo: sudo roadie device ...")
		}
		return 1
	}
	fmt.Printf("✅ %s: %s\n", *file, lines[at])
	if *noRestart {
		fmt.Println("Roadie uses the new details when it next starts: sudo systemctl restart roadie")
		return 0
	}
	if out, err := exec.Command("systemctl", "restart", "roadie.service").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "roadie device: restarting roadie: %v %s\n", err, strings.TrimSpace(string(out)))
		return 1
	}
	fmt.Println("✅ Roadie restarted; its stations get the new details as it reconnects")
	return 0
}

// checkDeviceValue refuses a value Roadie would refuse, or one that cannot
// sit in ROADIE_ARGS="..." in single quotes and pass through the sed that
// machine-setup and roadie-mode rewrite the line with.
func checkDeviceValue(flag, v string) error {
	switch flag {
	case "--device-name":
		return remote.CheckDeviceName(v)
	case "--platform":
		_, err := platform.ParsePlatform(v)
		return err
	}
	if v == "" {
		return fmt.Errorf("%s needs a value", flag)
	}
	if strings.ContainsAny(v, "'\"\\|&\n") {
		return fmt.Errorf("%s cannot contain quotes, \\, | or &", flag)
	}
	return nil
}

// envValue undoes an environment file's quoting of one value: "a \"b\""
// is a "b".
func envValue(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
		return strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(s)
	}
	return s
}

// splitArgs splits a value as systemd splits $ROADIE_ARGS: at spaces,
// keeping what is in single or double quotes together.
func splitArgs(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	in, quote := false, byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0 && c == quote:
			quote = 0
		case quote == '"' && c == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
		case quote != 0:
			cur.WriteByte(c)
		case c == '\'' || c == '"':
			quote, in = c, true
		case c == ' ' || c == '\t':
			if in {
				out = append(out, cur.String())
				cur.Reset()
				in = false
			}
		case c == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
			in = true
		default:
			cur.WriteByte(c)
			in = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unmatched %c in ROADIE_ARGS", quote)
	}
	if in {
		out = append(out, cur.String())
	}
	return out, nil
}

var bare = regexp.MustCompile(`^[A-Za-z0-9_.,:/+=@%-]+$`)

// joinArgs writes arguments back, a value with spaces in single quotes.
func joinArgs(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		if bare.MatchString(a) {
			q[i] = a
		} else {
			q[i] = "'" + a + "'"
		}
	}
	return strings.Join(q, " ")
}

// flagValue finds --name's value, written "--name v" or "--name=v".
func flagValue(args []string, name string) (string, bool) {
	v, found := "", false
	for i := 0; i < len(args); i++ {
		if args[i] == name && i+1 < len(args) {
			v, found = args[i+1], true
			i++
		} else if strings.HasPrefix(args[i], name+"=") {
			v, found = strings.TrimPrefix(args[i], name+"="), true
		}
	}
	return v, found
}

// withFlags drops every earlier value of the flags in set and appends the
// new ones, keeping the other arguments as they were.
func withFlags(args []string, set [][2]string) []string {
	drop := map[string]bool{}
	for _, kv := range set {
		drop[kv[0]] = true
	}
	var out []string
	for i := 0; i < len(args); i++ {
		name, _, hasEq := strings.Cut(args[i], "=")
		if drop[name] {
			if !hasEq {
				i++
			}
			continue
		}
		out = append(out, args[i])
	}
	for _, kv := range set {
		out = append(out, kv[0], kv[1])
	}
	return out
}

// writeKeepingMode replaces path with data through a temporary file in the
// same directory, keeping path's permissions.
func writeKeepingMode(path string, data []byte) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".roadie-device-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), info.Mode().Perm()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
