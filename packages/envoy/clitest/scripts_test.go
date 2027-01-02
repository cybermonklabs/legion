package clitest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rogpeppe/go-internal/testscript"
)

func TestFakeServerScripts(t *testing.T) {
	Scripts(t, os.Args[0], testscript.Params{
		Dir:  filepath.Join("testdata", "fake"),
		Cmds: map[string]func(*testscript.TestScript, bool, []string){"fetch": fetch},
	})
}

// Each check of the fake fails when what it checks is false, and fake-refuse refuses.
func TestFakeChecksFail(t *testing.T) {
	const start = "fake-start socket AGENT_SOCKET unix\nfake-route socket POST /send sent.json\nfetch socket POST /send one.json\nfetch socket POST /send two.json\n"
	const files = "-- sent.json --\n[{\"body_file\": \"answer.json\"}]\n-- answer.json --\n{}\n-- one.json --\n{\"key\":\"k-1\",\"m\":\"x\"}\n-- two.json --\n{\"key\":\"k-2\",\"m\":\"x\"}\n"
	for _, tc := range []struct{ name, check string }{
		{"count", "fake-count socket POST /send 3"},
		{"contacts", "fake-contacts socket 3 9"},
		{"field regex", "fake-field socket POST /send /key 1 '^k-2$'"},
		{"field absent", "fake-field socket POST /send /none 1 '.'"},
		{"same", "fake-field socket POST /send /key same"},
		{"distinct", "fake-field socket POST /send /m distinct"},
		{"contact gaps", "fake-contact-gaps socket 60000 70000"},
		{"contact gaps of the first two", "fake-contact-gaps socket 60000 70000 2"},
		{"fewer contacts than the first", "fake-contact-gaps socket 0 70000 5"},
		{"request gaps", "fake-request-gaps socket POST /send 60000 70000"},
		{"one instant", "fake-request-gaps socket POST /other 0 70000"},
		{"present", "! fake-field socket POST /send /key 1"},
		{"no request", "! fake-field socket POST /send /none 3"},
		{"refused", "fake-refuse socket 1\nfetch socket POST /send one.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "check.txtar"), []byte(start+tc.check+"\n"+files), 0o600); err != nil {
				t.Fatal(err)
			}
			params, err := ScriptParams(os.Args[0], testscript.Params{Dir: dir, WorkdirRoot: t.TempDir(), Cmds: map[string]func(*testscript.TestScript, bool, []string){"fetch": fetch}})
			if err != nil {
				t.Fatal(err)
			}
			run := &recordingT{}
			testscript.RunT(run, params)
			if !run.failed {
				t.Fatalf("%q passed; want it to fail\n%s", tc.check, run.log.String())
			}
			t.Logf("failed: %s", strings.TrimSpace(lastLine(run.log.String())))
		})
	}
}

// fake-fed fails for a request whose answer the output does not use, for a request the fake did not
// answer, and, with UNKNOWN, when no request came since the mark.
func TestFakeFedFails(t *testing.T) {
	const files = "-- sent.json --\n[{\"body_file\": \"answer.json\"}]\n-- answer.json --\n{\"event_id\":\"e-100\",\"n\":12345}\n-- drop.json --\n[{\"drop\": true}]\n-- one.json --\n{\"key\":\"k-1\"}\n"
	for _, tc := range []struct{ name, script, want string }{
		{"unused answer", "fetch socket POST /send one.json\nexec true\nfake-fed socket stdout", "none of the 2 values"},
		{"no route", "fetch socket GET /none\nfake-fed socket stdout", "no answer"},
		{"drop", "fake-route socket POST /drop drop.json\n! fetch socket POST /drop one.json\nfake-fed socket stdout", "no answer"},
		{"one unused of two", "fetch socket GET /none\nfetch socket POST /send one.json\nfake-fed socket stdout", "request 1, GET /none"},
		{"after a fed run", "fetch socket POST /send one.json\nfake-fed socket stdout\nfetch socket GET /none\nfake-fed socket stdout", "request 2, GET /none"},
		{"nothing since the mark", "fetch socket POST /send one.json\nfake-mark socket\nfake-fed socket stdout", "UNKNOWN"},
		{"no request", "fake-fed socket stdout", "UNKNOWN"},
		{"only left-out routes", "fetch socket GET /none\nfake-fed socket stdout GET /none", "UNKNOWN"},
		{"left out another route", "fetch socket GET /none\nfetch socket POST /send one.json\nfake-fed socket stdout GET /other", "request 1, GET /none"},
		{"idle after the mark", "fetch socket POST /send one.json\nfake-mark socket\nfetch socket POST /send one.json\nfake-idle socket", "2 connections, 2 requests (1 connections before the mark)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			script := "fake-start socket AGENT_SOCKET unix\nfake-route socket POST /send sent.json\n" + tc.script + "\n" + files
			if err := os.WriteFile(filepath.Join(dir, "check.txtar"), []byte(script), 0o600); err != nil {
				t.Fatal(err)
			}
			params, err := ScriptParams(os.Args[0], testscript.Params{Dir: dir, WorkdirRoot: t.TempDir(), Cmds: map[string]func(*testscript.TestScript, bool, []string){"fetch": fetch}})
			if err != nil {
				t.Fatal(err)
			}
			run := &recordingT{}
			testscript.RunT(run, params)
			if !run.failed || !strings.Contains(run.log.String(), tc.want) {
				t.Fatalf("failed %v; want a failure that says %q\n%s", run.failed, tc.want, run.log.String())
			}
			t.Logf("failed: %s", strings.TrimSpace(lastLine(run.log.String())))
		})
	}
}

