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

// fetch [-timeout D] [-header NAME:VALUE] FIXTURE METHOD TARGET [BODYFILE] makes one request
// on a new connection and prints the status, the headers the fake set and the body.
// With !, the request must fail without an answer.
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
