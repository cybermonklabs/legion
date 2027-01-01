package daemon

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stateevent"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/sqlcheck"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const selectedClaimOutboxHangGuard = 10 * time.Second

var selectedClaimOutboxRelation = regexp.MustCompile(`(?i)\b(?:from|join|into|update|using|table)\s+(?:"?public"?\.)?"?outbox\b`)

type selectedClaimRowReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func traceSelectedClaimOutboxWrites(t *testing.T, r *shownWorkerRig) *claimsTrace {
	t.Helper()
	trace := &claimsTrace{}
	st, err := store.OpenGated(t.Context(), daemonDSN(t, r.pool, "selected-claim-outbox"), pg.Gate{}, multitracer.New(trace, sqlcheck.Process))
	if err != nil {
		t.Fatalf("open the traced publisher store: %v", err)
	}
	testpg.ForProject(st.Pool())
	t.Cleanup(st.Close)
	r.runWorkflow(st)
	return trace
}

func selectedClaimPublicationRows(t *testing.T, q selectedClaimRowReader) string {
	t.Helper()
	var rows string
	if err := q.QueryRow(t.Context(), `select jsonb_build_array(
		(select jsonb_agg(to_jsonb(b) order by b.project, b.issue) from selected_claim_states b),
		(select jsonb_agg(to_jsonb(p) order by p.project) from state_publication p),
		(select jsonb_agg(to_jsonb(o) order by o.id) from outbox o),
		(select jsonb_agg(to_jsonb(h) order by h.project, h.kind, h.name) from claim_sessions h))::text`).Scan(&rows); err != nil {
		t.Fatalf("read the publication, outbox and session holds: %v", err)
	}
	return rows
}

func requireSelectedClaimNoPendingState(t *testing.T, q selectedClaimRowReader) {
	t.Helper()
	var owners, baselines, pending, lingering int
	if err := q.QueryRow(t.Context(), `select
		(select count(*) from state_publication where project = 'LEGION' and claim_project = 'legion'
			and claim_run = $1 and claims_enabled and claims_visible_at is not null),
		(select count(*) from selected_claim_states where project = 'LEGION' and issue = $2),
		(select count(*) from outbox where state_seq is null and kind in ('state_change', 'state_admission', 'state_boot')),
		(select count(*) from issues where key = tree and linger_until is not null)`, stateTestRun, shownWorkerIssue).Scan(
		&owners, &baselines, &pending, &lingering); err != nil {
		t.Fatalf("read the installed publisher's baseline and pending work: %v", err)
	}
	if owners != 1 || baselines != 1 || pending != 0 || lingering != 0 {
		t.Fatalf("publisher fixture has %d owners, %d baselines, %d pending state rows and %d lingering roots, want 1, 1, 0, 0",
			owners, baselines, pending, lingering)
	}
}

func requireSelectedClaimNoOutboxSQL(t *testing.T, statements []tracedStatement) {
	t.Helper()
	if len(statements) == 0 {
		t.Fatal("the write sent no traced SQL")
	}
	for _, statement := range statements {
		t.Logf("no-outbox write SQL: %s", statement.SQL)
		if selectedClaimOutboxRelation.MatchString(statement.SQL) {
			t.Errorf("a write with no outbox work sent an outbox reference: %s", statement.SQL)
		}
	}
}

func awaitSelectedClaimWithoutOutboxWait(t *testing.T, observer *store.Pool, lock *testLock, ends <-chan error, cancel context.CancelFunc) {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), selectedClaimOutboxHangGuard)
	defer stop()
	tick := time.NewTicker(lockPoll)
	defer tick.Stop()
	for {
		waiter, waiting, err := waiterOn(ctx, observer, "%", lock)
		if err != nil {
			cancel()
			t.Fatalf("read whether the write waits for outbox before its hang guard: %v", err)
		}
		if waiting {
			cancel()
			ended := testwait.Receive(t, "the cancelled outbox-dependent write", ends)
			t.Fatalf("a write with no outbox work waited for the held outbox lock: %s (ended with %v)", waiter.query, ended)
		}
		select {
		case err := <-ends:
			if err != nil {
				t.Fatalf("the write with no outbox work failed while outbox was held: %v", err)
			}
			return
		case <-ctx.Done():
			cancel()
			t.Fatal("the write with no outbox work did not finish before the hang guard")
		case <-tick.C:
		}
	}
}

