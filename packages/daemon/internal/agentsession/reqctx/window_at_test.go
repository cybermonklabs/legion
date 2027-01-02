package reqctx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

var atHead = event.WindowHead{SystemPrompt: "source prompt", Tools: []event.ToolSpec{
	{Name: "bash", Schema: json.RawMessage(`{}`)},
	{Name: "read", Schema: json.RawMessage(`{}`)},
	{Name: "write", Schema: json.RawMessage(`{}`)},
}}

func newAtLog(t *testing.T) driverLog {
	t.Helper()
	ctx := t.Context()
	l, err := sessionlog.Open(ctx, testdb.Database(t, "legion_window_at"), sessionlog.Config{Lease: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	if _, err := l.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	digest, err := l.PutAgentDefinition(ctx, "source", []byte("---\nname: source\nmodel: fake/m1\n---\nsource prompt\n"))
	if err != nil {
		t.Fatal(err)
	}
	sid, err := l.Create(ctx, testOwner, sessionlog.SessionSpec{
		Agent: "source", AgentDigest: digest, AgentOrigin: "/fixture/source.md",
	})
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := l.Acquire(ctx, sid, "window-at")
	if err != nil {
		t.Fatal(err)
	}
	return driverLog{t: t, ctx: ctx, log: l, sid: sid, epoch: epoch}
}

func (d driverLog) atCheckpoint(method event.Method, covers int64, opening, after []event.Item, provider *event.ProviderRef, raw []byte) int64 {
	d.t.Helper()
	ev, err := event.New(event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{Method: method, CoversToSeq: covers,
		WindowHead: &atHead, WindowItems: opening, AfterItems: after, Provider: provider})
	if err != nil {
		d.t.Fatal(err)
	}
	ev.Raw = raw
	return d.atWrite(ev)
}

func (d driverLog) atWrite(ev event.Event) int64 {
	d.t.Helper()
	seq, err := d.log.Write(d.ctx, d.sid, d.epoch, ev)
	if err != nil {
		d.t.Fatal(err)
	}
	return seq[0]
}

func (d driverLog) quiet(text string) int64 {
	d.t.Helper()
	ev, err := event.New(event.KindInput, event.AuthorGateway, event.Input{DeliveryID: uuid.NewString(), Source: event.SourceACP,
		Items: []event.Item{event.Text(event.RoleUser, text)}})
	if err != nil {
		d.t.Fatal(err)
	}
	seq, _, err := d.log.AppendInput(d.ctx, d.sid, testOwner, ev, sessionlog.AppendOpts{})
	if err != nil {
		d.t.Fatal(err)
	}
	return seq
}

func (d driverLog) fill(to int64) {
	d.t.Helper()
	h, err := d.log.Head(d.ctx, d.sid)
	if err != nil {
		d.t.Fatal(err)
	}
	for n := h.HeadSeq + 1; n <= to; n++ {
		if got := d.quiet(fmt.Sprint(n)); got != n {
			d.t.Fatalf("input seq = %d, want %d", got, n)
		}
	}
}

func (d driverLog) at(point int64, opts AtOptions) At {
	d.t.Helper()
	a, err := WindowAt(d.ctx, d.log, d.sid, point, opts)
	if err != nil {
		d.t.Fatal(err)
	}
	return a
}

func (d driverLog) fork(src uuid.UUID, at int64, a At) uuid.UUID {
	d.t.Helper()
	cp, err := ForkCheckpoint(a, event.ForkRef{Session: src, Seq: at}, "", false, nil, nil)
	if err != nil {
		d.t.Fatal(err)
	}
	sid, err := d.log.CreateFork(d.ctx, uuid.New(), testOwner, sessionlog.SessionSpec{Fork: &sessionlog.ForkPoint{Session: src, Seq: at}}, cp)
	if err != nil {
		d.t.Fatal(err)
	}
	return sid
}

func checkpointBody(t *testing.T, cp event.Event) event.Checkpoint {
	t.Helper()
	body, err := event.Decode[event.Checkpoint](cp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func assertItemText(t *testing.T, items []event.Item, want ...string) {
	t.Helper()
	var got []string
	for _, it := range items {
		for _, p := range it.Content {
			got = append(got, p.Text)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("window text %v; want %v", got, want)
	}
}

func TestWindowAtHead(t *testing.T) {
	t.Parallel()
	d := newAtLog(t)
	first := d.quiet("before open")
	if _, err := WindowAt(d.ctx, d.log, d.sid, first, AtOptions{}); !errors.Is(err, ErrNoWindow) {
		t.Fatalf("without checkpoint: %v", err)
	}
	d.atCheckpoint(event.MethodOpen, 0, nil, nil, nil, nil)
	assertItemText(t, d.at(first, AtOptions{}).AfterItems, "before open")
	newest := atHead
	newest.SystemPrompt = "compacted prompt"
	cp, err := Checkpoint(event.MethodSoft, first, []event.Item{event.Text(event.RoleUser, "summary")}, nil, newest)
	if err != nil {
		t.Fatal(err)
	}
	d.atWrite(cp)
	point := d.quiet("tail")
	a := d.at(point, AtOptions{})
	snap, err := d.log.Load(d.ctx, d.sid)
	if err != nil {
		t.Fatal(err)
	}
	w, err := Resume(snap.Checkpoint, snap.Tail)
	if err != nil {
		t.Fatal(err)
	}
	want, err := Items(w, target)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Items(Window{Checkpoint: &event.Checkpoint{WindowItems: a.WindowItems, AfterItems: a.AfterItems}}, target)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a.Head, newest) || !reflect.DeepEqual(got, want) {
		t.Fatalf("head or items differ from resume: %+v, %v; want %v", a.Head, got, want)
	}
	assertItemText(t, got, "summary", "tail")
	missingHead := d.write(event.KindCheckpoint, event.Checkpoint{Method: event.MethodSoft, CoversToSeq: point})
	if _, err := WindowAt(d.ctx, d.log, d.sid, missingHead, AtOptions{}); err == nil {
		t.Fatal("WindowAt accepted a checkpoint without a window head")
	}
}

type atRangeLog struct {
	sessionlog.Log
	ranges []sessionlog.SeqRange
}

func (l *atRangeLog) Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error) {
	l.ranges = append(l.ranges, sessionlog.SeqRange{From: from, To: to})
	return l.Log.Range(ctx, sid, from, to)
}

func TestWindowAtInsideCompaction(t *testing.T) {
	t.Parallel()
	d := newAtLog(t)
	d.atCheckpoint(event.MethodOpen, 0, []event.Item{event.Text(event.RoleUser, "opening")}, nil, nil, nil)
	d.fill(39)
	d.atCheckpoint(event.MethodSoft, 30, []event.Item{event.Text(event.RoleUser, "future summary")}, nil, nil, nil)
	log := &atRangeLog{Log: d.log}
	a, err := WindowAt(d.ctx, log, d.sid, 35, AtOptions{})
	if err != nil {
		t.Fatal(err)
	}
	assertItemText(t, a.WindowItems, "opening")
	var want []string
	for n := 2; n <= 35; n++ {
		want = append(want, fmt.Sprint(n))
	}
	assertItemText(t, a.AfterItems, want...)
	if !slices.Equal(log.ranges, []sessionlog.SeqRange{{From: 1, To: 35}}) {
		t.Fatalf("range reads %v, want only 1..35", log.ranges)
	}
}

func TestWindowAtMidTurn(t *testing.T) {
	t.Parallel()
	d := newAtLog(t)
	d.atCheckpoint(event.MethodOpen, 0, nil, nil, nil, nil)
	input := d.input("begin")
	d.write(event.KindTurnStarted, event.TurnStarted{Turn: 1, InputSeqs: []int64{input}})
	d.reply(1, "planning", call("first", "task", nil), call("second", "bash", nil))
	d.write(event.KindToolPlanned, event.ToolPlanned{Turn: 1, CallID: "first", Name: "task", Placement: event.PlacementDriver})
	point := d.write(event.KindToolPlanned, event.ToolPlanned{Turn: 1, CallID: "second", Name: "bash", Placement: event.PlacementExecutor})
	d.write(event.KindToolResult, event.ToolResult{CallID: "first", Status: event.StatusOK, Result: event.TextResult("future real result", false)})
	child := uuid.New()
	for _, opts := range []AtOptions{{}, {Self: "first", SelfSession: child}} {
		a := d.at(point, opts)
		var results []event.Item
		for _, it := range a.AfterItems {
			if it.Type == event.ItemFunctionCallOutput {
				results = append(results, it)
			}
		}
		if len(results) != 2 {
			t.Fatalf("results %#v, want two", results)
		}
		for i, id := range []string{"first", "second"} {
			r := results[i]
			want := fmt.Sprintf("This call may have run: it had not ended at event %d of session %s, the point this conversation continues from, so its result is not part of this conversation.", point, d.sid)
			if id == opts.Self {
				want = "This call started you: you are the subagent session " + child.String() + ". Your task follows."
			}
			if r.CallID != id || r.Status != "incomplete" || len(r.Output) != 1 || r.Output[0].Text != want {
				t.Fatalf("result %d = %#v, want %s: %s", i, r, id, want)
			}
		}
	}
	t.Run("fork turn numbers follow copied calls", func(t *testing.T) {
		d := d
		d.t, d.ctx = t, t.Context()
		fork := d.fork(d.sid, point, d.at(point, AtOptions{}))
		copy, err := WindowAt(d.ctx, d.log, fork, point+1, AtOptions{})
		if err != nil {
			t.Fatal(err)
		}
		cp, err := ForkCheckpoint(copy, event.ForkRef{Session: fork, Seq: point + 1}, "", false, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		b := checkpointBody(t, cp)
		s, err := core.Init(b.CoreStateVersion, b.CoreState)
		if err != nil || s.Turn != 1 || len(s.Calls) != 0 {
			t.Fatalf("fork state = %+v (%v); want turn 1 and no live calls", s, err)
		}
	})
	t.Run("closed call keeps the source result", func(t *testing.T) {
		d := d
		d.t, d.ctx = t, t.Context()
		d.write(event.KindCancelApplied, event.CancelApplied{Turn: 1, Code: event.CodeCancelled})
		ended := d.write(event.KindTurnEnded, event.TurnEnded{Turn: 1, Code: event.CodeCancelled, InputSeqs: []int64{input}})
		snap, err := d.log.Load(d.ctx, d.sid)
		if err != nil {
			t.Fatal(err)
		}
		source, err := Resume(snap.Checkpoint, snap.Tail)
		if err != nil {
			t.Fatal(err)
		}
		want, err := Items(source, target)
		if err != nil {
			t.Fatal(err)
		}
		copied := d.at(ended, AtOptions{}).AfterItems
		if !reflect.DeepEqual(copied, want) {
			t.Fatalf("copied items = %+v; want source items %+v", copied, want)
		}
		last := copied[len(copied)-1]
		if last.CallID != "second" || len(last.Output) != 1 || last.Output[0].Text != noResult {
			t.Fatalf("closed call was not answered with noResult: %+v", last)
		}
	})
}

func TestWindowAtFork(t *testing.T) {
	t.Parallel()
	d := newAtLog(t)
	d.atCheckpoint(event.MethodOpen, 0, []event.Item{event.Text(event.RoleUser, "root")}, nil, nil, nil)
	d.fill(5)
	a := d.at(5, AtOptions{})
	first := d.fork(d.sid, 5, a)
	inherited, err := WindowAt(d.ctx, d.log, first, 6, AtOptions{})
	if err != nil {
		t.Fatal(err)
	}
	second := d.fork(first, 6, inherited)
	fromFork, err := WindowAt(d.ctx, d.log, second, 3, AtOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if want := d.at(3, AtOptions{}); !reflect.DeepEqual(fromFork, want) {
		t.Fatalf("fork-of-fork at 3 = %+v, want %+v", fromFork, want)
	}
	assertItemText(t, fromFork.AfterItems, "2", "3")
}

func TestWindowAtRewound(t *testing.T) {
	t.Parallel()
	d := newAtLog(t)
	d.atCheckpoint(event.MethodOpen, 0, []event.Item{event.Text(event.RoleUser, "opening")}, nil, nil, nil)
	d.fill(87)
	request, err := event.New(event.KindRewindRequested, event.AuthorGateway, event.RewindRequested{ToSeq: 20, HeadSeq: 87})
	if err != nil {
		t.Fatal(err)
	}
	reqSeq, _, err := d.log.AppendInput(d.ctx, d.sid, testOwner, request, sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	rw := event.RewindRef{ToSeq: 20, RequestSeq: reqSeq}
	state := core.EncodeState(core.State{})
	cp, err := RewindCheckpoint(d.at(20, AtOptions{}), rw, 88, state, []string{"bash", "read", "write"})
	if err != nil {
		t.Fatal(err)
	}
	if body := checkpointBody(t, cp); !slices.Equal(body.CoreState, state) || body.CoversToSeq != 88 || body.Rewind == nil || body.Rewind.ToSeq != 20 {
		t.Fatalf("rewind body = %+v", body)
	}
	if seq := d.atWrite(cp); seq != 89 {
		t.Fatalf("rewind seq = %d, want 89", seq)
	}
	d.fill(95)
	a := d.at(95, AtOptions{})
	assertItemText(t, a.WindowItems, "opening")
	var want []string
	for n := 2; n <= 20; n++ {
		want = append(want, fmt.Sprint(n))
	}
	assertItemText(t, a.AfterItems, append(want, "90", "91", "92", "93", "94", "95")...)
	assertItemText(t, d.at(25, AtOptions{}).AfterItems, append(want, "21", "22", "23", "24", "25")...)
}

func TestWindowAtRemote(t *testing.T) {
	t.Parallel()
	d := newAtLog(t)
	d.atCheckpoint(event.MethodOpen, 0, nil, nil, nil, nil)
	d.fill(39)
	if plain := d.at(39, AtOptions{}); plain.Raw != nil || plain.Provider != nil || plain.OpensWith != "" {
		t.Fatalf("plain opening carries remote data: raw=%q provider=%+v opens_with=%q", plain.Raw, plain.Provider, plain.OpensWith)
	}
	opening := []event.Item{event.Text(event.RoleUser, "readable opening")}
	provider := &event.ProviderRef{Provider: "anthropic", API: string(agentloop.AnthropicMessages), ModelID: "claude-opus-5-5"}
	raw := []byte(`{"type":"compaction","content":"remote"}`)
	d.atCheckpoint(event.MethodRemote, 39, opening, nil, provider, raw)
	d.fill(45)
	check := func(a At) {
		t.Helper()
		if !reflect.DeepEqual(a.WindowItems, opening) || !reflect.DeepEqual(a.Provider, provider) || !slices.Equal(a.Raw, raw) || a.OpensWith != event.MethodRemote {
			t.Fatalf("remote window = %+v", a)
		}
		assertItemText(t, a.AfterItems, "41", "42", "43", "44", "45")
	}
	a := d.at(45, AtOptions{})
	check(a)
	fork := d.fork(d.sid, 45, a)
	snap, err := d.log.Load(d.ctx, fork)
	if err != nil {
		t.Fatal(err)
	}
	if body := checkpointBody(t, *snap.Checkpoint); !body.RemoteItem() {
		t.Fatalf("fork lost the remote opening: %+v", body)
	}
	copy, err := WindowAt(d.ctx, d.log, fork, 46, AtOptions{})
	if err != nil {
		t.Fatal(err)
	}
	check(copy)
}

func TestOpaqueByReply(t *testing.T) {
	t.Parallel()
	d := newAtLog(t)
	d.atCheckpoint(event.MethodOpen, 0, nil, nil, nil, nil)
	for i, name := range []string{"claude-opus-5-5", "claude-sonnet-5-5"} {
		d.quiet(name)
		d.write(event.KindModelReply, event.ModelReply{Turn: i + 1, Provider: "anthropic", API: string(agentloop.AnthropicMessages), Model: name,
			Items: []event.Item{{Type: modelcall.ItemAnthropicThinking, EncryptedContent: name}, event.Text(event.RoleAssistant, "reply")}})
	}
	a := d.at(5, AtOptions{})
	var models []string
	for _, it := range a.AfterItems {
		if it.Type != modelcall.ItemAnthropicThinking {
			continue
		}
		if it.ReplayFor == nil || it.ReplayFor.Provider != "anthropic" || it.ReplayFor.API != string(agentloop.AnthropicMessages) || it.ReplayFor.Model != it.EncryptedContent {
			t.Fatalf("bad replay target: %+v", it.ReplayFor)
		}
		models = append(models, it.ReplayFor.Model)
	}
	if !slices.Equal(models, []string{"claude-opus-5-5", "claude-sonnet-5-5"}) {
		t.Fatalf("copied reasoning from %v", models)
	}
	snapshot, err := d.log.Load(d.ctx, d.sid)
	if err != nil {
		t.Fatal(err)
	}
	source, err := Resume(snapshot.Checkpoint, snapshot.Tail)
	if err != nil {
		t.Fatal(err)
	}
	fork, err := d.log.Load(d.ctx, d.fork(d.sid, 5, a))
	if err != nil {
		t.Fatal(err)
	}
	copied, err := Resume(fork.Checkpoint, fork.Tail)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ provider, model, signature string }{
		{"anthropic", "claude-opus-5-5", "claude-opus-5-5"}, {"anthropic", "claude-sonnet-5-5", "claude-sonnet-5-5"}, {"other-provider", "claude-opus-5-5", ""},
	} {
		t.Run(tc.provider+"/"+tc.model, func(t *testing.T) {
			target := Target{Provider: tc.provider, API: agentloop.AnthropicMessages, Model: tc.model}
			got := buildAtRequest(t, copied, target, nil)
			want := buildAtRequest(t, source, target, nil)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("copied request differs from source: %v; want %v", got, want)
			}
			var signatures []string
			for _, m := range append(got.History, got.Input...) {
				for _, b := range m.Blocks {
					if b.Kind == agentloop.ThinkingBlock {
						signatures = append(signatures, b.Signature)
					}
				}
			}
			if tc.signature == "" && len(signatures) != 0 || tc.signature != "" && !slices.Equal(signatures, []string{tc.signature}) {
				t.Fatalf("replayed signatures = %v, want %q", signatures, tc.signature)
			}
		})
	}
}

func TestForkCheckpointMarker(t *testing.T) {
	prior := event.Text(event.RoleUser, "prior")
	for _, tc := range []struct {
		name, parent string
		keep, marker []string
		oneTurn      bool
	}{
		{"explore keeps read", "", []string{"read"}, []string{"read"}, false},
		{"btw", "", []string{}, []string{}, true},
		{"explore", "", nil, nil, false},
		{"child keeps every tool", "parent", []string{"write", "read", "bash", "task"}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := At{Head: atHead, AfterItems: []event.Item{prior}}
			cp, err := ForkCheckpoint(a, event.ForkRef{Session: uuid.New(), Seq: 7}, tc.parent, tc.oneTurn, tc.keep, nil)
			if err != nil {
				t.Fatal(err)
			}
			b := checkpointBody(t, cp)
			want := []event.Item{prior}
			if tc.marker != nil {
				want = append(want, event.ToolsAllowed(tc.marker))
			}
			s, err := core.Init(b.CoreStateVersion, b.CoreState)
			if err != nil || s.OneTurn != tc.oneTurn || s.Parent != tc.parent || !reflect.DeepEqual(b.AfterItems, want) {
				t.Fatalf("fork body = %+v, state = %+v, err = %v, want after items %+v", b, s, err, want)
			}
		})
	}
}

func TestRewindCheckpointMarker(t *testing.T) {
	for _, tc := range []struct {
		name              string
		prior, base, want []string
		add               bool
	}{
		{"new marker", nil, []string{"read"}, []string{"read"}, true},
		{"narrow newest", []string{"read", "write"}, []string{"read"}, []string{"read"}, true},
		{"never widen newest", []string{"read"}, []string{"bash", "read"}, nil, false},
		{"empty base", []string{"write"}, []string{}, []string{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := At{Head: atHead, AfterItems: []event.Item{event.Text(event.RoleUser, "before")}}
			if tc.prior != nil {
				a.AfterItems = append(a.AfterItems, event.ToolsAllowed(tc.prior))
			}
			cp, err := RewindCheckpoint(a, event.RewindRef{ToSeq: 7, RequestSeq: 9}, 9, nil, tc.base)
			if err != nil {
				t.Fatal(err)
			}
			got := checkpointBody(t, cp).AfterItems
			want := a.AfterItems
			if tc.add {
				want = append(want, event.ToolsAllowed(tc.want))
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("after_items = %+v, want %+v", got, want)
			}
		})
	}
}

func TestFrameRefs(t *testing.T) {
	t.Parallel()
	d := newAtLog(t)
	d.atCheckpoint(event.MethodOpen, 0, nil, nil, nil, nil)
	d.fill(39)
	opening := []event.Item{{Type: event.ItemMessage, Role: event.RoleUser, ID: "frame", Content: event.Parts{
		{Type: "input_text", Text: "unchanged"}, {Type: "input_image", ImageURL: "legion-frame:0", Detail: "high"},
		{Type: "input_image", ImageURL: "data:image/png;base64,Zg=="}, {Type: "input_image", ImageURL: "legion-frame:" + d.sid.String() + ":12:3"},
	}}}
	d.atCheckpoint(event.MethodSnapcompact, 39, opening, nil, nil, nil)
	fork := d.fork(d.sid, 40, d.at(40, AtOptions{}))
	a, err := WindowAt(d.ctx, d.log, fork, 41, AtOptions{})
	if err != nil {
		t.Fatal(err)
	}
	absolute := "legion-frame:" + d.sid.String() + ":40:0"
	opening[0].Content[1].ImageURL = absolute
	if !reflect.DeepEqual(a.WindowItems, opening) {
		t.Fatalf("copied frames = %+v; want %+v", a.WindowItems, opening)
	}
	for _, ref := range []string{"legion-frame:0", absolute} {
		id, seq, n, ok := ParseFrameRef(ref, d.sid, 40)
		if !ok || id != d.sid || seq != 40 || n != 0 || AbsoluteFrameRef(id, seq, n) != absolute {
			t.Fatalf("parse %q = %s:%d:%d, %v", ref, id, seq, n, ok)
		}
	}
	for _, ref := range []string{"legion-frame:-1", "legion-frame:+1", "legion-frame:bad:40:1", "legion-frame:" + d.sid.String() + ":0:0", "data:image/png;base64,Zg=="} {
		if _, _, _, ok := ParseFrameRef(ref, d.sid, 40); ok {
			t.Errorf("accepted %q as a frame", ref)
		}
	}
}

func TestConvertPlacesChange(t *testing.T) {
	asst := event.Text(event.RoleAssistant, "reply")
	result := modelcall.ResultItem("call", event.StatusOK, event.TextResult("result", false))
	user := event.Text(event.RoleUser, "new input")
	read, none := event.ToolsAllowed([]string{"read"}), event.ToolsAllowed(nil)
	for _, tc := range []struct {
		name  string
		items []event.Item
		want  []agentloop.ToolChange
	}{
		{"after the whole run", []event.Item{asst, read, result, user}, []agentloop.ToolChange{{After: 2, Allowed: []string{"read"}}}},
		{"net change", []event.Item{asst, read, result, none, user, asst}, []agentloop.ToolChange{{After: 2, Allowed: []string{}}}},
		{"wait for user", []event.Item{asst, read}, nil},
		{"prior user", []event.Item{user, read, asst}, []agentloop.ToolChange{{After: 0, Allowed: []string{"read"}}}},
		{"ignore invisible messages", []event.Item{asst, read, {Type: event.ItemMessage, Role: event.RoleUser}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, changes, err := modelcall.Convert(tc.items)
			if err != nil || !reflect.DeepEqual(changes, tc.want) {
				t.Fatalf("changes = %+v (%v), want %+v", changes, err, tc.want)
			}
		})
	}
}

func buildAtRequest(t *testing.T, w Window, target Target, base []string) modelcall.Request {
	t.Helper()
	r, err := Build(event.WindowHead{}, w, target, base)
	if err != nil {
		t.Fatal(err)
	}
	incremental, err := w.Build(event.WindowHead{}, target, base)
	if err != nil {
		t.Fatal(err)
	}
	incremental.Prefix = nil
	if !reflect.DeepEqual(incremental, r) {
		t.Fatalf("incremental request differs from replay: %+v; want %+v", incremental, r)
	}
	return r
}

func TestBuildMarkerEffectiveList(t *testing.T) {
	for _, tc := range []struct{ marker, base, want []string }{
		{[]string{"task", "read", "read", "bash", "write"}, []string{"bash", "read", "write", "task"}, []string{"bash", "read", "write"}},
		{[]string{"read", "write"}, []string{"read"}, []string{"read"}},
		{[]string{"read"}, nil, []string{}},
	} {
		marker := event.ToolsAllowed(tc.marker)
		w := Window{Checkpoint: &event.Checkpoint{WindowHead: &atHead, AfterItems: []event.Item{marker, event.Text(event.RoleUser, "request")}}}
		r := buildAtRequest(t, w, target, tc.base)
		if want := []agentloop.ToolChange{{After: 0, Allowed: tc.want}}; !reflect.DeepEqual(r.ToolChanges, want) {
			t.Fatalf("tool changes = %+v, want %+v", r.ToolChanges, want)
		}
		if got, _ := marker.AllowedTools(); !slices.Equal(got, tc.marker) {
			t.Fatalf("Build mutated the checkpoint marker: %v", got)
		}
	}
}

func TestBuildPrefixStableWithMarker(t *testing.T) {
	w := Window{Checkpoint: &event.Checkpoint{WindowHead: &atHead, AfterItems: []event.Item{event.ToolsAllowed([]string{"read"}), event.Text(event.RoleUser, "first")}}}
	base := []string{"bash", "read", "write"}
	first := buildAtRequest(t, w, target, base)
	reply, err := event.New(event.KindModelReply, event.AuthorDriver, event.ModelReply{Provider: "anthropic", API: string(agentloop.AnthropicMessages), Model: model, Items: []event.Item{event.Text(event.RoleAssistant, "reply")}})
	if err != nil {
		t.Fatal(err)
	}
	reply.Seq = 1
	w.Append(reply)
	second := buildAtRequest(t, w, target, base)
	a, b := append(first.History, first.Input...), append(second.History, second.Input...)
	firstTools, _ := json.Marshal(first.Tools)
	secondTools, _ := json.Marshal(second.Tools)
	if len(a) != 1 || len(b) != 2 || !reflect.DeepEqual(a, b[:len(a)]) || !reflect.DeepEqual(first.ToolChanges, []agentloop.ToolChange{{After: 0, Allowed: []string{"read"}}}) || !reflect.DeepEqual(first.ToolChanges, second.ToolChanges) || !bytes.Equal(firstTools, secondTools) {
		t.Fatalf("request prefix or tools changed:\n%+v\n%+v", first, second)
	}
}
