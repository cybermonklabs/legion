package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestTheDaemonRunsItsOwnRecoveryUntilARealRootLeave(t *testing.T) {
	t.Parallel()
	r := newOwnRecoveryRig(t)
	r.waitFor = func(what string, holds func() bool) {
		testwait.WithinPolling(t, 30*time.Second, 25*time.Millisecond, what, holds)
	}
	root := r.root(r.issue(919), phase.Admitted)
	child := r.root(r.issue(921), phase.Implementing)
	child.Tree, child.Parent = root.Key, &root.Key
	r.seed(root)
	worker, active := seedOpenRecoveryChild(t, r, child)
	hold := r.o.holdOutbox
	r.o.holdOutbox = func(row record.OutboxRow) bool {
		if row.Issue == child.Key && row.Kind == record.OutboxKindSupervise {
			var start record.SuperviseRequest
			if json.Unmarshal(row.Payload, &start) == nil && start.Op == "start" {
				return true
			}
		}
		return hold(row)
	}
	var refusals ownRecoveryRefusals
	r.o.outboxAttached = refusals.attach
	r.boot()
	r.eventually("the boot's admission pass to commit", func() bool {
		return r.count(`select count(*) from processed_events where source = 'daemon' and event_id like 'boot:%'`) == 1
	})
	sh := r.dialShim(pauseRigBootToken(worker.Token))
	launches := len(r.rt.launchesOf(worker.Token))
	failed, recovery := failOpenRecoveryChild(t, r, worker, active)
	if err := sh.conn.Close(); err != nil {
		t.Fatalf("close the failed worker's stream: %v", err)
	}
	r.eventually("the listener to remove the failed worker's stream", func() bool { return !r.built.connected(worker.Token) })
	r.makeRecoveryDue(recovery)
	r.awaitFinished(recovery)

	var typedID int64
	var typedPayload []byte
	r.eventually("the exact typed restart to reach the lane without a lease", func() bool {
		return r.count(`select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
			and payload->>'recoveryRestart' = 'true' and lease_token = '' and last_error = $2`, child.Key, errOutboxRowHeld.Error()) == 1
	})
	if err := r.pool.QueryRow(r.ctx, `select id, payload from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
		and payload->>'recoveryRestart' = 'true' and payload->>'needsSlot' = 'true' and payload->>'tree' = $2
		and payload->>'role' = $3 and payload->>'planTask' = $4 and (payload->>'generation')::bigint = $5
		and (payload->>'entry')::bigint = $6 and lease_token = '' and id > $7`, child.Key, root.Key, string(worker.Role),
		active.Ref.Task().String(), active.Ref.Generation(), active.Entry.Entry, recovery.id).Scan(&typedID, &typedPayload); err != nil {
		t.Fatalf("read the restart of the exact failed run %+v: %v", active.Ref, err)
	}
	if got := readRootLeaveRecoveryRun(t, r, active.Ref); got.Mark != record.RunOpen || got.Claim != worker.Token || got.Entry.Entry != active.Entry.Entry {
		t.Fatalf("run before the root leaves = %+v, want the original open run %+v", got, active)
	}
	r.effects(child.Key).want(t, "after the daemon queued the exact restart", []string{"fresh_session"}, nil)
	before := r.recordOf(root.Key)
	if before == nil || !record.InWorkflow(*before) || before.Lingers() {
		t.Fatalf("root before the Dispatch leave = %+v, want open work without linger", before)
	}

	// The competing start is just as specific and waits for the same
	// admission slot, but it is not a typed recovery. Hold it before lease,
	// too, so the leave witness can distinguish the two rows.
	var ordinaryReq record.SuperviseRequest
	if err := json.Unmarshal(typedPayload, &ordinaryReq); err != nil {
		t.Fatalf("decode the typed restart %d: %v", typedID, err)
	}
	ordinaryReq.RecoveryRestart = false
	ordinary := mustOutboxRow(t, child.Key, ordinaryReq, r.dueNow())
	var ordinaryID int64
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ordinaryID, err = r.records.EnqueueID(ctx, tx, ordinary)
		return err
	}); err != nil {
		t.Fatalf("queue the ordinary start control: %v", err)
	}
	r.eventually("the ordinary start to reach the lane without a lease", func() bool {
		return r.count(`select count(*) from outbox where id = $1 and lease_token = '' and last_error = $2`, ordinaryID, errOutboxRowHeld.Error()) == 1
	})
	stepID := workflow.StepID(child.Key, active.Ref.Generation(), active.Ref.Place(), active.Ref.Starts())
	watchRecoveryTreeLeaveCommit(t, r, root.Key, child.Key, stepID, string(worker.Token), string(worker.Role), typedID, ordinaryID)
	if n := r.count(`select count(*) from outbox where id in ($1, $2) and lease_token = ''`, typedID, ordinaryID); n != 2 {
		t.Fatalf("before the real Dispatch leave %d of the two starts are pending and unleased", n)
	}
	t.Logf("the original child run %s is open and starts %d (typed) and %d (ordinary) are both pending without leases", stepID, typedID, ordinaryID)

	// Backlog is a real workflow departure even with an open child. An
	// attempted close can instead wait on the child and never leave at all.
	r.board.show(root.Key, "backlog")
	r.applyFact("dispatch", "root-leaves-pending-recovery", intake.DispatchIssue{
		Key: root.Key, Seq: before.LastDispatchSeq + 1, Type: "issue.updated", Status: "backlog",
		Title: root.Title, Rank: root.Rank, HandedOver: true, ResolvedRepo: liveRepo,
	})
	var left, typedPending, ordinaryPending bool
	var stopped int
	var stopID int64
	if err := r.pool.QueryRow(r.ctx, `select root_left, typed_pending, ordinary_pending, stopped, end_session_id from recovery_tree_leave_commit`).
		Scan(&left, &typedPending, &ordinaryPending, &stopped, &stopID); err != nil {
		t.Fatalf("the real Dispatch leave has no commit witness: %v", err)
	}
	if !left || !ordinaryPending {
		t.Fatalf("Dispatch leave commit: root left = %t, ordinary start %d pending = %t; want both true", left, ordinaryID, ordinaryPending)
	}
	if stopID == 0 {
		t.Errorf("Dispatch leave commit did not write exactly one new end_session for %s in tree %s", worker.Token, root.Key)
	}
	t.Logf("the Dispatch leave committed backlog and linger for the root, kept ordinary start %d and queued end_session %d", ordinaryID, stopID)
	if typedPending || stopped != 1 {
		t.Errorf("root leave did not supersede the exact recovery at commit: typed row %d pending = %t, stopped records for %s = %d; want row gone and one stopped record",
			typedID, typedPending, stepID, stopped)
	}

	if stopID != 0 {
		r.awaitFinished(ownRecoveryRow{id: stopID, op: "end_session"})
	}
	closed := r.stored(worker.Token)
	if closed.Locator != nil || closed.Generation != failed.Generation || len(r.rt.launchesOf(worker.Token)) != launches {
		t.Fatalf("failed claim after the leave = %s at launch %d with process %+v and %d launches; want no process or new launch",
			closed.State, closed.Generation, closed.Locator, len(r.rt.launchesOf(worker.Token)))
	}
	ended := readRootLeaveRecoveryRun(t, r, active.Ref)
	if ended.Mark != record.RunEnded || ended.Claim != worker.Token || ended.Entry.Entry != active.Entry.Entry {
		t.Errorf("run after the root leave = %+v, want the original run %+v ended", ended, active)
	}
	if n := refusals.seen.Load(); n != 0 {
		t.Errorf("the real root leave submitted %d RecoveryRefused facts, want none", n)
	}
	if n := len(r.linesOf("workflow: recovery refusal recorded", worker.Token)); n != 0 {
		t.Errorf("the real root leave committed %d RecoveryRefused facts, want none", n)
	}
	r.effects(child.Key).want(t, "after the real root leave and its stop settled", []string{"fresh_session"}, nil)
}

