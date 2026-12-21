package dispatchtool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// question and session are the answer every test's calls run in: the question's id and the
// stopped agent's own session, which every call declares as its own.
const (
	question = "dispatch:m-1"
	session  = "ses_tester"
	// token is what the daemon's Dispatch token file holds, which no line the tool logs and no
	// output it answers may carry.
	token = "dsp-fixture-token-never-logged"
)

var bounds = config.AnswerBounds{GHCall: 20 * time.Second, GHOutputChars: 60000, GHCalls: 100}

// fakeRecorder is answer_tool_calls as the tool writes it, with a hook that sees each start.
type fakeRecorder struct {
	mu      sync.Mutex
	rows    map[int]store.AnswerToolCall
	onStart func(store.AnswerToolCall)
}

func (f *fakeRecorder) StartAnswerToolCall(_ context.Context, call store.AnswerToolCall) error {
	f.mu.Lock()
	if _, ok := f.rows[call.Seq]; ok {
		f.mu.Unlock()
		return fmt.Errorf("dispatch call %s.%d %w", call.Question, call.Seq, store.ErrAnswerToolCallRecorded)
	}
	f.rows[call.Seq] = call
	onStart := f.onStart
	f.mu.Unlock()
	if onStart != nil {
		onStart(call)
	}
	return nil
}

func (f *fakeRecorder) FinishAnswerToolCall(_ context.Context, _ string, seq int, result string, exit *int, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[seq]
	if !ok || row.Result != nil {
		return fmt.Errorf("finish dispatch call %d: no started, unfinished call has that number", seq)
	}
	row.Result, row.Exit, row.FinishedAt = &result, exit, &at
	f.rows[seq] = row
	return nil
}

func (f *fakeRecorder) row(seq int) (store.AnswerToolCall, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[seq]
	return row, ok
}

// AnswerToolCall reads a call back by its seq, which makes the recorder the gh tool's too
// (ghtool.Recorder).
func (f *fakeRecorder) AnswerToolCall(_ context.Context, _ string, seq int) (store.AnswerToolCall, bool, error) {
	row, ok := f.row(seq)
	return row, ok, nil
}

// fixture is one answer's dispatch tool over a stand-in dispatch: a shell script in a directory
// of the test's own that writes its arguments (each ended by a NUL), its standard input, the
// environment it was started with (/proc's copy, which no shell adds to) and what its HOME holds
// into the record directory, then prints a line and ends as the script's tail says.
type fixture struct {
	t      *testing.T
	record string
	host   Host
	answer *Answer
	calls  *fakeRecorder
	logs   *bytes.Buffer
}

func newFixture(t *testing.T, tail string) *fixture { return newPlacedFixture(t, tail, Place{}) }

// newPlacedFixture is newFixture's tool opened for an answer the loop posts at place.
func newPlacedFixture(t *testing.T, tail string, place Place) *fixture {
	t.Helper()
	root := t.TempDir()
	f := &fixture{t: t, record: filepath.Join(root, "record"), calls: &fakeRecorder{rows: map[int]store.AnswerToolCall{}}, logs: &bytes.Buffer{}}
	for _, dir := range []string{f.record, filepath.Join(root, "bin"), filepath.Join(root, "bun")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\nrec='" + f.record + "'\n" +
		"printf '%s\\0' \"$@\" > \"$rec/argv\"\n" +
		"cat > \"$rec/stdin\"\n" +
		"cat /proc/$$/environ > \"$rec/environ\"\n" +
		"ls -A \"$HOME\" > \"$rec/home\"\n" +
		"printf 'dispatch ran %s\\n' \"$1\"\n" + tail + "\n"
	dispatch := filepath.Join(root, "bin", "dispatch")
	if err := os.WriteFile(dispatch, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(root, "dispatch-token")
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.host = Host{
		Dispatch: dispatch, BunDir: filepath.Join(root, "bun"), URL: "https://dispatch.internal.example", TokenFile: tokenFile,
		StateDir: filepath.Join(root, "state"), Bounds: bounds, Calls: f.calls, Log: slog.New(slog.NewJSONHandler(f.logs, nil)), Now: time.Now,
	}
	answer, err := Open(f.host, session, question, place)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = answer.Close() })
	f.answer = answer
	return f
}

// args is argv as the model gives it, a JSON array of strings, [] for none.
func args(argv ...string) string {
	data, err := json.Marshal(append([]string{}, argv...))
	if err != nil {
		panic(err)
	}
	return string(data)
}

// run makes the call seq of the answer, its seq also its number among the answer's dispatch calls,
// with argv and stdin, the stand-in's record cleared first.
func (f *fixture) run(seq int, stdin string, argv ...string) Result {
	f.t.Helper()
	f.clear()
	return f.answer.Run(context.Background(), Call{Seq: seq, N: seq, Args: args(argv...), Stdin: stdin})
}

func (f *fixture) clear() {
	f.t.Helper()
	for _, name := range []string{"argv", "stdin", "environ", "home"} {
		if err := os.Remove(filepath.Join(f.record, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			f.t.Fatal(err)
		}
	}
}

// ran is whether the stand-in ran since the record was last cleared.
func (f *fixture) ran() bool {
	_, err := os.Stat(filepath.Join(f.record, "argv"))
	return err == nil
}

// argv is the arguments the stand-in was last run with.
func (f *fixture) argv() []string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.record, "argv"))
	if err != nil {
		f.t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
}

func (f *fixture) file(name string) string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.record, name))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

// logLines are the tool's log lines whose message is msg.
func (f *fixture) logLines(msg string) []map[string]any {
	f.t.Helper()
	var lines []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(f.logs.Bytes()), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal(line, &record); err != nil {
			f.t.Fatalf("log line %s: %v", line, err)
		}
		if record["msg"] == msg {
			lines = append(lines, record)
		}
	}
	return lines
}

