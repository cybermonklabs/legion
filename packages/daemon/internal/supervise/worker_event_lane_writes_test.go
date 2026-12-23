package supervise

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// A worker event whose write the daemon's own stop cut short (cutByStop) is logged at Info: the
// stop cancelled the machine's context, and the database refused nothing. A write that ran out its
// bound while the daemon stops waited on the database, and a cancellation the stop did not make is
// no stop's, so both stay at Error, as every other failed write does (writeWorkerEvent). The write
// here is the confirmation of an earlier daemon's send, which a result that ran a turn records
// first; the stop, where there is one, comes while the write runs.
func TestALaneWriteTheDaemonsStopCutShortIsLoggedAtInfo(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stopping bool
		err      error
		want     slog.Level
	}{
		{name: "cancelled by the stop", stopping: true, err: context.Canceled, want: slog.LevelInfo},
		{name: "out of its bound while the daemon stops", stopping: true, err: context.DeadlineExceeded, want: slog.LevelError},
		{name: "cancelled while the daemon runs", err: context.Canceled, want: slog.LevelError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.m.Wait()
			h.m.deps.WorkerEvent = func(context.Context, workerevent.Event) error {
				if tc.stopping {
					h.shutdown()
				}
				return fmt.Errorf("queue the worker event: %w", tc.err)
			}

			_ = h.m.Handle(h.ctx, StreamPromptResult{Claim: h.token, DeliveryID: "delivery-1",
				SendID: "delivery-1.EARLIERDAEMON", AgentInvoked: true, Status: shimwire.PromptStatusCompleted})
			h.m.Wait()

			lines := h.records.of(workerEventWriteLine)
			if len(lines) != 1 {
				t.Fatalf("the failed lane write is logged %d times, want once", len(lines))
			}
			if kind, _ := lines[0].attr("kind"); kind.String() != string(workerevent.PromptConfirmed) {
				t.Fatalf("the failed lane write is of kind %s, want %s", kind, workerevent.PromptConfirmed)
			}
			if lines[0].level != tc.want {
				t.Fatalf("the failed lane write is logged at %s, want %s", lines[0].level, tc.want)
			}
		})
	}
}

// Every worker-event write runs under the bound of a decision's store call (Machine.bounded), the
// refusal's under the machine's lock among them, so a database that stopped answering holds
// neither the lock nor a send for the length of the outage.
func TestEveryWorkerEventWriteIsBounded(t *testing.T) {
	h := newBareHarness(t)
	if _, set := h.ctx.Deadline(); set {
		t.Fatal("the harness context has a deadline of its own, so a bounded write cannot be told from one")
	}
	var mu sync.Mutex
	bounded := map[string]bool{}
	h.deps.WorkerEvent = func(ctx context.Context, event workerevent.Event) error {
		mu.Lock()
		defer mu.Unlock()
		_, set := ctx.Deadline()
		bounded[event.Kind] = set
		return nil
	}
	c := queuedClaim()
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	sent := h.wantPrompts(1)[0]
	h.m.Wait()
	h.must(sendRefusal(h, sent, runtime.OutcomeAgentBusy, h.conn.Sequence()))
	h.m.Wait()
	mu.Lock()
	defer mu.Unlock()
	if want := map[string]bool{"prompt": true, "prompt_result": true, "prompt_refused": true}; !maps.Equal(bounded, want) {
		t.Fatalf("worker-event writes with a deadline = %v, want %v", bounded, want)
	}
}

// A prompt the lane cannot record is not sent, and its failure is the store's: logged under its
// own name (laneUnavailable), uncharged, and never as the transport losing the prompt. Where the
// daemon's own stop cut the lane's write short, its line says so, at Info, and names no store.
func TestAPromptTheLaneCannotRecordIsNotSentAndIsTheStores(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stopped bool
	}{
		{name: "the store is down"},
		{name: "the daemon's stop cuts the write short", stopped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			h.deps.WorkerEvent = func(ctx context.Context, event workerevent.Event) error {
				if event.Kind != workerevent.Prompt {
					return nil
				}
				if !tc.stopped {
					return errors.New("the store is down")
				}
				h.shutdown()
				return fmt.Errorf("queue the worker event: %w", ctx.Err())
			}
			c := queuedClaim()
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
			h.m.Wait()
			if sent := h.prompts(); len(sent) != 0 {
				t.Fatalf("prompts sent = %+v, want none: the lane did not hold the prompt", sent)
			}
			wantStoreFailureLine(t, h, laneUnavailable, slog.LevelWarn, tc.stopped)
			if lines := h.logs.lines("lost to the transport"); len(lines) != 0 {
				t.Fatalf("the failed record was logged as the transport's: %v", lines)
			}
			h.wantBudgets(Budgets{})
		})
	}
}
