package driver

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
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
				got, err := s.translate(ev, event.RefusalStreak{})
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
