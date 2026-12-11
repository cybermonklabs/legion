package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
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
		return setRunStartedAt(ctx, tx, run.Ref, started)
	}); err != nil {
		t.Fatalf("start the run of %s's owner's step: %v", issue.Key, err)
	}
	return r
}

// ownersStepOf is the owner-step of run 1 of the owner's step of newOwnersStepRig, as its start
// queues it.
func ownersStepOf() record.Notice {
	return record.Notice{Kind: record.OwnerStepNotice, Role: claim.RoleImplementer, Phase: phase.Implementing,
		Reason: "Step 1 of 2: implementer:owner.", OwnerStep: &record.NoticeStep{Task: ownersStepPlace.Task, Kind: ownersStepPlace.Kind,
			Place: ownersStepPlace.Place, Starts: 1}}
}

// ownersStep is the owner's own `implementer:owner` step, step 1 of newOwnersStepRig.
var ownersStep = ownerPlace{rig: newOwnersStepRig, place: ownersStepPlace.Place, ownersStep: true,
	queued: func(*acceptanceRig) record.Notice { return ownersStepOf() }}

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

// TestASilenceSweptWhileItsNoticeWaitsIsToldOnceTheNoticeLeaves is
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
	silenceSweptWhileItsNoticeWaitsIsToldOnce(t, ownersStep)
}

// TestAnUnheardTellingOfAnOwnersStepIsToldOnceMoreAfterTheBound is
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
	unheardTellingIsToldOnceMore(t, ownersStep)
}

// TestARefusedNoticeOfAnOwnersStepIsToldOnceMoreAfterTheBound is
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
	refusedNoticeIsToldOnceMore(t, ownersStep)
}
