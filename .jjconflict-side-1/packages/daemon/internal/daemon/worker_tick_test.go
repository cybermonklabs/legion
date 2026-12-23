package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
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

// sentTick is one tick the listener was sent: the sequence it names, the time its message names,
// and its message's bytes.
type sentTick struct {
	seq   int64
	at    time.Time
	bytes string
}

// ticksSentWhole is ticksSent with each tick's time and its message's bytes.
func (r *tickRig) ticksSentWhole(t *testing.T, from int) []sentTick {
	t.Helper()
	var sent []sentTick
	for _, published := range r.publisher.publishes()[from:] {
		message, ok := published.payload.(record.WorkerEvent)
		if published.topic != notify.WorkerTopic("legion") || !ok || len(message.Events) == 0 || message.Events[0].Kind != workerevent.Tick {
			continue
		}
		encoded, err := json.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		sent = append(sent, sentTick{seq: message.Events[0].StateSeq, at: message.At, bytes: string(encoded)})
	}
	return sent
}

// While the listener refuses every publish no tick goes out. The tick the lane tried keeps its
// bytes; the ticks that come due after it queue one tick behind it and refresh that one, never a
// second. Once the listener takes publishes again, the lane sends the tried tick as its first try
// sent it, naming its own time and the sequence then, and then the one behind it, naming the
// sequence of the last tick that came due.
func TestATickWaitsOutAnOutageAndTheTickBehindItNamesTheCurrentSequence(t *testing.T) {
	t.Parallel()
	r := newTickRig(t)
	before := r.commitState(t)
	r.drain(t)

	r.publisher.refuseWith(errors.New("listener unreachable"))
	r.queueTick(t)
	r.drainWorkers()
	tried := r.tickRows(t)
	if len(tried) != 1 {
		t.Fatalf("tick rows after the refused try = %+v, want one", tried)
	}
	r.commitState(t)
	r.runner.drain(pg.Worker(context.Background(), pg.ClassSupervise), "LEGION", stateKinds)
	r.queueTick(t)
	r.queueTick(t)
	ticks := r.tickRows(t)
	if len(ticks) != 2 || ticks[0] != tried[0] || ticks[1].attempts != 0 || ticks[1].seq != before {
		t.Fatalf("ticks waiting in the outbox = %+v, want the tried tick as it was (%+v) and one tick behind it that no run claimed, naming %d: the outage's ticks queue no backlog, and nothing was published meanwhile",
			ticks, tried[0], before)
	}
	refusedUntil := len(r.publisher.publishes())

	r.publisher.refuseWith(nil)
	r.dueNow(t)
	r.drain(t)
	current := r.publishedSeq(t)
	r.queueTick(t)
	r.dueNow(t)
	if !r.drainWorkers() {
		t.Fatalf("the worker lane did not drain; log:\n%s", r.logged.String())
	}
	sent := r.ticksSentWhole(t, refusedUntil)
	if len(sent) != 2 || sent[0].bytes != tried[0].payload || sent[0].seq != before || sent[1].seq != current || current <= before {
		t.Fatalf("after the outage the lane sent ticks %+v, want the tried tick's own bytes (naming %d), then one naming %d, the sequence current at the last tick that came due",
			sent, before, current)
	}
}

// publishedSeq is the state sequence the outbox has published for LEGION (state_published).
func (r *tickRig) publishedSeq(t *testing.T) int64 {
	t.Helper()
	var seq int64
	if err := r.pool.QueryRow(context.Background(), `select coalesce((select seq from state_published where project = 'LEGION'), 0)`).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	return seq
}