func selectedClaimWriteWhileOutboxHeld(t *testing.T, observer *store.Pool, trace *claimsTrace, lock *testLock, write workerUpdate) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), selectedClaimOutboxHangGuard)
	defer cancel()
	mark := trace.mark()
	ends := startWorkerUpdate(ctx, write)
	awaitSelectedClaimWithoutOutboxWait(t, observer, lock, ends, cancel)
	requireSelectedClaimNoOutboxSQL(t, trace.since(mark))
}

func selectedClaimMarkedAgentWrite(r *shownWorkerRig, agent taskAgent, state supervise.ClaimState) workerUpdate {
	return func(ctx context.Context) error {
		return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := r.put(agent, state)(ctx); err != nil {
				return err
			}
			var dirty string
			if err := tx.QueryRow(ctx, `select coalesce(current_setting('legion.selected_claims_dirty', true), '')`).Scan(&dirty); err != nil {
				return err
			}
			if dirty != "on" {
				return fmt.Errorf("the changed state of %s left the selected-claim dirty mark %q, want on", agent.name, dirty)
			}
			return nil
		})
	}
}

func requireSelectedClaimSourceState(t *testing.T, q selectedClaimRowReader, agent taskAgent, want supervise.ClaimState) {
	t.Helper()
	var state string
	if err := q.QueryRow(t.Context(), "select state from claims where token = $1", string(agent.token)).Scan(&state); err != nil {
		t.Fatalf("read the committed state of %s: %v", agent.name, err)
	}
	if state != string(want) {
		t.Fatalf("the committed state of %s is %q, want %q", agent.name, state, want)
	}
}

func TestSelectedClaimNoWorkCommitsDoNotWaitForTheOutbox(t *testing.T) {
	t.Parallel()
	r := newShownWorkerRig(t, taskImplementer)
	observer := r.pool
	trace := traceSelectedClaimOutboxWrites(t, r)
	r.publish(t)
	r.receive(t)
	r.clock.advance(0)
	boot, err := r.claims.RecordBoot(t.Context(), "LEGION", r.clock.Now().UTC())
	if err != nil {
		t.Fatalf("record the boot to stop: %v", err)
	}
	requireSelectedClaimNoPendingState(t, observer)
	before := selectedClaimPublicationRows(t, observer)
	lock := holdLock(t, observer.Config(), "outbox", outboxLock)
	stoppedAt := r.clock.Now().UTC().Add(time.Minute).Truncate(time.Microsecond)
	for _, row := range []struct {
		name  string
		write workerUpdate
	}{
		{"an empty write transaction", func(ctx context.Context) error {
			return store.Transact(ctx, r.pool, func(context.Context, pgx.Tx) error { return nil })
		}},
		{"a zero-row session hold", func(ctx context.Context) error {
			held, err := r.claims.HoldRecordedSessions(ctx, "legion", "LEGION", r.clock.Now().UTC())
			if err == nil && held != 0 {
				return fmt.Errorf("held %d session names, want zero", held)
			}
			return err
		}},
		{"the stopped boot after pool reset", func(ctx context.Context) error {
			r.pool.Reset()
			return r.claims.StopBoot(ctx, boot, stoppedAt)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			selectedClaimWriteWhileOutboxHeld(t, observer, trace, lock, row.write)
			if after := selectedClaimPublicationRows(t, lock.tx); after != before {
				t.Errorf("the no-work commit changed publication, outbox or session holds:\n%s\nwant:\n%s", after, before)
			}
		})
	}
	var stopped *time.Time
	if err := observer.QueryRow(t.Context(), "select stopped_at from daemon_boot where id = $1", boot).Scan(&stopped); err != nil {
		t.Fatalf("read the stopped boot: %v", err)
	}
	if stopped == nil || !stopped.Equal(stoppedAt) {
		t.Errorf("boot stopped_at is %v, want %s", stopped, stoppedAt)
	}
	lock.rollback(t)
	if after := selectedClaimPublicationRows(t, observer); after != before {
		t.Errorf("the no-work commits changed durable publication, outbox or session holds:\n%s\nwant:\n%s", after, before)
	}
}

