package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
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

// run is one file tool call through Main, as `legion harness tool <name>` makes it.
func run(t *testing.T, name string, a any) (string, int) {
	t.Helper()
	var out bytes.Buffer
	code := Main(t.Context(), name, bytes.NewReader(args(t, a)), &out)
	return out.String(), code
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestTheFileToolsChangeTheWorkspace writes, reads, edits and patches files of a workspace through
// the tools' process entry, and checks each refusal leaves the files as they were.
func TestTheFileToolsChangeTheWorkspace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }

	if out, code := run(t, Write, map[string]string{"path": at("pkg/a.go"), "content": "package a\n\nfunc A() int {\n\treturn 1\n}\n"}); code != 0 {
		t.Fatalf("write: %d %s", code, out)
	}
	out, code := run(t, Read, map[string]any{"path": at("pkg/a.go"), "offset": 3, "limit": 2})
	if code != 0 || out != "     3\tfunc A() int {\n     4\t\treturn 1\n[more lines follow line 4; read on with offset 5]\n" {
		t.Errorf("read lines 3 and 4: %d %q", code, out)
	}
	if out, code := run(t, Read, map[string]string{"path": at("pkg")}); code != 0 || out != "a.go\n" {
		t.Errorf("read a directory: %d %q", code, out)
	}

	if out, code := run(t, Edit, map[string]string{"path": at("pkg/a.go"), "old_string": "return 1", "new_string": "return 2"}); code != 0 {
		t.Fatalf("edit: %d %s", code, out)
	}
	if got := readFile(t, at("pkg/a.go")); !strings.Contains(got, "return 2") {
		t.Errorf("after the edit: %q", got)
	}
	before := readFile(t, at("pkg/a.go"))
	for _, bad := range []map[string]any{
		{"path": at("pkg/a.go"), "old_string": "\n", "new_string": "\r\n"},
		{"path": at("pkg/a.go"), "old_string": "absent", "new_string": "x"},
		{"path": at("pkg/a.go"), "old_string": "package a"},
	} {
		if out, code := run(t, Edit, bad); code != 1 || out == "" {
			t.Errorf("edit %v: %d %q; want a refusal with its reason", bad, code, out)
		}
	}
	if out, code := run(t, Edit, map[string]any{"path": at("pkg/a.go"), "old_string": "\n", "new_string": "\n\n", "replace_all": true}); code != 0 ||
		!strings.Contains(out, "replaced 5 occurrences") {
		t.Errorf("edit every occurrence: %d %q", code, out)
	}
	if err := os.WriteFile(at("pkg/a.go"), []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}

	for name, content := range map[string]string{"old.txt": "moved\n", "gone.txt": "bye\n"} {
		if err := os.WriteFile(at(name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	patch := strings.Join([]string{
		"*** Begin Patch",
		"*** Add File: " + at("new/b.txt"),
		"+first",
		"+second",
		"*** Update File: " + at("pkg/a.go"),
		"@@ func A() int {",
		"-\treturn 2",
		"+\treturn 3",
		" }",
		"*** Update File: " + at("old.txt"),
		"*** Move to: " + at("moved.txt"),
		"*** Delete File: " + at("gone.txt"),
		"*** End Patch",
	}, "\n")
	if out, code := run(t, ApplyPatch, map[string]string{"input": patch}); code != 0 {
		t.Fatalf("apply_patch: %d %s", code, out)
	}
	if got := readFile(t, at("new/b.txt")); got != "first\nsecond\n" {
		t.Errorf("the added file: %q", got)
	}
	if got := readFile(t, at("pkg/a.go")); !strings.Contains(got, "\treturn 3\n}") || strings.Contains(got, "return 2") {
		t.Errorf("the updated file: %q", got)
	}
	if got := readFile(t, at("moved.txt")); got != "moved\n" {
		t.Errorf("the moved file: %q", got)
	}
	for _, gone := range []string{"old.txt", "gone.txt"} {
		if _, err := os.Stat(at(gone)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s still there after the patch: %v", gone, err)
		}
	}

	failing := strings.Join([]string{
		"*** Begin Patch",
		"*** Add File: " + at("never.txt"),
		"+x",
		"*** Update File: " + at("pkg/a.go"),
		"@@",
		"-\treturn 99",
		"+\treturn 100",
		"*** End Patch",
	}, "\n")
	if out, code := run(t, ApplyPatch, map[string]string{"input": failing}); code != 1 || !strings.Contains(out, "return 99") {
		t.Errorf("a patch whose hunk is not in the file: %d %q; want a refusal that quotes the hunk", code, out)
	}
	if _, err := os.Stat(at("never.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Error("a refused patch added a file")
	}

	twice := strings.Join([]string{
		"*** Begin Patch",
		"*** Update File: " + at("pkg/a.go"),
		"@@ func A() int {",
		"-\treturn 3",
		"+\treturn 4",
		"*** Update File: " + at("pkg/a.go"),
		"@@",
		"-package a",
		"+package b",
		"*** End Patch",
	}, "\n")
	if out, code := run(t, ApplyPatch, map[string]string{"input": twice}); code != 0 {
		t.Fatalf("a patch with two sections of one file: %d %s", code, out)
	}
	if got := readFile(t, at("pkg/a.go")); !strings.Contains(got, "package b") || !strings.Contains(got, "\treturn 4") {
		t.Errorf("after two sections of one file: %q; want both changes", got)
	}
	for _, deletedAs := range []string{at("pkg/a.go"), dir + "/pkg/./a.go"} {
		conflict := strings.Join([]string{
			"*** Begin Patch",
			"*** Update File: " + at("pkg/a.go"),
			"@@",
			"-package b",
			"+package c",
			"*** Delete File: " + deletedAs,
			"*** End Patch",
		}, "\n")
		if out, code := run(t, ApplyPatch, map[string]string{"input": conflict}); code != 1 || !strings.Contains(readFile(t, at("pkg/a.go")), "package b") {
			t.Errorf("a patch that updates pkg/a.go and deletes %s: %d %q; want a refusal that changes nothing", deletedAs, code, out)
		}
	}
	ontoItself := strings.Join([]string{
		"*** Begin Patch",
		"*** Update File: " + at("pkg/a.go"),
		"*** Move to: " + at("pkg/a.go"),
		"@@",
		"-package b",
		"+package c",
		"*** End Patch",
	}, "\n")
	if out, code := run(t, ApplyPatch, map[string]string{"input": ontoItself}); code != 0 || !strings.Contains(readFile(t, at("pkg/a.go")), "package c") {
		t.Errorf("an update that moves a file onto its own path: %d %q; want the file updated in place", code, out)
	}
}

// TestTheResolverStartsEachWorkspaceTool runs bash's program as the executor would, and checks a
// file tool resolves to legion's tool process with its arguments on stdin.
func TestTheResolverStartsEachWorkspaceTool(t *testing.T) {
	t.Parallel()
	resolve := builtins(t).Resolver("/opt/legion")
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
	if !slices.Equal(prog.Argv, []string{"/opt/legion", "harness", "tool", "edit"}) || !bytes.Equal(prog.Stdin, edit) {
		t.Errorf("edit's program %q with stdin %q", prog.Argv, prog.Stdin)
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

// fakeSession records what the driver-side tools ask of the driver.
type fakeSession struct {
	children   []Child
	notes      []string
	events     []event.Event
	chunks     []byte
	chunkReads [][2]int
	saveErr    error
}

func (s *fakeSession) StartChild(_ context.Context, c Child) (uuid.UUID, error) {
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

func (s *fakeSession) Chunks(_ context.Context, _ string, from, to int) ([]byte, error) {
	s.chunkReads = append(s.chunkReads, [2]int{from, to})
	return s.chunks, nil
}

func TestTheDriverToolsActThroughTheSession(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := &fakeSession{chunks: []byte("exact\x00bytes\xff")}
	for seq := int64(1); seq <= 300; seq++ {
		ev, err := event.New(event.KindToolResult, event.AuthorExecutor, event.ToolResult{CallID: "c", Status: event.StatusOK,
			Result: event.TextResult(strings.Repeat("y", 1000), false), OutputRef: &event.OutputRef{From: 0, To: 3}})
		if err != nil {
			t.Fatal(err)
		}
		ev.Seq = seq
		s.events = append(s.events, ev)
	}
	parent := Env{Tools: []string{Read, Bash, Task, History, Notes}, Depth: 1}

	reg := builtins(t)
	res, err := reg.RunDriver(ctx, s, parent, "call-1", Task, args(t, map[string]any{"agent": "reviewer", "task": "review", "tools": []string{"read"}}))
	if err != nil || res.IsError || len(s.children) != 1 {
		t.Fatalf("task: %+v, %v, children %+v", res, err, s.children)
	}
	if c := s.children[0]; !slices.Equal(c.Tools, []string{Read, History, Notes}) || c.Depth != 0 || c.Agent != "reviewer" || c.Key != "call-1" {
		t.Errorf("the child %+v; want read, history and notes at depth 0, keyed by the task call", c)
	}
	if res, _ := reg.RunDriver(ctx, s, parent, "call-2", Task, args(t, map[string]any{"agent": "a", "task": "t", "tools": []string{"edit"}})); !res.IsError {
		t.Error("task gave a child a tool its parent lacks")
	}
	if res, _ := reg.RunDriver(ctx, s, Env{Tools: parent.Tools}, "call-3", Task, args(t, map[string]any{"agent": "a", "task": "t"})); !res.IsError {
		t.Error("task started a child past the recursion limit")
	}
	if len(s.children) != 1 {
		t.Errorf("refused task calls started children: %+v", s.children)
	}

	if res, err := reg.RunDriver(ctx, s, parent, "call-4", Notes, args(t, map[string]string{"text": "plan: done"})); err != nil || res.IsError || !slices.Equal(s.notes, []string{"plan: done"}) {
		t.Errorf("notes: %+v, %v, saved %q", res, err, s.notes)
	}
	fenced := errors.New("fenced")
	s.saveErr = fenced
	if _, err := reg.RunDriver(ctx, s, parent, "call-5", Notes, args(t, map[string]string{"text": "late"})); !errors.Is(err, fenced) {
		t.Errorf("notes under a lost lease: %v; want the driver's error, not a result", err)
	}

	res, err = reg.RunDriver(ctx, s, parent, "call-6", History, args(t, map[string]any{"from_seq": 10, "to_seq": 300}))
	if err != nil || res.IsError {
		t.Fatal(res, err)
	}
	text := res.Content[0].Text
	if !strings.HasPrefix(text, "seq 10 tool_result") || len(text) > historyBytes+64 || !strings.Contains(text, "[read on from seq") ||
		!strings.Contains(text, "chunks 0 to 3") {
		t.Errorf("history of 291 events: %d bytes starting %q", len(text), text[:min(80, len(text))])
	}
	res, err = reg.RunDriver(ctx, s, parent, "call-7", History, args(t, map[string]any{"call_id": "c", "from_chunk": 0, "to_chunk": 3}))
	if err != nil || res.Content[0].Text != "exact\uFFFDbytes\uFFFD\n[read on from chunk 1]\n" || !slices.Equal(s.chunkReads, [][2]int{{0, 1}}) {
		t.Errorf("history of a call's chunks: %+v, %v, reads %v; want chunk 0 alone as valid text", res, err, s.chunkReads)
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
	res, err := reg.RunDriver(t.Context(), &fakeSession{}, Env{}, "c1", "answer", p.Args)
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
