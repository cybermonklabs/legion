package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// endsATurn is role's worker taking one turn and resting: its turn starts, which is the moment
// the record judges it from, and ends, each a write of its claim.
func (r *podUpdateRig) endsATurn(role claim.Role) {
	r.t.Helper()
	token := r.tokens[role]
	r.handle(role, supervise.StreamTurnStart{Claim: token})
	r.handle(role, supervise.StreamTurnEnd{Claim: token})
	r.awaitClaim(role, "its turn to end", func(c supervise.Claim) bool { return c.State != supervise.StateWorking })
}

// silenceRows is how many silence deadlines role's claim holds.
func (r *podUpdateRig) silenceRows(role claim.Role) int {
	r.t.Helper()
	var rows int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from silence_deadlines where token = $1`, string(r.tokens[role])).Scan(&rows); err != nil {
		r.t.Fatalf("read the silence deadlines of the %s: %v", role, err)
	}
	return rows
}

// silenceDue is the due moment and the pulls of role's claim's deadline.
func (r *podUpdateRig) silenceDue(role claim.Role) (time.Time, int64) {
	r.t.Helper()
	var due time.Time
	var pulls int64
	if err := r.pool.QueryRow(r.ctx, `select due, pulls from silence_deadlines where token = $1`, string(r.tokens[role])).Scan(&due, &pulls); err != nil {
		r.t.Fatalf("read the silence deadline of the %s: %v", role, err)
	}
	return due.UTC(), pulls
}

// A silent worker is told at its deadline, with no minute sweep: the end of its turn writes its
// claim's deadline due at once, the wake then judges it inside the bound and moves the deadline to
// its last step past the bound, and the wake at that moment tells its architect. The clock moves
// between the step and the wake, so the moment the wake writes can only be the step's, not a bound
// from the wake.
func TestASilentWorkersDeadlineTellsItAtItsDueTime(t *testing.T) {
	t.Parallel()
	rig := aSilentPhaseWorker(t)
	worker := claim.RoleImplementer
	rig.endsATurn(worker)
	rig.clock.advance(podUpdateSilence / 2)
	next, ok := rig.s.wakeDueSilences(rig.ctx)
	if want := rig.lastStep(worker).Add(podUpdateSilence); !ok || !next.Equal(want) {
		t.Fatalf("after the wake inside the bound the next deadline is %s (%t), want the last step past the bound, %s", next, ok, want)
	}
	if fallback := rig.clock.Now().Add(podUpdateSilence); next.Equal(fallback) {
		t.Fatalf("premise: the step's moment %s is the fallback a bound from the wake, so this tells the two apart for nothing", next)
	}
	if notices := rig.silenceNotices(); len(notices) != 0 {
		t.Fatalf("the wake inside the bound told %+v, want nothing", notices)
	}
	rig.clock.advance(podUpdateSilence)
	rig.s.wakeDueSilences(rig.ctx)
	if notices := rig.silenceNotices(); len(notices) != 1 {
		t.Fatalf("the wake at the deadline told %d notices, want the one its architect is owed", len(notices))
	}
}

// A fact the store refuses is retried a minute on, not a bound on: the deadline of the claim
// whose repair the store refused moves to the retry, and the wake there writes the start row.
func TestARefusedRepairIsRetriedAMinuteOn(t *testing.T) {
	t.Parallel()
	rig := aSilentPhaseWorker(t)
	worker := claim.RoleImplementer
	rig.refusesTheStartRow()
	rig.goesQuiet(worker)
	rig.s.wakeDueSilences(rig.ctx)
	if got := rig.starts(); len(got) != 0 {
		t.Fatalf("premise: the refused repair wrote the start rows %+v, want none", got)
	}
	due, _ := rig.silenceDue(worker)
	if want := rig.clock.Now().Add(orphanSweepInterval); !due.Equal(want) {
		t.Fatalf("after a refused repair the deadline is %s, want a minute on, %s", due, want)
	}
	rig.s.applySweepFacts = podUpdateWorkflow(rig.pool, rig.records, rig.clock, rig.log).applySweepFacts
	rig.clock.advance(orphanSweepInterval)
	rig.s.wakeDueSilences(rig.ctx)
	if got := rig.starts(); len(got) != 1 {
		t.Fatalf("the wake at the retry wrote the start rows %+v, want the one the repair owes", got)
	}
}

// A write that makes a deadline due at once during a wake is not overwritten by that wake's move:
// the move matches the pulls the wake read, so the row stays due and the next wake judges it.
func TestAPullDuringAWakeKeepsTheDeadlineDue(t *testing.T) {
	t.Parallel()
	rig := aSilentPhaseWorker(t)
	worker := claim.RoleImplementer
	rig.endsATurn(worker)
	due, pulls := rig.silenceDue(worker)
	if !due.Equal(time.Unix(0, 0).UTC()) {
		t.Fatalf("premise: after the turn the deadline is %s, want due at once", due)
	}
	stale := store.SilenceDue{Token: rig.tokens[worker], Issue: podUpdateIssue, Due: due, Pulls: pulls - 1}
	if err := rig.st.MoveSilenceDue(rig.ctx, stale, rig.clock.Now().Add(time.Hour)); err != nil {
		t.Fatalf("move the deadline with the pulls of a read before the turn: %v", err)
	}
	if moved, _ := rig.silenceDue(worker); !moved.Equal(due) {
		t.Fatalf("a move with the pulls of an older read put the deadline at %s, want it left due at %s", moved, due)
	}
}

// A wake that cannot read an issue's claims leaves that issue's deadlines standing a minute on,
// and the wake there tells the worker. The read fails because the claims table is renamed for that
// one wake: the deadlines are read from their own table, so only the claims read fails.
func TestAFailedClaimsReadKeepsTheIssuesDeadlineAMinuteOn(t *testing.T) {
	t.Parallel()
	rig := aSilentPhaseWorker(t)
	worker := claim.RoleImplementer
	rig.goesQuiet(worker)
	if _, err := rig.pool.Exec(rig.ctx, `alter table claims rename to claims_unread`); err != nil {
		t.Fatalf("hide the claims table: %v", err)
	}
	rig.s.wakeDueSilences(rig.ctx)
	if _, err := rig.pool.Exec(rig.ctx, `alter table claims_unread rename to claims`); err != nil {
		t.Fatalf("put the claims table back: %v", err)
	}
	if got := rig.starts(); len(got) != 0 {
		t.Fatalf("premise: the wake that could not read the claims wrote the start rows %+v, want none", got)
	}
	if rows := rig.silenceRows(worker); rows != 1 {
		t.Fatalf("after a failed claims read the worker holds %d deadlines, want its one", rows)
	}
	if due, _ := rig.silenceDue(worker); !due.Equal(rig.clock.Now().Add(orphanSweepInterval)) {
		t.Fatalf("after a failed claims read the deadline is %s, want a minute on, %s", due, rig.clock.Now().Add(orphanSweepInterval))
	}
	rig.clock.advance(orphanSweepInterval)
	rig.s.wakeDueSilences(rig.ctx)
	if got := rig.starts(); len(got) != 1 {
		t.Fatalf("the wake a minute on wrote the start rows %+v, want the one the repair owes", got)
	}
}

// Clearing an issue's wait mark through the daemon's records makes its deadlines due at once, so
// the wake that follows repairs the worker: the record's clear says so, and no claim write does.
// The wake is the timer's own (wakeDueSilences), not the sweep helper, which pulls the rows itself.
func TestClearingAWaitMarkMakesTheWorkersDeadlineDue(t *testing.T) {
	t.Parallel()
	rig := aSilentPhaseWorker(t)
	worker := claim.RoleImplementer
	rig.waitsOn(silenceBlocker)
	rig.goesQuiet(worker)
	rig.sweepForSilence()
	if got := rig.starts(); len(got) != 0 {
		t.Fatalf("premise: the judgment of a waiting issue wrote the start rows %+v, want none", got)
	}
	if due, _ := rig.silenceDue(worker); !due.After(rig.clock.Now()) {
		t.Fatalf("premise: after the judgment the deadline is %s, want a moment still to come", due)
	}
	records := projectRecords{Store: rig.records, project: "LEGION", deadlines: rig.st}
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := rig.records.PutSlot(ctx, tx, record.Slot{Issue: podUpdateIssue, Index: 0, AdmittedAt: rig.clock.Now()}); err != nil {
			return err
		}
		return records.ClearReleasedForWait(ctx, tx, podUpdateIssue)
	}); err != nil {
		t.Fatalf("clear the wait mark of %s: %v", podUpdateIssue, err)
	}
	rig.s.wakeDueSilences(rig.ctx)
	if got := rig.starts(); len(got) != 1 {
		t.Fatalf("the wake after the clear wrote the start rows %+v, want the one the repair owes", got)
	}
}

// A worker that steps before its deadline is not told at that deadline: the wake there judges its
// new last step, inside the bound, and moves the deadline to that step past the bound. A worker
// whose claim leaves its rest between turns, its next turn starting, holds no deadline at all.
func TestAWorkerThatStepsOrWorksIsNotToldAtItsOldDeadline(t *testing.T) {
	t.Parallel()
	rig := aSilentPhaseWorker(t)
	worker := claim.RoleImplementer
	rig.endsATurn(worker)
	rig.s.wakeDueSilences(rig.ctx)
	rig.clock.advance(podUpdateSilence / 2)
	rig.stepped(worker)
	rig.clock.advance(podUpdateSilence/2 + time.Minute)
	next, ok := rig.s.wakeDueSilences(rig.ctx)
	if notices := rig.silenceNotices(); len(notices) != 0 {
		t.Fatalf("the wake at the old deadline told %+v, want nothing: the worker stepped since", notices)
	}
	if want := rig.lastStep(worker).Add(podUpdateSilence); !ok || !next.Equal(want) {
		t.Fatalf("after the wake at the old deadline the next deadline is %s (%t), want the new step past the bound, %s", next, ok, want)
	}
	rig.handle(worker, supervise.StreamTurnStart{Claim: rig.tokens[worker]})
	rig.awaitClaim(worker, "its next turn to start", func(c supervise.Claim) bool { return c.State == supervise.StateWorking })
	if rows := rig.silenceRows(worker); rows != 0 {
		t.Fatalf("the working worker holds %d silence deadlines, want none", rows)
	}
}
