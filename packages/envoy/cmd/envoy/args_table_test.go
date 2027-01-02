package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

const (
	argsSession      = "7f1e2d3c-4b5a-4968-8776-a5b4c3d2e1f0"
	argsAgentSession = "5d0c3f8e-6a1b-4c2d-9e7f-0a1b2c3d4e5f"
)

var retiredWords = []string{"ps", "send", "notify", "broadcast", "config-path", "config-check", "bearer-check", "seed-check"}

type argsRow struct {
	id       string
	args     []string
	agent    bool
	exit     int
	stdout   string
	contains []string
	absent   []string
	order    []string
	within   time.Duration
	check    func(t *testing.T, c argsCall)
}

type argsCall struct {
	exit           int
	stdout, stderr string
	took           time.Duration
}

// TestArgumentsTable is the table of cases13-D sections 3.1 to 3.3 and 3.5 (and cases13-E row E13)
// for the calls that envoy refuses or answers from the binary alone. Every call runs the testhooks
// build with the settings file a named pipe, ENVOY_AGENT_SOCKET a recording socket and ENVOY_URL a
// recording listener, so a refused call that reads the settings blocks past the deadline, and a
// connection or a request fails the row. A FIFO word in a row is that pipe: a call that opens a
// message file it should not read blocks too.
func TestArgumentsTable(t *testing.T) {
	t.Parallel()
	bin := cmdtest.Build(t, "envoy", "testhooks")
	upper := strings.ToUpper(argsSession)
	rows := []argsRow{
		{id: "D1 ps --json --local", args: []string{"ps", "--json", "--local"}, exit: 2, check: oneLineHolds("envoy session list ", "--json", "--local")},
		{id: "D1 ps --local --json", args: []string{"ps", "--local", "--json"}, exit: 2, check: oneLineHolds("envoy session list ", "--json", "--local")},
		{id: "D2 ps --limit=abc", args: []string{"ps", "--limit=abc"}, exit: 2, contains: []string{"envoy session list"}, absent: []string{"--limit"}},
		{id: "D3 ps --help", args: []string{"ps", "--help"}, exit: 2, stdout: "empty", contains: []string{"envoy session list"}},
		{id: "D3 ps -h", args: []string{"ps", "-h"}, exit: 2, stdout: "empty", contains: []string{"envoy session list"}},
		{id: "D4 send --source envoy S hello", args: []string{"send", "--source", "envoy", argsSession, "hello"}, exit: 2,
			order: []string{"envoy session send SESSION --message TEXT", "envoy topic publish TOPIC --message TEXT"}, absent: []string{"hello"}},
		{id: "D5 send --message-file f --source envoy S", args: []string{"send", "--message-file", "FIFO", "--source", "envoy", argsSession}, exit: 2,
			order: []string{"envoy session send SESSION --message-file PATH", "envoy topic publish TOPIC --message-file PATH"}},
		{id: "D6 send --source=envoy S hunter2", args: []string{"send", "--source=envoy", argsSession, "hunter2"}, exit: 2,
			order: []string{"envoy topic publish TOPIC --message TEXT", "envoy session send SESSION --message TEXT"}, absent: []string{"hunter2"}},
		{id: "D7 send --message-file=P S", args: []string{"send", "--message-file=FIFO", argsSession}, exit: 2,
			order: []string{"envoy topic publish TOPIC --message TEXT", "envoy session send SESSION --message TEXT"}},
		{id: "D8 send S hunter2 secret", args: []string{"send", argsSession, "hunter2", "secret"}, exit: 2,
			contains: []string{"--message TEXT"}, absent: []string{"hunter2", "secret"}},
		{id: "D9 send -- S hello", args: []string{"send", "--", argsSession, "hello"}, exit: 2,
			order: []string{"envoy topic publish TOPIC --message TEXT", "envoy session send SESSION --message TEXT"}},
		{id: "D10 send --help", args: []string{"send", "--help"}, exit: 2, stdout: "empty"},
		{id: "D11 send --help S", args: []string{"send", "--help", argsSession}, exit: 2, stdout: "empty",
			order: []string{"envoy topic publish TOPIC --message TEXT", "envoy session send SESSION --message TEXT"}},
		{id: "D12 send UPPER hello", args: []string{"send", upper, "hello"}, exit: 2,
			order: []string{"envoy topic publish TOPIC --message TEXT", "envoy session send SESSION --message TEXT"}},
		{id: "D13 notify T hello", args: []string{"notify", "notifications.team.example", "hello"}, exit: 2,
			order: []string{"envoy topic publish TOPIC --message TEXT", "envoy session send SESSION --message TEXT"}},
		{id: "D13 notify S hello", args: []string{"notify", argsSession, "hello"}, exit: 2,
			order: []string{"envoy session send SESSION --message TEXT", "envoy topic publish TOPIC --message TEXT"}},
		{id: "D14 notify T --message-file f", args: []string{"notify", "notifications.team.example", "--message-file", "FIFO"}, exit: 2},
		{id: "D15 broadcast hello", args: []string{"broadcast", "hello"}, exit: 2, contains: []string{"envoy session broadcast --message TEXT"}, absent: []string{"hello"}},
		{id: "D15 broadcast -- -x hello", args: []string{"broadcast", "--", "-x", "hello"}, exit: 2, contains: []string{"envoy session broadcast --message TEXT"}},
		{id: "D16 broadcast combined", args: []string{"broadcast", "--dir", "d", "--untitled", "--machine", "m", "-n", "hello"}, exit: 2,
			check: oneLineHolds("envoy session broadcast", "--dir SUBSTR", "--untitled", "--machine ID", "--dry-run", "--message TEXT")},
		{id: "D17 broadcast -X hello", args: []string{"broadcast", "-X", "hello"}, exit: 2, stdout: "empty"},
		{id: "D17 broadcast --help", args: []string{"broadcast", "--help"}, exit: 2, stdout: "empty"},
		{id: "D18 role --json R", args: []string{"role", "--json", "legion-example"}, exit: 2, contains: []string{"envoy role view ROLE --json"}},
		{id: "D19 role --help", args: []string{"role", "--help"}, exit: 0, check: roleGroupHelp},
		{id: "D19 role -h", args: []string{"role", "-h"}, exit: 0, check: roleGroupHelp},
		{id: "D19 role R", args: []string{"role", "legion-example"}, exit: 2, stdout: "empty", contains: []string{"envoy role view ROLE"}},
		{id: "D19 role --json R", args: []string{"role", "--json", "legion-example"}, exit: 2, stdout: "empty", contains: []string{"envoy role view ROLE --json"}},
		{id: "D20 role", args: []string{"role"}, exit: 2, stdout: "empty"},
		{id: "D20 role R --json", args: []string{"role", "legion-example", "--json"}, exit: 2, stdout: "empty"},
		{id: "D21 config-path extra", args: []string{"config-path", "extra"}, exit: 2, contains: []string{"envoy config view --fields path"}},
		{id: "D21 config-path --help", args: []string{"config-path", "--help"}, exit: 2, stdout: "empty", contains: []string{"envoy config view --fields path"}},
		{id: "D22 config-check --help", args: []string{"config-check", "--help"}, exit: 2, stdout: "empty", contains: []string{"envoy config check --config FILE"}},
		{id: "D23 config-check", args: []string{"config-check"}, exit: 2},
		{id: "D23 config-check a b", args: []string{"config-check", "a", "b"}, exit: 2},
		{id: "D23 bearer-check", args: []string{"bearer-check"}, exit: 2},
		{id: "D23 seed-check a b", args: []string{"seed-check", "a", "b"}, exit: 2},
		{id: "D24 bogus", args: []string{"bogus"}, exit: 2},
		{id: "D25 send --message-file f S extra", args: []string{"send", "--message-file", "FIFO", argsSession, "extra-word-7"}, exit: 2, absent: []string{"extra-word-7"}},
		{id: "D26 send S", args: []string{"send", argsSession}, exit: 2},
		{id: "D27 help ps", args: []string{"help", "ps"}, exit: 0, stdout: "some"},
		{id: "D27 -h ps", args: []string{"-h", "ps"}, exit: 0, stdout: "some"},
		{id: "D28 bare", args: nil, exit: 0, stdout: "some"},
		{id: "D28 help", args: []string{"help"}, exit: 0, stdout: "some"},
		{id: "D28 -h", args: []string{"-h"}, exit: 0, stdout: "some"},
		{id: "D28 --help", args: []string{"--help"}, exit: 0, stdout: "some"},
		{id: "D29 ps", args: []string{"ps"}, exit: 2, within: time.Second},
		{id: "D29 send --source envoy S hi", args: []string{"send", "--source", "envoy", argsSession, "hi"}, exit: 2, within: time.Second},
		{id: "D29 config-path", args: []string{"config-path"}, exit: 2, within: time.Second},

		{id: "T23 session send --message PRIVATE --source envoy", args: []string{"session", "send", argsSession, "--message", "PRIVATE-TEXT", "--source", "envoy"}, exit: 2,
			contains: []string{"envoy session send", "--message TEXT"}, absent: []string{"PRIVATE-TEXT"}},
		{id: "D33 session send --source envoy --message-file f", args: []string{"session", "send", argsSession, "--source", "envoy", "--message-file", "FIFO"}, exit: 2,
			check: oneLineHolds("envoy session send ", "--message-file")},
		{id: "D34 session send --source=envoy --message-file f", args: []string{"session", "send", argsSession, "--source=envoy", "--message-file", "FIFO"}, exit: 2,
			check: oneLineHolds("envoy session send ", "--message-file")},
		{id: "D35 session send --source human", args: []string{"session", "send", argsSession, "--source", "human", "--message-file", "FIFO"}, exit: 2,
			contains: []string{"Unknown flag --source"}},
		{id: "D36 agent session send --message hunter2", args: []string{"session", "send", argsSession, "--message", "hunter2"}, agent: true, exit: 2,
			contains: []string{"--message-file"}, absent: []string{"hunter2"}},
		{id: "D37 agent send S hunter2", args: []string{"send", argsSession, "hunter2"}, agent: true, exit: 2, absent: []string{"hunter2"}},
		{id: "D38 session send --message --message-file", args: []string{"session", "send", argsSession, "--message", "hi", "--message-file", "FIFO"}, exit: 2},

		{id: "D41 session send", args: []string{"session", "send"}, exit: 2, check: stderrBegins("envoy session send was not called: 2 problems\n"), contains: []string{"Name one SESSION."}},
		{id: "D41 with a body: session send --message-file f", args: []string{"session", "send", "--message-file", "FIFO"}, exit: 2, check: stderrBegins("envoy session send was not called: 1 problem\n")},
		{id: "D42 role view", args: []string{"role", "view"}, exit: 2, contains: []string{"envoy role view was not called"}},
		{id: "D42 role view a b", args: []string{"role", "view", "a", "b"}, exit: 2, contains: []string{"envoy role view was not called"}},
		{id: "D42 topic publish", args: []string{"topic", "publish"}, exit: 2, contains: []string{"envoy topic publish was not called"}},
		{id: "D43 session view", args: []string{"session", "view"}, exit: 2},
		{id: "D43 session view S --self", args: []string{"session", "view", argsSession, "--self"}, exit: 2},
		{id: "D43 session view S T", args: []string{"session", "view", argsSession, argsAgentSession}, exit: 2},
		{id: "D44 topic unfollow", args: []string{"topic", "unfollow"}, exit: 2},
		{id: "D44 topic unfollow t --all", args: []string{"topic", "unfollow", "notifications.team.example", "--all"}, exit: 2},
		{id: "D44 topic follow a b", args: []string{"topic", "follow", "notifications.team.a", "notifications.team.b"}, exit: 2},
		{id: "D45 session list --limit=abc", args: []string{"session", "list", "--limit=abc"}, exit: 2, contains: []string{"envoy session list was not called"}},
		{id: "D46 --expires-at=abc", args: []string{"session", "send", argsSession, "--message-file", "FIFO", "--expires-at=abc"}, exit: 2},
		{id: "D47 --urgency=urgent", args: []string{"session", "send", argsSession, "--message-file", "FIFO", "--urgency=urgent"}, exit: 2},
		{id: "D48 --expects-reply=maybe", args: []string{"session", "send", argsSession, "--message-file", "FIFO", "--expects-reply=maybe"}, exit: 2},
		{id: "D49 --keep=maybe", args: []string{"topic", "publish", "notifications.team.example", "--message-file", "FIFO", "--keep=maybe"}, exit: 2},
		{id: "D50 session list --all-machines", args: []string{"session", "list", "--all-machines"}, exit: 2},
		{id: "D50 session broadcast --subagents", args: []string{"session", "broadcast", "--subagents", "--message-file", "FIFO"}, exit: 2},
		{id: "D51 session list --fields nope", args: []string{"session", "list", "--fields", "nope"}, exit: 2},
		{id: "D52 session list --limit=abc --json", args: []string{"session", "list", "--limit=abc", "--json"}, exit: 2, stdout: "empty", check: usageObject},
		{id: "D53 session send S --bogus", args: []string{"session", "send", argsSession, "--bogus"}, exit: 2, contains: []string{"Allowed flags:", "Example:"}},
		{id: "D54 session", args: []string{"session"}, exit: 0, stdout: "some"},
		{id: "D54 topic", args: []string{"topic"}, exit: 0, stdout: "some"},
		{id: "D54 config", args: []string{"config"}, exit: 0, stdout: "some"},
		{id: "D55 session bogus", args: []string{"session", "bogus"}, exit: 2},
		{id: "D56 sesion list", args: []string{"sesion", "list"}, exit: 2},

		{id: "D68 __complete session s", args: []string{"__complete", "session", "s"}, exit: 0, check: candidates([]string{"send"}, []string{"view", "list", "broadcast"})},
		{id: "D68 __complete session", args: []string{"__complete", "session", ""}, exit: 0, check: onlyCandidates("list", "view", "send", "broadcast")},
		{id: "D69 __complete --urgency", args: []string{"__complete", "session", "send", argsSession, "--urgency", ""}, exit: 0,
			check: candidates([]string{"low", "med", "high", "blocking"}, nil)},
		{id: "D70 __complete bogus", args: []string{"__complete", "bogus", ""}, exit: 0, check: candidates(nil, nil)},
		{id: "D72 __complete session s", args: []string{"__complete", "session", "s"}, exit: 0},
		{id: "D72 __complete --limit=abc", args: []string{"__complete", "session", "list", "--limit=abc", ""}, exit: 0},
		{id: "D72 __complete --bogus", args: []string{"__complete", "session", "send", "--bogus", ""}, exit: 0},
		{id: "D73 __complete root", args: []string{"__complete", ""}, exit: 0, check: candidates([]string{"session", "topic"}, retiredWords)},
		{id: "D74 help --json", args: []string{"help", "--json"}, exit: 0, stdout: "some", check: catalogueHasNoRetiredPath},
		{id: "D74 --help", args: []string{"--help"}, exit: 0, stdout: "some", check: helpListsNoRetiredWord},
	}
	for _, row := range rows {
		t.Run(row.id, func(t *testing.T) {
			t.Parallel()
			rig := newArgsRig(t, !row.agent)
			args := slices.Clone(row.args)
			for i, arg := range args {
				args[i] = strings.ReplaceAll(arg, "FIFO", rig.fifo)
			}
			env := rig.env
			if row.agent {
				env = append(env, "ENVOY_TEST_ANCESTRY=omp", "OMP_SESSION_ID="+argsAgentSession)
			}
			c := runArgs(t, bin, env, args...)
			if c.exit != row.exit {
				t.Errorf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", c.exit, row.exit, c.stdout, c.stderr)
			}
			switch row.stdout {
			case "empty":
				if c.stdout != "" {
					t.Errorf("stdout holds %q, want nothing", c.stdout)
				}
			case "some":
				if strings.TrimSpace(c.stdout) == "" {
					t.Errorf("stdout is empty, want help")
				}
			}
			for _, want := range row.contains {
				if !strings.Contains(c.stderr, want) {
					t.Errorf("stderr does not name %q:\n%s", want, c.stderr)
				}
			}
			for _, word := range row.absent {
				if strings.Contains(c.stderr, word) || strings.Contains(c.stdout, word) {
					t.Errorf("the output repeats %q:\nstdout:\n%s\nstderr:\n%s", word, c.stdout, c.stderr)
				}
			}
			if len(row.order) == 2 {
				first, second := strings.Index(c.stderr, row.order[0]), strings.Index(c.stderr, row.order[1])
				if first < 0 || second < 0 || first > second {
					t.Errorf("stderr does not name %q and then %q:\n%s", row.order[0], row.order[1], c.stderr)
				}
			}
			if row.within > 0 && c.took > row.within {
				t.Errorf("took %s, want at most %s", c.took, row.within)
			}
			if row.check != nil {
				row.check(t, c)
			}
			if requests := rig.recorder.Requests(); len(requests) != 0 {
				t.Errorf("the listener saw %d requests, want none: %q", len(requests), requests)
			}
			if n := rig.connections.Load(); n != 0 {
				t.Errorf("the agent socket saw %d connections, want none", n)
			}
			if _, err := os.Stat(rig.debugFile); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the call wrote BASH_COMP_DEBUG_FILE %s (stat: %v)", rig.debugFile, err)
			}
		})
	}
}