// A call runs dispatch with an environment built of nothing of the daemon's own: HOME the
// answer's empty directory under the state directory, the five DISPATCH variables naming the
// stopped agent's session, the daemon's Dispatch, its token file and the answer's own state
// directory, and PATH bun's directory and /bin, which the dispatch shim needs to start bun. No
// variable of the test's own environment reaches it, and its token reaches no output or log line.
func TestACallRunsWithTheEnvironmentTheDaemonBuildsAndNoOther(t *testing.T) {
	t.Setenv("LEGION_FIXTURE_DAEMON_SECRET", "daemon-only")
	t.Setenv("DISPATCH_TOKEN", "a-token-of-the-daemons-own")
	f := newFixture(t, "")
	got := f.run(1, "", "read", "LEGION-9")
	if !got.Ran || got.Exit != 0 || got.Output != "dispatch ran read\n" {
		t.Fatalf("the call = %+v; want it run, exit 0, with the stand-in's line", got)
	}
	dir := filepath.Join(f.host.StateDir, "answers", "dispatch:m-1", "dispatch")
	want := []string{
		"DISPATCH_HOST=omp",
		"DISPATCH_SESSION_ID=" + session,
		"DISPATCH_STATE_DIR=" + filepath.Join(dir, "state"),
		"DISPATCH_TOKEN_FILE=" + f.host.TokenFile,
		"DISPATCH_URL=https://dispatch.internal.example",
		"HOME=" + filepath.Join(dir, "home"),
		"PATH=" + f.host.BunDir + ":/bin",
	}
	env := strings.Split(strings.TrimSuffix(f.file("environ"), "\x00"), "\x00")
	slices.Sort(env)
	if !slices.Equal(env, want) {
		t.Errorf("dispatch ran with the environment\n%s\nwant exactly\n%s", strings.Join(env, "\n"), strings.Join(want, "\n"))
	}
	if home := f.file("home"); home != "" {
		t.Errorf("HOME held %q as the call ran; want it empty", home)
	}
	if strings.Contains(f.logs.String(), token) || strings.Contains(got.Output, token) {
		t.Errorf("the token reached the log or the output: %s", f.logs.String())
	}
}

// Each of the sixteen reads and the two writes the tool runs reaches dispatch as the model gave
// it, the write's mark aside.
func TestEachReadAndEachWriteRuns(t *testing.T) {
	f := newFixture(t, "")
	if len(ReadCommands) != 16 || len(WriteCommands) != 2 {
		t.Fatalf("the tool runs %d reads and %d writes, want 16 and 2: %v %v", len(ReadCommands), len(WriteCommands), ReadCommands, WriteCommands)
	}
	for i, command := range slices.Concat(ReadCommands, WriteCommands) {
		got := f.run(i+1, "", command, "--help")
		if !got.Ran || got.Exit != 0 || !f.ran() || f.argv()[0] != command {
			t.Errorf("dispatch %s = %+v, ran %t; want it run", command, got, f.ran())
		}
	}
}

// A command outside the tool's lists is refused before dispatch starts, with the reason the model
// reads: the daemon runs only those for a stopped agent, whose session holds no claim. One the
// dispatch command adds later is refused as well, since the tool keeps a list of what it runs and
// none of what it refuses.
func TestACommandOutsideTheListsIsRefusedBeforeItRuns(t *testing.T) {
	f := newFixture(t, "")
	for i, argv := range [][]string{
		{"issue-update", "--issue", "LEGION-9", "--status", "done"},
		{"claim", "--issue", "LEGION-9"},
		{"ask", "--issue", "LEGION-9", "--question", "Which?"},
		{"doc-edit", "--issue", "LEGION-9", "--edits-json", "[]"},
		{"issue-archive-everything", "--issue", "LEGION-9"},
		{"--help"},
		{},
	} {
		seq := i + 1
		got := f.run(seq, "", argv...)
		if got.Ran || got.Exit != -1 || !strings.HasPrefix(got.Output, "refused: ") || !strings.Contains(got.Output, "holds no claim") {
			t.Errorf("dispatch %q = %+v; want a refusal naming why", argv, got)
		}
		if f.ran() {
			t.Errorf("dispatch %q ran the command", argv)
		}
		row, ok := f.calls.row(seq)
		if !ok || row.Tool != store.ToolDispatch || row.Result == nil || *row.Result != got.Output || row.Exit != nil {
			t.Errorf("dispatch %q is recorded as %+v (%t); want its refusal, no exit", argv, row, ok)
		}
		if lines := f.logLines("answers: dispatch"); len(lines) != seq || lines[seq-1]["refused"] != got.Output {
			t.Errorf("dispatch %q logged %v; want one line naming its refusal", argv, lines)
		}
	}
}

// `dispatch message` and `dispatch send-to-agent`, which the CLI offers, are refused before
// dispatch starts, as every command outside the tool's lists is, whatever they name and wherever
// their values come from: the refusal names the writes the tool runs, a comment among them, and is
// recorded and logged as no write.
func TestMessageAndSendToAgentAreRefusedBeforeTheyRun(t *testing.T) {
	f := newFixture(t, "")
	for i, c := range []struct {
		stdin string
		argv  []string
	}{
		{"", []string{"message", "--issue", "LEGION-9", "--body", "Plum."}},
		{"", []string{"message", "--in-reply-to", "d0000000-0000-4000-8000-000000000001", "--body=Plum."}},
		{"", []string{"send-to-agent", "--session", "ses_asker", "--body", "Plum.", "--delivery", "btw"}},
		{"ses_asker", []string{"send-to-agent", "--session-file", "-", "--body", "Plum.", "--delivery", "aside"}},
	} {
		seq := i + 1
		got := f.run(seq, c.stdin, c.argv...)
		refused := "refused: `dispatch " + c.argv[0] + "` is none of the commands this tool runs. "
		if got.Ran || got.Exit != -1 || f.ran() || !strings.HasPrefix(got.Output, refused) || !strings.Contains(got.Output, "the writes comment, resolve-comment") {
			t.Errorf("dispatch %q = %+v, ran %t; want it refused before it ran, naming the writes the tool runs", c.argv, got, f.ran())
			continue
		}
		row, ok := f.calls.row(seq)
		if !ok || !row.RefusedBeforeRun() || len(Writes([]store.AnswerToolCall{row})) != 0 {
			t.Errorf("dispatch %q is recorded as %+v (%t); want its refusal, no exit, no write", c.argv, row, ok)
		}
		if lines := f.logLines("answers: dispatch"); len(lines) != seq || lines[seq-1]["ran"] != false || lines[seq-1]["refused"] != got.Output {
			t.Errorf("dispatch %q logged %v; want a line reading ran false with its refusal", c.argv, lines)
		}
	}
}