func TestSelectedClaimRolledBackEnqueueDoesNotWaitForTheOutbox(t *testing.T) {
	t.Parallel()
	r := newShownWorkerRig(t, taskImplementer)
	observer := r.pool
	trace := traceSelectedClaimOutboxWrites(t, r)
	r.publish(t)
	r.receive(t)
	r.clock.advance(0)
	requireSelectedClaimNoPendingState(t, observer)
	before := selectedClaimPublicationRows(t, observer)
	r.pool.Reset()
	ctx, cancel := context.WithTimeout(t.Context(), selectedClaimOutboxHangGuard)
	defer cancel()
	ready, finalize := make(chan uint32, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(finalize) })
	defer release()
	rolledBack := errors.New("roll back the first state enqueue")
	ends := startWorkerUpdate(ctx, func(ctx context.Context) error {
		return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			err := pg.Savepoint(ctx, tx, func(ctx context.Context, savepoint pgx.Tx) error {
				if err := r.records.EnqueueStateChange(ctx, savepoint, stateevent.Change{
					Project: "LEGION", Run: stateTestRun, Issue: shownWorkerIssue,
					Changes: []stateevent.FieldChange{{Field: stateevent.FieldPhase, Old: stateevent.Null, New: []byte(`"implementing"`)}},
				}, r.clock.Now().UTC()); err != nil {
					return err
				}
				var pending int
				if err := savepoint.QueryRow(ctx, `select count(*) from outbox where state_seq is null
					and kind in ('state_change', 'state_admission', 'state_boot')`).Scan(&pending); err != nil {
					return err
				}
				if pending != 1 {
					return fmt.Errorf("the savepoint contains %d pending state rows, want its first enqueue", pending)
				}
				return rolledBack
			})
			if !errors.Is(err, rolledBack) {
				return fmt.Errorf("roll back the first enqueue: %w", err)
			}
			ready <- tx.Conn().PgConn().PID()
			select {
			case <-finalize:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	})
	var pid uint32
	select {
	case pid = <-ready:
	case err := <-ends:
		t.Fatalf("the savepoint transaction ended before the outbox lock: %v", err)
	case <-ctx.Done():
		t.Fatal("the savepoint did not roll back before the hang guard")
	}
	lock := holdLock(t, observer.Config(), "outbox after the savepoint rollback", outboxLock)
	mark := trace.mark()
	release()
	awaitSelectedClaimWithoutOutboxWait(t, observer, lock, ends, cancel)
	requireSelectedClaimNoOutboxSQL(t, trace.since(mark))
	selectedClaimWriteWhileOutboxHeld(t, observer, trace, lock, func(ctx context.Context) error {
		return store.Transact(ctx, r.pool, func(_ context.Context, tx pgx.Tx) error {
			if next := tx.Conn().PgConn().PID(); next != pid {
				return fmt.Errorf("the next no-work transaction used backend %d, want reused backend %d", next, pid)
			}
			return nil
		})
	})
	if after := selectedClaimPublicationRows(t, lock.tx); after != before {
		t.Errorf("the rolled-back enqueue or reused connection changed durable publication rows:\n%s\nwant:\n%s", after, before)
	}
	lock.rollback(t)
	if after := selectedClaimPublicationRows(t, observer); after != before {
		t.Errorf("the savepoint rollback changed durable publication rows:\n%s\nwant:\n%s", after, before)
	}
}

func TestSelectedClaimHiddenAgentCommitDoesNotWaitForTheOutbox(t *testing.T) {
	t.Parallel()
	r := newShownWorkerRig(t, taskImplementer, taskImplementer2)
	observer := r.pool
	trace := traceSelectedClaimOutboxWrites(t, r)
	r.publish(t)
	r.receive(t)
	r.clock.advance(0)
	r.launchTasks(t, taskImplementer, taskImplementer2)
	r.write(t, "the first agent's queue", r.put(taskImplementer, supervise.StateQueued))
	r.write(t, "the second agent's queue", r.put(taskImplementer2, supervise.StateQueued))
	r.write(t, "the first agent's selected phase entry", r.enter(taskImplementer, 1))
	r.startFromTheObservedState(t)
	r.agree(t, "the first agent's selected phase entry", taskImplementer)
	requireSelectedClaimNoPendingState(t, observer)
	requireSelectedClaimSourceState(t, observer, taskImplementer2, supervise.StateQueued)
	before := selectedClaimPublicationRows(t, observer)
	lock := holdLock(t, observer.Config(), "outbox", outboxLock)
	selectedClaimWriteWhileOutboxHeld(t, observer, trace, lock, selectedClaimMarkedAgentWrite(r, taskImplementer2, supervise.StateFailed))
	requireSelectedClaimSourceState(t, observer, taskImplementer2, supervise.StateFailed)
	if after := selectedClaimPublicationRows(t, lock.tx); after != before {
		t.Errorf("the hidden agent's commit changed its baseline, counter, outbox or session holds:\n%s\nwant:\n%s", after, before)
	}

	ctx, cancel := context.WithTimeout(t.Context(), selectedClaimOutboxHangGuard)
	defer cancel()
	ends := startWorkerUpdate(ctx, selectedClaimMarkedAgentWrite(r, taskImplementer, supervise.StateWorking))
	waiter := awaitWaiter(t, observer, ends, r.logged, "the chosen agent's state change", "%outbox%", lock)
	t.Logf("the chosen agent waits for outbox: %s", waiter.query)
	requireSelectedClaimSourceState(t, observer, taskImplementer, supervise.StateQueued)
	lock.rollback(t)
	finishWorkerUpdates(t, ends)
	requireSelectedClaimSourceState(t, observer, taskImplementer, supervise.StateWorking)
	want := []workerFieldMove{
		{workerField{stateevent.FieldClaim, taskImplementer.role}, `"queued"`, `"queued"`, `"running"`},
		{workerField{stateevent.FieldInTurn, taskImplementer.role}, "false", "false", "true"},
	}
	if told := r.receive(t); !slices.Equal(told, want) {
		t.Errorf("the chosen agent's committed write told %+v, want %+v", told, want)
	}
	r.agree(t, "the chosen agent's committed state change", taskImplementer)
}

