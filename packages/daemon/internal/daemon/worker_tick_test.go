package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// tickRig is the state rig with a workflow runtime whose worker lane ticks at the moments a test
// delivers (workflowRuntime.workerTicks).
type tickRig struct {
	*stateRig
	w     *workflowRuntime
	ticks chan time.Time
}

func newTickRig(t *testing.T) *tickRig {
	t.Helper()
	r := &tickRig{stateRig: newStateRig(t), ticks: make(chan time.Time)}
	r.w = &workflowRuntime{pool: r.pool, records: r.records, dispatchProject: "LEGION", stateRun: stateTestRun, log: quietLogger(), workerTicks: r.ticks}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.w.tickWorkerLane(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return r
}

// commitState commits one state row, answering its sequence.
func (r *tickRig) commitState(t *testing.T) int64 {
	t.Helper()
	ids := r.commit(t, r.records, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		row, err := record.NewOutboxRow("LEGION", record.StateAdmission{Project: "LEGION", Run: stateTestRun, Admission: []byte(`{"cap":1}`)}, time.Now())
		if err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, row)
	})
	var seq int64
	if err := r.pool.QueryRow(context.Background(), `select state_seq from outbox where id = $1`, ids[0]).Scan(&seq); err != nil {
		t.Fatalf("read the sequence of state row %d: %v", ids[0], err)
	}
	return seq
}

