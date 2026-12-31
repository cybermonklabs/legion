package main

import (
	"bytes"
	"context"
	"debug/elf"
	"errors"
	"fmt"
	"io"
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
	"github.com/sjawhar/envoy/slackpost/slackposttest"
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

type leafCall struct {
	args    []string
	stdin   string
	env     []string
	exit    int
	reaches bool
}

func (f *helpFixture) readProblems(t *testing.T, bin string, wantExit int, args ...string) []string {
	t.Helper()
	return f.callProblems(t, bin, leafCall{args: args, exit: wantExit})
}

func (f *helpFixture) callProblems(t *testing.T, bin string, call leafCall) []string {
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
	cmd := exec.CommandContext(t.Context(), bin, call.args...)
	cmd.Env, cmd.Dir = append(env, call.env...), t.TempDir()
	cmd.Stdin = strings.NewReader(call.stdin)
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
	if exit != call.exit {
		problems = append(problems, fmt.Sprintf("exit %d, want %d", exit, call.exit))
	}
	if call.exit == 2 && stdout.Len() != 0 {
		problems = append(problems, fmt.Sprintf("a refused call printed %q on stdout", stdout.String()))
	}
	if line := regexp.MustCompile(`(?m)^panic: .*$`).FindString(stderr.String()); line != "" {
		problems = append(problems, line)
	}
	if n := settle(t, f.listener) - listener - 1; n != 0 && !call.reaches {
		problems = append(problems, fmt.Sprintf("%d connections to the listener", n))
	}
	if n := settle(t, f.socket) - socket - 1; n != 0 && !call.reaches {
		problems = append(problems, fmt.Sprintf("%d connections to the socket", n))
	}
	for _, dir := range dirs {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			problems = append(problems, fmt.Sprintf("%s holds %v (%v)", filepath.Base(dir), entries, err))
		}
	}
	return problems
}

func TestHelpReadsNothing(t *testing.T) {
	fixture := startHelpFixture(t)
	visible, _ := newProgram(migration).Paths()
	if len(visible) == 0 {
		t.Fatal("the tree has no visible command: UNKNOWN")
	}
	calls := [][]string{{"--help"}, {"-h"}, {"help"}, {"help", "environment"}, {"help", "output"}, {"help", "exit-codes"}, {"help", "--json"}}
	for _, path := range visible {
		calls = append(calls, slices.Concat(path, []string{"--help"}), slices.Concat([]string{"help"}, path))
	}
	for _, tags := range [][]string{nil, {"testhooks"}} {
		bin := cmdtest.Build(t, "envoy", tags...)
		for _, args := range calls {
			if problems := fixture.readProblems(t, bin, 0, args...); len(problems) != 0 {
				t.Errorf("envoy %s (tags %q): %s", strings.Join(args, " "), tags, strings.Join(problems, "; "))
			}
		}
	}
	t.Logf("%d help calls on each binary", len(calls))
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
			fixture.requirePlantCaught(t, bin, tc.stage, tc.exit, tc.args)
		})
	}
}

func (f *helpFixture) requirePlantCaught(t *testing.T, bin, stage string, exit int, args []string) {
	t.Helper()
	if problems := f.readProblems(t, bin, exit, append([]string{"--test-read=none"}, args...)...); len(problems) != 0 {
		t.Fatalf("unplanted run of the same call: %s", strings.Join(problems, "; "))
	}
	problems := f.readProblems(t, bin, exit, append([]string{"--test-read=" + stage}, args...)...)
	if !slices.ContainsFunc(problems, func(problem string) bool {
		return strings.Contains(problem, "panic: clikit: read of ENVOY_URL before argument parsing ended")
	}) {
		t.Fatalf("the planted read at %s was not caught: %q", stage, problems)
	}
	t.Logf("caught: %s", strings.Join(problems, "; "))
}

var headLeaves = [][]string{{"mcp", "serve"}, {"slack-poster", "serve"}, {"slack", "message", "send"}}

func headLeavesIn(t *testing.T) [][]string {
	t.Helper()
	if len(headLeaves) == 0 {
		t.Fatal("the list of leaves this head adds is empty: UNKNOWN")
	}
	visible, hidden := newProgram(migration).Paths()
	tree := slices.Concat(visible, hidden)
	for _, leaf := range headLeaves {
		if !slices.ContainsFunc(tree, func(path []string) bool { return slices.Equal(path, leaf) }) {
			t.Fatalf("envoy %s is not a command of this build", strings.Join(leaf, " "))
		}
	}
	return headLeaves
}

type namedCall struct {
	name string
	leafCall
	slack, broker int
}

