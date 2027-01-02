package reqctx

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
)

type script struct {
	t      *testing.T
	events []event.Event
	built  int64
	digest string
}

func (s *script) add(kind event.Kind, author event.Author, body any) int64 {
	s.t.Helper()
	ev, err := event.New(kind, author, body)
	if err != nil {
		s.t.Fatal(err)
	}
	ev.Seq = int64(len(s.events) + 1)
	s.events = append(s.events, ev)
	return ev.Seq
}

func (s *script) input(text string) int64 {
	return s.add(event.KindInput, event.AuthorGateway, event.Input{DeliveryID: uuid.NewString(), Source: event.SourceACP, Wake: true,
		Items: []event.Item{event.Text(event.RoleUser, text)}})
}

func (s *script) reply(model, text string, calls ...event.Item) int64 {
	items := []event.Item{
		{Type: modelcall.ItemAnthropicThinking, EncryptedContent: "sig-" + text, Content: event.Parts{{Type: "reasoning_text", Text: "thinking about " + text}}},
		{Type: event.ItemMessage, Role: event.RoleAssistant, Content: event.Parts{{Type: "output_text", Text: text}}},
	}
	items = append(items, calls...)
	return s.add(event.KindModelReply, event.AuthorDriver, event.ModelReply{Provider: "anthropic", API: string(agentloop.AnthropicMessages),
		Model: model, Items: items, RequestSeq: s.built, ReplayScope: target.ReplayScope, ReplayHead: s.digest})
}

func (s *script) failedReply(model string) int64 {
	return s.add(event.KindModelReply, event.AuthorDriver, event.ModelReply{Provider: "anthropic", API: string(agentloop.AnthropicMessages),
		Model: model, Items: []event.Item{}, Fault: &event.Fault{Detail: "overloaded", Status: 529}, RequestSeq: s.built})
}

func call(id, name string, args any) event.Item {
	encoded, _ := json.Marshal(args)
	return event.Item{Type: event.ItemFunctionCall, CallID: id, Name: name, Arguments: string(encoded)}
}

func (s *script) planned(c event.Item) {
	s.add(event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{CallID: c.CallID, Name: c.Name, Args: json.RawMessage(c.Arguments),
		Placement: event.PlacementExecutor})
}

func (s *script) result(id, text string) int64 {
	return s.add(event.KindToolResult, event.AuthorExecutor, event.ToolResult{CallID: id, Status: event.StatusOK,
		Result: event.TextResult(text, false)})
}

func (s *script) notes(text string) {
	s.add(event.KindDocRevision, event.AuthorDriver, event.DocRevision{Doc: event.DocNotes, Text: text})
}

func head() Head {
	return Head{Role: "You are a worker.", Rules: []string{"Work in the workspace."},
		Skills: []agentdef.Skill{{Name: "tdd", Description: "Use when writing code.", Path: "/skills/tdd/SKILL.md"}}}
}

var tools = []agentloop.ToolSpec{{Name: "bash", Description: "Runs a command.", Schema: json.RawMessage(`{"type":"object"}`)}}

const model = "claude-test"

var target = Target{Provider: "anthropic", API: agentloop.AnthropicMessages, Model: model, ReplayScope: "anthropic-test-account"}

func TestWorkspaceAndCheckpointTextAreLabeledAsHarnessNotices(t *testing.T) {
	t.Parallel()
	s := script{t: t}
	s.add(event.KindWorkspaceSet, event.AuthorGateway, event.WorkspaceSet{
		Workspace: &event.WorkspaceRef{ExecutorID: "executor", Dir: "/workspace"},
	})
	s.add(event.KindWorkspaceSet, event.AuthorGateway, event.WorkspaceSet{})
	s.input("This is the person's prompt.")
	w := Window{Checkpoint: &event.Checkpoint{WindowItems: []event.Item{
		SummaryItem("Earlier work."), NotesItem("The plan."),
	}}, Events: s.events}
	req, err := w.Build(WindowHead(head(), tools), target)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, msg := range req.Input {
		for _, block := range msg.Blocks {
			got = append(got, block.Text)
		}
	}
	want := []string{
		"[Harness notice: summary of the earlier conversation]\n\nEarlier work.",
		"[Harness notice: your notes document, as you last saved it]\n\nThe plan.",
		"[Harness notice: A workspace is attached. Workspace tools can run.]",
		"[Harness notice: The workspace was detached. Workspace tools cannot run.]",
		"This is the person's prompt.",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("model input = %q; want %q", got, want)
	}
}