// tick delivers one tick to the lane's loop and waits until a tick waits in the outbox: the caller
// drains the lane between ticks, so the waiting tick is the one this tick queued.
func (r *tickRig) tick(t *testing.T) {
	t.Helper()
	r.ticks <- time.Now()
	testwait.Eventually(t, "a tick waits in the outbox", func() bool {
		var waiting bool
		if err := r.pool.QueryRow(context.Background(), `select exists (select 1 from outbox where kind = 'worker_event'
			and payload @> '{"events":[{"kind":"tick"}]}')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
}

// queueTick queues one tick as the loop does at a tick, and returns once it committed.
func (r *tickRig) queueTick(t *testing.T) {
	t.Helper()
	if err := r.w.queueWorkerTick(context.Background()); err != nil {
		t.Fatalf("queue a tick: %v", err)
	}
}

// drainWorkers runs the worker lane's due rows, answering whether it drained.
func (r *tickRig) drainWorkers() bool {
	drained, _ := r.runner.drain(pg.ForConcurrentWorker(context.Background()), "LEGION", []record.OutboxKind{record.OutboxKindWorkerEvent})
	return drained
}

// dueNow makes every row of the outbox due now, as its backoff would once it passed.
func (r *tickRig) dueNow(t *testing.T) {
	t.Helper()
	if _, err := r.pool.Exec(context.Background(), `update outbox set next_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
}

// ticksSent is the state sequence of each tick the listener took, from the publishes from index
// from on: the fake records a publish whether it answers it or not, so the caller names where
// the publishes it took begin.
func (r *tickRig) ticksSent(t *testing.T, from int) []int64 {
	t.Helper()
	var seqs []int64
	for _, published := range r.publisher.publishes()[from:] {
		if published.topic != notify.WorkerTopic("legion") {
			continue
		}
		message, ok := published.payload.(record.WorkerEvent)
		if !ok {
			t.Fatalf("a worker publish carries %T, want the worker row's message", published.payload)
		}
		for _, event := range message.Events {
			if event.Kind == workerevent.Tick {
				if message.Project != "LEGION" || event.Issue != "" || event.Role != "" || event.Session != "" {
					t.Fatalf("tick %+v of message for %s, want the daemon's project and no issue, role or session", event, message.Project)
				}
				seqs = append(seqs, event.StateSeq)
			}
		}
	}
	return seqs
}

// Three ticks in three periods each name the highest state sequence the outbox has published by
// then, which never falls; a state row the listener refuses for good, which the outbox drops, is
// never named, and the tick after it names the highest sequence published before or after it.
// Naming the highest committed sequence instead would name one the bus never carries.
func TestEachTickNamesTheHighestStateSequenceThePublishedLaneHolds(t *testing.T) {
	t.Parallel()
	r := newTickRig(t)
	first := r.commitState(t)
	r.drain(t)
	r.tick(t)
	if !r.drainWorkers() {
		t.Fatalf("the worker lane did not drain; log:\n%s", r.logged.String())
	}
	r.commitState(t)
	second := r.commitState(t)
	r.drain(t)
	r.tick(t)
	if !r.drainWorkers() {
		t.Fatalf("the worker lane did not drain; log:\n%s", r.logged.String())
	}

	r.publisher.refuseWith(fmt.Errorf("publish notice to %s: listener returned 413 Request Entity Too Large: %w", notify.StateTopic("legion"),
		notify.ErrMessageRefused{Status: http.StatusRequestEntityTooLarge, Message: "bus: the message is too large: nats: maximum payload exceeded"}))
	dropped := r.commitState(t)
	r.drain(t)
	r.publisher.refuseWith(nil)
	if rows := r.stateRows(t); len(rows) != 0 {
		t.Fatalf("state rows left = %+v, want the refused row dropped", rows)
	}
	r.tick(t)
	if !r.drainWorkers() {
		t.Fatalf("the worker lane did not drain; log:\n%s", r.logged.String())
	}
	after := r.commitState(t)
	r.drain(t)
	r.tick(t)
	if !r.drainWorkers() {
		t.Fatalf("the worker lane did not drain; log:\n%s", r.logged.String())
	}

	sent := r.ticksSent(t, 0)
	if want := []int64{first, second, second, after}; fmt.Sprint(sent) != fmt.Sprint(want) {
		t.Fatalf("ticks sent naming %v, want %v: the highest sequence published at each tick", sent, want)
	}
	for i := 1; i < len(sent); i++ {
		if sent[i] < sent[i-1] {
			t.Fatalf("tick %d names %d after %d: a tick's sequence fell", i, sent[i], sent[i-1])
		}
	}
	if sent[2] == dropped || dropped <= second {
		t.Fatalf("the tick after the dropped row names %d, the dropped row is %d: want the dropped sequence above the last published and never named", sent[2], dropped)
	}
}

// While the listener refuses every publish no tick goes out, and the ticks that come due queue no
// second row behind the one that waits; once the listener takes publishes again, the one tick the
// lane sends names the sequence current at the last tick that came due.
func TestATickWaitsOutAnOutageAndThenNamesTheCurrentSequence(t *testing.T) {
	t.Parallel()
	r := newTickRig(t)
	before := r.commitState(t)
	r.drain(t)

	r.publisher.refuseWith(errors.New("listener unreachable"))
	r.queueTick(t)
	r.drainWorkers()
	during := r.commitState(t)
	r.runner.drain(pg.Worker(context.Background(), pg.ClassSupervise), "LEGION", stateKinds)
	r.queueTick(t)
	var waiting int
	var named int64
	if err := r.pool.QueryRow(context.Background(), `select count(*), coalesce(max((payload->'events'->0->>'state_seq')::bigint), -1)
		from outbox where kind = 'worker_event' and payload @> '{"events":[{"kind":"tick"}]}'`).Scan(&waiting, &named); err != nil ||
		waiting != 1 || named != before {
		t.Fatalf("ticks waiting in the outbox = %d naming %d (%v), want one naming %d: the outage's ticks queue no backlog, and nothing was published meanwhile", waiting, named, err, before)
	}
	refusedUntil := len(r.publisher.publishes())

	r.publisher.refuseWith(nil)
	r.dueNow(t)
	r.drain(t)
	r.queueTick(t)
	r.dueNow(t)
	if !r.drainWorkers() {
		t.Fatalf("the worker lane did not drain; log:\n%s", r.logged.String())
	}
	if sent := r.ticksSent(t, refusedUntil); len(sent) != 1 || sent[0] != during {
		t.Fatalf("after the outage the lane sent ticks naming %v, want the one tick naming %d, the sequence current then", sent, during)
	}
}
