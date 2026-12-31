package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

type helpFixture struct {
	listener, socket *clitest.FakeServer
}

func startHelpFixture(t *testing.T) *helpFixture {
	t.Helper()
	listener, err := clitest.NewFakeServer("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	dir, err := os.MkdirTemp("", "envoy-help-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket, err := clitest.NewFakeServer(filepath.Join(dir, "agent.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	return &helpFixture{listener, socket}
}

func settle(t *testing.T, fake *clitest.FakeServer) int {
	t.Helper()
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
	response, err := (&http.Client{Transport: transport, Timeout: 10 * time.Second}).Get(base + "/settle")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	return fake.Contacts()
}

func (f *helpFixture) readProblems(t *testing.T, bin string, wantExit int, args ...string) []string {
	t.Helper()
	problems, _ := f.readCall(t, bin, wantExit, args...)
	return problems
}

func (f *helpFixture) readCall(t *testing.T, bin string, wantExit int, args ...string) ([]string, string) {
	t.Helper()
	env := []string{
		"PATH=/usr/bin:/bin", "TMPDIR=" + t.TempDir(),
		"ENVOY_URL=" + f.listener.Endpoint, "AGENT_SECRETS_URL=" + f.listener.Endpoint,
		"ENVOY_AGENT_SOCKET=" + f.socket.Endpoint, "ENVOY_AGENT_SOCKET_KIND=go-harness",
		"OMP_SESSION_ID=11111111-1111-1111-1111-111111111111", "SLACK_POST_SECRET_NAME=SLACK_EXAMPLE",
	}
	root := t.TempDir()
	var dirs []string
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR"} {
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, dir)
		env = append(env, name+"="+dir)
	}
	listener, socket := settle(t, f.listener), settle(t, f.socket)
	cmd := exec.CommandContext(t.Context(), bin, args...)
	cmd.Env, cmd.Dir = env, t.TempDir()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	exit := 0
	if err := cmd.Run(); err != nil {
		var exited *exec.ExitError
		if !errors.As(err, &exited) {
			t.Fatal(err)
		}
		exit = exited.ExitCode()
	}
	var problems []string
	if exit != wantExit {
		problems = append(problems, fmt.Sprintf("exit %d, want %d", exit, wantExit))
	}
	if line := regexp.MustCompile(`(?m)^panic: .*$`).FindString(stderr.String()); line != "" {
		problems = append(problems, line)
	}
	if n := settle(t, f.listener) - listener - 1; n != 0 {
		problems = append(problems, fmt.Sprintf("%d connections to the listener", n))
	}
	if n := settle(t, f.socket) - socket - 1; n != 0 {
		problems = append(problems, fmt.Sprintf("%d connections to the socket", n))
	}
	for _, dir := range dirs {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			problems = append(problems, fmt.Sprintf("%s holds %v (%v)", filepath.Base(dir), entries, err))
		}
	}
	return problems, stdout.String()
}

func TestHelpReadsNothing(t *testing.T) {
	fixture := startHelpFixture(t)
	paths := expectedPaths(t)
	calls := [][]string{{"--help"}, {"-h"}, {"help"}, {"help", "environment"}, {"help", "output"}, {"help", "exit-codes"}, {"help", "--json"}}
	for _, path := range paths {
		words := strings.Fields(path)
		calls = append(calls, slices.Concat(words, []string{"--help"}), slices.Concat([]string{"help"}, words))
	}
	for _, tags := range [][]string{nil, {"testhooks"}} {
		bin := cmdtest.Build(t, "envoy", tags...)
		for _, args := range calls {
			problems, stdout := fixture.readCall(t, bin, 0, args...)
			if path, ok := helpPath(args); ok && !regexp.MustCompile(`(?m)^  envoy `+regexp.QuoteMeta(path)+`( |$)`).MatchString(stdout) {
				problems = append(problems, "the help names no usage line envoy "+path)
			}
			if len(problems) != 0 {
				t.Errorf("envoy %s (tags %q): %s", strings.Join(args, " "), tags, strings.Join(problems, "; "))
			}
		}
	}
	t.Logf("%d paths of the inventory, %d help calls on each binary", len(paths), len(calls))
}

// helpPath gives the command path that a help call asks about, when it asks about one.
func helpPath(args []string) (string, bool) {
	switch {
	case len(args) > 1 && args[len(args)-1] == "--help":
		return strings.Join(args[:len(args)-1], " "), true
	case len(args) > 1 && args[0] == "help" && !strings.HasPrefix(args[1], "-") && !slices.Contains([]string{"environment", "output", "exit-codes"}, args[1]):
		return strings.Join(args[1:], " "), true
	}
	return "", false
}