// TestPrefixStable builds the request of each model call of a session through two turns, a wake
// input during a tool, calls answered out of order, a failed attempt, two revisions of the notes
// document and a skill file that changes mid-window, then a shake and the window after it. Within a
// window each request only grows at its end: its system prompt and tools are the previous
// request's, and its history is exactly the previous request's messages, so a provider's cache
// holds until the compaction, whose checkpoint alone carries the changed skill.
func TestPrefixStable(t *testing.T) {
	t.Parallel()
	s := prefixStableScript(t)
	requests, after := s.before, s.after
	if !reflect.DeepEqual(s.retry[0], s.retry[1]) {
		t.Error("a failed attempt's record changed the request the next model is sent")
	}
	for i := 1; i < len(requests); i++ {
		prev, next := requests[i-1], requests[i]
		if next.System != prev.System {
			t.Errorf("request %d changed the system prompt:\n%q\nafter\n%q", i, next.System, prev.System)
		}
		if !reflect.DeepEqual(next.Tools, prev.Tools) {
			t.Errorf("request %d changed the tools", i)
		}
		was := append(append([]agentloop.Message{}, prev.History...), prev.Input...)
		if !reflect.DeepEqual(next.History, was) {
			t.Errorf("request %d's history is not request %d's messages:\n%s\nwant\n%s", i, i-1, render(next.History), render(was))
		}
	}
	last := requests[len(requests)-1]
	all := append(append([]agentloop.Message{}, last.History...), last.Input...)
	for i, m := range all {
		if m.Role != agentloop.Assistant {
			continue
		}
		for j, b := range m.Blocks {
			if b.Kind == agentloop.ToolCallBlock && (i+1 >= len(all) || all[i+1].Role != agentloop.ToolRole) {
				t.Errorf("message %d block %d: the call %s is not answered by the next message", i, j, b.ToolCallID)
			}
		}
	}

	if after[0].System == requests[0].System || !strings.Contains(after[0].System, "before the first edit") {
		t.Errorf("the window the shake opened kept the old head; want the skill as it changed:\n%s", after[0].System)
	}
	if after[1].System != after[0].System {
		t.Error("the second request of the new window changed the system prompt")
	}
	opened := append(append([]agentloop.Message{}, after[0].History...), after[0].Input...)
	text := render(opened)
	firstSeq := strconv.FormatInt(seqOf(t, s.events, "c1"), 10)
	if strings.Contains(text, strings.Repeat("file\n", 400)) || !strings.Contains(text, "seq "+firstSeq) {
		t.Errorf("the shaken window keeps c1's output or names no seq %s for it:\n%s", firstSeq, text)
	}
	if !strings.Contains(text, "package b") || !strings.Contains(text, "Found 400 files; b and c are Go.") {
		t.Errorf("the window after the shake lost what followed the covered range:\n%s", text)
	}
	thoughts := 0
	for _, m := range opened {
		for _, b := range m.Blocks {
			if b.Kind == agentloop.ThinkingBlock {
				thoughts++
			}
		}
	}
	if thoughts != 0 {
		t.Errorf("the new prompt head replayed %d thoughts signed under the old head", thoughts)
	}
	if !reflect.DeepEqual(after[1].History, opened) {
		t.Errorf("the second request of the new window is not prefix-stable:\n%s\nwant\n%s", render(after[1].History), text)
	}
}

type prefixScript struct {
	events        []event.Event
	before, after []modelcall.Request
	retry         [2]modelcall.Request
}

