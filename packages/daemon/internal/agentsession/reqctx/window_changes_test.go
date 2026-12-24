package reqctx

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/testport"
)

func windowChangesScript(t *testing.T) []event.Event {
	t.Helper()
	s := &script{t: t, events: prefixStableScript(t).events}
	latest := func() int64 { return s.events[len(s.events)-1].Seq }
	checkpoint := func(method event.Method, covered int64, items []event.Item, head event.WindowHead) {
		t.Helper()
		cp, err := Checkpoint(method, covered, items, []byte("core"), head)
		if err != nil {
			t.Fatal(err)
		}
		cp.Seq = latest() + 1
		s.events = append(s.events, cp)
	}

	s.add(event.KindModelReply, event.AuthorDriver, event.ModelReply{
		API: string(agentloop.AnthropicMessages), Model: model, Finish: "refusal",
		Fault: &event.Fault{Detail: "the model refused"}, RequestSeq: latest(),
	})
	s.add(event.KindTurnEnded, event.AuthorDriver, event.TurnEnded{Turn: 2, Code: event.CodeModelRefused})
	s.built = s.input("Read d.go.")
	c5 := call("c5", "read", map[string]string{"path": "d.go"})
	s.reply(model, "Reading d.go.", c5)
	s.planned(c5)
	s.add(event.KindCancelRequested, event.AuthorGateway, event.CancelRequested{DeliveryID: "stop"})
	s.add(event.KindCancelApplied, event.AuthorDriver, event.CancelApplied{Turn: 3, Killed: []string{"c5"}, Code: event.CodeCancelled})
	s.add(event.KindTurnEnded, event.AuthorDriver, event.TurnEnded{Turn: 3, Code: event.CodeCancelled})
	cancelled := latest()
	s.built = s.input("Read e.go instead.")
	c6 := call("c6", "read", map[string]string{"path": "e.go"})
	s.reply(model, "Reading e.go.", c6)
	s.planned(c6)
	s.input("And f.go.")
	s.result("c6", "package e\n")
	i := len(s.events) - 1
	for s.events[i].Kind != event.KindCheckpoint {
		i--
	}
	items, err := Soft(t.Context(), windowOf(t, s.events[i], s.events), cancelled, SoftOptions{},
		func(context.Context, modelcall.Request) (string, error) {
			return "Earlier: the files were listed and noted.", nil
		})
	if err != nil {
		t.Fatal(err)
	}
	checkpoint(event.MethodSoft, cancelled, items, WindowHead(head(), tools))
	s.built = latest()
	s.reply(model, "Both read.")
	s.add(event.KindTurnEnded, event.AuthorDriver, event.TurnEnded{Turn: 4, Code: event.CodeDone})
	checkpoint(event.MethodNewWindow, latest(), []event.Item{event.Text(event.RoleUser, "Working notes: e.go read.")},
		WindowHead(Head{Role: "You are a reviewer."}, tools))
	s.built = s.input("Review e.go.")
	c7 := call("c7", "read", map[string]string{"path": "e.go"})
	s.reply(model, "Reviewing.", c7)
	s.planned(c7)
	s.result("c7", "package e\n")

	// Three refused calls leave a tool message with spare block capacity. A preview
	// adds a missing result for the fourth call; its real result must not overwrite
	// the preview's backing array and make the wire cache mistake it for the old block.
	s.built = latest()
	c8 := call("c8", "read", map[string]string{"path": "g.go"})
	replyItems := []event.Item{c8}
	for _, id := range []string{"c9", "c10", "c11"} {
		replyItems = append(replyItems, call(id, "read", map[string]string{}))
	}
	for _, id := range []string{"c9", "c10", "c11"} {
		replyItems = append(replyItems, event.Item{Type: event.ItemFunctionCallOutput, CallID: id, Status: "incomplete",
			Output: event.Parts{{Type: "input_text", Text: "path is required"}}})
	}
	s.reply(model, "Reading g.go.", replyItems...)
	s.planned(c8)
	s.result("c8", "package g\n")
	s.input("Thanks.")
	return s.events
}