// tickRows reads every tick row of the outbox, in id order: its id, its lease token, its counted
// attempts, the sequence it names and its payload's bytes.
func (r *tickRig) tickRows(t *testing.T) []tickRow {
	t.Helper()
	rows, err := r.pool.Query(context.Background(), `select id, lease_token, attempts, (payload->'events'->0->>'state_seq')::bigint, payload::text
		from outbox where kind = 'worker_event' and payload @> '{"events":[{"kind":"tick"}]}' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ticks []tickRow
	for rows.Next() {
		var tick tickRow
		if err := rows.Scan(&tick.id, &tick.lease, &tick.attempts, &tick.seq, &tick.payload); err != nil {
			t.Fatal(err)
		}
		var message record.WorkerEvent
		if err := json.Unmarshal([]byte(tick.payload), &message); err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		tick.payload = string(encoded)
		ticks = append(ticks, tick)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ticks
}

// tickRow is one tick row of the outbox (tickRig.tickRows); payload is its message as the worker
// executor encodes it to publish.
type tickRow struct {
	id       int64
	lease    string
	attempts int
	seq      int64
	payload  string
}

// claimTick claims tick row id in tx, as a worker lane's run claims it (record.Store.ClaimRow), at
// now, and answers the claimed row.
func (r *tickRig) claimTick(t *testing.T, tx pgx.Tx, id int64, now time.Time) record.OutboxRow {
	t.Helper()
	claimed, ok, err := r.records.ClaimRow(context.Background(), tx, id, now, time.Minute)
	if err != nil || !ok {
		t.Fatalf("claim tick row %d: claimed %t, %v", id, ok, err)
	}
	return claimed
}

// onlyTick is the id of the one tick row of the outbox.
func (r *tickRig) onlyTick(t *testing.T) int64 {
	t.Helper()
	ticks := r.tickRows(t)
	if len(ticks) != 1 {
		t.Fatalf("tick rows = %+v, want one", ticks)
	}
	return ticks[0].id
}

// queueTickBeside runs the tick that comes due (queueWorkerTick) while tx, another transaction,
// holds what it wrote, and commits tx once that tick has either committed or waits on tx's lock,
// as a run's claim or finish racing the scheduler does; it answers once the tick has committed.
func (r *tickRig) queueTickBeside(t *testing.T, tx pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	queued := make(chan error, 1)
	go func() { queued <- r.w.queueWorkerTick(ctx) }()
	var err error
	done := false
	testwait.Eventually(t, "the due tick commits or waits on the racing transaction's lock", func() bool {
		select {
		case err = <-queued:
			done = true
			return true
		default:
		}
		var waiting int
		if qerr := r.pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database()
			and wait_event_type = 'Lock' and query like 'update outbox set payload%'`).Scan(&waiting); qerr != nil {
			t.Fatal(qerr)
		}
		return waiting > 0
	})
	if cerr := tx.Commit(ctx); cerr != nil {
		t.Fatalf("commit the racing transaction: %v", cerr)
	}
	if !done {
		err = <-queued
	}
	if err != nil {
		t.Fatalf("queue the due tick: %v", err)
	}
}

// A tick queued before an outage is retried once the listener takes publishes again, with no
// scheduled tick in between: it names the time and the sequence it was composed with, a pair true
// as of then, not a sequence published after its time; the tick that comes due next names the
// sequence current then.
func TestATickRetriedAfterAnOutageNamesItsOwnTimeAndSequence(t *testing.T) {
	t.Parallel()
	r := newTickRig(t)
	before := r.commitState(t)
	r.drain(t)
	r.publisher.refuseWith(errors.New("listener unreachable"))
	r.queueTick(t)
	r.drainWorkers()
	queued := r.tickRows(t)
	if len(queued) != 1 || queued[0].seq != before {
		t.Fatalf("tick rows during the outage = %+v, want one naming %d", queued, before)
	}
	var composed record.WorkerEvent
	if err := json.Unmarshal([]byte(queued[0].payload), &composed); err != nil {
		t.Fatal(err)
	}
	refusedUntil := len(r.publisher.publishes())

	r.publisher.refuseWith(nil)
	during := r.commitState(t)
	r.dueNow(t)
	r.drain(t)
	r.dueNow(t)
	if !r.drainWorkers() {
		t.Fatalf("the worker lane did not drain; log:\n%s", r.logged.String())
	}
	r.queueTick(t)
	if !r.drainWorkers() {
		t.Fatalf("the worker lane did not drain; log:\n%s", r.logged.String())
	}
	sent := r.ticksSentWhole(t, refusedUntil)
	if len(sent) != 2 || sent[0].seq != before || !sent[0].at.Equal(composed.At) || sent[1].seq != during || !sent[1].at.After(composed.At) {
		t.Fatalf("after the outage the lane sent ticks %+v, want the retried tick naming %d at %s, the pair it was composed with, then the next tick naming %d, later",
			sent, before, composed.At, during)
	}
}