type argsRig struct {
	env         []string
	fifo        string
	debugFile   string
	recorder    *clitest.Recorder
	connections *atomic.Int64
}

func newArgsRig(t *testing.T, settingsPipe bool) *argsRig {
	t.Helper()
	dir := t.TempDir()
	config := filepath.Join(dir, "config")
	if err := os.MkdirAll(filepath.Join(config, "legion"), 0o700); err != nil {
		t.Fatal(err)
	}
	if settingsPipe {
		if err := syscall.Mkfifo(filepath.Join(config, "legion", "envoy.json"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fifo := filepath.Join(dir, "body")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	socketDir, err := os.MkdirTemp("", "args")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socket := filepath.Join(socketDir, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	connections := &atomic.Int64{}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			_ = conn.Close()
		}
	}()
	recorder := clitest.NewRecorder(t)
	debugFile := filepath.Join(dir, "completion-debug.log")
	env := []string{
		"PATH=/usr/bin:/bin", "HOME=" + filepath.Join(dir, "home"), "TMPDIR=" + dir,
		"XDG_CONFIG_HOME=" + config, "XDG_STATE_HOME=" + filepath.Join(dir, "state"),
		"ENVOY_URL=" + recorder.URL(), "ENVOY_AGENT_SOCKET=" + socket, "BASH_COMP_DEBUG_FILE=" + debugFile,
	}
	return &argsRig{env: env, fifo: fifo, debugFile: debugFile, recorder: recorder, connections: connections}
}

func runArgs(t *testing.T, bin string, env []string, args ...string) argsCall {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	err := cmd.Run()
	took := time.Since(start)
	if ctx.Err() != nil {
		t.Fatalf("envoy %q did not exit within 10 s: it waits on the settings pipe, a message file pipe or the network", args)
	}
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		t.Fatal(err)
	}
	return argsCall{exit: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String(), took: took}
}

func oneLineHolds(words ...string) func(*testing.T, argsCall) {
	return func(t *testing.T, c argsCall) {
		t.Helper()
		for _, line := range strings.Split(c.stderr, "\n") {
			if !strings.Contains(line, "--source") && !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(line, w) }) {
				return
			}
		}
		t.Errorf("no stderr line without --source holds each of %q:\n%s", words, c.stderr)
	}
}