// An option that reads a file of the daemon's host is refused for every command, in either of its
// forms, as is a picture to upload: the daemon hands dispatch no file of its host. The call's
// stdin is the one input a `-` reads.
func TestAFileOfTheHostIsRefusedAndStdinIsTheCallsInput(t *testing.T) {
	f := newFixture(t, "")
	for i, argv := range [][]string{
		{"comment", "--issue", "LEGION-9", "--body-file", "/etc/passwd"},
		{"comment", "--issue", "LEGION-9", "--body-file=/x"},
		{"read", "--payload-json-file", "x"},
		{"read", "--issue-file"},
		{"resolve-comment", "--comment", "c-1", "--image", "/etc/hostname"},
		{"comment", "--issue", "LEGION-9", "--body", "See.", "--image=/etc/hostname"},
	} {
		got := f.run(i+1, "", argv...)
		if got.Ran || !strings.HasPrefix(got.Output, "refused: ") || !strings.Contains(got.Output, "file of the daemon's host") {
			t.Errorf("dispatch %q = %+v; want a refusal naming the host's file", argv, got)
		}
		if f.ran() {
			t.Errorf("dispatch %q ran the command", argv)
		}
	}
	got := f.run(7, "LEGION-9", "read", "--issue-file", "-")
	if !got.Ran || f.file("stdin") != "LEGION-9" || !slices.Equal(f.argv(), []string{"read", "--issue-file", "-"}) {
		t.Errorf("a read of stdin = %+v, argv %q, stdin %q; want it run on the call's stdin, unchanged", got, f.argv(), f.file("stdin"))
	}
	got = f.run(8, "", "read", "--issue-file=-")
	if !got.Ran || f.file("stdin") != "" {
		t.Errorf("a read of an empty stdin = %+v, stdin %q; want it run on none", got, f.file("stdin"))
	}
}

// Every body a comment posts carries the loop's mark, whether it is given in --body, in --body=, or
// on stdin under --body-file -, so the loop answers nothing its own tool posted; a read and a
// resolution run as they are given.
func TestWhatTheToolPostsCarriesTheLoopsMark(t *testing.T) {
	f := newFixture(t, "")
	mark := "\n\n<!-- legion-answer:dispatch:m-1." // the call's seq and the marker's end follow
	got := f.run(1, "", "comment", "--issue", "LEGION-12", "--body", "Plum.")
	if want := []string{"comment", "--issue", "LEGION-12", "--body", "Plum." + mark + "1 -->"}; !got.Ran || !slices.Equal(f.argv(), want) {
		t.Errorf("a comment ran with %q; want %q", f.argv(), want)
	}
	f.run(2, "", "comment", "--issue", "LEGION-12", "--body=Plum.")
	if want := []string{"comment", "--issue", "LEGION-12", "--body=Plum." + mark + "2 -->"}; !slices.Equal(f.argv(), want) {
		t.Errorf("a comment ran with %q; want %q", f.argv(), want)
	}
	f.run(3, "Plum, from stdin.", "comment", "--reply-to", "c-1", "--body-file", "-")
	if want := "Plum, from stdin." + mark + "3 -->"; f.file("stdin") != want || !slices.Equal(f.argv(), []string{"comment", "--reply-to", "c-1", "--body-file", "-"}) {
		t.Errorf("a reply ran with %q on stdin %q; want the body %q", f.argv(), f.file("stdin"), want)
	}
	f.run(4, "Plum.", "comment", "--issue", "LEGION-12", "--body-file=-")
	if want := "Plum." + mark + "4 -->"; f.file("stdin") != want {
		t.Errorf("a comment's stdin %q; want %q", f.file("stdin"), want)
	}
	f.run(5, "", "read", "LEGION-12", "--events")
	if want := []string{"read", "LEGION-12", "--events"}; !slices.Equal(f.argv(), want) || f.file("stdin") != "" {
		t.Errorf("a read ran with %q, stdin %q; want %q as given", f.argv(), f.file("stdin"), want)
	}
	f.run(6, "", "resolve-comment", "--comment", "c-1")
	if want := []string{"resolve-comment", "--comment", "c-1"}; !slices.Equal(f.argv(), want) {
		t.Errorf("a resolution ran with %q; want %q as given", f.argv(), want)
	}
}

// EventBodyMax is Dispatch's own bound on the body an event carries whole, as packages/contracts
// declares it (DISPATCH_EVENT_BODY_MAX), which no package the daemon may import exports.
func TestEventBodyMaxIsDispatchsOwn(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "src", "dispatch-tools-constants.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("export const DISPATCH_EVENT_BODY_MAX = %d;", EventBodyMax); !strings.Contains(string(source), want) {
		t.Fatalf("packages/contracts/src/dispatch-tools-constants.ts declares no %q; want EventBodyMax to be Dispatch's bound", want)
	}
}

