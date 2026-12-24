package driver

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/clock/clocktest"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func TestLargeInputIsNotDecodedAgainForTheCoreOrRequestSizing(t *testing.T) {
	var s session
	ev, err := event.New(event.KindInput, event.AuthorGateway, event.Input{
		DeliveryID: "input", Source: event.SourceACP, Wake: true,
		Items: []event.Item{event.Text(event.RoleUser, strings.Repeat("a", 800_000))},
	})
	if err != nil {
		t.Fatal(err)
	}
	ev.Seq = 17
	s.window.Append(ev)
	for _, tc := range []struct {
		name string
		run  func(*testing.B)
	}{
		{"translate", func(b *testing.B) {
			for b.Loop() {
				got, err := s.translate(replayEvent{Event: ev}, event.RefusalStreak{})
				if err != nil || got != (core.Input{Seq: 17, Wake: true}) {
					panic(fmt.Sprintf("translate: %+v, %v", got, err))
				}
			}
		}},
		{"size", func(b *testing.B) {
			for b.Loop() {
				if got := s.requestTokens(); got != 200_000 {
					panic(fmt.Sprintf("request size: %d, want 200000 tokens", got))
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := testing.Benchmark(tc.run).AllocedBytesPerOp(); got > 4096 {
				t.Fatalf("reusing an 800 KB input allocated %d bytes; want at most 4 KiB", got)
			}
		})
	}
}

func TestSoftCompactionDiscardsTheWireCacheBeforeCallingTheModel(t *testing.T) {
	// A summary's request marks the session's lease (summarizer); a bare lease of no driver takes it.
	s := session{lease: &lease{ctx: t.Context(), r: &renewer{}}, d: &Driver{cfg: Config{OutputTokens: 1024}},
		routes: []modelcall.Route{{Model: agentloop.Model{ID: "test"}}}}
	ev, err := event.New(event.KindInput, event.AuthorGateway, event.Input{
		Items: []event.Item{event.Text(event.RoleUser, "Read this before compacting.")},
	})
	if err != nil {
		t.Fatal(err)
	}
	ev.Seq = 1
	s.window.Append(ev)
	head := event.WindowHead{SystemPrompt: "Keep the task."}
	target := reqctx.Target{API: agentloop.AnthropicMessages, Model: "test"}
	build := func() modelcall.Request {
		r, err := s.window.Build(head, target)
		if err != nil || r.Prefix == nil {
			t.Fatalf("build: prefix missing or invalid: %v", err)
		}
		return r
	}
	before := build()
	calls := 0
	s.d.cfg.Model = func(context.Context, agentloop.CallRequest) (agentloop.CallResult, error) {
		calls++
		after := build()
		if after.Prefix == before.Prefix {
			t.Error("the soft compaction call still retains the old wire cache")
		}
		after.Prefix, before.Prefix = nil, nil
		if !reflect.DeepEqual(after, before) {
			t.Error("discarding the wire cache changed the original request before the checkpoint")
		}
		return say("The task is still open."), nil
	}
	items, _, err := s.methods(0, s.imageEstimate(), nil)(t.Context(), event.MethodSoft, ev.Seq)
	if err != nil || len(items) != 1 || calls != 1 {
		t.Fatalf("soft compaction: %d items, %d model calls, %v", len(items), calls, err)
	}
}

func TestFedInputDoesNotRetainItsRawTextForCheckpointReplay(t *testing.T) {
	s := session{d: &Driver{}}
	s.apply(core.Opened{})
	s.origin.state = s.state
	text := strings.Repeat("an escaped log line\n", 8192)
	ev, err := event.New(event.KindInput, event.AuthorGateway, event.Input{
		DeliveryID: "quiet-log", Source: event.SourceACP, Wake: true,
		Items: []event.Item{event.Text(event.RoleUser, text)},
	})
	if err != nil {
		t.Fatal(err)
	}
	ev.Seq = 1
	if err := s.feed(ev, false, false); err != nil {
		t.Fatal(err)
	}
	if raw := len(s.since[0].Body) + len(s.window.Events[0].Body); raw != 0 {
		t.Errorf("the live session still holds %d bytes of raw input alongside its decoded text", raw)
	}
	built, err := s.window.Build(event.WindowHead{}, reqctx.Target{API: agentloop.AnthropicMessages})
	if err != nil || len(built.Input) != 1 || len(built.Input[0].Blocks) != 1 || built.Input[0].Blocks[0].Text != text {
		t.Fatalf("the decoded input did not reach the prompt: %v", err)
	}
	// Replaying the covered prefix cannot look up this input in the new window.
	s.window = reqctx.Window{}
	if got, _ := s.at(ev.Seq); !reflect.DeepEqual(got, s.state) {
		t.Fatalf("checkpoint replay lost the input's wake: got %+v, live state %+v", got, s.state)
	}
}

// A fed model reply and tool result are decoded once, as an input is: the window and the
// checkpoint replay share the decoded bodies, and neither keeps the log's raw bytes beside them.
// Replaying the events after the window has moved on folds the same state and facts.
func TestAFedReplyAndResultDoNotRetainTheirRawBodies(t *testing.T) {
	// The lease's epoch is one no event names, so feeding hands no event to a live sink.
	s := session{d: &Driver{}, lease: &lease{epoch: 1}, planned: map[core.CallID]event.ToolPlanned{},
		replyCalls: map[core.CallID]event.Item{}, startedOn: map[core.CallID]string{}, terminal: map[int64]core.Fault{}}
	s.apply(core.Opened{})
	s.origin.state = s.state
	long := strings.Repeat("a line of the model's answer\n", 4096)
	evs := []event.Event{
		mustEvent(t, event.KindInput, event.AuthorGateway, event.Input{DeliveryID: "go", Source: event.SourceACP, Wake: true,
			Items: []event.Item{event.Text(event.RoleUser, "Run it.")}}),
		mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}),
		mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: 1, RequestSeq: 2, Model: "m1",
			Usage: event.Usage{Input: 7, Output: 3}, Items: []event.Item{event.Text(event.RoleAssistant, long)}}),
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{CallID: "c1", Name: "bash", Turn: 1,
			Args: []byte(`{"command":"ls"}`), Placement: event.PlacementExecutor}),
		mustEvent(t, event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{CallID: "c1", ExecutorID: "x"}),
		mustEvent(t, event.KindToolResult, event.AuthorExecutor, event.ToolResult{CallID: "c1", Status: event.StatusOK,
			Result: event.TextResult(long, false)}),
	}
	for i := range evs {
		evs[i].Seq = int64(i + 1)
		if err := s.feed(evs[i], false, false); err != nil {
			t.Fatal(err)
		}
	}
	for _, i := range []int{2, 5} {
		if raw := len(s.since[i].Body) + len(s.window.Events[i].Body); raw != 0 {
			t.Errorf("the live session still holds %d raw bytes of its %s beside the decoded body", raw, evs[i].Kind)
		}
	}
	if got := s.imageEstimate().eventTokens(s.window.Events[2]); got == 0 {
		t.Error("sizing read nothing of the fed reply")
	}
	live, facts := s.state, s.facts
	s.window = reqctx.Window{}
	if got, f := s.at(evs[len(evs)-1].Seq); !reflect.DeepEqual(got, live) || !reflect.DeepEqual(f, facts) {
		t.Fatalf("checkpoint replay folded state %+v and facts %+v; live %+v and %+v", got, f, live, facts)
	}
}