func prefixStableScript(t *testing.T) prefixScript {
	t.Helper()
	skills := t.TempDir()
	setSkill := func(description string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(skills, "tdd"), 0o755); err != nil {
			t.Fatal(err)
		}
		text := "---\nname: tdd\ndescription: " + description + "\n---\n"
		if err := os.WriteFile(filepath.Join(skills, "tdd", "SKILL.md"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	current := func() event.WindowHead {
		t.Helper()
		loaded, err := agentdef.LoadSkills([]string{skills}, []string{"tdd"})
		if err != nil {
			t.Fatal(err)
		}
		h := head()
		h.Skills = loaded
		return WindowHead(h, tools)
	}
	setSkill("Use when writing code.")
	s := &script{t: t}
	open, err := Open(current(), nil)
	if err != nil {
		t.Fatal(err)
	}
	open.Seq = 1
	s.events = append(s.events, open)
	var requests []modelcall.Request
	build := func(w Window) {
		t.Helper()
		req, err := Build(current(), w, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		requests = append(requests, req)
		s.digest = req.HeadDigest
		s.built = s.events[len(s.events)-1].Seq
	}
	whole := func() Window { return windowOf(t, open, s.events) }

	s.input("List the files, then note what you found.")
	build(whole())
	s.input("Skip the hidden files.")
	c1 := call("c1", "bash", map[string]string{"command": "ls"})
	s.reply(model, "I will list them.", c1)
	s.planned(c1)
	s.result("c1", strings.Repeat("file\n", 400))
	setSkill("Use when writing or changing code, before the first edit.")
	build(whole())
	n1 := call("n1", "notes", map[string]string{"text": "Found 400 files."})
	c2 := call("c2", "read", map[string]string{"path": "a.go"})
	s.reply(model, "Noting and reading.", n1, c2)
	s.planned(n1)
	s.planned(c2)
	s.notes("Found 400 files.")
	s.result("n1", "notes saved")
	s.input("Also count the Go files.")
	s.result("c2", "package a\n")
	build(whole())
	s.failedReply(model)
	build(whole())
	retry := [2]modelcall.Request{requests[len(requests)-2], requests[len(requests)-1]}
	requests = requests[:len(requests)-1]
	s.reply(model, "There are 400 files, one of them Go.")
	s.add(event.KindTurnEnded, event.AuthorDriver, event.TurnEnded{Turn: 1, Code: event.CodeDone})
	s.input("Now check b.go and c.go.")
	build(whole())
	c3 := call("c3", "read", map[string]string{"path": "b.go"})
	c4 := call("c4", "read", map[string]string{"path": "c.go"})
	s.reply(model, "Reading both.", c3, c4)
	s.planned(c3)
	s.planned(c4)
	s.result("c4", "package c\n")
	s.result("c3", "package b\n")
	build(whole())
	n2 := call("n2", "notes", map[string]string{"text": "Found 400 files; b and c are Go."})
	s.reply(model, "Updating my notes.", n2)
	s.planned(n2)
	s.notes("Found 400 files; b and c are Go.")
	s.result("n2", "notes saved")
	build(whole())
	inWindow := len(requests)

	coversTo := int64(0)
	for _, ev := range s.events {
		if ev.Kind == event.KindTurnEnded {
			coversTo = ev.Seq
		}
	}
	window := whole()
	items, err := Shake(window, coversTo, ShakeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cp, err := Checkpoint(event.MethodShake, coversTo, items, []byte("core"), current())
	if err != nil {
		t.Fatal(err)
	}
	cp.Seq = int64(len(s.events) + 1)
	s.events = append(s.events, cp)
	build(windowOf(t, cp, s.events))
	s.reply(model, "Notes updated.")
	s.input("Thanks.")
	build(windowOf(t, cp, s.events))
	return prefixScript{events: s.events, before: requests[:inWindow], after: requests[inWindow:], retry: retry}
}

func TestAnAppendedWindowBuildsWhatAWholeOneDoes(t *testing.T) {
	t.Parallel()
	events := prefixStableScript(t).events
	current := WindowHead(head(), tools)
	targets := []Target{
		target,
		{API: agentloop.AnthropicMessages, Model: "claude-other"},
		{API: agentloop.OpenAIResponses, Model: model},
	}
	var grown, whole Window
	check := func(seq int64) {
		t.Helper()
		for _, route := range targets {
			want, err := Build(current, whole, route, nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := grown.Build(current, route, nil)
			if err != nil {
				t.Fatalf("seq %d, target %+v: %v", seq, route, err)
			}
			got.Prefix = nil
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("seq %d, target %+v: appended request differs from whole request:\ngot %s\nwant %s",
					seq, route, render(append(got.History, got.Input...)), render(append(want.History, want.Input...)))
			}
		}
	}
	for i, ev := range events {
		grown.Append(ev)
		whole.Events = events[:i+1]
		check(ev.Seq)
	}
	for i, ev := range events {
		if ev.Kind != event.KindCheckpoint {
			grown.Append(ev)
			whole.Events = append(whole.Events, ev)
		} else {
			grown = windowOf(t, ev, events[:i])
			cp, err := event.Decode[event.Checkpoint](ev.Body)
			if err != nil {
				t.Fatal(err)
			}
			whole = Window{Checkpoint: &cp}
			for _, tail := range events[:i] {
				if tail.Seq > cp.CoversToSeq && tail.Kind != event.KindCheckpoint {
					whole.Events = append(whole.Events, tail)
				}
			}
		}
		check(ev.Seq)
	}
}

func TestRequestProjectionResetsAtEveryWindowBoundary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		method event.Method
	}{
		{"compaction", event.MethodShake},
		{"rollover", event.MethodNewWindow},
		{"definition switch", event.MethodNewWindow},
		{"rewind", "rewind"},
		{"fork", "fork"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := script{t: t}
			s.built = s.input("original question")
			s.reply(model, "old window's answer")
			s.input("input kept across the boundary")
			var grown Window
			for _, ev := range s.events {
				grown.Append(ev)
			}
			current := WindowHead(head(), tools)
			before, err := grown.Build(current, target, nil)
			if err != nil {
				t.Fatal(err)
			}
			next := current
			if tc.name == "definition switch" {
				next = WindowHead(Head{Role: "The new definition."}, nil)
			}
			cp := event.Checkpoint{
				Method: tc.method, CoversToSeq: 2, WindowHead: &next,
				WindowItems: []event.Item{event.Text(event.RoleUser, "opening context for "+tc.name)},
			}
			s.add(event.KindCheckpoint, event.AuthorDriver, cp)
			boundary := s.events[3]
			if tc.method == "fork" {
				grown, err = Resume(&boundary, s.events[2:3])
			} else {
				err = grown.Rebase(boundary)
			}
			if err != nil {
				t.Fatal(err)
			}
			whole := Window{Checkpoint: &cp, Events: s.events[2:3]}
			for i := range 2 {
				got, err := grown.Build(current, target, nil)
				if err != nil {
					t.Fatal(err)
				}
				want, err := Build(current, whole, target, nil)
				if err != nil {
					t.Fatal(err)
				}
				gotPrefix := got.Prefix
				got.Prefix = nil
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("%s retained a stale request prefix: got %s, want %s", tc.name, render(got.Input), render(want.Input))
				}
				if gotPrefix == nil || gotPrefix == before.Prefix {
					t.Fatal("the new window did not get its own wire prefix")
				}
				if i == 0 {
					s.built = boundary.Seq
					s.reply(model, "new window reply")
					ev := s.events[4]
					grown.Append(ev)
					whole.Events = append(whole.Events[:1:1], ev)
				}
			}
		})
	}
}

