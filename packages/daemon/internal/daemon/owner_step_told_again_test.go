package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// ownersStepPlace is the place of the owner's own step of newOwnersStepRig: step 1 of task a,
// `implementer:owner reviewer`.
var ownersStepPlace = record.StepPlace{Task: "a", Kind: "step", Place: 1}

// newOwnersStepRig is LEGION-208, a root of its own, standing at step 1 of its task a,
// `implementer:owner reviewer`, the owner's own implementer step, with the run of that step open
// since at.started, and its own architect's claim, the owner of the step, in the state at gives
// it, its last step at at.stepped and its report's next reminder at at.reminder: newOwnerRig's
// rig at a step of the owner's of another role than acceptance. The run is started as a start
// starts it (record.Store.StartRun), its moment then set to at.started, as seedAcceptanceRun
// starts the run of the acceptance.
func newOwnersStepRig(t *testing.T, at ownerAt) *acceptanceRig {
	t.Helper()
	issue := ownerRoot(phase.Implementing, "in_progress")
	base := newOwnerBase(t)
	if err := store.Transact(base.ctx, base.pool, func(ctx context.Context, tx pgx.Tx) error {
		return putPlannedIssue(t, ctx, tx, base.records, issue, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, base.at,
			"implementer:owner", "reviewer")
	}); err != nil {
		t.Fatalf("seed %s at its owner's implementer step: %v", issue.Key, err)
	}
	r := &acceptanceRig{ownerBase: base, st: outboxTreeStore(t, base.pool, issue.Key), issue: issue,
		token: mustClaimToken(t, issue.Key, claim.RoleArchitect), task: ownersStepPlace.Task}
	putOwnerClaim(t, r.st, r.token, issue.Tree, issue.Key, at.state, at.by, "ses-owner")
	var reminder *time.Time
	if !at.reminder.IsZero() {
		reminder = &at.reminder
	}
	r.exec(`update claims set step_at = $1, activity_next_reminder_at = $2 where token = $3`, at.stepped, reminder, string(r.token))
	started := at.started
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, err := r.records.StartRun(ctx, tx, storedTaskID(t, tx, r.records, issue.Key, 1, ownersStepPlace.Task),
			record.TaskPlace{Kind: record.PlaceStep, Position: ownersStepPlace.Place}, record.RunStart{Claim: r.token, StartedAt: started,
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(issue.Key, 1, ownersStepPlace, ref.Starts()), Task: ownersStepPlace.Task,
						Step: ownersStepPlace.Place, Kind: record.PlaceStep, Role: "implementer", Agent: string(r.token), Generation: 1, StartedAt: &started}
				}})
		if err != nil {
			return err
		}
		if run.Ref.Starts() != 1 || run.Claim != r.token {
			return fmt.Errorf("the owner's step's run %+v does not name attempt 1 under %s", run, r.token)
		}
		ref := run.Ref
		_, err = tx.Exec(ctx, `update step_starts set started_at = $7, record = jsonb_set(record, '{started_at}', to_jsonb($7::timestamptz))
			where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5 and starts = $6`,
			ref.Issue(), int64(ref.Generation()), ref.Task().String(), ref.Kind(), ref.Position(), ref.Starts(), started)
		return err
	}); err != nil {
		t.Fatalf("start the run of %s's owner's step: %v", issue.Key, err)
	}
	return r
}

// ownersStepOf is the owner-step of run starts of the owner's step of newOwnersStepRig, as its
// start queues it, with resends copies spent before it.
func ownersStepOf(starts int64, resends int) record.Notice {
	return record.Notice{Kind: record.OwnerStepNotice, Role: claim.RoleImplementer, Phase: phase.Implementing,
		Reason: "Step 1 of 2: implementer:owner.", OwnerStep: &record.NoticeStep{Task: ownersStepPlace.Task, Kind: ownersStepPlace.Kind,
			Place: ownersStepPlace.Place, Starts: starts}, Resends: resends}
}