// A body the tool posts reaches the Dispatch event of it with the loop's mark, which the loop reads
// there (EventBodyMax): a body that fits with its mark to the unit runs, and one a unit longer is
// refused before dispatch starts, naming the bound and the most the body may be, whether it is
// given in --body, in --body= or on stdin, a character outside the Basic Multilingual Plane
// counting the two units of its surrogate pair.
func TestABodyTooLongForItsMarkIsRefused(t *testing.T) {
	f := newFixture(t, "")
	room := EventBodyMax - Units16(Mark(question, 1)) // every seq below makes a mark of one length
	flag := func(f *fixture) string { return f.argv()[4] }
	inline := func(f *fixture) string { return strings.TrimPrefix(f.argv()[3], "--body=") }
	stdin := func(f *fixture) string { return f.file("stdin") }
	for i, c := range []struct {
		stdin  string
		argv   []string
		fits   bool
		posted func(*fixture) string
	}{
		{"", []string{"comment", "--issue", "LEGION-9", "--body", strings.Repeat("a", room)}, true, flag},
		{"", []string{"comment", "--issue", "LEGION-9", "--body", strings.Repeat("a", room+1)}, false, flag},
		{"", []string{"comment", "--issue", "LEGION-9", "--body=" + strings.Repeat("a", room-2) + "𝄞"}, true, inline},
		{"", []string{"comment", "--issue", "LEGION-9", "--body=" + strings.Repeat("a", room-1) + "𝄞"}, false, inline},
		{strings.Repeat("a", room), []string{"comment", "--reply-to", "c-1", "--body-file", "-"}, true, stdin},
		{strings.Repeat("a", room+1), []string{"comment", "--reply-to", "c-1", "--body-file", "-"}, false, stdin},
	} {
		seq := i + 1
		got := f.run(seq, c.stdin, c.argv...)
		if c.fits {
			if posted := c.posted(f); !got.Ran || Units16(posted) != EventBodyMax || !strings.HasSuffix(posted, Mark(question, seq)) {
				t.Errorf("call %d (%s) = %+v, posting %d units; want it run, its body with its mark at the bound of %d", seq, c.argv[0], got, Units16(posted), EventBodyMax)
			}
			continue
		}
		limit, most := fmt.Sprintf("the %d characters a Dispatch event carries", EventBodyMax), fmt.Sprintf("at most %d characters", room)
		if got.Ran || f.ran() || !strings.HasPrefix(got.Output, "refused: ") || !strings.Contains(got.Output, limit) || !strings.Contains(got.Output, most) {
			t.Errorf("call %d (%s) = %+v, ran %t; want it refused before dispatch starts, naming %q and %q", seq, c.argv[0], got, f.ran(), limit, most)
		}
	}
}

// An answer makes at most gh_calls dispatch calls, counted apart from its gh calls: the call's
// number among the answer's dispatch calls, an earlier run's counted, is what the bound reads, not
// its seq among every call of the answer. The call past it is refused with the bound, dispatch
// never started.
func TestTheCallPastTheBoundIsRefused(t *testing.T) {
	f := newFixture(t, "")
	capped := Call{Args: args("whoami")}
	f.answer.host.Bounds = config.AnswerBounds{GHCall: 20 * time.Second, GHOutputChars: 100, GHCalls: 2}
	for _, c := range []struct{ seq, n int }{{4, 1}, {7, 2}, {8, 3}} {
		f.clear()
		capped.Seq, capped.N = c.seq, c.n
		got := f.answer.Run(context.Background(), capped)
		switch {
		case c.n <= 2 && (!got.Ran || !f.ran()):
			t.Errorf("dispatch call %d (seq %d) of 2 = %+v; want it run", c.n, c.seq, got)
		case c.n == 3 && (got.Ran || f.ran() || !strings.Contains(got.Output, "this answer has made its 2 dispatch calls")):
			t.Errorf("dispatch call 3 of 2 = %+v, ran %t; want it refused with the bound", got, f.ran())
		}
	}
}

// What dispatch prints reaches the model cut at gh_output_chars characters, with the note gh's
// output is cut with; a call past gh_seconds is ended, its whole process group, with the bound's
// note, and recorded finished; and an exit is dispatch's own.
func TestOutputIsCutAndASlowCallIsEnded(t *testing.T) {
	f := newFixture(t, "printf '%s' 'éééééééééééééééééééééééééééééé'\nexit 1")
	f.answer.host.Bounds = config.AnswerBounds{GHCall: 20 * time.Second, GHOutputChars: 10, GHCalls: 5}
	got := f.run(1, "", "search", "--query", "plum")
	if want := "dispatch r\n[cut: 40 more characters]"; got.Output != want || got.Exit != 1 || !got.Ran {
		t.Errorf("a long answer = %+v; want %q, exit 1", got, want)
	}

	slow := newFixture(t, "sleep 60")
	slow.answer.host.Bounds = config.AnswerBounds{GHCall: 2 * time.Second, GHOutputChars: 100, GHCalls: 5}
	start := time.Now()
	got = slow.run(1, "", "read", "LEGION-9")
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Errorf("a dispatch sleeping a minute under a 2s bound returned after %s", elapsed)
	}
	if !got.Ran || !strings.Contains(got.Output, "[stopped: dispatch ran past its 2s bound (answers.bounds.gh_seconds)]") {
		t.Errorf("a slow dispatch = %+v; want it ended with the note", got)
	}
	if row, _ := slow.calls.row(1); row.Result == nil || row.Exit == nil {
		t.Errorf("the ended call is recorded as %+v; want it finished", row)
	}
}