func TestCandidateCheckpointKeepsDecodedTail(t *testing.T) {
	t.Parallel()
	var w Window
	for i, text := range []string{"covered prompt", "unseen prompt"} {
		ev, err := event.New(event.KindInput, event.AuthorGateway, event.Input{Items: []event.Item{event.Text(event.RoleUser, text)}})
		if err != nil {
			t.Fatal(err)
		}
		ev.Seq = int64(i + 1)
		w.Append(ev)
	}
	if len(w.Events[1].Body) != 0 {
		t.Fatal("fixture did not release the original encoded input")
	}
	cp := event.Checkpoint{Method: event.MethodSoft, CoversToSeq: 1,
		WindowItems: []event.Item{event.Text(event.RoleUser, "new opening")}}
	req, err := Build(event.WindowHead{}, w.WithCandidate(&cp, nil), Target{})
	if err != nil {
		t.Fatal(err)
	}
	if len(req.History) != 0 || len(req.Input) != 2 || len(req.Input[0].Blocks) != 1 || len(req.Input[1].Blocks) != 1 ||
		req.Input[0].Blocks[0].Text != "new opening" || req.Input[1].Blocks[0].Text != "unseen prompt" {
		t.Fatalf("candidate tail was lost or reordered: %+v", req)
	}
}

