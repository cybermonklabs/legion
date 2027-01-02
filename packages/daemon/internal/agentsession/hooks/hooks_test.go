package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// fixtureEnv names the hook fixture's runfile under Bazel (BUILD.bazel); go test builds it.
const fixtureEnv = "LEGION_HOOKFIXTURE"

var fixtureBuild struct {
	once      sync.Once
	dir, path string
	err       error
}

func TestMain(m *testing.M) {
	code := m.Run()
	if fixtureBuild.dir != "" {
		if err := os.RemoveAll(fixtureBuild.dir); err != nil {
			fmt.Fprintln(os.Stderr, "remove the built hook fixture:", err)
			code = max(code, 1)
		}
	}
	os.Exit(code)
}

// fixture is the path of the hook fixture binary (e2e/hookfixture).
func fixture(t *testing.T) string {
	t.Helper()
	if path := os.Getenv(fixtureEnv); path != "" {
		if !filepath.IsAbs(path) {
			path = filepath.Join(os.Getenv("TEST_SRCDIR"), path)
		}
		return path
	}
	fixtureBuild.once.Do(func() {
		dir, err := os.MkdirTemp("", "hookfixture-")
		if err != nil {
			fixtureBuild.err = err
			return
		}
		fixtureBuild.dir, fixtureBuild.path = dir, filepath.Join(dir, "hookfixture")
		if out, err := exec.Command("go", "build", "-o", fixtureBuild.path, "../e2e/hookfixture").CombinedOutput(); err != nil {
			fixtureBuild.err = fmt.Errorf("go build the hook fixture: %v\n%s", err, out)
		}
	})
	if fixtureBuild.err != nil {
		t.Fatal(fixtureBuild.err)
	}
	return fixtureBuild.path
}

// hook is an exec-form spec of ev that runs the fixture with args.
func hook(t *testing.T, ev Event, args ...string) Spec {
	t.Helper()
	return Spec{ID: "a1b2c3d4e5f6", Source: Source{Kind: SourceDeployment, Name: "test"}, Event: ev, Type: TypeCommand,
		Command: fixture(t), Args: args, Timeout: MaxTimeout, Placement: PlacementExecutor}
}

var (
	rootID   = uuid.MustParse("11111111-1111-4111-8111-111111111111")
	parentID = uuid.MustParse("22222222-2222-4222-8222-222222222222")
	childID  = uuid.MustParse("33333333-3333-4333-8333-333333333333")
)

// writeCall is a child session's write of /w/x.txt, the call the tool-event tests run hooks for.
func writeCall(ev Event) []byte {
	parent := parentID
	return Input(ev, InputCtx{
		Session: childID, Root: rootID, Parent: &parent, Agent: "worker", Turn: 3,
		Tools: []string{"bash", "write"}, Cwd: "/w", Source: "startup", LastMessage: "done",
		Call: &Call{Name: "write", Args: json.RawMessage(`{"path":"/w/x.txt","content":"y"}`), ID: "t3s1_abc",
			Result: json.RawMessage(`{"content":[{"type":"text","text":"wrote 1 byte"}]}`)},
	})
}

func run(t *testing.T, s Spec, input []byte) Output {
	t.Helper()
	return Run(context.Background(), s, input, Env{Session: childID, Root: rootID, HookID: s.ID}, t.TempDir(), nil)
}

