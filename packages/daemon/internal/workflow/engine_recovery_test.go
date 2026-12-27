package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestAnIndependentPassClearsTheHoldAndNothingElse drives the one valid recovery: m's merge is
// held because its only pass of its own implementation is its implementer's, and then a second
// checker of m, an agent of its own, reports. Both passes are produced through intake.ApplyFact,
// not seeded, so the evidence has the shape the route writes.
//
// The hold clears. What must not change with it is asserted beside that: the merge is taken once,
// the input a stays done rather than being re-run, and no pass is invented for work nobody checked.
func TestAnIndependentPassClearsTheHoldAndNothingElse(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-a", "rev-a"},
			state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "m", steps: []string{"implementer", "tester", "reviewer"}, agents: []claim.Agent{"impl-m", "impl-m", "rev-m"},
			needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(2)})
	records := record.NewStore()

	approve := func(task string, role claim.Role, head string) {
		t.Helper()
		onTask(t, f.pool, f.engine, f.issue.Key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
			row, err := f.engine.phaseRowOn(ctx, tx, s.issue, s.walk, role)
			if err != nil {
				return err
			}
			row.Decision = &record.ReviewDecision{State: "approved", Head: head}
			if err := records.PutPhase(ctx, tx, row); err != nil {
				return err
			}
			if _, err := f.engine.approveAttestation(ctx, tx, s, row); err != nil {
				return err
			}
			return f.engine.transition(ctx, tx, s, TriggerReviewApproved, record.TaskPlace{}, row, nil, "")
		})
	}

	// a is implemented and then checked by an agent of its own, so it completes.
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleReviewer)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := records.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "a", "head-a"); err != nil {
			return err
		}
		return records.PutPhase(t.Context(), tx, record.PhaseRow{Issue: f.issue.Key, Role: claim.RoleImplementer,
			StepTask: "a", StepPlace: 1, HandoffCommit: "head-a", HandoffRecord: "impl-a-report",
			HandoffVersion: 1, CompletedAt: stepClock})
	})
	aRun := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleReviewer)
	aReview := completedBy(t, f.issue.Key, claim.RoleReviewer, "rev-a", "a", "")
	aReview.Commit, aReview.HandoffRecord, aReview.Claim, aReview.Entry = "head-a", "review-a", aRun.Claim, aRun.Entry.Entry
	mustTake(t, "a's review", completeRaw(t, f.pool, f.engine, "reviewed-a", aReview))
	approve("a", claim.RoleReviewer, "head-a")

	// m's own implementer tests m's implementation: a pass of its own work.
	deliverStart(t, f.pool, f.issue.Key, "m", claim.RoleTester)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := records.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "m", "head-m"); err != nil {
			return err
		}
		return records.PutPhase(t.Context(), tx, record.PhaseRow{Issue: f.issue.Key, Role: claim.RoleImplementer,
			StepTask: "m", StepPlace: 1, HandoffCommit: "head-m", HandoffRecord: "impl-m-report",
			HandoffVersion: 1, CompletedAt: stepClock})
	})
	m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
	mRun := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "m", claim.RoleTester)
	mTest := completedBy(t, f.issue.Key, claim.RoleTester, "impl-m", "m", "pass")
	mTest.Commit, mTest.HandoffRecord, mTest.Claim, mTest.Entry = "head-m", "test-m", mRun.Claim, mRun.Entry.Entry
	mTest.AttestationRead = &intake.AttestationRead{Task: "m", Position: 2, Entry: mTest.Entry,
		Attempt: m.JoinAttempt, Head: mTest.Commit, Inputs: map[string]string{"m": "head-m"}}
	mustTake(t, "m's test of its own work", completeRaw(t, f.pool, f.engine, "tested-m", mTest))
	for _, id := range []string{"a", "m"} {
		proveTaskHead(t, f.pool, f.engine, f.issue.Key, id)
	}

	held := tasksOf(t, f.pool, f.engine, f.issue.Key)
	heldMergers := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m"))
	t.Logf("with only its implementer's pass: m is %s at %+v, mergers %d; a is %s", held["m"].State, held["m"].Place,
		heldMergers, held["a"].State)
	if heldMergers != 0 {
		t.Fatalf("m released its merge on its implementer's own pass: this case cannot show a recovery")
	}

	// The recovery: a checker of m that wrote none of it reports, through the same route.
	deliverStart(t, f.pool, f.issue.Key, "m", claim.RoleReviewer)
	mReviewRun := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "m", claim.RoleReviewer)
	mReview := completedBy(t, f.issue.Key, claim.RoleReviewer, "rev-m", "m", "")
	mReview.Commit, mReview.HandoffRecord, mReview.Claim, mReview.Entry = "head-m", "review-m", mReviewRun.Claim, mReviewRun.Entry.Entry
	mustTake(t, "m's independent review", completeRaw(t, f.pool, f.engine, "reviewed-m", mReview))
	approve("m", claim.RoleReviewer, "head-m")

	onTask(t, f.pool, f.engine, f.issue.Key, "m", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		stored, err := records.Plan(ctx, tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		s.plan = stored
		rows, err := records.Attestations(ctx, tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		row, err := f.engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		approved, err := f.engine.approveAttestation(ctx, tx, s, row)
		if err != nil {
			return err
		}
		ready, err := f.engine.mergeAttested(ctx, tx, &s)
		if err != nil {
			return err
		}
		t.Logf("PROBE: approveAttestation %t; mergeAttested %t; independent over m %t; walk place %+v",
			approved, ready, independentPassStands(stored, "m", rows), s.walk.Place)
		return nil
	})
	after := tasksOf(t, f.pool, f.engine, f.issue.Key)
	mergers := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m"))
	var evidence []record.Attestation
	seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
		evidence, err = records.Attestations(t.Context(), tx, f.issue.Key, 1)
		return err
	})
	for _, e := range evidence {
		t.Logf("EVIDENCE: task %q attester %q position %d verdict %q source %q read %q step %q",
			e.Task, e.Attester, e.Position, e.Verdict, e.SourceHead, e.ReadHead, e.Step)
	}
	t.Logf("after the independent review: m is %s at %+v, mergers %d; a is %s", after["m"].State, after["m"].Place,
		mergers, after["a"].State)

	if mergers != 1 {
		t.Errorf("after the independent pass m started %d mergers, want its one: the recovery clears the hold exactly once", mergers)
	}
	if after["a"].State != record.TaskDone {
		t.Errorf("a reads %s after m's recovery, want it still done: clearing m's hold re-runs no input", after["a"].State)
	}
	for _, e := range evidence {
		if attesterAgent(recoveryPlan(t, f), e) == "" {
			t.Errorf("the store holds a pass of %s by %s at %d whose step names no agent: no pass may be invented for work nobody checked",
				e.Task, e.Attester, e.Position)
		}
	}
}

func recoveryPlan(t *testing.T, f *attestationFixture) *record.StoredPlan {
	t.Helper()
	var stored *record.StoredPlan
	seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
		stored, err = record.NewStore().Plan(t.Context(), tx, f.issue.Key, 1)
		return err
	})
	return stored
}