func headLeafCalls(leaf []string, slackAPI string, env []string) []namedCall {
	words := func(more ...string) []string { return append(slices.Clone(leaf), more...) }
	ordinary := namedCall{name: "ordinary", leafCall: leafCall{args: words(), reaches: true}}
	refused := namedCall{name: "args-refused", leafCall: leafCall{args: words("extra"), exit: 2}}
	switch strings.Join(leaf, " ") {
	case "slack-poster serve":
		env = append(slices.Clone(env), "SLACK_POST_BOT_TOKEN=xoxb-fixture")
		ordinary.stdin = fmt.Sprintf(`{"api":%q,"channel":"C00000000","text":"hello"}`, slackAPI)
		ordinary.slack = 2
	case "slack message send":
		ordinary.args = words("--channel", "C00000000", "--message-file", "-")
		ordinary.stdin = "hello"
		ordinary.slack, ordinary.broker = 2, 1
		refused.args = words("--channel", "C00000000")
	}
	calls := []namedCall{
		{name: "help", leafCall: leafCall{args: words("--help")}},
		ordinary,
		{name: "unknown-flag", leafCall: leafCall{args: words("--clitest-unknown-flag"), exit: 2}},
		refused,
	}
	for i := range calls {
		calls[i].env = env
	}
	return calls
}

func TestLeafCallsUnderTheRecorders(t *testing.T) {
	fixture := startHelpFixture(t)
	leaves := headLeavesIn(t)
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	broker := slackposttest.NewBroker(t)
	env := append(broker.Env("granted", slack.URL), "SLACK_POST_SECRET_NAME="+slackposttest.SecretName)
	for _, tags := range [][]string{nil, {"testhooks"}} {
		bin := cmdtest.Build(t, "envoy", tags...)
		for _, leaf := range leaves {
			for _, call := range headLeafCalls(leaf, slack.URL, env) {
				t.Run(fmt.Sprintf("tags=%s/%s/%s", strings.Join(tags, ","), strings.Join(leaf, "-"), call.name), func(t *testing.T) {
					requests, asked := len(slack.Calls())+len(slack.Reads()), len(broker.Calls(t))
					problems := fixture.callProblems(t, bin, call.leafCall)
					if n := len(slack.Calls()) + len(slack.Reads()) - requests; n != call.slack {
						problems = append(problems, fmt.Sprintf("%d Slack requests, want %d", n, call.slack))
					}
					if n := len(broker.Calls(t)) - asked; n != call.broker {
						problems = append(problems, fmt.Sprintf("%d agent-secrets calls, want %d", n, call.broker))
					}
					if len(problems) != 0 {
						t.Errorf("envoy %s: %s", strings.Join(call.args, " "), strings.Join(problems, "; "))
					}
				})
			}
		}
	}
}

func TestPlantedReadsOnTheLeavesPathsAreCaught(t *testing.T) {
	fixture := startHelpFixture(t)
	bin := cmdtest.Build(t, "envoy", "testhooks")
	for _, leaf := range headLeavesIn(t) {
		for _, tc := range []struct {
			stage string
			exit  int
			words string
		}{
			{"init", 0, "--help"},
			{"constructor", 0, "--help"},
			{"help", 0, "--help"},
			{"flag-error", 2, "--clitest-unknown-flag"},
		} {
			t.Run(strings.Join(leaf, "-")+"/"+tc.stage, func(t *testing.T) {
				fixture.requirePlantCaught(t, bin, tc.stage, tc.exit, append(slices.Clone(leaf), tc.words))
			})
		}
	}
}

var traceLine = regexp.MustCompile(`^(?:\d+\s+)?([a-z_0-9]+)\((.*)$`)
var quoted = regexp.MustCompile(`"([^"]*)"`)

const parseMarker = "/dev/null/clikit-parsed"

type traced struct {
	before, after []string
	marked        bool
	exit          int
}

type tracer struct {
	strace   string
	prefix   []string
	baseline []string
}

func (tr tracer) trace(t *testing.T, bin string, call leafCall) (traced, error) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "trace")
	words := slices.Concat(tr.prefix, []string{tr.strace, "-f", "-qq", "-e", "trace=%file,%network", "-o", out, "--", bin}, call.args)
	cmd := exec.CommandContext(t.Context(), words[0], words[1:]...)
	cmd.Env, cmd.Dir = append([]string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}, call.env...), t.TempDir()
	cmd.Stdin = strings.NewReader(call.stdin)
	var result traced
	said, err := cmd.CombinedOutput()
	var exited *exec.ExitError
	switch {
	case errors.As(err, &exited):
		result.exit = exited.ExitCode()
	case err != nil:
		return result, fmt.Errorf("%v: %s", err, said)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		return result, fmt.Errorf("%v; the traced call said %q", err, said)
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
		switch {
		case subject == parseMarker && !result.marked:
			result.marked = true
		case result.marked:
			result.after = append(result.after, match[1]+" "+subject)
		default:
			result.before = append(result.before, match[1]+" "+subject)
		}
	}
	return result, nil
}

func (tr tracer) extra(t *testing.T, bin string, call leafCall) traced {
	t.Helper()
	result, err := tr.trace(t, bin, call)
	if err != nil {
		t.Fatal(err)
	}
	beyond := func(calls []string) []string {
		return slices.DeleteFunc(calls, func(call string) bool { return slices.Contains(tr.baseline, call) })
	}
	result.before, result.after = beyond(result.before), beyond(result.after)
	return result
}