// TestParseTable runs the fixture for each cell of Claude Code's output rules
// (https://code.claude.com/docs/en/hooks.md#exit-code-output and each event's decision control),
// as the harness keeps them, and reads its run.
func TestParseTable(t *testing.T) {
	t.Parallel()
	refused := "PreToolUse hook a1b2c3d4e5f6 (test) failed: "
	for _, row := range []struct {
		name    string
		ev      Event
		args    []string
		timeout time.Duration
		status  string
		verdict string
		reason  string // a prefix of the decision's reason
		context string
		ignored []string
	}{
		{"pre/exit 0 no JSON", PreToolUse, []string{"allow"}, 0, StatusOK, VerdictAllow, "", "", nil},
		{"pre/permissionDecision allow", PreToolUse, []string{"print", "0", `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow"}}`}, 0, StatusOK, VerdictAllow, "", "", nil},
		{"pre/legacy approve", PreToolUse, []string{"print", "0", `{"decision":"approve"}`}, 0, StatusOK, VerdictAllow, "", "", nil},
		{"pre/additionalContext", PreToolUse, []string{"context", "a note"}, 0, StatusOK, VerdictAllow, "", "a note", nil},
		{"pre/exit 2", PreToolUse, []string{"exit2", "not here"}, 0, StatusDenied, VerdictDeny, "not here", "", nil},
		{"pre/exit 2 with a JSON reason", PreToolUse, []string{"print", "2", `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"the JSON's"}}`, "stderr's"}, 0, StatusDenied, VerdictDeny, "the JSON's", "", nil},
		{"pre/exit 2 with allow JSON", PreToolUse, []string{"print", "2", `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow"}}`, "still no"}, 0, StatusDenied, VerdictDeny, "still no", "", nil},
		{"pre/permissionDecision deny", PreToolUse, []string{"deny", "guarded"}, 0, StatusDenied, VerdictDeny, "guarded", "", nil},
		{"pre/legacy block", PreToolUse, []string{"print", "0", `{"decision":"block","reason":"legacy no"}`}, 0, StatusDenied, VerdictDeny, "legacy no", "", nil},
		{"pre/ask", PreToolUse, []string{"print", "0", `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"ask"}}`}, 0, StatusFailed, VerdictDeny, refused + `it asked for permissionDecision "ask"`, "", nil},
		{"pre/defer", PreToolUse, []string{"print", "0", `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"defer"}}`}, 0, StatusFailed, VerdictDeny, refused + `it asked for permissionDecision "defer"`, "", nil},
		{"pre/updatedInput", PreToolUse, []string{"print", "0", `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow","updatedInput":{"path":"/tmp/y"}}}`}, 0, StatusFailed, VerdictDeny, refused + "it asked for updatedInput", "", nil},
		{"pre/continue false", PreToolUse, []string{"print", "0", `{"continue":false,"stopReason":"halt"}`}, 0, StatusFailed, VerdictDeny, refused + "it asked for continue false", "", nil},
		{"pre/crash", PreToolUse, []string{"crash"}, 0, StatusFailed, VerdictDeny, refused + "it exited 1: boom", "", nil},
		{"pre/json-exit1", PreToolUse, []string{"json-exit1"}, 0, StatusFailed, VerdictDeny, refused + "it exited 1", "", nil},
		{"pre/badjson", PreToolUse, []string{"badjson"}, 0, StatusFailed, VerdictDeny, refused + "its stdout starts with {", "", nil},
		{"pre/two objects", PreToolUse, []string{"print", "0", "{\"decision\":\"approve\"}\n{\"decision\":\"approve\"}"}, 0, StatusFailed, VerdictDeny, refused + "its stdout is not one JSON object", "", nil},
		{"pre/lines of empty objects", PreToolUse, []string{"print", "0", "{}\n{}"}, 0, StatusFailed, VerdictDeny, refused + "its stdout is not one JSON object", "", nil},
		{"pre/another event's output", PreToolUse, []string{"print", "0", `{"hookSpecificOutput":{"hookEventName":"PostToolUse","permissionDecision":"allow"}}`}, 0, StatusFailed, VerdictDeny, refused + "its hookSpecificOutput is for PostToolUse", "", nil},
		{"pre/deadline", PreToolUse, []string{"sleep", "5"}, time.Second, StatusTimeout, VerdictDeny, refused + "it timed out after 1s; the call was refused", "", nil},

		{"post/additionalContext", PostToolUse, []string{"context", "LINT: 2 warnings"}, 0, StatusOK, VerdictNone, "", "LINT: 2 warnings", nil},
		{"post/block with reason", PostToolUse, []string{"stop-block", "look again"}, 0, StatusOK, VerdictNone, "", "look again", nil},
		{"post/exit 2", PostToolUse, []string{"exit2", "warned"}, 0, StatusOK, VerdictNone, "", "warned", nil},
		{"post/another exit with JSON", PostToolUse, []string{"print", "1", `{"hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":"fields decide"}}`}, 0, StatusOK, VerdictNone, "", "fields decide", nil},
		{"post/updatedToolOutput", PostToolUse, []string{"print", "0", `{"hookSpecificOutput":{"hookEventName":"PostToolUse","updatedToolOutput":{"stdout":"x"}}}`}, 0, StatusOK, VerdictNone, "", "", []string{"updatedToolOutput"}},
		{"post/updatedMCPToolOutput", PostToolUse, []string{"print", "0", `{"hookSpecificOutput":{"hookEventName":"PostToolUse","updatedMCPToolOutput":[{"type":"text","text":"x"}]}}`}, 0, StatusOK, VerdictNone, "", "", []string{"updatedMCPToolOutput"}},
		{"post/crash", PostToolUse, []string{"crash"}, 0, StatusFailed, VerdictNone, "", "", nil},

		{"stop/block", Stop, []string{"stop-block", "run the tests"}, 0, StatusOK, VerdictContinue, "run the tests", "", nil},
		{"stop/additionalContext", Stop, []string{"context", "one more thing"}, 0, StatusOK, VerdictContinue, "", "one more thing", nil},
		{"stop/exit 2", Stop, []string{"exit2", "keep going"}, 0, StatusOK, VerdictContinue, "keep going", "", nil},
		{"stop/exit 2 with no reason", Stop, []string{"print", "2", "", ""}, 0, StatusOK, VerdictContinue, "it exited 2 and gave no reason", "", nil},
		{"stop/missing script", Stop, []string{"print", "2", "", "/bin/sh: 1: /x/stop.sh: No such file or directory"}, 0, StatusFailed, VerdictNone, "", "", nil},
		{"stop/cannot open", Stop, []string{"print", "2", "", "sh: 0: Can't open /x/stop.sh"}, 0, StatusFailed, VerdictNone, "", "", nil},
		{"stop/continue false", Stop, []string{"print", "0", `{"continue":false,"decision":"block","reason":"no"}`}, 0, StatusOK, VerdictNone, "", "", nil},
		{"stop/crash", Stop, []string{"crash"}, 0, StatusFailed, VerdictNone, "", "", nil},

		{"start/additionalContext", SessionStart, []string{"context", "branch main"}, 0, StatusOK, VerdictNone, "", "branch main", nil},
		{"start/plain stdout", SessionStart, []string{"print", "0", "branch main\n"}, 0, StatusOK, VerdictNone, "", "branch main", nil},
		{"start/lines of empty objects are text", SessionStart, []string{"print", "0", "{}\n{}"}, 0, StatusOK, VerdictNone, "", "{}\n{}", nil},
		{"start/ignored fields", SessionStart, []string{"print", "0", `{"hookSpecificOutput":{"hookEventName":"SessionStart","initialUserMessage":"m","sessionTitle":"t","watchPaths":["/w"],"reloadSkills":true}}`}, 0, StatusOK, VerdictNone, "", "", []string{"initialUserMessage", "sessionTitle", "watchPaths", "reloadSkills"}},

		{"subagent/additionalContext", SubagentStart, []string{"context", "subagent"}, 0, StatusOK, VerdictNone, "", "subagent", nil},
		{"subagent/plain stdout adds nothing", SubagentStart, []string{"print", "0", "plain"}, 0, StatusOK, VerdictNone, "", "", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := hook(t, row.ev, row.args...)
			if row.timeout != 0 {
				s.Timeout = row.timeout
			}
			out := run(t, s, writeCall(row.ev))
			d := Parse(row.ev, s, out)
			if d.Status != row.status || d.Verdict != row.verdict || !strings.HasPrefix(d.Reason, row.reason) ||
				(row.reason == "" && d.Reason != "") || d.Context != row.context || !slices.Equal(d.Ignored, row.ignored) {
				t.Fatalf("Parse = %+v\nwant status %s, verdict %s, reason starting %q, context %q, ignored %q\nrun: exit %d, stdout %q, stderr %q",
					d, row.status, row.verdict, row.reason, row.context, row.ignored, out.Exit, out.Stdout, out.Stderr)
			}
			if d.Hook != s.ID || d.Source != s.Source.Name {
				t.Fatalf("Parse names hook %q of %q, want %q of %q", d.Hook, d.Source, s.ID, s.Source.Name)
			}
		})
	}
	// onFailure "block" makes a failed PostToolUse run add its failure as text, as exit 2 does there,
	// and changes nothing on Stop.
	for _, row := range []struct {
		name    string
		ev      Event
		args    []string
		verdict string
		context string
	}{
		{"post/crash with onFailure block", PostToolUse, []string{"crash"}, VerdictNone, "failed: it exited 1: boom"},
		{"post/json-exit1 with onFailure block", PostToolUse, []string{"print", "1", `{"hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":"fields"}}`}, VerdictNone, "failed: it exited 1"},
		{"post/two objects with onFailure block", PostToolUse, []string{"print", "0", "{\"a\":1}\n{\"b\":2}"}, VerdictNone, "failed: its stdout is not one JSON object"},
		{"stop/crash with onFailure block", Stop, []string{"crash"}, VerdictNone, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := hook(t, row.ev, row.args...)
			s.BlockOnFailure = true
			d := Parse(row.ev, s, run(t, s, writeCall(row.ev)))
			if d.Status != StatusFailed || d.Verdict != row.verdict || !strings.HasPrefix(d.Context, row.context) || (row.context == "" && d.Context != "") {
				t.Fatalf("Parse = %+v, want a failure with verdict %s and context starting %q", d, row.verdict, row.context)
			}
		})
	}
}