func TestRemoteOpeningKeepsAnIndependentWirePrefix(t *testing.T) {
	t.Parallel()
	target := Target{Provider: "openai", API: agentloop.OpenAIResponses, Model: model}
	cp := event.Checkpoint{
		Method:      event.MethodRemote,
		Provider:    &event.ProviderRef{Provider: "openai", API: "openai-responses", ModelID: model},
		WindowItems: []event.Item{event.Text(event.RoleUser, "readable summary")},
		AfterItems:  []event.Item{event.Text(event.RoleAssistant, "a copied reply")},
	}
	w := Window{Checkpoint: &cp, CheckpointRaw: []byte(`{"type":"compaction","id":"cmp_1","encrypted_content":"opaque-content"}`)}
	head := WindowHead(Head{Role: "Test"}, nil)
	var prefix *agentloop.RequestPrefix
	for range 2 {
		req, err := w.Build(head, target)
		if err != nil {
			t.Fatal(err)
		}
		if len(req.History) != 1 || len(req.History[0].Blocks) != 1 || req.History[0].Blocks[0].Kind != agentloop.CompactionBlock ||
			len(req.Input) != 1 || len(req.Input[0].Blocks) != 1 || req.Input[0].Blocks[0].Text != "a copied reply" {
			t.Fatalf("native opening and copied reply are not separate: history %+v, input %+v", req.History, req.Input)
		}
		if req.Prefix == nil || prefix != nil && req.Prefix != prefix {
			t.Fatal("the native opening did not keep its wire prefix")
		}
		prefix = req.Prefix
	}
}

func TestDecodeWorkDoesNotGrowOverATurn(t *testing.T) {
	const steps, eventsPerStep = 100, 3
	const tenth = steps / 10
	events := exchanges(t, steps, "text")
	current := WindowHead(head(), tools)
	var w Window
	var first, last int64
	for i := range steps {
		before := decodes.Load()
		for _, ev := range events[i*eventsPerStep : (i+1)*eventsPerStep] {
			w.Append(ev)
		}
		if _, err := w.Build(current, target, nil); err != nil {
			t.Fatal(err)
		}
		switch n := decodes.Load() - before; {
		case i < tenth:
			first += n
		case i >= steps-tenth:
			last += n
		}
	}
	if first != last || first != tenth*eventsPerStep {
		t.Fatalf("decoded %d bodies in the first %d steps and %d in the last %d; want %d in each", first, tenth, last, tenth, tenth*eventsPerStep)
	}
}

func TestRebaseDoesNotDecodeTheRetainedTailAgain(t *testing.T) {
	var w Window
	s := &script{t: t}
	covers := s.input("summarize this")
	tail := strings.Repeat("unanswered work\n", 32_000)
	s.input(tail)
	for _, ev := range s.events {
		w.Append(ev)
	}
	s.add(event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{Method: event.MethodSoft, CoversToSeq: covers,
		WindowItems: []event.Item{SummaryItem("earlier work")}})
	before := DecodeCount()
	if err := w.Rebase(s.events[2]); err != nil {
		t.Fatal(err)
	}
	items, err := Items(w, target)
	if err != nil || len(items) != 2 || items[1].Content[0].Text != tail {
		t.Fatalf("the checkpoint did not preserve the unanswered input: %d items, %v", len(items), err)
	}
	if delta := DecodeCount() - before; delta != 0 {
		t.Fatalf("rebasing decoded %d previously decoded events, want zero", delta)
	}
}

func TestResumeRetainsDecodedInputWithoutOwningTheRawBody(t *testing.T) {
	s := &script{t: t}
	text := strings.Repeat("a log line\n", 8192)
	s.input(text)
	cp, err := event.New(event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{Method: event.MethodSoft})
	if err != nil {
		t.Fatal(err)
	}
	for _, checkpoint := range []*event.Event{nil, &cp} {
		w, err := Resume(checkpoint, s.events)
		if err != nil {
			t.Fatal(err)
		}
		in, err := w.Input(w.Events[0])
		if err != nil || !in.Wake || in.Items[0].Content[0].Text != text {
			t.Fatalf("resume lost the input from the next request: %v", err)
		}
		if len(w.Events[0].Body) != 0 {
			t.Errorf("resumed window retained %d raw input bytes", len(w.Events[0].Body))
		}
		if len(s.events[0].Body) == 0 {
			t.Fatal("resume edited the load caller's event in place")
		}
	}
}