// stepNoticeEndedOf is owner_notice_ended_at of run starts of the owner's step of key, zero for none.
func stepNoticeEndedOf(t *testing.T, pool *store.Pool, key string, starts int64) time.Time {
	t.Helper()
	var at *time.Time
	if err := pool.QueryRow(context.Background(), `select owner_notice_ended_at from step_starts
		where issue = $1 and task = $2 and kind = $3 and place = $4 and starts = $5`,
		key, ownersStepPlace.Task, ownersStepPlace.Kind, ownersStepPlace.Place, starts).Scan(&at); err != nil {
		t.Fatalf("read the end of the owner-step of %s run %d: %v", key, starts, err)
	}
	if at == nil {
		return time.Time{}
	}
	return at.UTC()
}

// ownerSilences is each fact of minted that is an owner's silence (an architect's WorkerSilent).
func ownerSilences(minted []sweptFact) []sweptFact {
	var owners []sweptFact
	for _, fact := range minted {
		if silent, ok := fact.Fact.(intake.WorkerSilent); ok && silent.Role == claim.RoleArchitect {
			owners = append(owners, fact)
		}
	}
	return owners
}

// The owner of LEGION-208 stands idle at its own `implementer:owner` step, silent past
// worker_silence_minutes, and has reported no wait, while the daemon records the issue as waiting
// on another issue (released_for_wait_at): the owner is judged by SilenceBound, which is a day
// while that mark stands (workflow.WaitSilenceBound). The real sweep on a moved clock mints no
// owner's silence and queues no owner-step past worker_silence_minutes, and queues exactly one past
// a day. That notice then leaves the queue, published and reaching no turn; a pass past
// worker_silence_minutes after its end tells nothing while the mark stands, and once the mark
// clears the configured bound holds again: the same pass tells the step once.
//
// The control: the owner's sweep and its handler judging against the configured bound alone mint
// the silence and tell the owner past worker_silence_minutes.
func TestTheSweepReadsTheWaitBoundOfAnOwnerWhoseIssueWaitsOnAnother(t *testing.T) {
	t.Parallel()
	base := time.Now().UTC().Truncate(time.Second)
	stepped, started := base.Add(-3*time.Hour), base.Add(-2*time.Hour)
	r := newOwnersStepRig(t, ownerAt{state: supervise.StateIdle, stepped: stepped, started: started})
	r.exec(`update issues set released_for_wait_at = $1 where key = $2`, started, r.issue.Key)

	if owners := ownerSilences(r.minted(base, stepped)); len(owners) != 0 {
		t.Fatalf("the sweep past worker_silence_minutes of an issue waiting on another minted %+v, want no owner's silence", owners)
	}
	r.sweep(base, stepped)
	if told, _ := r.told(); told != 0 {
		t.Fatalf("the pass past worker_silence_minutes of an issue waiting on another queued %d owner-steps, want none", told)
	}
	day := started.Add(workflow.WaitSilenceBound + time.Minute)
	r.sweep(day, stepped)
	if told, _ := r.told(); told != 1 {
		t.Fatalf("the pass past a day queued %d owner-steps, want one", told)
	}

	left := day.Add(time.Minute)
	r.deliver(left, &outboxPublisher{})
	if told, _ := r.told(); told != 0 {
		t.Fatalf("%d owner-steps are queued after the publish, want none", told)
	}
	past := left.Add(ownerBound + time.Minute)
	r.sweep(past, stepped)
	if told, _ := r.told(); told != 0 {
		t.Fatalf("the pass past worker_silence_minutes of the notice's end, the mark standing, queued %d owner-steps, want none", told)
	}
	r.exec(`update issues set released_for_wait_at = null where key = $1`, r.issue.Key)
	r.sweep(past, stepped)
	if told, _ := r.told(); told != 1 || architectStarts(t, r.pool, r.issue.Key) != 0 {
		t.Fatalf("the pass once the mark cleared queued %d owner-steps and %d starts, want one owner-step and no start",
			told, architectStarts(t, r.pool, r.issue.Key))
	}
}