func TestScriptsRefuseLeftoverFilesInHome(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		failed       bool
	}{
		{"untouched", "exists $HOME\n", false},
		{"home", "mkdir $HOME/leftover\n", true},
		{"xdg-config", "mkdir $XDG_CONFIG_HOME/envoy\n", true},
		{"xdg-runtime", "mkdir $XDG_RUNTIME_DIR/socket\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, tc.name+".txtar"), []byte(tc.script), 0o600); err != nil {
				t.Fatal(err)
			}
			params, err := ScriptParams(os.Args[0], testscript.Params{Dir: dir, WorkdirRoot: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			run := &recordingT{}
			testscript.RunT(run, params)
			if run.failed != tc.failed {
				t.Fatalf("script %q failed = %t, want %t\n%s", tc.script, run.failed, tc.failed, run.log.String())
			}
			if tc.failed && !strings.Contains(run.log.String(), "expected empty") {
				t.Fatalf("script %q failed for another reason\n%s", tc.script, run.log.String())
			}
			t.Logf("failed = %t: %s", run.failed, strings.TrimSpace(lastLine(run.log.String())))
		})
	}
}

func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return lines[len(lines)-1]
}

var errStop = errors.New("clitest: recorded failure")

type recordingT struct {
	log    strings.Builder
	failed bool
}

func (t *recordingT) Skip(args ...any) {
	t.Log(args...)
	panic(errStop)
}

func (t *recordingT) Fatal(args ...any) {
	t.Log(args...)
	t.FailNow()
}

func (t *recordingT) Parallel() {}

func (t *recordingT) Log(args ...any) { fmt.Fprintln(&t.log, args...) }

func (t *recordingT) FailNow() {
	t.failed = true
	panic(errStop)
}

func (t *recordingT) Run(_ string, f func(testscript.T)) {
	defer func() {
		if r := recover(); r != nil && r != errStop {
			panic(r)
		}
	}()
	f(t)
}

func (t *recordingT) Verbose() bool { return false }

func fetch(ts *testscript.TestScript, neg bool, args []string) {
	timeout := 5 * time.Second
	var header string
	for len(args) > 1 && strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "-timeout":
			d, err := time.ParseDuration(args[1])
			ts.Check(err)
			timeout = d
		case "-header":
			header = args[1]
		default:
			ts.Fatalf("unknown fetch option %s", args[0])
		}
		args = args[2:]
	}
	if len(args) < 3 || len(args) > 4 {
		ts.Fatalf("use fetch [-timeout D] [-header NAME:VALUE] FIXTURE METHOD TARGET [BODYFILE]")
	}
	fake := fixture(ts, args[0])
	transport := &http.Transport{DisableKeepAlives: true}
	base := fake.Endpoint
	if !strings.HasPrefix(base, "http://") {
		socket := base
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socket)
		}
		base = "http://socket"
	}
	var body io.Reader
	if len(args) == 4 {
		data, err := os.ReadFile(ts.MkAbs(args[3]))
		ts.Check(err)
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequest(args[1], base+args[2], body)
	ts.Check(err)
	req.Header.Set("User-Agent", "clitest-fetch")
	if name, value, ok := strings.Cut(header, ":"); ok {
		req.Header.Set(name, value)
	}
	response, err := (&http.Client{Transport: transport, Timeout: timeout}).Do(req)
	if err != nil {
		if !neg {
			ts.Fatalf("fetch: %v", err)
		}
		return
	}
	defer response.Body.Close()
	if neg {
		ts.Fatalf("fetch: the fake answered %d", response.StatusCode)
	}
	data, err := io.ReadAll(response.Body)
	ts.Check(err)
	fmt.Fprintf(ts.Stdout(), "%d\n", response.StatusCode)
	for _, name := range slices.Sorted(maps.Keys(response.Header)) {
		if name != "Date" && name != "Content-Length" {
			fmt.Fprintf(ts.Stdout(), "%s: %s\n", name, strings.Join(response.Header.Values(name), ", "))
		}
	}
	_, _ = ts.Stdout().Write(data)
}
