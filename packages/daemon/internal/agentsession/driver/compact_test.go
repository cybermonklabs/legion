package driver

import (
	"bytes"
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/compact"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type compactionResult struct {
	name   compact.Name
	result compact.Result
}

func (m compactionResult) Name() compact.Name                     { return m.name }
func (m compactionResult) Available(compact.Input) (bool, string) { return true, "" }
func (m compactionResult) Run(context.Context, compact.Input) (compact.Result, error) {
	return m.result, nil
}

func TestCompactWritesOneCheckpoint(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.agents["coder"] = []byte("---\nname: coder\nmodel: fake/m1\ntools: [notes]\n---\nYou code.\n")
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) { return say("answered"), nil }
	items := []event.Item{event.Text(event.RoleUser, "compacted conversation")}
	provider := &event.ProviderRef{Provider: "fake", API: "openai-responses", ModelID: "m1", ServedModel: "m1-dated", APIVersion: "v1"}
	raw := []byte(`{"type":"compaction","id":"cmp_example","encrypted_content":"opaque fixture"}`)
	frames := [][]byte{[]byte("first frame"), []byte("second frame")}
	u1, u2 := &event.Usage{Input: 40, Output: 5, CostUSD: 1}, &event.Usage{Input: 30, Output: 4, CostUSD: 2}
	d, _ := r.start("driver", func(c *Config) {
		c.CompactAt = 0
		p := c.Deployment.Providers["fake"]
		p.Models = map[string]agentdef.ModelEntry{"m1": {ContextWindow: 2000}}
		c.Deployment.Providers["fake"] = p
		c.CompactionOrder = []compact.Name{"shake", "remote"}
	}, WithCompactionMethods(
		compactionResult{"shake", compact.Result{TokensAfter: 1500, Usage: u1}},
		compactionResult{"remote", compact.Result{TokensAfter: 100, WindowItems: items, Provider: provider, Raw: raw, Frames: frames, Usage: u2}},
	))
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "d1", strings.Repeat("abcd", 1600))
	end := r.await(sid, "first turn to end", turnEnded(1))
	if turn := decode[event.TurnEnded](t, end); turn.Code != event.CodeDone {
		t.Fatalf("seed turn ended with %s, want done", turn.Code)
	}
	ctx := testwait.Context(t)
	if _, _, err := r.log.AppendInput(ctx, sid, testOwner, mustEvent(t, event.KindCompactRequested, event.AuthorGateway,
		event.CompactRequested{DeliveryID: "compact"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	outcome := r.await(sid, "a compaction outcome", func(ev event.Event) bool {
		return ev.Seq > end.Seq && (ev.Kind == event.KindCheckpoint || ev.Kind == event.KindCompactionFailed)
	})
	if outcome.Kind != event.KindCheckpoint {
		t.Fatalf("compaction did not write a checkpoint: %s", outcome.Body)
	}
	testwait.Eventually(t, "driver to finish compaction", func() bool { return d.Held() == 0 })
	var checkpoints []event.Event
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindCheckpoint && ev.Seq > end.Seq {
			checkpoints = append(checkpoints, ev)
		}
	}
	if len(checkpoints) != 1 {
		t.Fatalf("compaction wrote %d checkpoints; want exactly one", len(checkpoints))
	}
	ev := checkpoints[0]
	cp := decode[event.Checkpoint](t, ev)
	var shown int64
	for _, e := range r.events(sid) {
		if e.Kind == event.KindModelReply && e.Seq < end.Seq {
			shown = decode[event.ModelReply](t, e).RequestSeq
		}
	}
	if shown == 0 || cp.Method != event.MethodRemote || cp.CoversToSeq != shown || cp.WindowHead == nil || cp.WindowHead.Digest == "" || cp.Turn == nil || cp.Turn.Turn != 1 {
		t.Fatalf("checkpoint does not identify the winning method, covered turn and new head: %+v", cp)
	}
	state, err := core.Init(cp.CoreStateVersion, cp.CoreState)
	if err != nil || state.Phase != core.Running || !state.Calling || state.Turn != 1 || state.Seq != shown {
		t.Fatalf("checkpoint's core state = %+v, %v; want the call in turn 1 at shown seq %d", state, err, shown)
	}
	gotRaw, err := r.log.Raw(ctx, sid, ev.Seq)
	if err != nil || !reflect.DeepEqual(cp.WindowItems, items) || !reflect.DeepEqual(cp.Provider, provider) || !bytes.Equal(gotRaw, raw) {
		t.Fatalf("wrong result in checkpoint: items=%+v provider=%+v raw=%q error=%v", cp.WindowItems, cp.Provider, gotRaw, err)
	}
	gotFrames, err := r.log.Frames(ctx, sid, ev.Seq)
	if err != nil || cp.Frames != len(frames) || !reflect.DeepEqual(gotFrames, frames) {
		t.Fatalf("frames = %q (checkpoint count %d), %v; want %q", gotFrames, cp.Frames, err, frames)
	}
	if cp.TokensBefore <= 220 || cp.TokensAfter != 100 || cp.Usage == nil || *cp.Usage != (event.Usage{Input: 70, Output: 9, CostUSD: 3}) {
		t.Fatalf("wrong token sizes or aggregate usage: before=%d after=%d usage=%+v", cp.TokensBefore, cp.TokensAfter, cp.Usage)
	}
	want := []event.Attempt{
		{Method: "shake", Outcome: "too_little", Detail: "left the request at about 1500 tokens, above the recovery band 1360", TokensAfter: 1500, Usage: u1},
		{Method: "remote", Outcome: "chosen", TokensAfter: 100, Usage: u2},
	}
	if !reflect.DeepEqual(cp.Attempts, want) {
		t.Fatalf("attempts = %+v; want %+v", cp.Attempts, want)
	}
}

func TestCompactFailedIdle(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.agents["coder"] = []byte("---\nname: coder\nmodel: fake/m1\ncompaction: [soft, remote]\n---\nYou code.\n")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.system == "You code." {
			return say("answered"), nil
		}
		res := failed("summary model unavailable")
		res.Step.Usage = agentloop.Usage{Input: 13, Output: 2, CostUSD: 1}
		return res, nil
	}
	d, _ := r.start("driver", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "d1", "first")
	end := r.await(sid, "first turn to end", turnEnded(1))
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, mustEvent(t, event.KindCompactRequested, event.AuthorGateway,
		event.CompactRequested{DeliveryID: "compact"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	ev := r.await(sid, "compaction failure", kind(event.KindCompactionFailed))
	testwait.Eventually(t, "driver to release the idle session", func() bool { return d.Held() == 0 })
	if f := decode[event.CompactionFailed](t, ev); !slices.Equal(f.Order, []event.Method{"soft", "remote"}) ||
		len(f.Attempts) != 2 || f.Attempts[0].Outcome != "failed" || f.Attempts[1].Outcome != "unavailable" || f.Usage.CostUSD != 1 {
		t.Fatalf("compaction failure = %+v; want the failed soft and unavailable remote attempts and $1 usage", f)
	}
	var after []event.Kind
	for _, e := range r.events(sid) {
		if e.Seq > end.Seq {
			after = append(after, e.Kind)
		}
	}
	if !slices.Equal(after, []event.Kind{event.KindCompactRequested, event.KindCompactionFailed}) {
		t.Fatalf("after the turn ended, log holds %v; want just the compact request and its failure", after)
	}
}

func TestCompactCountsTheUnansweredInputInBothSizes(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.agents["coder"] = []byte("---\nname: coder\nmodel: fake/m1\ncompaction: [shake]\n---\nYou code.\n")
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) { return say("answered"), nil }
	r.start("driver", func(c *Config) { c.CompactAt = 1000 })
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "first", "first")
	r.await(sid, "first turn to end", turnEnded(1))

	const userTokens = 4000
	input := r.send(sid, "large", strings.Repeat("abcd", userTokens))
	ev := r.await(sid, "compaction before the large call", func(ev event.Event) bool {
		return ev.Kind == event.KindCheckpoint && ev.Seq > input
	})
	cp := decode[event.Checkpoint](t, ev)
	if cp.CoversToSeq >= input {
		t.Fatalf("checkpoint covers through %d; unanswered input at %d must stay in the tail", cp.CoversToSeq, input)
	}
	if cp.TokensBefore < userTokens || cp.TokensAfter < userTokens {
		t.Fatalf("checkpoint sizes before=%d after=%d; both must include the %d-token unanswered input",
			cp.TokensBefore, cp.TokensAfter, userTokens)
	}
	r.await(sid, "second turn to end", turnEnded(2))
}