func requestRecorder(t *testing.T) func(modelcall.Request) []byte {
	t.Helper()
	bodies := make(chan []byte, 1)
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		select {
		case bodies <- body:
		default:
			http.Error(w, "unexpected second request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range [][2]string{
			{"message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"` + model + `","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":1}}}`},
			{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
			{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Done."}}`},
			{"content_block_stop", `{"type":"content_block_stop","index":0}`},
			{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":2}}`},
			{"message_stop", `{"type":"message_stop"}`},
		} {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e[0], e[1])
		}
	})}}
	server.Start()
	t.Cleanup(server.Close)
	routes := []modelcall.Route{{Model: agentloop.Model{ID: model, Endpoint: agentloop.Endpoint{
		Kind: agentloop.AnthropicMessages, BaseURL: server.URL,
		Token: func(context.Context) (string, error) { return "test-key", nil },
	}}}}
	return func(req modelcall.Request) []byte {
		t.Helper()
		req.Time, req.OutputTokens = time.Minute, 1024
		out, err := (modelcall.Client{}).Call(t.Context(), routes, 0, func(modelcall.Route) (modelcall.Request, error) { return req, nil }, nil)
		if err != nil || out.Answer == nil {
			t.Fatalf("model call: %+v, %v", out, err)
		}
		select {
		case body := <-bodies:
			return body
		default:
			t.Fatal("the provider received no request")
			return nil
		}
	}
}

// Compare incremental, resumed, and full rebuilds at every step. The HTTP check also
// exercises the boundary between request projection and the provider's encoded cache.
func TestAProjectionSendsWhatAWholeRebuildSendsAcrossEveryWindowChange(t *testing.T) {
	t.Parallel()
	events := windowChangesScript(t)
	send := requestRecorder(t)
	targets := []Target{target, {API: agentloop.AnthropicMessages, Model: "claude-other"}, {API: agentloop.OpenAIResponses, Model: model}}
	current := WindowHead(head(), tools)
	var live Window
	var newest *event.Event
	var opened *event.Checkpoint
	sent := 0
	for i, ev := range events {
		if ev.Kind == event.KindCheckpoint {
			if err := live.Rebase(ev); err != nil {
				t.Fatal(err)
			}
			cp, err := event.Decode[event.Checkpoint](ev.Body)
			if err != nil {
				t.Fatal(err)
			}
			newest, opened = &events[i], &cp
		} else {
			live.Append(ev)
		}
		var tail []event.Event
		for _, e := range events[:i+1] {
			if e.Kind != event.KindCheckpoint && (opened == nil || e.Seq > opened.CoversToSeq) {
				tail = append(tail, e)
			}
		}
		resumed, err := Resume(newest, tail)
		if err != nil {
			t.Fatal(err)
		}
		if ev.Kind == event.KindCancelApplied {
			live = resumed
		}
		whole := Window{Checkpoint: opened, Events: tail}
		for _, to := range targets {
			want, err := Build(current, whole, to)
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range []struct {
				name   string
				window *Window
			}{{"live", &live}, {"resumed", &resumed}} {
				got, err := w.window.Build(current, to)
				if err != nil {
					t.Fatalf("seq %d, %s window, target %+v: %v", ev.Seq, w.name, to, err)
				}
				prefix := got.Prefix
				got.Prefix = nil
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("seq %d, %s window, target %+v: request differs from a whole rebuild:\ngot %s\nwant %s",
						ev.Seq, w.name, to, render(append(got.History, got.Input...)), render(append(want.History, want.Input...)))
				}
				if w.name != "live" || to != target || len(want.History)+len(want.Input) == 0 {
					continue
				}
				got.Prefix = prefix
				if full, cached := send(want), send(got); !bytes.Equal(cached, full) {
					t.Fatalf("seq %d: the provider received other bytes from the projection:\ngot  %s\nwant %s", ev.Seq, cached, full)
				}
				sent++
			}
		}
	}
	if sent == 0 {
		t.Fatal("no request reached the provider")
	}
}