// TestASilenceSweptWhileItsAcceptanceNoticeWaitsIsToldOnceItLeaves at the owner's own
// `implementer:owner` step: the owner is idle there, silent past the bound, and the first
// owner-step of the step's run, as its start queued it, is still queued. The real sweep's pass
// queues no second notice. That notice then leaves the queue at T, published and reaching no turn,
// and the owner stays idle. A pass before T plus the bound queues nothing, and the first pass after
// it queues exactly one owner-step, with no relaunch and no act of the operator.
//
// A further row holds a delayed fact: the sweep mints the fact of the owner's silence before T, the
// notice ends at T, and the intake applies the fact after T. The silence handler reads the end of
// the run's notice in its own transaction (workflow's ownerSilent, OwnerSilentSince), so that fact
// tells nothing, nothing is queued before T plus the bound, and the first pass after it queues
// exactly one owner-step.
//
// The controls: a pass that tells while an owner-step of the open run is queued queues a second
// notice; OwnerSilentSince with the notice's end deleted from its moments queues none after the end
// of the first; and ownerSilent that drops the end of the run's notice it reads in its transaction
// tells at the delayed fact, before T plus the bound.
func TestASilenceSweptWhileItsNoticeWaitsIsToldOnceTheNoticeLeaves(t *testing.T) {
	t.Parallel()
	base := time.Now().UTC().Truncate(time.Second)
	stepped := base.Add(-3 * time.Hour)
	queued := func(t *testing.T) *acceptanceRig {
		r := newOwnersStepRig(t, ownerAt{state: supervise.StateIdle, stepped: stepped, started: base.Add(-2 * time.Hour)})
		enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, r.issue.Key, ownersStepOf(1, 0), base.Add(-2*time.Hour)))
		return r
	}
	left := base.Add(time.Minute)
	toldOnceAfterTheEnd := func(t *testing.T, r *acceptanceRig) {
		t.Helper()
		if ended := stepNoticeEndedOf(t, r.pool, r.issue.Key, 1); !ended.Equal(left) {
			t.Fatalf("the run's notice ended at %s, want %s", ended, left)
		}
		r.sweep(left.Add(ownerBound-time.Minute), stepped)
		if told, _ := r.told(); told != 0 {
			t.Fatalf("the pass within the bound of the notice's end queued %d owner-steps, want none", told)
		}
		r.sweep(left.Add(ownerBound+time.Minute), stepped)
		if told, _ := r.told(); told != 1 || architectStarts(t, r.pool, r.issue.Key) != 0 {
			t.Fatalf("the pass past the bound of the notice's end queued %d owner-steps and %d starts, want one owner-step and no start",
				told, architectStarts(t, r.pool, r.issue.Key))
		}
	}
	t.Run("a pass while the notice waits", func(t *testing.T) {
		t.Parallel()
		r := queued(t)
		r.sweep(base, stepped)
		if told, _ := r.told(); told != 1 {
			t.Fatalf("the pass while the first owner-step is queued left %d owner-steps, want that one alone", told)
		}
		r.deliver(left, &outboxPublisher{})
		if told, _ := r.told(); told != 0 {
			t.Fatalf("%d owner-steps are queued after the first one left, want none", told)
		}
		toldOnceAfterTheEnd(t, r)
	})
	t.Run("a fact minted before the notice ended and applied after", func(t *testing.T) {
		t.Parallel()
		r := queued(t)
		minted := ownerSilences(r.minted(base, stepped))
		if len(minted) != 1 {
			t.Fatalf("the sweep while the notice waits minted %+v, want the owner's silence", minted)
		}
		r.deliver(left, &outboxPublisher{})
		if _, err := intake.ApplyFact(r.ctx, r.pool, "supervise", minted[0].ID, minted[0].Fact, ownerEngine(t, r.st, r.records, left.Add(time.Minute))); err != nil {
			t.Fatalf("apply the delayed fact %s: %v", minted[0].ID, err)
		}
		if told, _ := r.told(); told != 0 {
			t.Fatalf("the fact minted before the notice ended and applied after it queued %d owner-steps, want none", told)
		}
		toldOnceAfterTheEnd(t, r)
	})
}