func stderrBegins(prefix string) func(*testing.T, argsCall) {
	return func(t *testing.T, c argsCall) {
		t.Helper()
		if !strings.HasPrefix(c.stderr, prefix) {
			t.Errorf("stderr does not begin %q:\n%s", prefix, c.stderr)
		}
	}
}

func usageObject(t *testing.T, c argsCall) {
	t.Helper()
	var problem map[string]any
	decoder := json.NewDecoder(strings.NewReader(c.stderr))
	if err := decoder.Decode(&problem); err != nil {
		t.Fatalf("stderr is no JSON object: %v\n%s", err, c.stderr)
	}
	if decoder.More() {
		t.Errorf("stderr holds more than one value:\n%s", c.stderr)
	}
	if problem["code"] != "USAGE" {
		t.Errorf("code %v, want USAGE", problem["code"])
	}
	if _, ok := problem["status"]; ok {
		t.Errorf("a local usage error has status %v", problem["status"])
	}
}

func completionCandidates(stdout string) []string {
	var names []string
	for _, line := range strings.Split(stdout, "\n") {
		if strings.HasPrefix(line, ":") {
			break
		}
		if name, _, _ := strings.Cut(line, "\t"); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func candidates(want, not []string) func(*testing.T, argsCall) {
	return func(t *testing.T, c argsCall) {
		t.Helper()
		got := completionCandidates(c.stdout)
		if want == nil && len(got) != 0 {
			t.Errorf("candidates %q, want none", got)
		}
		for _, name := range want {
			if !slices.Contains(got, name) {
				t.Errorf("candidates %q lack %q", got, name)
			}
		}
		for _, name := range not {
			if slices.Contains(got, name) {
				t.Errorf("candidates %q hold %q", got, name)
			}
		}
	}
}

func onlyCandidates(want ...string) func(*testing.T, argsCall) {
	return func(t *testing.T, c argsCall) {
		t.Helper()
		got := completionCandidates(c.stdout)
		if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
			t.Errorf("candidates %q, want exactly %q", got, want)
		}
	}
}

func roleGroupHelp(t *testing.T, c argsCall) {
	t.Helper()
	var entries []string
	for _, entry := range helpEntry.FindAllStringSubmatch(c.stdout, -1) {
		entries = append(entries, entry[1])
	}
	if c.stderr != "" || !slices.Contains(entries, "view") || !slices.Contains(entries, "claim") || slices.Contains(entries, "session") {
		t.Errorf("want the role group's help (entries view and claim, no session) and no stderr\nstdout:\n%s\nstderr:\n%s", c.stdout, c.stderr)
	}
}

func catalogueHasNoRetiredPath(t *testing.T, c argsCall) {
	t.Helper()
	var catalogue struct {
		Commands []struct {
			Path []string `json:"path"`
		} `json:"commands"`
	}
	if err := json.Unmarshal([]byte(c.stdout), &catalogue); err != nil || len(catalogue.Commands) == 0 {
		t.Fatalf("help --json gives %d commands (%v): UNKNOWN", len(catalogue.Commands), err)
	}
	for _, command := range catalogue.Commands {
		if len(command.Path) > 0 && slices.Contains(retiredWords, command.Path[0]) {
			t.Errorf("help --json lists the retired path %q", command.Path)
		}
	}
}

var helpEntry = regexp.MustCompile(`(?m)^\s+(\S+)\s`)

func helpListsNoRetiredWord(t *testing.T, c argsCall) {
	t.Helper()
	entries := helpEntry.FindAllStringSubmatch(c.stdout, -1)
	if len(entries) == 0 {
		t.Fatalf("the help lists no entry: UNKNOWN\n%s", c.stdout)
	}
	for _, entry := range entries {
		if slices.Contains(retiredWords, entry[1]) {
			t.Errorf("the help lists the retired word %q", entry[1])
		}
	}
}

var secretWord = regexp.MustCompile(`(?i)(^|[^a-z])(token|password|secret|seed|bearer|credential)s?([^a-z]|$)`)

var secretName = regexp.MustCompile(`(^|-)(token|password|secret|seed|bearer|credential)$`)

// TestNoFlagTakesASecret is row E9 of cases13-E (parent R4, parent line 92): no flag of envoy help
// --json is named, or ends in, token, password, secret, seed, bearer or credential, and no flag that
// takes a value has a description that names one (a bool flag takes no value). The control plants
// --token and a string --auth that takes a bearer on session send, beside a bool flag that names a
// credential.
func TestNoFlagTakesASecret(t *testing.T) {
	t.Parallel()
	bin := cmdtest.Build(t, "envoy", "testhooks")
	rig := newArgsRig(t, true)
	c := runArgs(t, bin, rig.env, "help", "--json")
	if c.exit != 0 {
		t.Fatalf("help --json: exit %d\nstderr:\n%s", c.exit, c.stderr)
	}
	found, flags := secretFlags(t, c.stdout)
	if flags == 0 {
		t.Fatalf("help --json lists no flag: UNKNOWN\n%s", c.stdout)
	}
	for _, flag := range found {
		t.Errorf("the flag %s takes a secret", flag)
	}
	t.Logf("%d flags of help --json read", flags)
	planted := `{"commands":[{"path":["session","send"],"flags":[{"name":"message","description":"The message text."},{"name":"token","description":"A value."},{"name":"auth","type":"string","description":"The bearer to send."},{"name":"self","type":"bool","description":"Show the credential session."}]}]}`
	if found, _ := secretFlags(t, planted); !slices.Equal(found, []string{"envoy session send --token", "envoy session send --auth"}) {
		t.Errorf("the control found %q, want the planted --token and --auth", found)
	}
}

func secretFlags(t *testing.T, catalogueJSON string) ([]string, int) {
	t.Helper()
	var catalogue struct {
		Commands []struct {
			Path  []string `json:"path"`
			Flags []struct {
				Name        string `json:"name"`
				Type        string `json:"type"`
				Description string `json:"description"`
			} `json:"flags"`
		} `json:"commands"`
	}
	if err := json.Unmarshal([]byte(catalogueJSON), &catalogue); err != nil {
		t.Fatalf("help --json: %v", err)
	}
	var found []string
	flags := 0
	for _, command := range catalogue.Commands {
		for _, flag := range command.Flags {
			flags++
			if secretName.MatchString(flag.Name) || flag.Type != "bool" && secretWord.MatchString(flag.Description) {
				found = append(found, "envoy "+strings.Join(command.Path, " ")+" --"+flag.Name)
			}
		}
	}
	return found, flags
}