// A refusal is cut at gh_output_chars as dispatch's output is: a file of the host named at more
// length than the bound, which the refusal quotes, gives a result, a record and an `answers:
// dispatch` line holding the refusal's first gh_output_chars characters and the cut's note.
func TestARefusalIsCutAtTheOutputBound(t *testing.T) {
	const limit = 100
	f := newFixture(t, "")
	f.answer.host.Bounds = config.AnswerBounds{GHCall: 20 * time.Second, GHOutputChars: limit, GHCalls: 5}
	file := "/" + strings.Repeat("é", 2*limit)
	got := f.run(1, "", "comment", "--issue", "LEGION-9", "--body-file", file)
	whole := []rune(store.RefusedPrefix + fmt.Sprintf(fileRefusal, "--body-file "+file))
	want := string(whole[:limit]) + fmt.Sprintf("\n[cut: %d more characters]", len(whole)-limit)
	if got.Ran || got.Exit != -1 || f.ran() {
		t.Fatalf("the call = %+v, ran %t; want it refused, dispatch never started", got, f.ran())
	}
	row, ok := f.calls.row(1)
	if !ok || row.Result == nil || !row.RefusedBeforeRun() {
		t.Fatalf("the call is recorded as %+v (%t); want its refusal and no exit", row, ok)
	}
	lines := f.logLines("answers: dispatch")
	if len(lines) != 1 {
		t.Fatalf("%d answers: dispatch lines, want 1: %s", len(lines), f.logs.String())
	}
	refused, _ := lines[0]["refused"].(string)
	for what, held := range map[string]string{"the result": got.Output, "the record": *row.Result, "the log line": refused} {
		if held != want {
			t.Errorf("%s holds %q, want %q", what, held, want)
		}
	}
}

// Each call is recorded as the dispatch tool's, with no App and no owner, before dispatch starts,
// with its arguments as run, and finished after with what the model read and dispatch's exit.
// Its one `answers: dispatch` line names the question, the seq, the session it ran as, the command
// and the exit.
func TestEachCallIsRecordedBeforeItRunsAndFinishedAfterAndLogged(t *testing.T) {
	f := newFixture(t, "exit 3")
	var ranAtStart []bool
	f.calls.onStart = func(store.AnswerToolCall) { ranAtStart = append(ranAtStart, f.ran()) }
	got := f.run(1, "", "comment", "--issue", "LEGION-12", "--body", "Plum.")
	if got.Exit != 3 || !got.Ran {
		t.Fatalf("the call = %+v; want it run, exit 3", got)
	}
	if !slices.Equal(ranAtStart, []bool{false}) {
		t.Errorf("dispatch had run when the call's start was recorded (%v); want it recorded first", ranAtStart)
	}
	row, ok := f.calls.row(1)
	if !ok || row.Tool != store.ToolDispatch || row.App != "" || row.Owner != "" || !slices.Equal(row.Args, f.argv()) ||
		row.Result == nil || *row.Result != got.Output || row.Exit == nil || *row.Exit != 3 || row.FinishedAt == nil {
		t.Errorf("the call is recorded as %+v; want the dispatch tool's, no App or owner, its arguments as run, finished with exit 3", row)
	}
	lines := f.logLines("answers: dispatch")
	if len(lines) != 1 {
		t.Fatalf("%d answers: dispatch lines, want 1: %s", len(lines), f.logs.String())
	}
	for key, want := range map[string]any{"question": question, "seq": 1.0, "session": session, "command": "comment", "exit": 3.0, "ran": true} {
		if lines[0][key] != want {
			t.Errorf("the line's %s is %v, want %v", key, lines[0][key], want)
		}
	}
	if _, refused := lines[0]["refused"]; refused {
		t.Errorf("the line of a call that ran names a refusal: %v", lines[0])
	}
}

// Close removes the answer's directory, its HOME and state with it.
func TestCloseRemovesTheAnswersDirectory(t *testing.T) {
	f := newFixture(t, "")
	f.run(1, "", "whoami")
	dir := filepath.Join(f.host.StateDir, "answers", "dispatch:m-1", "dispatch")
	if _, err := os.Stat(filepath.Join(dir, "home")); err != nil {
		t.Fatalf("the answer's HOME before Close: %v", err)
	}
	if err := f.answer.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the answer's directory after Close: %v; want it gone", err)
	}
}

// The question's directory holds one directory for each tool of its answer, and goes with the
// last of them to close, whichever that is: the first to close leaves the other's directory where
// it is, and the last removes the question's directory with its own, so an answered question
// leaves no directory under answers/.
func TestTheLastToolToCloseRemovesTheQuestionsDirectory(t *testing.T) {
	f := newFixture(t, "")
	questionDir := filepath.Join(f.host.StateDir, "answers", "dispatch:m-1")
	ghHost := ghtool.Host{
		GH: "/opt/gh/gh", Legion: "/opt/legion/legion", StateDir: f.host.StateDir, LeakCheck: ghtool.MachineLeakCheck{},
		Calls: f.calls, Log: slog.New(slog.DiscardHandler), Now: time.Now,
		Credential: func(context.Context, string, claim.Role, ghrepo.Repository) (ghconfig.Bundle, error) {
			return ghconfig.Bundle{Default: "acme", Dirs: map[string]ghconfig.Rendered{"acme": ghconfig.Render("ghs_x", "implement", time.Now().Add(time.Hour))}}, nil
		},
	}
	agent := ghtool.Agent{Issue: "LEG-1", Role: claim.RoleImplementer, Session: session, Phase: "implement", Repository: ghrepo.MustParse("acme/widgets")}
	for _, dispatchFirst := range []bool{true, false} {
		gh, err := ghtool.Open(context.Background(), ghHost, agent, question)
		if err != nil {
			t.Fatal(err)
		}
		dispatch, err := Open(f.host, session, question, Place{})
		if err != nil {
			t.Fatal(err)
		}
		first, last, other := io.Closer(dispatch), io.Closer(gh), "gh"
		if !dispatchFirst {
			first, last, other = gh, dispatch, "dispatch"
		}
		if err := first.Close(); err != nil {
			t.Fatal(err)
		}
		if entries, err := os.ReadDir(questionDir); err != nil || len(entries) != 1 || entries[0].Name() != other {
			t.Fatalf("the question's directory after the first Close = %v, %v; want it holding %s alone", entries, err, other)
		}
		if err := last.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(questionDir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the question's directory after both tools closed (dispatch first: %t) = %v, want it gone", dispatchFirst, err)
		}
	}
}