func TestAWindowAtTheCompactionSizeKeepsItsBodiesOnce(t *testing.T) {
	const count = 100
	const textBytes = 200_000 * 85 / 100 * 4
	sample := strings.Repeat("x", textBytes/(count*3))
	heap := func() int64 {
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return int64(stats.HeapAlloc)
	}
	before := heap()
	var w Window
	for _, ev := range exchanges(t, count, sample) {
		w.Append(ev)
	}
	withBodies := heap()
	runtime.KeepAlive(w)
	w.bodies = nil
	raw := heap()
	runtime.KeepAlive(w.Events)
	total, decoded := withBodies-before, withBodies-raw
	t.Logf("window at %d text bytes: %.2f MiB retained (%.2f MiB added by decoded bodies)",
		3*count*len(sample), float64(total)/(1<<20), float64(decoded)/(1<<20))
	if total > 4<<20 {
		t.Logf("REPORT: the window retained %d bytes, above the 4 MiB per-turn target", total)
	}
}

func exchanges(t *testing.T, n int, text string) []event.Event {
	t.Helper()
	s := &script{t: t}
	for i := range n {
		s.built = s.input(text)
		id := strconv.Itoa(i)
		s.add(event.KindModelReply, event.AuthorDriver, event.ModelReply{API: string(target.API), Model: target.Model,
			RequestSeq: s.built, Items: []event.Item{event.Text(event.RoleAssistant, text), call(id, "bash", nil)}})
		s.result(id, text)
	}
	return s.events
}

