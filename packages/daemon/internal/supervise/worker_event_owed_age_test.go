package supervise

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workerevent"
)

type owedResultRig struct {
	h       *harness
	sent    fake.Prompt
	mu      sync.Mutex
	failing bool
	stored  []string
}

func newOwedResultRig(t *testing.T) *owedResultRig {
	t.Helper()
	r := &owedResultRig{h: newBareHarness(t), failing: true}
	r.h.deps.WorkerEvent = func(_ context.Context, event workerevent.Event) error {
		if event.Kind != workerevent.PromptResult {
			return nil
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.failing {
			return &pgconn.PgError{Code: "57P01", Message: "terminating connection due to administrator command"}
		}
		r.stored = append(r.stored, event.ID)
		return nil
	}
	c := queuedClaim()
	if _, err := r.h.store.PutClaim(r.h.ctx, c); err != nil {
		t.Fatal(err)
	}
	r.h.start(c)
	r.h.reach(StateReady)
	r.h.must(RequestDeliver{Claim: r.h.token, Task: "the task"})
	r.sent = r.h.wantPrompts(1)[0]
	r.h.m.Wait()
	return r
}

func (r *owedResultRig) recover() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failing = false
}

func (r *owedResultRig) results() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.stored)
}

func (r *owedResultRig) owed() int {
	r.h.m.mu.Lock()
	defer r.h.m.mu.Unlock()
	return len(r.h.m.owedEvents)
}

func decideAgain(h *harness) {
	h.must(StreamAnswered{Claim: h.token, Model: "test/model", Generation: h.generation()})
}

func tickWorkerLane(h *harness) {
	h.m.WriteOwedWorkerEvents(h.ctx)
}

func TestAnOwedResultIsWrittenOnlyWithinADayOfItsFailedWrite(t *testing.T) {
	for _, tc := range []struct {
		name    string
		after   time.Duration
		retry   func(*harness)
		written bool
	}{
		{name: "a decision within the day writes it", after: 23 * time.Hour, retry: decideAgain, written: true},
		{name: "a decision eight days on drops it", after: 8 * 24 * time.Hour, retry: decideAgain},
		{name: "the worker lane's tick within the day writes it", after: 23 * time.Hour, retry: tickWorkerLane, written: true},
		{name: "the worker lane's tick eight days on drops it", after: 8 * 24 * time.Hour, retry: tickWorkerLane},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newOwedResultRig(t)
			if owed := r.owed(); owed != 1 {
				t.Fatalf("owed results after the failed writes = %d, want 1: this test proves nothing", owed)
			}
			r.h.clock.setNow(r.h.clock.Now().Add(tc.after))
			r.recover()
			tc.retry(r.h)
			id := workerevent.PromptResult + ":" + r.sent.SendID
			var want []string
			if tc.written {
				want = []string{id}
			}
			if got := r.results(); !slices.Equal(got, want) {
				t.Fatalf("results stored %s after the failed write = %v, want %v", tc.after, got, want)
			}
			if owed := r.owed(); owed != 0 {
				t.Fatalf("owed results left = %d, want none", owed)
			}
			lines := r.h.records.of(droppedWorkerEventLine)
			if tc.written {
				if len(lines) != 0 {
					t.Fatalf("a result written within the day was also logged as dropped: %+v", lines)
				}
				return
			}
			if len(lines) != 1 {
				t.Fatalf("the aged result is logged as dropped %d times, want once; log:\n%s", len(lines), r.h.logs.String())
			}
			if logged, _ := lines[0].attr("id"); logged.String() != id {
				t.Fatalf("the drop names id %s, want %s", logged, id)
			}
		})
	}
}

func TestAnIdleMachinesOwedResultIsWrittenOnceOnTheWorkerLanesTick(t *testing.T) {
	r := newOwedResultRig(t)
	r.recover()
	if got := r.results(); len(got) != 0 {
		t.Fatalf("results stored before the tick = %v, want none: no decision ran", got)
	}
	tickWorkerLane(r.h)
	tickWorkerLane(r.h)
	if got, want := r.results(), []string{workerevent.PromptResult + ":" + r.sent.SendID}; !slices.Equal(got, want) {
		t.Fatalf("results stored after two ticks = %v, want %v", got, want)
	}
	if marked := r.h.store.load(r.h.token).Pending.MarkedBy; marked != r.sent.SendID {
		t.Fatalf("the delivery is marked by %q, want its send %s: the result was written ahead of its outcome", marked, r.sent.SendID)
	}
}