// Writes are the dispatch calls a question's record holds that ran, or may have, a write: every
// command but the dispatch command's reads, one the daemon stopped during and one the tool does
// not know among them, and no call it refused before dispatch started, no read, no write's help
// or dry run, which post nothing, and no gh call.
func TestWritesAreTheDispatchCallsThatRanAWrite(t *testing.T) {
	ok, failed := 0, 1
	posted, refused := "posted", "refused: `dispatch claim` is none of the commands this tool runs"
	calls := []store.AnswerToolCall{
		{Seq: 1, Tool: store.ToolGH, Args: []string{"pr", "comment", "7", "--body", "x"}, Owner: "acme", Result: &posted, Exit: &ok},
		{Seq: 2, Tool: store.ToolDispatch, Args: []string{"read", "LEGION-9"}, Result: &posted, Exit: &ok},
		{Seq: 3, Tool: store.ToolDispatch, Args: []string{"comment", "--issue", "LEGION-9", "--body", "x"}, Result: &posted, Exit: &ok},
		{Seq: 4, Tool: store.ToolDispatch, Args: []string{"claim", "--issue", "LEGION-9"}, Result: &refused},
		{Seq: 5, Tool: store.ToolDispatch, Args: []string{"message", "--issue", "LEGION-9", "--body", "x"}},
		{Seq: 6, Tool: store.ToolDispatch, Args: []string{"resolve-comment", "--comment", "c-1"}, Result: &posted, Exit: &failed},
		{Seq: 7, Tool: store.ToolDispatch, Args: []string{"issue-archive", "LEGION-9"}, Result: &posted, Exit: &ok},
		{Seq: 8, Tool: store.ToolDispatch, Args: []string{"comment", "--issue", "LEGION-9", "--help"}, Result: &posted, Exit: &ok},
		{Seq: 9, Tool: store.ToolDispatch, Args: []string{"message", "--issue", "LEGION-9", "--body", "x", "--dry-run"}, Result: &posted, Exit: &ok},
	}
	want := []Write{{Seq: 3, Command: "comment", Exit: &ok}, {Seq: 5, Command: "message"}, {Seq: 6, Command: "resolve-comment", Exit: &failed}, {Seq: 7, Command: "issue-archive", Exit: &ok}}
	if got := Writes(calls); !reflect.DeepEqual(got, want) {
		t.Errorf("Writes = %+v; want %+v", got, want)
	}
}

// A call the model asks for writes, by its arguments as the tool is handed them, exactly when its
// command is one of WriteCommands, the writes the tool runs, and it asks for neither help nor a dry
// run, wherever its `--help` or `--dry-run` stands. Every read is none, and so is a write's help or
// dry run, which posts nothing, a command the tool does not run and arguments that are no JSON
// array of strings, which the tool refuses before dispatch starts. The project's pause refuses the
// calls that write and runs the rest (internal/answer's run.startTool).
func TestCallWritesIsACallOfOneOfTheWrites(t *testing.T) {
	for _, command := range WriteCommands {
		if args := `["` + command + `","--issue","LEGION-9","--body","x"]`; !CallWrites(args) {
			t.Errorf("CallWrites(%s) = false, want true", args)
		}
		for _, args := range []string{`["` + command + `","--issue","LEGION-9","--help"]`, `["` + command + `","--help","--issue","LEGION-9"]`,
			`["` + command + `","--issue","LEGION-9","--body","x","--dry-run"]`} {
			if CallWrites(args) {
				t.Errorf("CallWrites(%s) = true, want false: it posts nothing", args)
			}
		}
	}
	for _, command := range ReadCommands {
		if args := `["` + command + `","LEGION-9"]`; CallWrites(args) {
			t.Errorf("CallWrites(%s) = true, want false", args)
		}
	}
	for _, args := range []string{`["claim","--issue","LEGION-9"]`, `"comment --issue LEGION-9"`, `[]`} {
		if CallWrites(args) {
			t.Errorf("CallWrites(%s) = true, want false", args)
		}
	}
}

// Each call's `answers: dispatch` line says whether it wrote (write), so its reader need not judge
// the arguments: true for a call dispatch ran that writes as CallWrites and Writes read one, a
// comment and a resolution; false for a read, a write's help and its dry run, which post
// nothing, a command the tool does not run and a write aimed where the loop posts the answer,
// both refused before dispatch started.
func TestEachCallsLineSaysWhetherItWrote(t *testing.T) {
	f := newPlacedFixture(t, "", Place{Ask: theAsk})
	for i, c := range []struct {
		argv       []string
		ran, write bool
	}{
		{[]string{"read", "LEGION-9"}, true, false},
		{[]string{"comment", "--issue", "LEGION-9", "--body", "Plum."}, true, true},
		{[]string{"resolve-comment", "--comment", "c-1"}, true, true},
		{[]string{"comment", "--issue", "LEGION-9", "--help"}, true, false},
		{[]string{"comment", "--issue", "LEGION-9", "--body", "Plum.", "--dry-run"}, true, false},
		{[]string{"claim", "--issue", "LEGION-9"}, false, false},
		{[]string{"comment", "--issue", "LEGION-9", "--reply-to-ask", theAsk, "--body", "Plum."}, false, false},
	} {
		seq := i + 1
		got := f.run(seq, "", c.argv...)
		lines := f.logLines("answers: dispatch")
		if got.Ran != c.ran || len(lines) != seq {
			t.Errorf("dispatch %q = %+v with %d lines; want ran %t and one line more", c.argv, got, len(lines), c.ran)
			continue
		}
		if write, ok := lines[seq-1]["write"].(bool); !ok || write != c.write || lines[seq-1]["ran"] != c.ran {
			t.Errorf("dispatch %q logged %v; want ran %t, write %t", c.argv, lines[seq-1], c.ran, c.write)
		}
	}
}