// A run claims a tick and stalls at its publish; its lease lapses, the state lane publishes on, a
// tick comes due, and a second run claims the tick and publishes it; then the stalled run's publish
// goes out. Both publishes are the bytes the row held when it was first claimed, so the listener
// stores the second as the first (the row's key and the same bytes), and no late attempt can store
// an older tick beside a newer one. The due tick changes nothing of the claimed row; it queues a
// tick of its own.
func TestALateAttemptOfATickSendsTheBytesEveryAttemptOfItsRowSends(t *testing.T) {
	t.Parallel()
	r := newTickRig(t)
	first := r.commitState(t)
	r.drain(t)
	r.queueTick(t)
	id := r.onlyTick(t)
	ctx := context.Background()
	gate := &stallingPublisher{outboxNotices: r.runner.notices, entered: make(chan struct{}), release: make(chan struct{})}
	r.runner.notices = gate
	from := len(r.publisher.publishes())

	claim, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	stalled := r.claimTick(t, claim, id, time.Now())
	if err := claim.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	late := make(chan error, 1)
	go func() { late <- r.runner.run(ctx, stalled) }()
	<-gate.entered

	second := r.commitState(t)
	r.drain(t)
	r.queueTick(t)
	takeover, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	current := r.claimTick(t, takeover, id, time.Now().Add(2*time.Minute))
	if err := takeover.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.runner.run(ctx, current); err != nil {
		t.Fatalf("run the tick under the lease that took it over: %v", err)
	}
	close(gate.release)
	if err := <-late; err != nil {
		t.Fatalf("the stalled run's publish: %v", err)
	}

	sent := r.ticksSentWhole(t, from)
	if len(sent) != 2 || sent[0].bytes != sent[1].bytes || sent[0].seq != first {
		t.Fatalf("the tick's two attempts sent %+v, want the same bytes twice, naming %d, the sequence it was composed with", sent, first)
	}
	ticks := r.tickRows(t)
	if len(ticks) != 2 || ticks[0].id != id || ticks[0].seq != first || ticks[1].attempts != 0 || ticks[1].seq != second {
		t.Fatalf("tick rows = %+v, want the claimed row %d still naming %d and the due tick queued behind it naming %d", ticks, id, first, second)
	}
}