func TestCompactHeadroomUsesTheStricterThreshold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		first, fallback int
	}{
		{"first route smaller", 1000, 4000},
		{"fallback route smaller", 4000, 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testCompactHeadroomAfterFallback(t, tc.first, tc.fallback)
		})
	}
}

func testCompactHeadroomAfterFallback(t *testing.T, first, fallback int) {
	t.Helper()
	r := newRig(t, rigOptions{})
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1, fake/m2]\ncompaction: [shake]\n---\nYou code.\n")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.model == "m1" {
			return failed("first route unavailable"), nil
		}
		if req.lastUser() == "second" && !strings.Contains(req.userText(), "compacted") {
			if len(req.results()) == 0 {
				return calls(toolCall{"notes", "notes", `{"text":"keep this"}`}), nil
			}
			return agentloop.CallResult{Fault: agentloop.FaultLength, FinishRaw: "model_context_window_exceeded"}, nil
		}
		return say("answered"), nil
	}
	r.start("driver", func(c *Config) {
		c.CompactAt = CompactAtWindow
		p := c.Deployment.Providers["fake"]
		p.Models = map[string]agentdef.ModelEntry{
			"m1": {ContextWindow: first}, "m2": {ContextWindow: fallback},
		}
		c.Deployment.Providers["fake"] = p
	}, WithCompactionMethods(compactionResult{"shake", compact.Result{
		WindowItems: []event.Item{event.Text(event.RoleUser, "compacted")}, TokensAfter: 900,
	}}))
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "first", "first")
	r.await(sid, "first turn to end", turnEnded(1))
	input := r.send(sid, "second", "second")
	ev := r.await(sid, "compaction after the fallback's tool call", func(ev event.Event) bool {
		return ev.Kind == event.KindCheckpoint && ev.Seq > input
	})
	cp := decode[event.Checkpoint](t, ev)
	if cp.Turn == nil || cp.Turn.Turn != 2 || cp.Turn.ModelID != "m2" {
		t.Fatalf("checkpoint turn = %+v; want open turn 2 answered by fallback m2", cp.Turn)
	}
	if len(cp.Attempts) != 1 || cp.Attempts[0].Outcome != "chosen" || cp.Attempts[0].Detail != "above headroom" {
		t.Fatalf("attempts = %+v; 900 tokens must be above headroom for the stricter 850-token threshold", cp.Attempts)
	}
	r.await(sid, "second turn to end", turnEnded(2))
}