func windowOf(t *testing.T, cp event.Event, events []event.Event) Window {
	t.Helper()
	w, err := WindowOf(cp, events)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func seqOf(t *testing.T, events []event.Event, callID string) int64 {
	t.Helper()
	for _, ev := range events {
		if ev.Kind != event.KindToolResult {
			continue
		}
		r, err := event.Decode[event.ToolResult](ev.Body)
		if err != nil {
			t.Fatal(err)
		}
		if r.CallID == callID {
			return ev.Seq
		}
	}
	t.Fatalf("no result of %s", callID)
	return 0
}

func render(msgs []agentloop.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString(string(m.Role) + ":")
		for _, blk := range m.Blocks {
			b.WriteString(" [" + string(blk.Kind) + " " + blk.ToolCallID + " " + blk.Text + strings.Join(blk.Pieces, "") + string(blk.Input) + "]")
			for _, c := range blk.Content {
				b.WriteString(" {" + c.Text + "}")
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}

// Anthropic Messages lets the provider decide whether an earlier signed block is
// usable after a model, account or cloud-platform switch.
func TestAnthropicThinkingCrossesModelAndAccountSwitches(t *testing.T) {
	t.Parallel()
	s := &script{t: t, digest: WindowHead(head(), tools).Digest}
	s.input("Go.")
	s.reply(model, "Done.")
	for _, tc := range []struct {
		target   Target
		thinking bool
	}{
		{target, true},
		{Target{API: agentloop.AnthropicMessages, Model: "claude-other"}, true},
		{Target{API: agentloop.AnthropicMessages, Model: model, ReplayScope: "other-account"}, true},
		{Target{API: agentloop.AzureAnthropic, Model: model}, true},
		{Target{API: agentloop.OpenAIResponses, Model: model}, false},
	} {
		req, err := Build(WindowHead(head(), tools), Window{Events: s.events}, tc.target, nil)
		if err != nil {
			t.Fatal(err)
		}
		thinking := false
		for _, m := range append(req.History, req.Input...) {
			for _, b := range m.Blocks {
				thinking = thinking || b.Kind == agentloop.ThinkingBlock
			}
		}
		if thinking != tc.thinking {
			t.Errorf("target %+v: thinking replayed %v; want %v", tc.target, thinking, tc.thinking)
		}
	}
}

func TestAppendingToHistoryDoesNotReplaceInput(t *testing.T) {
	t.Parallel()
	s := &script{t: t}
	s.input("Begin.")
	s.reply(model, "Ready.")
	s.input("Continue.")
	req, err := Build(WindowHead(head(), tools), Window{Events: s.events}, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(req.History) == 0 || len(req.Input) == 0 || req.Input[0].Role != agentloop.Assistant {
		t.Fatalf("fixture did not produce a split request with an assistant reply: %+v", req)
	}
	side := req
	side.History = append(side.History, agentloop.Message{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: "Summarize."}}})
	if req.Input[0].Role != agentloop.Assistant {
		t.Fatalf("the side request replaced the next model input: %+v", req.Input[0])
	}
}

func TestResponsesReasoningIsBoundToItsRoute(t *testing.T) {
	h := WindowHead(head(), tools)
	s := &script{t: t}
	s.input("Go.")
	s.add(event.KindModelReply, event.AuthorDriver, event.ModelReply{
		API: string(agentloop.OpenAIResponses), Model: model, ReplayScope: "account", ReplayHead: h.Digest,
		Items: []event.Item{
			{Type: event.ItemReasoning, ID: "rs_x", EncryptedContent: "ciphertext"},
			event.Text(event.RoleAssistant, "Done."),
		},
	})
	for _, tc := range []struct {
		target   Target
		replayed bool
	}{
		{Target{API: agentloop.OpenAIResponses, Model: model, ReplayScope: "account"}, true},
		{Target{API: agentloop.OpenAIResponses, Model: model, ReplayScope: "other-account"}, false},
		{Target{API: agentloop.OpenAIResponses, Model: "different-model", ReplayScope: "account"}, false},
		{Target{API: agentloop.AnthropicMessages, Model: model, ReplayScope: "account"}, false},
	} {
		req, err := Build(h, Window{Events: s.events}, tc.target)
		if err != nil {
			t.Fatal(err)
		}
		got := false
		for _, msg := range append(req.History, req.Input...) {
			for _, block := range msg.Blocks {
				got = got || block.Kind == agentloop.ReasoningBlock
			}
		}
		if got != tc.replayed {
			t.Errorf("target %+v: replayed = %v, want %v", tc.target, got, tc.replayed)
		}
	}
}

// TestSoftSummarisesTheCoveredRangeAndCarriesTheNotes asks the summariser for one summary of the
// covered range, after the previous window's summary, and opens the next window with it and the
// latest notes.
func TestSoftSummarisesTheCoveredRangeAndCarriesTheNotes(t *testing.T) {
	t.Parallel()
	s := &script{t: t}
	s.input("Build the parser.")
	n := call("n1", "notes", map[string]string{"text": "Parser: half done."})
	s.reply(model, "Noting.", n)
	s.planned(n)
	s.notes("Parser: half done.")
	s.result("n1", "notes saved")
	s.reply(model, "Half done.")
	coversTo := int64(len(s.events))
	var asked []modelcall.Request
	summarise := func(_ context.Context, req modelcall.Request) (string, error) {
		asked = append(asked, req)
		return "The parser is half done.", nil
	}
	prev := &event.Checkpoint{Method: event.MethodSoft, WindowItems: []event.Item{SummaryItem("Earlier: the lexer works.")}}
	items, err := Soft(context.Background(), Window{Checkpoint: prev, Events: s.events}, coversTo, SoftOptions{}, summarise)
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 {
		t.Fatalf("%d summary requests; want 1", len(asked))
	}
	sent := render(asked[0].Input)
	if !strings.Contains(sent, "Earlier: the lexer works.") || !strings.Contains(sent, "Build the parser.") || len(asked[0].Tools) != 0 {
		t.Errorf("the summary request holds neither the previous summary nor the covered range, or offers tools:\n%s", sent)
	}
	msgs, err := modelcall.Messages(items)
	if err != nil {
		t.Fatal(err)
	}
	opened := render(msgs)
	if !strings.Contains(opened, "The parser is half done.") || !strings.Contains(opened, "Parser: half done.") || strings.Contains(opened, "Build the parser.") {
		t.Errorf("the next window opens with\n%s\nwant the summary and the notes, and none of the covered range", opened)
	}
}