// stallingPublisher holds the first publish made through it until release closes, having closed
// entered: a run stalled at its publish.
type stallingPublisher struct {
	outboxNotices
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (g *stallingPublisher) Publish(ctx context.Context, topic, message string, payload any, key string) (string, error) {
	first := false
	g.once.Do(func() { first = true })
	if first {
		close(g.entered)
		<-g.release
	}
	return g.outboxNotices.Publish(ctx, topic, message, payload, key)
}

// A tick comes due while the waiting tick is one a run has claimed: one whose try failed and waits
// for its retry, and one whose run's lease lapsed. The due tick changes neither, so each attempt of
// a row sends the bytes its first attempt sent, and queues a tick of its own, the one tick no run
// has claimed.
func TestADueTickNeverChangesATickARunHasClaimed(t *testing.T) {
	t.Parallel()
	t.Run("a tick waiting for its retry", func(t *testing.T) {
		t.Parallel()
		r := newTickRig(t)
		first := r.commitState(t)
		r.drain(t)
		r.publisher.refuseWith(errors.New("listener unreachable"))
		r.queueTick(t)
		r.drainWorkers()
		r.publisher.refuseWith(nil)
		retried := r.tickRows(t)
		if len(retried) != 1 || retried[0].lease != "" || retried[0].attempts != 1 {
			t.Fatalf("tick rows after the refused try = %+v, want one waiting for its retry", retried)
		}
		second := r.commitState(t)
		r.drain(t)
		r.queueTick(t)
		ticks := r.tickRows(t)
		if len(ticks) != 2 || ticks[0] != retried[0] || ticks[1].attempts != 0 || ticks[1].seq != second {
			t.Fatalf("tick rows = %+v, want the retried tick as it was (%+v, naming %d) and a due tick of its own naming %d", ticks, retried[0], first, second)
		}
	})
	t.Run("a tick whose run's lease lapsed", func(t *testing.T) {
		t.Parallel()
		r := newTickRig(t)
		r.commitState(t)
		r.drain(t)
		r.queueTick(t)
		ctx := context.Background()
		claim, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		id := r.onlyTick(t)
		r.claimTick(t, claim, id, time.Now())
		if err := claim.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(ctx, `update outbox set lease_until = now() - interval '1 second' where id = $1`, id); err != nil {
			t.Fatal(err)
		}
		lapsed := r.tickRows(t)
		second := r.commitState(t)
		r.drain(t)
		r.queueTick(t)
		after := r.tickRows(t)
		if len(after) != 2 || after[0] != lapsed[0] || after[1].attempts != 0 || after[1].lease != "" || after[1].seq != second {
			t.Fatalf("tick rows = %+v, want the lapsed tick as it was (%+v) and a due tick of its own naming %d", after, lapsed[0], second)
		}
	})
}

// A tick comes due while a run claims the waiting tick: the claim commits first, so the due tick
// finds no tick no run has claimed, leaves the claimed row as the claim left it, and queues one of
// its own; the claimed run publishes the bytes the row held when it was claimed.
func TestATickThatComesDueAsARunClaimsTheWaitingOneQueuesItsOwn(t *testing.T) {
	t.Parallel()
	r := newTickRig(t)
	first := r.commitState(t)
	r.drain(t)
	r.queueTick(t)
	ctx := context.Background()
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	claimed := r.claimTick(t, tx, r.onlyTick(t), time.Now())
	second := r.commitState(t)
	r.drain(t)
	r.queueTickBeside(t, tx)

	ticks := r.tickRows(t)
	if len(ticks) != 2 || ticks[0].id != claimed.ID || ticks[0].lease != claimed.LeaseToken || ticks[0].seq != first ||
		ticks[1].lease != "" || ticks[1].attempts != 0 || ticks[1].seq != second {
		t.Fatalf("tick rows = %+v, want the claimed row %d as its claim left it (naming %d) and one tick waiting that no run claimed, naming %d",
			ticks, claimed.ID, first, second)
	}
	from := len(r.publisher.publishes())
	if err := r.runner.run(ctx, claimed); err != nil {
		t.Fatalf("run the claimed tick: %v", err)
	}
	if sent := r.ticksSentWhole(t, from); len(sent) != 1 || sent[0].seq != first || sent[0].bytes != ticks[0].payload {
		t.Fatalf("the claimed run sent %+v, want the bytes its row held, naming %d", sent, first)
	}
}

// A run finishes the waiting tick while the tick that comes due reads whether one waits: the due
// tick does not count the finished row, and queues one of its own, so a tick still waits once
// both commit.
func TestATickThatComesDueAsARunFinishesTheWaitingOneStaysQueued(t *testing.T) {
	t.Parallel()
	r := newTickRig(t)
	r.commitState(t)
	r.drain(t)
	r.queueTick(t)
	ctx := context.Background()
	claim, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	claimed := r.claimTick(t, claim, r.onlyTick(t), time.Now())
	if err := claim.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	finish, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = finish.Rollback(ctx) }()
	if err := r.records.FinishOutbox(ctx, finish, claimed.ID, claimed.LeaseToken); err != nil {
		t.Fatalf("finish the claimed tick: %v", err)
	}
	r.queueTickBeside(t, finish)

	ticks := r.tickRows(t)
	if len(ticks) != 1 || ticks[0].id == claimed.ID || ticks[0].lease != "" {
		t.Fatalf("tick rows once both commit = %+v, want one tick waiting unclaimed, the due one: the finished row %d is gone", ticks, claimed.ID)
	}
}