// TestAnUnheardTellingIsToldOnceMoreAfterTheBound at the owner's own `implementer:owner` step: the
// owner is idle there and silent past the bound. The real sweep's pass queues one owner-step,
// which is published at T and reaches no turn, and the owner stays idle. A pass before T plus the
// bound queues nothing; the first pass after it queues exactly one owner-step, with no relaunch and
// no act of the operator; and a pass while that one is queued queues nothing. The finish of the
// told row wrote owner_notice_ended_at, from which the owner's silence runs.
//
// Two rows move the end from the publish. A delayed finish: the owner-step is published at T0 and
// its row finished at T1, half the bound later, so the end is T1, a pass at T0 plus the bound
// queues nothing, and the first pass after T1 plus the bound queues exactly one. A stale lease:
// worker A leases the owner-step row and stalls, its lease expires, worker B leases the row,
// publishes it and finishes it at T1, and the finish of A returns at T2, half the bound later, and
// deletes nothing: the end stays T1, and the first pass after T1 plus the bound queues exactly one.
//
// The control: an owner's silence whose event id and start do not name the end of the run's last
// notice queues none after the first telling.
func TestAnUnheardTellingOfAnOwnersStepIsToldOnceMoreAfterTheBound(t *testing.T) {
	t.Parallel()
	base := time.Now().UTC().Truncate(time.Second)
	stepped := base.Add(-3 * time.Hour)
	start := func(t *testing.T) *acceptanceRig {
		r := newOwnersStepRig(t, ownerAt{state: supervise.StateIdle, stepped: stepped, started: base.Add(-2 * time.Hour)})
		r.sweep(base, stepped)
		if told, _ := r.told(); told != 1 {
			t.Fatalf("the pass past the bound queued %d owner-steps, want one", told)
		}
		return r
	}
	// toldOnceAfter holds the passes after a notice that ended at ended: none within the bound, one
	// past it, with no start, and none more while that one is queued.
	toldOnceAfter := func(t *testing.T, r *acceptanceRig, ended time.Time) {
		t.Helper()
		if got := stepNoticeEndedOf(t, r.pool, r.issue.Key, 1); !got.Equal(ended) {
			t.Fatalf("the run's notice ended at %s, want %s", got, ended)
		}
		r.sweep(ended.Add(ownerBound-time.Minute), stepped)
		if told, _ := r.told(); told != 0 {
			t.Fatalf("the pass within the bound of the notice's end queued %d owner-steps, want none", told)
		}
		r.sweep(ended.Add(ownerBound+time.Minute), stepped)
		if told, _ := r.told(); told != 1 || architectStarts(t, r.pool, r.issue.Key) != 0 {
			t.Fatalf("the pass past the bound of the notice's end queued %d owner-steps and %d starts, want one owner-step and no start",
				told, architectStarts(t, r.pool, r.issue.Key))
		}
		r.sweep(ended.Add(ownerBound+2*time.Minute), stepped)
		if told, _ := r.told(); told != 1 {
			t.Fatalf("the pass while the owner-step is queued left %d owner-steps, want the one", told)
		}
	}
	t.Run("a telling that reached no turn", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		at := base.Add(time.Minute)
		r.deliver(at, &outboxPublisher{})
		if told, _ := r.told(); told != 0 {
			t.Fatalf("%d owner-steps are queued after the publish, want none", told)
		}
		toldOnceAfter(t, r, at)
	})
	t.Run("a delayed finish", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		published := base.Add(time.Minute)
		clock := &heldClock{at: published}
		runner := r.runner(clock, &outboxPublisher{})
		runner.records = laterFinish{Store: r.records, clock: clock, by: ownerBound / 2}
		if err := runner.RunOnce(r.ctx); err != nil {
			t.Fatalf("run the outbox at %s: %v", published, err)
		}
		r.sweep(published.Add(ownerBound), stepped)
		if told, _ := r.told(); told != 0 {
			t.Fatalf("the pass at the publish plus the bound queued %d owner-steps, want none: the notice ended at its finish", told)
		}
		toldOnceAfter(t, r, published.Add(ownerBound/2))
	})
	t.Run("a stale lease", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		stalled := claimDueOutboxRow(t, r.pool, r.records, base.Add(time.Minute))
		finished := stalled.LeaseUntil.Add(time.Second)
		r.deliver(finished, &outboxPublisher{})
		if told, _ := r.told(); told != 0 {
			t.Fatalf("%d owner-steps are queued after worker B's finish, want none", told)
		}
		if err := r.runner(&heldClock{at: finished.Add(ownerBound / 2)}, &outboxPublisher{}).finish(r.ctx, stalled); err != nil {
			t.Fatalf("worker A's late finish: %v", err)
		}
		toldOnceAfter(t, r, finished)
	})
}