// Neither the window nor the replay slice keeps a fed model reply's or tool result's raw bytes, so
// every reader of one reads the window's decoded body: the facts (the turn's model and spend, and
// the files a write changed), the request's size and metered ratio, the size of a result, and the
// session's final message. A reader that decoded the event's own body would read nothing.
func TestEveryReaderOfAFedReplyAndResultReadsItsDecodedBody(t *testing.T) {
	registry, err := tools.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	s := session{d: &Driver{cfg: Config{Clock: clocktest.New(time.Unix(0, 0))}, tools: registry}, lease: &lease{epoch: 1},
		planned: map[core.CallID]event.ToolPlanned{}, replyCalls: map[core.CallID]event.Item{}, startedOn: map[core.CallID]string{},
		terminal: map[int64]core.Fault{}}
	s.apply(core.Opened{})
	s.origin.state = s.state
	long := strings.Repeat("a line of the model's answer\n", 4096)
	args := `{"path":"a.txt","content":"x"}`
	evs := []event.Event{
		mustEvent(t, event.KindInput, event.AuthorGateway, event.Input{DeliveryID: "go", Source: event.SourceACP, Wake: true,
			Items: []event.Item{event.Text(event.RoleUser, "Write it.")}}),
		mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}),
		mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: 1, RequestSeq: 2, Model: "m1",
			Usage: event.Usage{Input: 7, Output: 3, Metered: true}, Items: []event.Item{event.Text(event.RoleAssistant, long),
				{Type: event.ItemFunctionCall, CallID: "c1", Name: tools.Write, Arguments: args}}}),
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{CallID: "c1", Name: tools.Write, Turn: 1,
			Args: []byte(args), Placement: event.PlacementDriver}),
		mustEvent(t, event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{CallID: "c1", ExecutorID: "x"}),
		mustEvent(t, event.KindToolResult, event.AuthorExecutor, event.ToolResult{CallID: "c1", Status: event.StatusOK,
			Result: event.TextResult(long, false)}),
	}
	for i := range evs {
		evs[i].Seq = int64(i + 1)
		if err := s.feed(evs[i], false, false); err != nil {
			t.Fatal(err)
		}
	}
	if s.facts.turn.Model != "m1" || s.facts.turn.Usage.Input != 7 || !slices.Contains(s.facts.totals.ChangedFiles, "a.txt") {
		t.Errorf("the facts did not fold the reply and the result: turn %+v, changed files %v", s.facts.turn, s.facts.totals.ChangedFiles)
	}
	result := s.imageEstimate().eventTokens(s.window.Events[5])
	if result == 0 {
		t.Error("sizing read nothing of the fed result")
	}
	if got, want := s.requestTokens(), 7+3+result; got != want {
		t.Errorf("the next request is %d tokens, want %d: the metered reply's input and output and the result after it", got, want)
	}
	if s.meteredRatio() == 0 {
		t.Error("the metered ratio found no metered reply")
	}
	if end := s.sessionEnded(core.CodeDone); text(end.FinalMessage) != long {
		t.Errorf("the session's final message is %d bytes, want the reply's %d", len(text(end.FinalMessage)), len(long))
	}
}