// The ids of the places TestAWriteWhereTheLoopPostsTheAnswerIsRefused aims at, and of the places
// elsewhere a write of the same command may go.
const (
	theAsk         = "e10f5bb8-0000-4000-8000-000000000001"
	theAskReply    = "c0000000-0000-4000-8000-0000000000a1"
	theRoot        = "c0000000-0000-4000-8000-000000000001"
	theReply       = "c0000000-0000-4000-8000-000000000002"
	theMention     = "c0000000-0000-4000-8000-000000000003"
	anotherAsk     = "e10f5bb9-0000-4000-8000-000000000002"
	anotherComment = "c0000000-0000-4000-8000-000000000009"
	theMessage     = "d0000000-0000-4000-8000-000000000001"
	theDirectRoot  = "f0000000-0000-4000-8000-000000000001"
	theDirectPost  = "f0000000-0000-4000-8000-000000000002"
	theDirectReply = "f0000000-0000-4000-8000-000000000003"
	theAsker       = "ses_asker"
)

// A write aimed where the loop posts the answer itself is a second reply there, and is refused
// before dispatch starts, with a reason that says the daemon posts the reply there and that the
// answer goes in the reply: for each kind of question, in each form the CLI reads the option that
// aims it (`--x v`, `--x=v`, and `--x-file -` with the value on stdin) and each spelling of the id
// it reads (a part or block reference, an ask's id prefix, a uuid's other spellings). The refusal
// is recorded and logged as every refusal is, so it is no write (Writes) and its line reads ran
// false. The same command aimed anywhere else runs, as do a resolution, a help call and a dry run
// of the aimed write, which post nothing. A tool opened with no place refuses none of them.
func TestAWriteWhereTheLoopPostsTheAnswerIsRefused(t *testing.T) {
	type aimed struct {
		stdin string
		argv  []string
	}
	at := func(argv ...string) aimed { return aimed{argv: argv} }
	onStdin := func(stdin string, argv ...string) aimed { return aimed{stdin: stdin, argv: argv} }
	compact := func(id string) string { return strings.ReplaceAll(id, "-", "") }
	for _, c := range []struct {
		kind      string
		place     Place
		refused   []aimed
		elsewhere []aimed
	}{
		{
			// A person's reply on the agent's ask: the loop posts on the ask's thread (postOnAsk),
			// where a reply to the person's own comment lands too, since Dispatch climbs it to the ask.
			kind: "an ask reply", place: Place{Ask: theAsk, Comments: []string{theAskReply}},
			refused: []aimed{
				at("comment", "--issue", "ALP-8", "--reply-to-ask", theAsk, "--turn", "agent", "--body", "The flaky test is plum."),
				at("comment", "--issue", "ALP-8", "--reply-to-ask="+theAsk, "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--reply-to-ask", "e10f5bb8", "--turn", "human", "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--reply-to-ask", "E10F5BB8000040008000000000000001", "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--reply-to-ask", "dispatch://ALP-8/ask/"+theAsk+"#b-b2", "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--reply-to-ask", "urn:uuid:"+compact(theAsk), "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--reply-to-ask", "dispatch://ALP-8/ask/URN:Uuid:"+strings.ToUpper(compact(theAsk))+"#b-b2", "--body", "Plum."),
				onStdin(theAsk, "comment", "--issue", "ALP-8", "--reply-to-ask-file", "-", "--body", "Plum."),
				onStdin(theAsk, "comment", "--issue", "ALP-8", "--reply-to-ask-file=-", "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--reply-to", theAskReply, "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--reply-to={"+theAskReply+"}", "--body", "Plum."),
			},
			elsewhere: []aimed{
				at("comment", "--issue", "ALP-8", "--reply-to-ask", anotherAsk, "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--reply-to-ask", "urn:uuid:"+compact(anotherAsk), "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--reply-to-ask", "e10f5bb9", "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--reply-to", anotherComment, "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--body", "Plum."),
				at("resolve-comment", "--comment", theAskReply),
				at("comment", "--issue", "ALP-8", "--reply-to-ask", theAsk, "--body", "Plum.", "--help"),
				at("comment", "--issue", "ALP-8", "--reply-to-ask", theAsk, "--body", "Plum.", "--dry-run"),
			},
		},
		{
			// A person's answer to the ask: the loop posts on its thread too.
			kind: "an answer to the ask", place: Place{Ask: theAsk},
			refused: []aimed{
				at("comment", "--issue", "ALP-8", "--reply-to-ask", theAsk, "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--reply-to-ask=e10f5bb8-0000", "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--reply-to-ask=Urn:UUID:"+compact(theAsk), "--body", "Plum."),
			},
			elsewhere: []aimed{
				at("comment", "--issue", "ALP-8", "--reply-to-ask", anotherAsk, "--body", "Plum."),
			},
		},
		{
			// A reply in a comment thread: the loop replies in that thread (postInThread), and a reply
			// naming any comment of it lands there, Dispatch climbing it to the thread's root.
			kind: "a thread reply", place: Place{Comments: []string{theReply, theRoot}},
			refused: []aimed{
				at("comment", "--issue", "ALP-8", "--reply-to", theRoot, "--body-file", "-"),
				at("comment", "--issue", "ALP-8", "--reply-to="+theReply, "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--reply-to", "dispatch://ALP-8/comment/"+theRoot+"#b-b1", "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--reply-to", "urn:uuid:"+theReply, "--body", "Plum."),
				onStdin(theRoot, "comment", "--issue", "ALP-8", "--reply-to-file", "-", "--body", "Plum."),
			},
			elsewhere: []aimed{
				at("comment", "--issue", "ALP-8", "--reply-to", anotherComment, "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--reply-to-ask", theAsk, "--body", "Plum."),
				at("resolve-comment", "--comment", theRoot),
			},
		},
		{
			// A comment mentioning the agent in a thread: Dispatch's reply route puts the loop's
			// reply to the mention in the mention's thread.
			kind: "a mention", place: Place{Comments: []string{theMention, theRoot}},
			refused: []aimed{
				at("comment", "--issue", "ALP-8", "--reply-to", theMention, "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--reply-to="+theRoot, "--body", "Plum."),
			},
			elsewhere: []aimed{
				at("comment", "--issue", "ALP-8", "--reply-to", anotherComment, "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--body", "Plum."),
			},
		},
		{
			// A comment mentioning the agent under an ask: Dispatch puts the reply on that ask.
			kind: "a mention under an ask", place: Place{Ask: theAsk, Comments: []string{theMention}},
			refused: []aimed{
				at("comment", "--issue", "ALP-8", "--reply-to-ask", theAsk, "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--reply-to", theMention, "--body", "Plum."),
			},
			elsewhere: []aimed{
				at("comment", "--issue", "ALP-8", "--reply-to-ask", anotherAsk, "--body", "Plum."),
			},
		},
		{
			// A Dispatch message: the loop replies to it (its delivery's reply route), and Dispatch
			// holds the message as a comment of the same id, so a comment replying to it lands where
			// the loop's reply does.
			kind: "a message", place: Place{Comments: []string{theMessage}},
			refused: []aimed{
				at("comment", "--issue", "ALP-8", "--reply-to", theMessage, "--body", "Plum."),
				at("comment", "--reply-to="+theMessage, "--body", "Plum."),
				onStdin(theMessage, "comment", "--reply-to-file", "-", "--body", "Plum."),
				onStdin(theMessage, "comment", "--reply-to-file=-", "--body", "Plum."),
				at("comment", "--reply-to", "dispatch://ALP-8/comment/"+theMessage+"#b-b1", "--body", "Plum."),
				at("comment", "--reply-to", "urn:uuid:"+compact(theMessage), "--body", "Plum."),
			},
			elsewhere: []aimed{
				at("comment", "--issue", "ALP-8", "--reply-to", anotherComment, "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--body", "Plum."),
				at("comment", "--reply-to", theMessage, "--body", "Plum.", "--dry-run"),
			},
		},
		{
			// A post of the agent's direct conversation: the loop answers its delivery at the
			// direct-reply route, which puts the reply in the post's thread, where a comment
			// replying to any comment of that thread lands too.
			kind: "a direct post", place: Place{Comments: []string{theDirectPost, theDirectRoot, theDirectReply}},
			refused: []aimed{
				at("comment", "--reply-to", theDirectReply, "--body", "Plum."),
				at("comment", "--reply-to="+theDirectRoot, "--body", "Plum."),
				onStdin(theDirectPost, "comment", "--reply-to-file", "-", "--body", "Plum."),
				at("comment", "--reply-to", "urn:uuid:"+compact(theDirectPost), "--body", "Plum."),
			},
			elsewhere: []aimed{
				at("comment", "--reply-to", anotherComment, "--body", "Plum."),
				at("comment", "--session", "ses_reviewer", "--body", "Plum."),
				at("comment", "--reply-to", theDirectReply, "--body", "Plum.", "--dry-run"),
			},
		},
		{
			// Another agent's Envoy message: the loop sends its reply to that session, where a
			// comment to the session lands too.
			kind: "an Envoy message", place: Place{Session: theAsker},
			refused: []aimed{
				at("comment", "--session", theAsker, "--body", "Plum."),
				at("comment", "--session="+theAsker, "--body", "Plum."),
				onStdin(theAsker, "comment", "--session-file", "-", "--body", "Plum."),
				onStdin(theAsker, "comment", "--session-file=-", "--body", "Plum."),
			},
			elsewhere: []aimed{
				at("comment", "--session", "ses_reviewer", "--body", "Plum."),
				at("comment", "--issue", "ALP-8", "--body", "Plum."),
				at("comment", "--session", theAsker, "--body", "Plum.", "--help"),
			},
		},
	} {
		f := newPlacedFixture(t, "", c.place)
		seq := 0
		for _, call := range c.refused {
			seq++
			got := f.run(seq, call.stdin, call.argv...)
			if got.Ran || got.Exit != -1 || f.ran() || !strings.HasPrefix(got.Output, "refused: ") ||
				!strings.Contains(got.Output, "the daemon posts your reply") || !strings.Contains(got.Output, "in your reply") {
				t.Errorf("%s: dispatch %q (stdin %q) = %+v, ran %t; want it refused before it ran, saying the daemon posts the reply there", c.kind, call.argv, call.stdin, got, f.ran())
				continue
			}
			row, ok := f.calls.row(seq)
			if !ok || !row.RefusedBeforeRun() || len(Writes([]store.AnswerToolCall{row})) != 0 {
				t.Errorf("%s: dispatch %q is recorded as %+v (%t); want its refusal, no exit, no write", c.kind, call.argv, row, ok)
			}
			if lines := f.logLines("answers: dispatch"); len(lines) != seq || lines[seq-1]["ran"] != false || lines[seq-1]["refused"] != got.Output {
				t.Errorf("%s: dispatch %q logged %v; want a line reading ran false with its refusal", c.kind, call.argv, lines)
			}
		}
		for _, call := range c.elsewhere {
			seq++
			if got := f.run(seq, call.stdin, call.argv...); !got.Ran || !f.ran() {
				t.Errorf("%s: dispatch %q = %+v; want it run, aimed elsewhere or posting nothing", c.kind, call.argv, got)
			}
		}
		unplaced := newFixture(t, "")
		for i, call := range c.refused {
			if got := unplaced.run(i+1, call.stdin, call.argv...); !got.Ran || !unplaced.ran() {
				t.Errorf("%s: dispatch %q with no place = %+v; want it run", c.kind, call.argv, got)
			}
		}
	}
}
