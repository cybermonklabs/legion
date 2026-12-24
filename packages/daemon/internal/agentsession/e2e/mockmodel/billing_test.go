package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
)

// The mock knows its charges from the request size and its scripted output, independently
// of which usage fields the harness decodes. Cut its wire bytes before, at and after the
// usage boundaries, then at reproducible random offsets, through the real SDK and journal builder.
func TestRecordedSpendMatchesMockBillingAtStreamCuts(t *testing.T) {
	st := Step{Text: strings.Repeat("A useful partial answer. ", 80)}
	blocks, _ := content(st, 0)
	var cut, sent atomic.Int64
	var calls atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		sent.Store(r.ContentLength)
		full := httptest.NewRecorder()
		stream(full, "mock", int(r.ContentLength), st, 0)
		w.Header().Set("Content-Type", "text/event-stream")
		p := full.Body.Bytes()
		if n := cut.Load(); n >= 0 {
			p = p[:min(int(n), len(p))]
		}
		_, _ = w.Write(p)
	}))
	defer s.Close()
	route := modelcall.Route{Route: agentdef.Route{Provider: "mock"}, Model: agentloop.Model{
		ID: "mock", Price: agentloop.Price{Input: 1e6, Output: 2e6},
		Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages, BaseURL: s.URL,
			Token: func(context.Context) (string, error) { return "fixture", nil }},
	}}
	build := func(modelcall.Route) (modelcall.Request, error) {
		return modelcall.Request{Input: []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: "run the billing oracle"}}}}, OutputTokens: 100, Time: 2 * time.Second}, nil
	}
	record := func() (event.ModelReply, modelcall.Outcome, error) {
		var reply event.ModelReply
		out, err := (modelcall.Client{CostLimit: 1}).Call(t.Context(), []modelcall.Route{route, route}, 0, build, func(a modelcall.Attempt) error {
			ev, err := modelcall.ReplyEvent(1, 1, 1, a)
			if err == nil {
				reply, err = event.Decode[event.ModelReply](ev.Body)
			}
			return err
		})
		return reply, out, err
	}
	cut.Store(-1)
	whole, out, err := record()
	inputBytes := int(sent.Load())
	bill := usage(inputBytes, blocks)
	input, generated := bill["input_tokens"].(int), bill["output_tokens"].(int)
	if err != nil || out.Answer == nil || whole.Usage.Input != input || whole.Usage.Output != generated {
		t.Fatalf("complete control: reply %+v, outcome %+v, error %v; want billing %v", whole, out, err, bill)
	}
	full := httptest.NewRecorder()
	stream(full, "mock", inputBytes, st, 0)
	wire := full.Body.Bytes()
	start := bytes.Index(wire, []byte("\n\n")) + 2
	stop := bytes.Index(wire, []byte("event: message_stop"))
	if start <= 2 || stop <= start {
		t.Fatal("the mock did not send its separate start and terminal usage frames")
	}
	// Read the actual text bytes in the mock's complete emitted frames, independently
	// of the SDK and the harness's usage accumulator.
	type delta struct{ end, size int }
	var deltas []delta
	at := 0
	for _, frame := range bytes.SplitAfter(wire, []byte("\n\n")) {
		at += len(frame)
		if !bytes.HasPrefix(frame, []byte("event: content_block_delta\n")) {
			continue
		}
		_, data, ok := bytes.Cut(frame, []byte("\ndata: "))
		var payload struct {
			Delta struct {
				Text string `json:"text"`
			} `json:"delta"`
		}
		if !ok || json.Unmarshal(data, &payload) != nil || payload.Delta.Text == "" {
			t.Fatalf("the mock emitted an unreadable text delta: %q", frame)
		}
		deltas = append(deltas, delta{at, len(payload.Delta.Text)})
	}
	if len(deltas) != 2 {
		t.Fatalf("the mock sent %d text deltas, want two", len(deltas))
	}
	cuts := []int{0, 1, start - 1, start, start + 1, stop - 1, stop, stop + 1, len(wire) - 1}
	for _, d := range deltas {
		cuts = append(cuts, d.end-1, d.end, d.end+1)
	}
	random := rand.New(rand.NewPCG(44, 9156))
	for range 24 {
		cuts = append(cuts, random.IntN(len(wire)))
	}
	for _, n := range cuts {
		t.Run(fmt.Sprintf("cut-%d", n), func(t *testing.T) {
			cut.Store(int64(n))
			before := calls.Load()
			r, out, err := record()
			wantIn, wantOut := input, 1
			metered := n >= start
			estimated := !metered
			switch {
			case !metered:
				wantIn, wantOut = (inputBytes+3)/4, 0
			case n >= stop:
				wantOut = generated
			default:
				generatedBytes := 0
				for _, d := range deltas {
					if n >= d.end {
						generatedBytes += d.size
					}
				}
				wantOut = max(wantOut, (generatedBytes+3)/4)
				estimated = wantOut > 1
			}
			wantCost := float64(wantIn + 2*wantOut)
			if err != nil || out.Code != event.CodeCostLimit || calls.Load() != before+1 || r.Fault == nil || len(r.Items) != 0 ||
				r.Usage.Input != wantIn || r.Usage.Output != wantOut || r.Usage.CostUSD != wantCost || r.Usage.Metered != metered || r.Usage.Estimated != estimated {
				t.Fatalf("reply %+v, outcome %+v, error %v, calls %d; want no reply, one attempt, %d/%d tokens at $%v (estimated: %t)", r, out, err, calls.Load()-before, wantIn, wantOut, wantCost, estimated)
			}
		})
	}
}
