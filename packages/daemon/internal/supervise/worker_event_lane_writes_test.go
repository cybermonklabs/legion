package supervise

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// A worker event whose write the daemon's own stop cut short (cutByStop) is logged at Info: the
// stop cancelled the machine's context, and the database refused nothing. A write that ran out its
// bound while the daemon stops waited on the database, and a cancellation the stop did not make is
// no stop's, so both stay at Error, as every other failed write does (writeWorkerEvent).
// The stop comes while the lane records the task's send intent, before publication.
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
			h := readyHarness(t)
			h.settle(h.m)
			h.m.deps.WorkerEvent = func(ctx context.Context, event workerevent.Event) error {
				if event.Kind != workerevent.Prompt {
					return nil
				}
				if tc.stopping {
					h.shutdown()
					if tc.err == context.Canceled {
						return fmt.Errorf("queue the worker event: %w", ctx.Err())
					}
				}
				return fmt.Errorf("queue the worker event: %w", tc.err)
			}

			h.must(RequestDeliver{Claim: h.token, Task: "the task", ID: "row-1", Generation: 7, Reason: "operator task"})

			lines := h.records.of(workerEventWriteLine)
			if len(lines) != 1 {
				t.Fatalf("the failed lane write is logged %d times, want once", len(lines))
			}
			if kind, _ := lines[0].attr("kind"); kind.String() != string(workerevent.Prompt) {
				t.Fatalf("the failed lane write is of kind %s, want %s", kind, workerevent.Prompt)
			}
			if lines[0].level != tc.want {
				t.Fatalf("the failed lane write is logged at %s, want %s", lines[0].level, tc.want)
			}
		})
	}
}

// Every worker-event write runs under the bound of a decision's store call (Machine.bounded): the
// intent before a publish, the timeout a publish's deadline records, and the confirmation of a
// card's take among them, so a database that stopped answering holds neither the machine nor a
// publish for the length of the outage.
func TestEveryWorkerEventWriteIsBounded(t *testing.T) {
	h := readyHarness(t)
	if _, set := h.ctx.Deadline(); set {
		t.Fatal("the harness context has a deadline of its own, so a bounded write cannot be told from one")
	}
	var mu sync.Mutex
	bounded := map[string]bool{}
	h.settle(h.m)
	h.m.deps.WorkerEvent = func(ctx context.Context, event workerevent.Event) error {
		mu.Lock()
		defer mu.Unlock()
		_, set := ctx.Deadline()
		bounded[event.Kind] = set
		return nil
	}
	h.tasks.loseNextStoredAnswer(fmt.Errorf("publish the task: %w", context.DeadlineExceeded))
	card := publishedTask(h, "row-1")
	h.must(StreamTurnStart{Claim: h.token})
	h.observe(runtime.Alive)
	h.must(StreamCardTaken{Claim: h.token, EventID: card})
	mu.Lock()
	defer mu.Unlock()
	if want := map[string]bool{workerevent.Prompt: true, workerevent.PromptResult: true, workerevent.PromptConfirmed: true}; !maps.Equal(bounded, want) {
		t.Fatalf("worker-event writes with a deadline = %v, want %v", bounded, want)
	}
}

// A task whose intent the lane cannot record is not published, and its failure is the store's:
// logged under its own line at Warn, or at Info where the daemon's own stop cut the lane's write
// short, never as a publish whose outcome is unknown, charged nothing, with the task still owed.
// The daemon retries it itself, after the publish retry's wait: the retry's intent names the same
// send the failed one did, and once the lane holds it the task is published.
func TestATaskTheLaneCannotRecordIsNotPublishedAndIsTheStores(t *testing.T) {
	unrecorded := storeFailureLines{
		failed:  "supervise: the worker lane did not record the task; the task was not published",
		stopped: "supervise: the daemon's stop cut short the worker lane write; the task was not published",
	}
	refusal := errors.New("the store is down")
	for _, tc := range []struct {
		name    string
		stopped bool
	}{
		{name: "the store is down"},
		{name: "the daemon's stop cuts the write short", stopped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := readyHarness(t)
			var mu sync.Mutex
			var attempted []workerevent.Event
			failing := true
			h.settle(h.m)
			h.m.deps.WorkerEvent = func(ctx context.Context, event workerevent.Event) error {
				mu.Lock()
				attempted = append(attempted, event)
				fails := failing && event.Kind == workerevent.Prompt
				mu.Unlock()
				if !fails {
					return nil
				}
				if !tc.stopped {
					return refusal
				}
				h.shutdown()
				return fmt.Errorf("queue the worker event: %w", ctx.Err())
			}
			intents := func() []workerevent.Event {
				mu.Lock()
				defer mu.Unlock()
				return laneEvents(attempted, workerevent.Prompt, "row-1")
			}

			h.must(RequestDeliver{Claim: h.token, Task: "the task", ID: "row-1", Generation: 7, Reason: "operator task"})
			if sent := h.prompts(); len(sent) != 0 {
				t.Fatalf("tasks published = %+v, want none: the lane did not hold the task's intent", sent)
			}
			wantStoreFailureLine(t, h, unrecorded, slog.LevelWarn, tc.stopped)
			if lines := h.logs.lines("the task publish outcome is unknown"); len(lines) != 0 {
				t.Fatalf("the failed record was logged as a publish of unknown outcome: %v", lines)
			}
			h.wantBudgets(Budgets{})
			if p := h.pending(); p.ID != "row-1" || !p.ConfirmedAt.IsZero() || p.EventID != "" {
				t.Fatalf("pending %+v after the failed record, want row-1 owed, unpublished and untaken", p)
			}
			if tc.stopped {
				return
			}
			lines := h.records.of(workerEventWriteLine)
			if len(lines) != 1 || lines[0].level != slog.LevelError {
				t.Fatalf("lines of the failed lane write = %+v, want one at Error", lines)
			}
			if kind, _ := lines[0].attr("kind"); kind.String() != string(workerevent.Prompt) {
				t.Fatalf("the failed lane write is of kind %s, want %s", kind, workerevent.Prompt)
			}
			failed := intents()
			if len(failed) != 1 || failed[0].Send == "" {
				t.Fatalf("intents the lane was asked to record = %+v, want the one it refused", failed)
			}

			mu.Lock()
			failing = false
			mu.Unlock()
			h.advance(time.Second)
			h.wantPrompts(1)
			retried := intents()
			if len(retried) != 2 || retried[1].Send != failed[0].Send {
				t.Fatalf("intents after the retry = %+v, want the retry to name the refused intent's send %s", retried, failed[0].Send)
			}
			h.wantBudgets(Budgets{})
			mu.Lock()
			all := slices.Clone(attempted)
			mu.Unlock()
			if result := slices.IndexFunc(all, func(e workerevent.Event) bool { return e.Kind == workerevent.PromptResult }); result >= 0 {
				t.Fatalf("the lane recorded the result %+v, want none: a stored publish's receipt is no delivery", all[result])
			}
		})
	}
}