// TestCombine reads the decisions of several hooks of one point together.
func TestCombine(t *testing.T) {
	t.Parallel()
	allow := Decision{Status: StatusOK, Verdict: VerdictAllow, Context: "note", Hook: "aaa", Source: "deploy"}
	deny := Decision{Status: StatusDenied, Verdict: VerdictDeny, Reason: "guarded", Hook: "bbb", Source: "full"}
	failed := Decision{Status: StatusFailed, Verdict: VerdictDeny, Reason: "PreToolUse hook ccc (full) failed: it exited 1; the call was refused", Hook: "ccc", Source: "full"}
	if got := Combine(PreToolUse, []Decision{allow}); got.Verdict != VerdictAllow || got.Context != "PreToolUse hook aaa (deploy): note" {
		t.Fatalf("one allow: %+v", got)
	}
	got := Combine(PreToolUse, []Decision{allow, deny, failed})
	want := "PreToolUse hook bbb (full): guarded\nPreToolUse hook ccc (full) failed: it exited 1; the call was refused"
	if got.Verdict != VerdictDeny || got.Status != StatusDenied || got.Reason != want {
		t.Fatalf("allow, deny, failed: %+v\nwant reason %q", got, want)
	}
	if got := Combine(PreToolUse, nil); got.Verdict != VerdictAllow {
		t.Fatalf("no hooks: %+v", got)
	}
	stop := Combine(Stop, []Decision{
		{Status: StatusOK, Verdict: VerdictNone, Hook: "aaa", Source: "deploy"},
		{Status: StatusOK, Verdict: VerdictContinue, Reason: "run the tests", Hook: "bbb", Source: "deploy"},
	})
	if stop.Verdict != VerdictContinue || stop.Reason != "Stop hook bbb (deploy): run the tests" {
		t.Fatalf("stop: %+v", stop)
	}
}