func watchRecoveryTreeLeaveCommit(t *testing.T, r *ownRecoveryRig, root, child, stepID, worker, role string, typed, ordinary int64) {
	t.Helper()
	// Record the writer on new audit rows so the witness cannot count an
	// end or stop already committed by another fact.
	for _, statement := range []string{
		`alter table outbox_written add column observed_writer xid8`,
		`alter table outbox_written alter column observed_writer set default pg_current_xact_id()`,
		`create table recovery_tree_leave_subject (root text, child text, step_id text, worker text, role text, typed bigint, ordinary bigint)`,
		`create table recovery_tree_leave_commit (root_left boolean, typed_pending boolean, ordinary_pending boolean, stopped bigint, end_session_id bigint)`,
		`create function witness_recovery_tree_leave() returns trigger language plpgsql as $$ begin
			insert into recovery_tree_leave_commit select
				exists (select 1 from issues where key = subject.root and status = 'backlog' and phase = 'done' and linger_until is not null),
				exists (select 1 from outbox where id = subject.typed),
				exists (select 1 from outbox where id = subject.ordinary),
				(select count(*) from outbox_written where issue = subject.child and kind = 'step_record'
				 and payload->>'id' = subject.step_id and payload->>'agent' = subject.worker
				 and payload->>'result' = 'stopped' and payload->>'ended_at' is not null
				 and observed_writer = pg_current_xact_id()),
				(select case when count(*) = 1 then min(id) else 0 end
				 from outbox_written where issue = subject.child and kind = 'supervise'
				 and payload->>'op' = 'end_session' and payload->>'tree' = subject.root and payload->>'role' = subject.role
				 and coalesce(nullif(payload->>'claim', ''), subject.worker) = subject.worker
				 and id > subject.ordinary and observed_writer = pg_current_xact_id())
			from recovery_tree_leave_subject subject;
			return new;
		end; $$`,
		`create constraint trigger recovery_tree_leave_commit after insert on processed_events
			deferrable initially deferred for each row
			when (new.source = 'dispatch' and new.event_id = 'root-leaves-pending-recovery')
			execute function witness_recovery_tree_leave()`,
	} {
		if _, err := r.pool.Exec(r.ctx, statement); err != nil {
			t.Fatalf("install root-leave commit witness: %v", err)
		}
	}
	if _, err := r.pool.Exec(r.ctx, `insert into recovery_tree_leave_subject values ($1, $2, $3, $4, $5, $6, $7)`,
		root, child, stepID, worker, role, typed, ordinary); err != nil {
		t.Fatalf("bind the commit witness to root %s and rows %d and %d: %v", root, typed, ordinary, err)
	}
}

func readRootLeaveRecoveryRun(t *testing.T, r *ownRecoveryRig, ref record.StepRef) record.Run {
	t.Helper()
	run, err := store.ReadOnly(r.ctx, r.pool, "read the child run of the real root leave", func(ctx context.Context, tx pgx.Tx) (record.Run, error) {
		got, found, err := r.records.Run(ctx, tx, ref)
		if err == nil && !found {
			t.Fatalf("missing the original run %+v", ref)
		}
		return got, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return run
}