func TestPlantedParseReadsAreCaught(t *testing.T) {
	fixture := startHelpFixture(t)
	bin := cmdtest.Build(t, "envoy", "testhooks")
	for _, tc := range []struct {
		stage string
		exit  int
		args  []string
	}{
		{"init", 0, []string{"--help"}},
		{"constructor", 0, []string{"--help"}},
		{"help", 0, []string{"session", "send", "--help"}},
		{"flag-set", 0, []string{"--read-probe", "value", "--help"}},
		{"flag-error", 2, []string{"--unknown", "--help"}},
		{"args", 2, []string{"unknown"}},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			if problems := fixture.readProblems(t, bin, tc.exit, append([]string{"--test-read=none"}, tc.args...)...); len(problems) != 0 {
				t.Fatalf("unplanted run of the same call: %s", strings.Join(problems, "; "))
			}
			problems := fixture.readProblems(t, bin, tc.exit, append([]string{"--test-read=" + tc.stage}, tc.args...)...)
			if !slices.ContainsFunc(problems, func(problem string) bool {
				return strings.Contains(problem, "panic: clikit: read of ENVOY_URL before argument parsing ended")
			}) {
				t.Fatalf("the planted read at %s was not caught: %q", tc.stage, problems)
			}
			t.Logf("caught: %s", strings.Join(problems, "; "))
		})
	}
}

var traceLine = regexp.MustCompile(`^(?:\d+\s+)?([a-z_0-9]+)\((.*)$`)
var quoted = regexp.MustCompile(`"([^"]*)"`)

const parseMarker = "/dev/null/clikit-parsed"

func traceCalls(t *testing.T, strace, bin string, args ...string) (calls []string, marked bool, err error) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "trace")
	cmd := exec.CommandContext(t.Context(), strace, append([]string{"-f", "-qq", "-e", "trace=%file,%network", "-o", out, "--", bin}, args...)...)
	cmd.Env, cmd.Dir = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}, t.TempDir()
	if said, err := cmd.CombinedOutput(); err != nil {
		return nil, false, fmt.Errorf("%v: %s", err, said)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		return nil, false, err
	}
	for line := range strings.Lines(string(data)) {
		match := traceLine.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil || match[1] == "execve" {
			continue
		}
		subject := strings.SplitN(match[2], ",", 2)[0]
		if path := quoted.FindStringSubmatch(match[2]); path != nil {
			subject = path[1]
		}
		if subject == parseMarker {
			return calls, true, nil
		}
		calls = append(calls, match[1]+" "+subject)
	}
	return calls, false, nil
}

func TestHelpSystemCallsUnderStrace(t *testing.T) {
	strace, given := os.LookupEnv("LEGION_PREPUSH_STRACE")
	cannot := func(format string, args ...any) {
		t.Helper()
		if given {
			t.Fatalf(format, args...)
		}
		t.Skipf("UNKNOWN: "+format, args...)
	}
	if given && !filepath.IsAbs(strace) {
		t.Fatalf("LEGION_PREPUSH_STRACE=%q is not an absolute path", strace)
	}
	if !given {
		var err error
		if strace, err = exec.LookPath("strace"); err != nil {
			cannot("strace is not on PATH (%v); run TestHelpSystemCallsUnderStrace by name where it is", err)
		}
	}
	baseline, _, err := traceCalls(t, strace, cmdtest.BuildCommand(t, cmdtest.Command{Name: "emptymain", Target: "./testdata/emptymain"}))
	if err != nil {
		cannot("%s cannot trace a program here (%v); run TestHelpSystemCallsUnderStrace by name where it can", strace, err)
	}
	if len(baseline) == 0 {
		cannot("%s recorded no file call of the empty program, so it cannot show one of envoy", strace)
	}
	t.Logf("baseline: %q", baseline)
	extra := func(bin string, args ...string) ([]string, bool) {
		t.Helper()
		calls, marked, err := traceCalls(t, strace, bin, args...)
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(calls, func(call string) bool { return slices.Contains(baseline, call) }), marked
	}
	helps := [][]string{{"--help"}, {"help", "session", "send"}, {"topic", "publish", "--help"}}
	release := cmdtest.Build(t, "envoy")
	for _, args := range helps {
		calls, marked := extra(release, args...)
		if marked {
			t.Errorf("release envoy %s: stats %s, the end-of-parsing marker of a testhooks build", strings.Join(args, " "), parseMarker)
		}
		if len(calls) != 0 {
			t.Errorf("release envoy %s: file or network calls the empty program does not make: %q", strings.Join(args, " "), calls)
		}
	}
	bin := cmdtest.Build(t, "envoy", "testhooks")
	beforeMarker := func(args ...string) []string {
		t.Helper()
		calls, marked := extra(bin, args...)
		if !marked {
			t.Fatalf("envoy %s: no %s marker in the trace, so the end of parsing is unknown", strings.Join(args, " "), parseMarker)
		}
		return calls
	}
	for _, args := range helps {
		if calls := beforeMarker(args...); len(calls) != 0 {
			t.Errorf("envoy %s: file or network calls the empty program does not make: %q", strings.Join(args, " "), calls)
		}
	}
	planted := filepath.Join(t.TempDir(), "planted-read")
	if err := os.WriteFile(planted, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := beforeMarker("--test-read=help:file:"+planted, "--help")
	if !slices.ContainsFunc(calls, func(call string) bool { return strings.HasSuffix(call, " "+planted) }) {
		t.Fatalf("control: the planted read of %s is not in the trace: %q", planted, calls)
	}
	t.Logf("control caught: %q", calls)
}