// TestARefusedNoticeIsToldOnceMoreAfterTheBound at the owner's own `implementer:owner` step: a
// notice refused at its publish is no telling, and its end opens a silence of its own. The real
// sweep's owner-step is answered, in one row each, 403 publish_denied, 403 capability, and 504
// receipt_timeout until its copies are spent (noticeReholdDelays), so its last row finishes
// undelivered at T and writes owner_notice_ended_at. The cause then clears, with no turn of the
// owner and no relaunch. A pass before T plus the bound queues nothing, and the first pass after it
// queues exactly one owner-step, which is published.
//
// The control: a finish of an owner-step row undelivered that writes no owner_notice_ended_at: no
// later pass queues a notice, since the owner's silence keeps the event id of the first telling.
func TestARefusedNoticeOfAnOwnersStepIsToldOnceMoreAfterTheBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refusal error
	}{
		{name: "403 publish_denied", refusal: fmt.Errorf("publish notice: listener returned 403 Forbidden: %w",
			notify.ErrPublishDenied{Message: "envoy: the message bus denied the publish under this listener's own permissions"})},
		{name: "403 capability", refusal: fmt.Errorf(`publish notice: listener returned 403 Forbidden: {"reason":"capability","holder":"ses-owner"}: %w`,
			notify.ErrRefusedByHolder{Holder: "ses-owner"})},
		{name: "504 receipt_timeout until its copies are spent", refusal: confirmedAnswer(notify.ReasonReceiptTimeout, "ses-owner")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := time.Now().UTC().Truncate(time.Second)
			stepped := base.Add(-3 * time.Hour)
			r := newOwnersStepRig(t, ownerAt{state: supervise.StateIdle, stepped: stepped, started: base.Add(-2 * time.Hour)})
			r.sweep(base, stepped)
			publisher := &outboxPublisher{err: tc.refusal}
			at := base.Add(time.Minute)
			for attempt := 0; ; attempt++ {
				if told, _ := r.told(); told == 0 {
					break
				}
				if attempt > len(noticeReholdDelays)+1 {
					t.Fatalf("the refused owner-step is still queued after %d attempts", attempt)
				}
				r.deliver(at, publisher)
				at = at.Add(time.Hour)
			}
			ended := stepNoticeEndedOf(t, r.pool, r.issue.Key, 1)
			if ended.IsZero() {
				t.Fatal("the refused owner-step finished and marked no end of the run's notice")
			}
			publisher.refuseWith(nil)
			r.sweep(ended.Add(ownerBound-time.Minute), stepped)
			if told, _ := r.told(); told != 0 {
				t.Fatalf("the pass within the bound of the refusal queued %d owner-steps, want none", told)
			}
			r.sweep(ended.Add(ownerBound+time.Minute), stepped)
			if told, _ := r.told(); told != 1 || architectStarts(t, r.pool, r.issue.Key) != 0 {
				t.Fatalf("the pass past the bound of the refusal queued %d owner-steps and %d starts, want one owner-step and no start",
					told, architectStarts(t, r.pool, r.issue.Key))
			}
			before := len(publisher.publishes())
			r.deliver(ended.Add(ownerBound+2*time.Minute), publisher)
			published := publisher.publishes()
			if told, _ := r.told(); told != 0 || len(published) != before+1 || published[len(published)-1].message != "owner-step on LEGION-208" {
				t.Fatalf("after the cause cleared %d owner-steps are queued and the publishes are %+v, want the owner-step published", told, published[before:])
			}
		})
	}
}