func interpreter(t *testing.T, path string) string {
	t.Helper()
	file, err := elf.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for _, prog := range file.Progs {
		if prog.Type == elf.PT_INTERP {
			data, err := io.ReadAll(prog.Open())
			if err != nil {
				t.Fatal(err)
			}
			return strings.TrimRight(string(data), "\x00")
		}
	}
	return ""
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
	empty := cmdtest.BuildCommand(t, cmdtest.Command{Name: "emptymain", Target: "./testdata/emptymain"})
	release, bin := cmdtest.Build(t, "envoy"), cmdtest.Build(t, "envoy", "testhooks")
	mode := interpreter(t, empty)
	for _, built := range []string{release, bin} {
		if got := interpreter(t, built); got != mode {
			t.Fatalf("%s has the ELF interpreter %q and the baseline %s has %q, so the baseline is not built in the same link mode", built, got, empty, mode)
		}
	}
	if mode == "" {
		t.Log("link mode: static; no binary has an ELF interpreter")
	} else {
		t.Logf("link mode: dynamic; each binary's ELF interpreter is %s", mode)
	}
	tr := tracer{strace: strace, prefix: []string{"unshare", "-rn"}}
	base, err := tr.trace(t, empty, leafCall{})
	if err != nil || base.exit != 0 {
		t.Logf("UNKNOWN whether a traced call can reach a network: unshare -rn cannot run the trace here (exit %d, %v), so each call runs in this network namespace", base.exit, err)
		tr.prefix = nil
		if base, err = tr.trace(t, empty, leafCall{}); err != nil || base.exit != 0 {
			cannot("%s cannot trace a program here (exit %d, %v); run TestHelpSystemCallsUnderStrace by name where it can", strace, base.exit, err)
		}
	} else {
		t.Log("each traced call runs under unshare -rn, in a network namespace with no route")
	}
	if tr.baseline = base.before; len(tr.baseline) == 0 {
		cannot("%s recorded no file call of the empty program, so it cannot show one of envoy", strace)
	}
	t.Logf("baseline: %q", tr.baseline)
	helps := [][]string{{"--help"}, {"help", "session", "send"}, {"topic", "publish", "--help"}}
	for _, args := range helps {
		result := tr.extra(t, release, leafCall{args: args})
		if result.marked {
			t.Errorf("release envoy %s: stats %s, the end-of-parsing marker of a testhooks build", strings.Join(args, " "), parseMarker)
		}
		if len(result.before) != 0 {
			t.Errorf("release envoy %s: file or network calls the empty program does not make: %q", strings.Join(args, " "), result.before)
		}
	}
	beforeMarker := func(args ...string) []string {
		t.Helper()
		result := tr.extra(t, bin, leafCall{args: args})
		if !result.marked {
			t.Fatalf("envoy %s: no %s marker in the trace, so the end of parsing is unknown", strings.Join(args, " "), parseMarker)
		}
		return result.before
	}
	for _, args := range helps {
		if calls := beforeMarker(args...); len(calls) != 0 {
			t.Errorf("envoy %s: file or network calls the empty program does not make: %q", strings.Join(args, " "), calls)
		}
	}
	traceHeadLeaves(t, tr, release, bin)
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

func traceHeadLeaves(t *testing.T, tr tracer, release, bin string) {
	t.Helper()
	const closed = "http://127.0.0.1:9"
	env := append(slackposttest.NewBroker(t).Env("granted", closed), "SLACK_POST_SECRET_NAME="+slackposttest.SecretName)
	for _, leaf := range headLeavesIn(t) {
		for _, call := range headLeafCalls(leaf, closed, env) {
			name := "envoy " + strings.Join(call.args, " ")
			if call.name != "ordinary" {
				result := tr.extra(t, release, call.leafCall)
				if result.exit != call.exit || result.marked || len(result.before) != 0 {
					t.Errorf("release %s: exit %d, want %d; marker %t; file or network calls the empty program does not make: %q", name, result.exit, call.exit, result.marked, result.before)
				}
			}
			result := tr.extra(t, bin, call.leafCall)
			switch {
			case call.name != "ordinary" && result.exit != call.exit:
				t.Errorf("%s: exit %d, want %d", name, result.exit, call.exit)
			case call.exit == 2 && len(result.before)+len(result.after) != 0:
				t.Errorf("%s: the rejected call makes file or network calls the empty program does not make: %q", name, slices.Concat(result.before, result.after))
			case call.exit == 0 && !result.marked:
				t.Errorf("%s: no %s marker in the trace (exit %d), so the end of parsing is unknown", name, parseMarker, result.exit)
			case len(result.before) != 0:
				t.Errorf("%s: before the marker, file or network calls the empty program does not make: %q", name, result.before)
			default:
				t.Logf("%s: exit %d, marker %t, %d calls beyond the baseline after it", name, result.exit, result.marked, len(result.after))
			}
		}
	}
}