func TestSelectedClaimLingerExtensionKeepsOneTimerAtItsNewEnd(t *testing.T) {
	t.Parallel()
	r := newShownWorkerRig(t, taskImplementer, taskImplementer2)
	observer := r.pool
	traceSelectedClaimOutboxWrites(t, r)
	r.publish(t)
	r.receive(t)
	r.launchTasks(t, taskImplementer, taskImplementer2)
	r.write(t, "the first agent's queue", r.put(taskImplementer, supervise.StateQueued))
	r.write(t, "the second agent's queue", r.put(taskImplementer2, supervise.StateQueued))
	r.write(t, "the first agent's selected phase entry", r.enter(taskImplementer, 1))
	until := r.clock.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	r.write(t, "the root's end with a linger", r.move(phase.Done, "done", &until))
	r.startFromTheObservedState(t)
	r.clock.advance(0)
	r.agree(t, "the root's end with a linger", taskImplementer)
	r.tellsMove(t, "the selected agent's state change reaches the reader", r.put(taskImplementer, supervise.StateWorking),
		taskImplementer, workerQueued, workerRunning)
	timers := func(at time.Time) string {
		t.Helper()
		var matching int
		var rows string
		if err := observer.QueryRow(t.Context(), `select
			count(*) filter (where next_at = $2 and payload = jsonb_build_object('dueAt', $2::timestamptz)),
			coalesce(jsonb_agg(to_jsonb(o) order by o.id), '[]'::jsonb)::text
			from outbox o where kind = 'selected_claims_refresh' and issue = $1`, shownWorkerIssue, at).Scan(&matching, &rows); err != nil {
			t.Fatalf("read the root's linger timers: %v", err)
		}
		if matching != 1 {
			t.Fatalf("the root has %d timers at %s, want exactly one with the matching dueAt; rows: %s", matching, at, rows)
		}
		return rows
	}
	timers(until)
	later := until.Add(time.Hour)
	lock := holdLock(t, observer.Config(), "outbox for the extended linger's timer", outboxLock)
	ctx, cancel := context.WithTimeout(t.Context(), selectedClaimOutboxHangGuard)
	defer cancel()
	ends := startWorkerUpdate(ctx, r.move(phase.Done, "done", &later))
	waiter := awaitWaiter(t, observer, ends, r.logged, "the extended linger's timer", "%outbox%", lock)
	t.Logf("the extended linger waits for outbox: %s", waiter.query)
	lock.rollback(t)
	finishWorkerUpdates(t, ends)
	var persisted time.Time
	if err := observer.QueryRow(t.Context(), "select linger_until from issues where key = $1", shownWorkerIssue).Scan(&persisted); err != nil {
		t.Fatalf("read the extended linger's committed end: %v", err)
	}
	if !persisted.Equal(later) {
		t.Fatalf("the committed linger ends at %s, want %s", persisted, later)
	}
	before := timers(later)
	r.write(t, "the hidden agent's marked state change", selectedClaimMarkedAgentWrite(r, taskImplementer2, supervise.StateFailed))
	requireSelectedClaimSourceState(t, observer, taskImplementer2, supervise.StateFailed)
	if after := timers(later); after != before {
		t.Errorf("the later marked write changed the linger timers:\n%s\nwant:\n%s", after, before)
	}
	if moves := r.receive(t); len(moves) != 0 {
		t.Errorf("the extended linger and hidden agent's change told %+v, want no worker changes", moves)
	}
	r.agree(t, "the extended linger and hidden agent's marked state change", taskImplementer)
}
