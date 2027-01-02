package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func args(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestTheResolverStartsEachWorkspaceTool runs bash's program and checks a file tool resolves
// to the built-in name with its arguments on stdin.
func TestTheResolverStartsEachWorkspaceTool(t *testing.T) {
	t.Parallel()
	resolve := builtins(t).Resolver()
	prog, err := resolve(Bash, args(t, map[string]string{"command": "echo out; echo err >&2; exit 3"}))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(prog.Argv[0], prog.Argv[1:]...)
	cmd.Dir = t.TempDir()
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 || string(out) != "out\nerr\n" {
		t.Errorf("bash's program: %v, %q; want exit 3 and both streams", err, out)
	}
	edit := args(t, map[string]string{"path": "a", "old_string": "x", "new_string": "y"})
	prog, err = resolve(Edit, edit)
	if err != nil {
		t.Fatal(err)
	}
	if prog.File != "edit" || len(prog.Argv) != 0 || !bytes.Equal(prog.Stdin, edit) {
		t.Errorf("edit's program: %+v", prog)
	}
	for name, a := range map[string]json.RawMessage{
		Bash:   args(t, map[string]any{"command": "true", "shell": "zsh"}),
		Read:   args(t, map[string]any{}),
		Notes:  args(t, map[string]string{"text": "x"}),
		"grep": args(t, map[string]string{"pattern": "x"}),
	} {
		if _, err := resolve(name, a); err == nil {
			t.Errorf("the resolver started %s with %s", name, a)
		}
	}
}

func TestPlan(t *testing.T) {
	t.Parallel()
	reg := builtins(t)
	allowed := reg.Allowed([]string{"read", "edit", "bash", "todowrite"}, []string{"read", "edit", "bash", "notes"})
	if want := []string{Bash, Read, Edit, ApplyPatch, Notes}; !slices.Equal(allowed, want) {
		t.Errorf("Allowed = %q; want %q", allowed, want)
	}
	if all := reg.Allowed(nil); len(all) != len(builtin) {
		t.Errorf("a definition with no tools list allows %q; want every tool", all)
	}
	deep := reg.Allowed([]string{"read", "edit", "write", "glob", "grep", "bash", "todo", "task"})
	if !slices.Contains(deep, History) || !slices.Contains(deep, Notes) {
		t.Errorf("a definition whose list names neither history nor notes allows %q; want both, the session's own", deep)
	}
	p, err := reg.Plan("c1", Bash, args(t, map[string]any{"command": "make", "timeout": 1200}), allowed)
	if err != nil || p.Placement != event.PlacementExecutor || p.DeadlineMS != (1200*time.Second).Milliseconds() {
		t.Errorf("Plan(bash) = %+v, %v", p, err)
	}
	p, err = reg.Plan("c2", Read, args(t, map[string]string{"path": "a"}), allowed)
	if err != nil || p.DeadlineMS != (2*time.Minute).Milliseconds() {
		t.Errorf("Plan(read) = %+v, %v", p, err)
	}
	for _, tc := range []struct {
		name string
		args json.RawMessage
	}{
		{History, args(t, map[string]int{"from_seq": 1, "to_seq": 2})},
		{"grep", args(t, map[string]string{"pattern": "x"})},
		{Bash, json.RawMessage(`{"command":`)},
		{Bash, args(t, map[string]any{"command": "x", "timeout": 4000})},
		{ApplyPatch, args(t, map[string]string{"input": "*** Begin Patch\n*** End Patch"})},
	} {
		p, err := reg.Plan("c3", tc.name, tc.args, allowed)
		if err == nil || p.Placement != event.PlacementDriver || !json.Valid(p.Args) {
			t.Errorf("Plan(%s, %s) = %+v, %v; want a driver-placed refusal with valid args", tc.name, tc.args, p, err)
		}
	}
	if specs := reg.Specs(allowed); len(specs) != 5 || specs[0].Name != Bash || !json.Valid(specs[3].Schema) {
		t.Errorf("Specs = %+v", specs)
	}
}

func TestToolArgumentsHaveOneExactNamePerField(t *testing.T) {
	t.Parallel()
	r := builtins(t)
	allowed := r.Allowed(nil)
	for _, tc := range []struct {
		tool, ambiguous, canonical, badKey string
	}{
		{Bash, `{"command":"echo first","Command":"echo second"}`, `{"command":"echo first"}`, "Command"},
		{Bash, `{"command":"echo first","command":"echo second"}`, `{"command":"echo first"}`, "command"},
		{Write, `{"path":"one","Path":"two","content":""}`, `{"path":"one","content":""}`, "Path"},
		{Task, `{"agent":"lead","task":"one","Task":"two"}`, `{"agent":"lead","task":"one"}`, "Task"},
	} {
		plan, err := r.Plan("ambiguous", tc.tool, json.RawMessage(tc.ambiguous), allowed)
		if err == nil || !strings.Contains(err.Error(), tc.badKey) || plan.Placement != event.PlacementDriver {
			t.Errorf("%s accepted ambiguous arguments: %+v (%v)", tc.tool, plan, err)
		}
		if tc.tool == Bash || tc.tool == Write {
			if _, err := r.Resolver()(tc.tool, json.RawMessage(tc.ambiguous)); err == nil {
				t.Errorf("%s executor resolver accepted ambiguous arguments", tc.tool)
			}
		}
		if _, err := r.Plan("canonical", tc.tool, json.RawMessage(tc.canonical), allowed); err != nil {
			t.Errorf("%s refused its exact argument names: %v", tc.tool, err)
		}
	}
}

type fakeSession struct {
	children   []Child
	notes      []string
	events     []event.Event
	chunks     []byte
	chunkReads [][2]int
	saveErr    error
	abandoned  []int64
}

func (s *fakeSession) StartChild(_ context.Context, c Child, start func() error) (uuid.UUID, error) {
	if err := start(); err != nil {
		return uuid.Nil, err
	}
	s.children = append(s.children, c)
	return uuid.MustParse("00000000-0000-0000-0000-00000000000c"), nil
}

func (s *fakeSession) SaveNotes(_ context.Context, text string) error {
	if s.saveErr != nil {
		return s.saveErr
	}
	s.notes = append(s.notes, text)
	return nil
}

func (s *fakeSession) Range(_ context.Context, from, to int64) ([]event.Event, error) {
	var out []event.Event
	for _, ev := range s.events {
		if ev.Seq >= from && ev.Seq <= to {
			out = append(out, ev)
		}
	}
	return out, nil
}

func (s *fakeSession) Abandoned(_ context.Context, from, to int64) ([]int64, error) {
	var seqs []int64
	for _, seq := range s.abandoned {
		if from <= seq && seq <= to {
			seqs = append(seqs, seq)
		}
	}
	return seqs, nil
}

func (s *fakeSession) Chunks(_ context.Context, _ string, from, to int) ([]byte, error) {
	s.chunkReads = append(s.chunkReads, [2]int{from, to})
	return s.chunks, nil
}

func allowToolStart() error { return nil }

func TestTheDriverToolsActThroughTheSession(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := &fakeSession{chunks: []byte("exact\x00bytes\xff")}
	for seq := int64(1); seq <= 300; seq++ {
		ev, err := event.New(event.KindToolResult, event.AuthorExecutor, event.ToolResult{CallID: "c", Status: event.StatusOK,
			Result: event.TextResult(strings.Repeat("y", 1000), false), OutputRef: &event.OutputRef{From: 0, To: 3, Omitted: 5}})
		if err != nil {
			t.Fatal(err)
		}
		ev.Seq = seq
		s.events = append(s.events, ev)
	}
	parent := Env{Tools: []string{Read, Bash, Task, History, Notes}, Depth: 1}

	reg := builtins(t)
	res, err := reg.RunDriver(ctx, s, parent, allowToolStart, "call-1", Task, args(t, map[string]any{"agent": "reviewer", "task": "review", "tools": []string{"read"}}))
	if err != nil || res.IsError || len(s.children) != 1 {
		t.Fatalf("task: %+v, %v, children %+v", res, err, s.children)
	}
	if c := s.children[0]; !slices.Equal(c.Tools, []string{Read, History, Notes}) || c.Depth != 0 || c.Agent != "reviewer" || c.Key != "call-1" {
		t.Errorf("the child %+v; want read, history and notes at depth 0, keyed by the task call", c)
	}
	if res, _ := reg.RunDriver(ctx, s, parent, allowToolStart, "call-2", Task, args(t, map[string]any{"agent": "a", "task": "t", "tools": []string{"edit"}})); !res.IsError {
		t.Error("task gave a child a tool its parent lacks")
	}
	if res, _ := reg.RunDriver(ctx, s, Env{Tools: parent.Tools}, allowToolStart, "call-3", Task, args(t, map[string]any{"agent": "a", "task": "t"})); !res.IsError {
		t.Error("task started a child past the recursion limit")
	}
	if len(s.children) != 1 {
		t.Errorf("refused task calls started children: %+v", s.children)
	}

	if res, err := reg.RunDriver(ctx, s, parent, allowToolStart, "call-4", Notes, args(t, map[string]string{"text": "plan: done"})); err != nil || res.IsError || !slices.Equal(s.notes, []string{"plan: done"}) {
		t.Errorf("notes: %+v, %v, saved %q", res, err, s.notes)
	}
	fenced := errors.New("fenced")
	s.saveErr = fenced
	if _, err := reg.RunDriver(ctx, s, parent, allowToolStart, "call-5", Notes, args(t, map[string]string{"text": "late"})); !errors.Is(err, fenced) {
		t.Errorf("notes under a lost lease: %v; want the driver's error, not a result", err)
	}

	res, err = reg.RunDriver(ctx, s, parent, allowToolStart, "call-6", History, args(t, map[string]any{"from_seq": 10, "to_seq": 300}))
	if err != nil || res.IsError {
		t.Fatal(res, err)
	}
	text := res.Content[0].Text
	if !strings.HasPrefix(text, "seq 10 tool_result") || len(text) > historyBytes+64 || !strings.Contains(text, "[read on from seq") ||
		!strings.Contains(text, "chunks 0 to 3; the log does not keep the 5 bytes after them)") {
		t.Errorf("history of 291 events: %d bytes starting %q", len(text), text[:min(80, len(text))])
	}
	res, err = reg.RunDriver(ctx, s, parent, allowToolStart, "call-7", History, args(t, map[string]any{"call_id": "c", "from_chunk": 0, "to_chunk": 3}))
	if err != nil || res.Content[0].Text != "exact\uFFFDbytes\uFFFD\n[read on from chunk 1]\n" || !slices.Equal(s.chunkReads, [][2]int{{0, 1}}) {
		t.Errorf("history of a call's chunks: %+v, %v, reads %v; want chunk 0 alone as valid text", res, err, s.chunkReads)
	}
}

func TestHistoryStopsAtTheLastEvent(t *testing.T) {
	s := &fakeSession{events: []event.Event{{Seq: 1, Kind: event.KindDocRevision, Body: json.RawMessage(`{"text":"last"}`)}}}
	res, err := builtins(t).RunDriver(t.Context(), s, Env{}, allowToolStart, "history", History, args(t, map[string]any{"from_seq": 1, "to_seq": 100}))
	if err != nil || res.IsError || !strings.Contains(res.Content[0].Text, "last") || strings.Contains(res.Content[0].Text, "[read on from") {
		t.Fatalf("history through the end of the log: %+v, %v", res, err)
	}
}

func TestHistoryByteLimitIncludesExplanationAndCursor(t *testing.T) {
	const entryOverhead = len("seq 1 doc_revision by  at 0001-01-01T00:00:00Z\n\n\n")
	const explanation = len(abandonedNote) + len("\n [abandoned]")
	events := make([]event.Event, 9)
	for i := range events {
		n := historyEventText
		if i == 7 {
			n = historyBytes - 7*historyEventText - 8*entryOverhead - explanation
		}
		events[i] = event.Event{Seq: int64(i + 1), Kind: event.KindDocRevision, Body: []byte(strings.Repeat("x", n))}
	}
	text := renderHistory(events, []int64{1}, 0)
	if len(text) > historyBytes || !strings.Contains(text, abandonedNote) || !strings.Contains(text, "[read on from seq 8]") {
		t.Fatalf("history: %d bytes, tail %q", len(text), text[max(0, len(text)-120):])
	}
}

func TestTaskFork(t *testing.T) {
	t.Parallel()
	reg := builtins(t)
	tool, _ := reg.Lookup(Task)
	var schema struct {
		Properties map[string]struct{ Type string }
		Required   []string
	}
	if err := json.Unmarshal(tool.Schema, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.Properties["fork"].Type != "boolean" || !slices.Equal(schema.Required, []string{"task"}) {
		t.Fatalf("model-facing task schema does not admit fork without agent: %s", tool.Schema)
	}
	env := Env{Depth: 1, Tools: []string{Task}}
	for _, tc := range []struct {
		name, input, refusal string
	}{
		{"fork", `{"fork":true,"task":"x"}`, ""},
		{"fork and agent", `{"fork":true,"agent":"a"}`, "a forked subagent runs this session's agent; leave agent empty"},
		{"fork without task", `{"fork":true}`, "the arguments miss task"},
		{"fresh without agent", `{"task":"x"}`, "the arguments miss agent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &fakeSession{}
			planned, planErr := reg.Plan("task-call", Task, json.RawMessage(tc.input), env.Tools)
			res, err := reg.RunDriver(t.Context(), s, env, allowToolStart, planned.CallID, Task, planned.Args)
			if err != nil || len(res.Content) != 1 {
				t.Fatalf("task: %+v, %v", res, err)
			}
			if tc.refusal != "" {
				if planErr == nil || !strings.Contains(planErr.Error(), tc.refusal) ||
					!res.IsError || !strings.Contains(res.Content[0].Text, tc.refusal) || len(s.children) != 0 {
					t.Fatalf("task did not refuse before starting a child: plan=%v result=%+v children=%+v", planErr, res, s.children)
				}
				return
			}
			if planErr != nil || res.IsError || len(s.children) != 1 {
				t.Fatalf("task did not start a fork: plan=%v result=%+v children=%+v", planErr, res, s.children)
			}
			if child := s.children[0]; !child.Fork || child.Agent != "" || child.Task != "x" || child.Key != "task-call" {
				t.Fatalf("child = %+v; want the fork request without an agent override", child)
			}
		})
	}
}

func TestHistoryMarksAbandoned(t *testing.T) {
	t.Parallel()
	s := &fakeSession{
		events: []event.Event{
			{Seq: 4, Kind: event.KindInput},
			{Seq: 5, Kind: event.KindInput},
			{Seq: 6, Kind: event.KindInput},
			{Seq: 7, Kind: event.KindInput},
		},
		abandoned: []int64{5, 6},
	}
	reg := builtins(t)
	read := func(from, to int64) string {
		t.Helper()
		res, err := reg.RunDriver(t.Context(), s, Env{}, allowToolStart, "history-call", History, args(t, historyArgs{FromSeq: from, ToSeq: to}))
		if err != nil || res.IsError || len(res.Content) != 1 {
			t.Fatalf("history: %+v, %v", res, err)
		}
		return res.Content[0].Text
	}
	mixed := read(4, 7)
	var marked []string
	for _, line := range strings.Split(mixed, "\n") {
		if row, ok := strings.CutPrefix(line, "seq "); ok && strings.HasSuffix(row, " [abandoned]") {
			seq, _, _ := strings.Cut(row, " ")
			marked = append(marked, seq)
		}
	}
	if strings.Count(mixed, abandonedNote) != 1 || !slices.Equal(marked, []string{"5", "6"}) {
		t.Fatalf("want one explanation and marks on seqs 5 and 6 alone; got:\n%s", mixed)
	}
	active := read(4, 4)
	if !strings.Contains(active, "seq 4 ") || strings.Contains(active, "[abandoned]") {
		t.Errorf("active-only history = %q; want seq 4 without a mark or explanation", active)
	}
}

func builtins(t *testing.T) *Registry {
	t.Helper()
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestACompiledInToolJoinsTheBuiltInOnes adds a driver's Go tool to the registry: it is offered
// after the built-in tools, planned in the driver with its EndsTurn, and run through its Run.
func TestACompiledInToolJoinsTheBuiltInOnes(t *testing.T) {
	t.Parallel()
	var got json.RawMessage
	answer := Tool{Name: "answer", Description: "Answers the person.", Schema: schema(`{"text":{"type":"string"}}`, "text"),
		Placement: event.PlacementDriver, EndsTurn: true,
		Run: func(_ context.Context, a json.RawMessage) (event.CallToolResult, error) {
			got = a
			return event.TextResult("answered", false), nil
		}}
	reg, err := NewRegistry(answer)
	if err != nil {
		t.Fatal(err)
	}
	allowed := reg.Allowed(nil)
	if allowed[len(allowed)-1] != "answer" || len(reg.Specs(allowed)) != len(builtin)+1 {
		t.Errorf("Allowed = %q; want every built-in tool, then answer", allowed)
	}
	p, err := reg.Plan("c1", "answer", args(t, map[string]string{"text": "done"}), allowed)
	if err != nil || p.Placement != event.PlacementDriver || !p.EndsTurn {
		t.Errorf("Plan(answer) = %+v, %v; want a driver call that ends the turn", p, err)
	}
	if _, err := reg.Plan("c2", "answer", json.RawMessage(`["done"]`), allowed); err == nil {
		t.Error("Plan accepted arguments that are no JSON object")
	}
	if p, err := reg.Plan("c3", "answer", json.RawMessage(`null`), allowed); err == nil || !strings.Contains(err.Error(), "answer: the arguments are null") ||
		p.Placement != event.PlacementDriver {
		t.Errorf("Plan(answer, null) = %+v, %v; want a driver-placed refusal that says the arguments are null", p, err)
	}
	res, err := reg.RunDriver(t.Context(), &fakeSession{}, Env{}, allowToolStart, "c1", "answer", p.Args)
	if err != nil || res.Content[0].Text != "answered" || string(got) != `{"text":"done"}` {
		t.Errorf("RunDriver(answer) = %+v, %v, ran with %s", res, err, got)
	}
	for _, bad := range []Tool{
		{Name: Bash, Schema: answer.Schema, Placement: event.PlacementDriver, Run: answer.Run},
		{Name: "norun", Schema: answer.Schema, Placement: event.PlacementDriver},
		{Name: "elsewhere", Schema: answer.Schema, Placement: event.PlacementExecutor, Run: answer.Run},
	} {
		if _, err := NewRegistry(bad); err == nil {
			t.Errorf("NewRegistry accepted %+v", bad)
		}
	}
}