// TestRunDeadline ends a hook at its deadline with its whole process group: the fixture's child
// sleep, which shares the hook's group, is gone too.
func TestRunDeadline(t *testing.T) {
	// Not parallel: it bounds the run's length to a second past its deadline.
	s := hook(t, PreToolUse, "sleep", "10")
	s.Timeout = 2 * time.Second
	out := run(t, s, writeCall(PreToolUse))
	if !out.TimedOut || out.Duration < 2*time.Second || out.Duration > 3*time.Second {
		t.Fatalf("Run = timed out %t after %s, want true within [2s, 3s]; stderr %q", out.TimedOut, out.Duration, out.Stderr)
	}
	var pid int
	if _, err := fmt.Sscanf(string(out.Stderr), "sleeper %d", &pid); err != nil {
		t.Fatalf("the fixture named no sleeper: %q", out.Stderr)
	}
	deadline := time.Now().Add(2 * time.Second)
	for running(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("the hook's child sleep (pid %d) is still running after the hook's deadline", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if d := Parse(PreToolUse, s, out); d.Status != StatusTimeout || d.Verdict != VerdictDeny {
		t.Fatalf("Parse = %+v, want a timeout that denies", d)
	}
}

// running is a process that exists and is not a zombie, read from /proc/<pid>/stat.
func running(pid int) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	end := bytes.LastIndexByte(stat, ')')
	return end < 0 || end+2 >= len(stat) || stat[end+2] != 'Z'
}

// TestTimeoutCap caps a handler's timeout at 30 seconds, Claude Code's default of 600 included.
func TestTimeoutCap(t *testing.T) {
	t.Parallel()
	specs, err := ParseHooks(Source{Kind: SourceDeployment, Name: "test"}, json.RawMessage(`{"PreToolUse":[{"matcher":"Bash","hooks":[
		{"type":"command","command":"guard","timeout":600},
		{"type":"command","command":"guard"},
		{"type":"command","command":"guard","timeout":5},
		{"type":"command","command":"guard","timeout":0.5},
		{"type":"command","command":"guard","timeout":1e10},
		{"type":"command","command":"guard","timeout":1e-10}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	var got []time.Duration
	for _, s := range specs {
		got = append(got, s.Timeout)
	}
	if want := []time.Duration{30 * time.Second, 30 * time.Second, 5 * time.Second, 500 * time.Millisecond, 30 * time.Second, time.Nanosecond}; !slices.Equal(got, want) {
		t.Fatalf("timeouts = %v, want %v", got, want)
	}
}

func TestMatcherGroupRefusesUnknownKey(t *testing.T) {
	t.Parallel()
	src := Source{Kind: SourceDeployment, Name: "test"}
	specs, err := ParseHooks(src, json.RawMessage(`{"PreToolUse":[{"matcher":"Bash","hook":[{"type":"command","command":"true"}]}]}`))
	if err == nil || !strings.Contains(err.Error(), `unknown field "hook"`) || len(specs) != 0 {
		t.Fatalf("matcher group did not refuse unknown key hook: specs=%v, error=%v", specs, err)
	}
	specs, err = ParseHooks(src, json.RawMessage(`{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"true","statusMessage":"Checking Bash"}]}]}`))
	if err != nil || len(specs) != 1 || specs[0].Matcher != "Bash" {
		t.Fatalf("documented matcher and handler status message: specs=%v, error=%v", specs, err)
	}
}

// TestParseHooks reads a hooks object into specs, and refuses one with any part the harness does
// not carry out, naming every such part.
func TestParseHooks(t *testing.T) {
	t.Parallel()
	src := Source{Kind: SourceBundle, Name: "full", Root: "/b", DataDir: "/d"}
	specs, err := ParseHooks(src, json.RawMessage(`{
		"Stop":[{"hooks":[{"type":"command","command":"stop.sh"}]}],
		"PreToolUse":[{"matcher":"Write|Edit","hooks":[
			{"type":"command","command":"guard","args":["--strict"],"onFailure":"block"},
			{"type":"command","command":"guard","args":["--strict"],"legionPlacement":"driver"}]},
			{"matcher":"Write|Edit","hooks":[{"type":"command","command":"guard","args":["--strict"]}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(specs) != 4 || specs[0].Event != PreToolUse || specs[3].Event != Stop || specs[3].Args != nil || specs[0].Args == nil {
		t.Fatalf("specs = %+v", specs)
	}
	if specs[0].Placement != PlacementExecutor || specs[1].Placement != PlacementDriver {
		t.Fatalf("placements = %s, %s", specs[0].Placement, specs[1].Placement)
	}
	if !specs[0].BlockOnFailure || specs[1].BlockOnFailure {
		t.Fatalf("BlockOnFailure = %t, %t; want onFailure block's handler alone", specs[0].BlockOnFailure, specs[1].BlockOnFailure)
	}
	ids := map[string]bool{}
	for _, s := range specs {
		if len(s.ID) != 12 || ids[s.ID] {
			t.Fatalf("spec IDs are not 12 hex digits each, one per handler: %+v", specs)
		}
		ids[s.ID] = true
	}
	again, _ := ParseHooks(src, json.RawMessage(`{"PreToolUse":[{"matcher":"Write|Edit","hooks":[{"type":"command","command":"guard","args":["--strict"]}]}]}`))
	if again[0].ID != specs[0].ID {
		t.Fatalf("one handler at one place gets ID %s, then %s", specs[0].ID, again[0].ID)
	}

	_, err = ParseHooks(src, json.RawMessage(`{
		"UserPromptSubmit":[{"hooks":[{"type":"command","command":"title.sh"}]}],
		"PreToolUse":[{"matcher":"(?<=x)Bash","hooks":[
			{"type":"command","command":"a","if":"Bash(git *)"},
			{"type":"command","command":"a","async":true},
			{"type":"command","command":"a","asyncRewake":true},
			{"type":"http","url":"http://localhost"},
			{"type":"mcp_tool","server":"s","tool":"t"},
			{"type":"prompt","prompt":"p"},
			{"type":"agent","prompt":"p"},
			{"type":"command","command":"a","shell":"powershell"},
			{"type":"command","command":"a","onFailure":"continue"},
			{"type":"command","command":"a","args":["${user_config.token}"]},
			{"type":"legion","name":"no-such-hook"},
			{"type":"command","command":"a","legionToolProcesses":true,"legionPlacement":"driver"}]}],
		"PostToolUse":[{"matcher":"Bash","hooks":[
			{"type":"command","command":"lint","onFailure":"continue"},
			{"type":"command","command":"lint","legionToolProcesses":true}]}]}`))
	var refusal *RefusedError
	if !errors.As(err, &refusal) {
		t.Fatalf("ParseHooks = %v, want a refusal", err)
	}
	want := []string{
		"PreToolUse[0]: matcher \"(?<=x)Bash\" is no regular expression Go can run",
		"PreToolUse[0].hooks[0]: if",
		"PreToolUse[0].hooks[1]: async",
		"PreToolUse[0].hooks[2]: asyncRewake",
		"PreToolUse[0].hooks[3]: type http",
		"PreToolUse[0].hooks[4]: type mcp_tool",
		"PreToolUse[0].hooks[5]: type prompt",
		"PreToolUse[0].hooks[6]: type agent",
		"PreToolUse[0].hooks[7]: shell powershell",
		"PreToolUse[0].hooks[8]: onFailure continue",
		"PreToolUse[0].hooks[9]: ${user_config.*}",
		`PreToolUse[0].hooks[10]: no in-binary hook is named "no-such-hook"`,
		"PreToolUse[0].hooks[11]: legionToolProcesses requires an executor-side PreToolUse command",
		"PostToolUse[0].hooks[1]: legionToolProcesses requires an executor-side PreToolUse command",
		"event UserPromptSubmit",
	}
	for _, part := range want {
		if !slices.ContainsFunc(refusal.Parts, func(p string) bool { return strings.HasPrefix(p, part) }) {
			t.Errorf("the refusal does not name %q:\n%s", part, strings.Join(refusal.Parts, "\n"))
		}
	}
	if len(refusal.Parts) != len(want) {
		t.Errorf("the refusal names %d parts, want %d (PostToolUse's onFailure continue cannot let a call through):\n%s",
			len(refusal.Parts), len(want), strings.Join(refusal.Parts, "\n"))
	}
}

// TestRunMissingCommand refuses the call of a hook that cannot start, and of one whose shell finds
// no script.
func TestRunMissingCommand(t *testing.T) {
	t.Parallel()
	for _, s := range []Spec{
		{ID: "a1b2c3d4e5f6", Source: Source{Name: "test"}, Event: PreToolUse, Type: TypeCommand, Command: "/nonexistent/legion-guard", Args: []string{}},
		{ID: "a1b2c3d4e5f6", Source: Source{Name: "test"}, Event: PreToolUse, Type: TypeCommand, Command: "legion-no-such-guard", Args: []string{"--x"}},
	} {
		out := run(t, s, writeCall(PreToolUse))
		d := Parse(PreToolUse, s, out)
		if !out.StartFailed || d.Status != StatusFailed || d.Verdict != VerdictDeny ||
			!strings.HasPrefix(d.Reason, "PreToolUse hook a1b2c3d4e5f6 (test) failed: it did not start: ") {
			t.Fatalf("%s: Run = %+v, Parse = %+v; want a start failure that refuses the call", s.Command, out, d)
		}
	}
	s := Spec{ID: "a1b2c3d4e5f6", Source: Source{Name: "test"}, Event: PreToolUse, Type: TypeCommand, Command: "/nonexistent/guard.sh"}
	out := run(t, s, writeCall(PreToolUse))
	if d := Parse(PreToolUse, s, out); out.StartFailed || d.Status != StatusFailed || d.Verdict != VerdictDeny || !strings.Contains(d.Reason, "it exited 127") {
		t.Fatalf("shell form: Run = %+v, Parse = %+v; want sh's exit 127 to refuse the call", out, d)
	}
}

// TestRunEnvironment gives a hook the listed variables and no other.
func TestRunEnvironment(t *testing.T) {
	// Not parallel: it calls t.Setenv.
	t.Setenv("LEGION_HOOKS_TEST_ONLY", "leaked")
	parent := parentID
	env := Env{ProjectDir: "/w", PluginRoot: "/b", PluginData: "/d", Session: childID, Root: rootID, Parent: &parent, HookID: "a1b2c3d4e5f6"}
	s := Spec{ID: "a1b2c3d4e5f6", Event: PreToolUse, Type: TypeCommand, Command: "env", Args: []string{}}
	out := Run(context.Background(), s, nil, env, t.TempDir(), nil)
	if out.Exit != 0 {
		t.Fatalf("env: %+v", out)
	}
	got := map[string]string{}
	for line := range strings.Lines(string(out.Stdout)) {
		k, v, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
		got[k] = v
	}
	want := map[string]string{
		"CLAUDE_PROJECT_DIR": "/w", "CLAUDE_PLUGIN_ROOT": "/b", "CLAUDE_PLUGIN_DATA": "/d", "PLUGIN_ROOT": "/b", "PLUGIN_DATA": "/d",
		"LEGION_SESSION_ID": childID.String(), "LEGION_ROOT_SESSION_ID": rootID.String(), "LEGION_PARENT_SESSION_ID": parentID.String(),
		"LEGION_HOOK_ID": "a1b2c3d4e5f6",
	}
	for _, k := range []string{"PATH", "HOME", "LANG", "TZ", "TMPDIR"} {
		if v, ok := os.LookupEnv(k); ok {
			want[k] = v
		}
	}
	if !maps.Equal(got, want) {
		t.Fatalf("the hook's environment is\n%v\nwant\n%v", got, want)
	}

	s.Command, s.Args = "printf", []string{"%s|%s|%s", "${CLAUDE_PROJECT_DIR}", "${CLAUDE_PLUGIN_ROOT}", "${CLAUDE_PLUGIN_DATA}"}
	if out := Run(context.Background(), s, nil, env, t.TempDir(), nil); string(out.Stdout) != "/w|/b|/d" {
		t.Fatalf("an exec-form hook's placeholders came to %q, want /w|/b|/d", out.Stdout)
	}
}

// TestMatch reads matchers as Claude Code does, against the names a harness tool goes by.
func TestMatch(t *testing.T) {
	t.Parallel()
	subjects := []string{"Bash", "bash", "apply_patch", "mcp__srv__echo", "NotebookEdit"}
	for _, row := range []struct {
		matcher string
		want    []string
	}{
		{"Bash", []string{"Bash", "bash"}},
		{"Edit|Write", []string{"apply_patch"}},
		{"Edit, Write", []string{"apply_patch"}},
		{"mcp__srv__.*", []string{"mcp__srv__echo"}},
		{"^Edit$", []string{"apply_patch"}},
		{"Edit.*", []string{"apply_patch", "NotebookEdit"}},
		{"echo", nil},
		{"*", subjects},
		{"", subjects},
	} {
		var got []string
		for _, subject := range subjects {
			if len(Match([]Spec{{Event: PreToolUse, Matcher: row.matcher}}, PreToolUse, subject)) == 1 {
				got = append(got, subject)
			}
		}
		if !slices.Equal(got, row.want) {
			t.Errorf("matcher %q matches %q, want %q", row.matcher, got, row.want)
		}
	}
	specs := []Spec{
		{ID: "start", Event: SessionStart, Matcher: "startup|resume"},
		{ID: "stop", Event: Stop, Matcher: "never"},
		{ID: "child", Event: SubagentStart, Matcher: "^full:reviewer$"},
	}
	for _, row := range []struct {
		ev      Event
		subject string
		want    int
	}{
		{SessionStart, "resume", 1}, {SessionStart, "compact", 0}, {Stop, "", 1}, {SubagentStart, "full:reviewer", 1}, {SubagentStart, "reviewer", 0},
	} {
		if got := len(Match(specs, row.ev, row.subject)); got != row.want {
			t.Errorf("%s %q: %d specs match, want %d", row.ev, row.subject, got, row.want)
		}
	}
}

// TestInputShape gives a hook Claude Code's input on stdin: the fixture-free shell form `cat`
// prints back what the hook read.
func TestInputShape(t *testing.T) {
	t.Parallel()
	read := func(t *testing.T, input []byte) map[string]json.RawMessage {
		t.Helper()
		out := run(t, Spec{ID: "a1b2c3d4e5f6", Event: PreToolUse, Type: TypeCommand, Command: "cat"}, input)
		var got map[string]json.RawMessage
		if err := json.Unmarshal(out.Stdout, &got); err != nil {
			t.Fatalf("the hook read %q: %v", out.Stdout, err)
		}
		return got
	}
	field := func(t *testing.T, got map[string]json.RawMessage, key string) string {
		t.Helper()
		var s string
		if err := json.Unmarshal(got[key], &s); err != nil {
			t.Fatalf("%s = %s: %v", key, got[key], err)
		}
		return s
	}

	got := read(t, writeCall(PreToolUse))
	for key, want := range map[string]string{
		"hook_event_name": "PreToolUse", "tool_name": "Write", "tool_use_id": "t3s1_abc", "session_id": rootID.String(),
		"agent_id": childID.String(), "agent_type": "worker", "cwd": "/w", "permission_mode": "default", "turn_id": childID.String() + ":3",
	} {
		if v := field(t, got, key); v != want {
			t.Errorf("%s = %q, want %q", key, v, want)
		}
	}
	if string(got["tool_input"]) != `{"content":"y","file_path":"/w/x.txt"}` || string(got["legion_tools"]) != `["bash","write"]` {
		t.Errorf("tool_input = %s, legion_tools = %s", got["tool_input"], got["legion_tools"])
	}
	for _, key := range []string{"transcript_path", "tool_response", "source", "stop_hook_active"} {
		if _, ok := got[key]; ok {
			t.Errorf("a PreToolUse input holds %s", key)
		}
	}

	post := read(t, writeCall(PostToolUse))
	if string(post["tool_response"]) != `{"content":[{"text":"wrote 1 byte","type":"text"}]}` {
		t.Errorf("tool_response = %s", post["tool_response"])
	}
	if _, ok := post["legion_tools"]; ok {
		t.Errorf("a PostToolUse input holds legion_tools")
	}
	stop := read(t, writeCall(Stop))
	if string(stop["stop_hook_active"]) != "false" || field(t, stop, "last_assistant_message") != "done" {
		t.Errorf("stop input = %v", stop)
	}
	if start := read(t, writeCall(SessionStart)); field(t, start, "source") != "startup" {
		t.Errorf("session start input = %v", start)
	}

	root := read(t, Input(PreToolUse, InputCtx{Session: rootID, Root: rootID, Agent: "lead",
		Call: &Call{Name: "bash", Args: json.RawMessage(`{"command":"ls","timeout":10}`), ID: "t1s1_x"}}))
	if _, ok := root["agent_id"]; ok || field(t, root, "session_id") != rootID.String() || string(root["tool_input"]) != `{"command":"ls","timeout":10000}` {
		t.Errorf("root bash input = %v", root)
	}
	mcp := read(t, Input(PreToolUse, InputCtx{Session: rootID, Root: rootID,
		Call: &Call{Name: "mcp__srv__echo", Args: json.RawMessage(`{"text":"hi"}`), ID: "t1s1_y"}}))
	if field(t, mcp, "tool_name") != "mcp__srv__echo" || string(mcp["tool_input"]) != `{"text":"hi"}` || string(mcp["mcp_server"]) != `{"name":"srv"}` {
		t.Errorf("mcp input = %v", mcp)
	}

	html := run(t, Spec{ID: "a1b2c3d4e5f6", Event: PostToolUse, Type: TypeCommand, Command: "cat"}, Input(PostToolUse, InputCtx{Session: rootID, Root: rootID,
		Call: &Call{Name: "bash", Args: json.RawMessage(`{"command":"ls \u0026\u0026 echo x > f"}`), ID: "t1s1_z",
			Result: json.RawMessage(`{"content":[{"type":"text","text":"x \u003c y"}]}`)}}))
	mcpHTML := run(t, Spec{ID: "a1b2c3d4e5f6", Event: PreToolUse, Type: TypeCommand, Command: "cat"}, Input(PreToolUse, InputCtx{Session: rootID, Root: rootID,
		Call: &Call{Name: "mcp__srv__echo", Args: json.RawMessage(`{"text":"a \u003e b & c"}`), ID: "t1s1_w"}}))
	for _, want := range []struct{ stdin, text []byte }{
		{html.Stdout, []byte(`"command":"ls && echo x > f"`)},
		{html.Stdout, []byte(`"text":"x < y"`)},
		{mcpHTML.Stdout, []byte(`"text":"a > b & c"`)},
	} {
		if !bytes.Contains(want.stdin, want.text) {
			t.Errorf("the hook read %s, want %s: <, > and & as they are, as Claude Code's JSON.stringify writes them", want.stdin, want.text)
		}
	}
}

func CheckToolInputCoversSchemas(t *testing.T, schemas map[string]json.RawMessage) {
	t.Helper()
	for name := range builtinTools {
		if _, ok := schemas[name]; !ok {
			t.Errorf("hook mapping for %q has no tool in the registry", name)
		}
	}
	for name, schema := range schemas {
		tool, ok := builtinTools[name]
		if !ok {
			t.Errorf("built-in tool %q has no row in the hooks' tool table", name)
			continue
		}
		var s struct {
			Required []string `json:"required"`
		}
		if err := json.Unmarshal(schema, &s); err != nil {
			t.Fatalf("%s's schema: %v", name, err)
		}
		if tool.fields == nil {
			continue
		}
		for _, arg := range s.Required {
			field := arg
			if renamed, ok := tool.rename[arg]; ok {
				field = renamed
			}
			if !slices.Contains(tool.fields, field) {
				t.Errorf("%s's required argument %q reaches hooks as %q, which %s's tool_input does not have (%q)", name, arg, field, tool.name, tool.fields)
			}
		}
	}
}

// TestGoHook runs a hook compiled into the binary under the command hook's contract.
func TestGoHook(t *testing.T) {
	t.Parallel()
	var seen struct {
		sync.Mutex
		ev    Event
		input []byte
	}
	exit2, hang := "test-exit2-"+uuid.NewString(), "test-hang-"+uuid.NewString()
	RegisterGo(exit2, GoFunc(func(_ context.Context, ev Event, input []byte) (Output, error) {
		seen.Lock()
		defer seen.Unlock()
		seen.ev, seen.input = ev, input
		return Output{Exit: 2, Stderr: []byte("not with this tool")}, nil
	}))
	RegisterGo(hang, GoFunc(func(ctx context.Context, _ Event, _ []byte) (Output, error) {
		<-ctx.Done()
		return Output{}, ctx.Err()
	}))
	specs, err := ParseHooks(Source{Kind: SourceDeployment, Name: "test"}, json.RawMessage(fmt.Sprintf(`{"PreToolUse":[{"matcher":"Write","hooks":[
		{"type":"legion","name":%q},{"type":"legion","name":%q,"timeout":0.2}]}]}`, exit2, hang)))
	if err != nil {
		t.Fatal(err)
	}
	if specs[0].Placement != PlacementDriver {
		t.Fatalf("a Go hook's placement is %s, want the driver", specs[0].Placement)
	}
	input := writeCall(PreToolUse)
	goDecision := Parse(PreToolUse, specs[0], run(t, specs[0], input))
	commandHook := hook(t, PreToolUse, "exit2", "not with this tool")
	commandHook.ID = specs[0].ID
	commandDecision := Parse(PreToolUse, commandHook, run(t, commandHook, input))
	if goDecision.Verdict != VerdictDeny || !equalDecisions(goDecision, commandDecision) {
		t.Fatalf("Go hook: %+v\ncommand hook: %+v\nwant the same denial", goDecision, commandDecision)
	}
	seen.Lock()
	if seen.ev != PreToolUse || !bytes.Equal(seen.input, input) {
		t.Errorf("the Go hook read %s %q, want PreToolUse and the hook input", seen.ev, seen.input)
	}
	seen.Unlock()
	if d := Parse(PreToolUse, specs[1], run(t, specs[1], input)); d.Status != StatusTimeout || d.Verdict != VerdictDeny {
		t.Fatalf("a Go hook past its deadline: %+v, want a timeout that denies", d)
	}
}

func equalDecisions(a, b Decision) bool {
	return a.Status == b.Status && a.Verdict == b.Verdict && a.Reason == b.Reason && a.Context == b.Context && slices.Equal(a.Ignored, b.Ignored) && a.Hook == b.Hook
}
