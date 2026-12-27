package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestTheReleaseTermRefusesAMergeOfItsOwnAuthorsWork isolates the release term. Its input a is
// checked by an agent of its own, so a completes and the gate's first loop passes; the merging
// task m implements its own work and its only checker is the agent that implemented it. Every
// other term the gate reads is satisfied, so the independent-pass term is the only one that can
// refuse, which is what the input-attestation arms could not show: there, completion held a and
// the gate refused upstream.
func TestTheReleaseTermRefusesAMergeOfItsOwnAuthorsWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		checker     claim.Agent
		wantRelease bool
	}{
		{name: "m's checker is the agent that implemented m", checker: "impl-m"},
		{name: "m's checker is an agent of its own", checker: "test-m", wantRelease: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-a", "rev-a"},
					state: record.TaskRunning, place: stepPlace(2)},
				planTask{id: "m", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"impl-m", tc.checker},
					needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(2)})
			records := record.NewStore()

			// a's own reviewer attests a: an agent that wrote none of it.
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
			aReview.Commit, aReview.HandoffRecord, aReview.Claim = "head-a", "review-a", aRun.Claim
			aReview.Entry = aRun.Entry.Entry
			mustTake(t, "a's review", completeRaw(t, f.pool, f.engine, "reviewed-a", aReview))
			onTask(t, f.pool, f.engine, f.issue.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				row, err := f.engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
				if err != nil {
					return err
				}
				row.Decision = &record.ReviewDecision{State: "approved", Head: "head-a"}
				if err := records.PutPhase(ctx, tx, row); err != nil {
					return err
				}
				if _, err := f.engine.approveAttestation(ctx, tx, s, row); err != nil {
					return err
				}
				return f.engine.transition(ctx, tx, s, TriggerReviewApproved, record.TaskPlace{}, row, nil, "")
			})

			// m's own checker attests m's implementation.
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
			mTest := completedBy(t, f.issue.Key, claim.RoleTester, tc.checker, "m", "pass")
			mTest.Commit, mTest.HandoffRecord, mTest.Claim = "head-m", "test-m", mRun.Claim
			mTest.Entry = mRun.Entry.Entry
			mTest.AttestationRead = &intake.AttestationRead{Task: "m", Position: 2, Entry: mTest.Entry,
				Attempt: m.JoinAttempt, Head: mTest.Commit,
				Inputs: map[string]string{"m": "head-m"}}
			mustTake(t, "m's test of its own work", completeRaw(t, f.pool, f.engine, "tested-m", mTest))
			for _, id := range []string{"a", "m"} {
				proveTaskHead(t, f.pool, f.engine, f.issue.Key, id)
			}

			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			var evidence []record.Attestation
			seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
				evidence, err = records.Attestations(t.Context(), tx, f.issue.Key, 1)
				return err
			})
			t.Logf("ARM %s: a is %s at %+v; m is %s at %+v waiting %q; mergers %d",
				tc.name, tasks["a"].State, tasks["a"].Place, tasks["m"].State, tasks["m"].Place, tasks["m"].StepWait,
				len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m")))
			for _, a := range evidence {
				t.Logf("ARM EVIDENCE %s: task %q attester %q position %d source %q read %q verdict %q",
					tc.name, a.Task, a.Attester, a.Position, a.SourceHead, a.ReadHead, a.Verdict)
			}
			onTask(t, f.pool, f.engine, f.issue.Key, "m", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				stored, err := records.Plan(ctx, tx, f.issue.Key, 1)
				if err != nil {
					return err
				}
				s.plan = stored
				ready, err := f.engine.mergeAttested(ctx, tx, &s)
				if err != nil {
					return err
				}
				if ready != tc.wantRelease {
					t.Errorf("merge gate = %t, want %t (independent over a %t, over m %t)", ready, tc.wantRelease,
						independentPassStands(stored, "a", evidence), independentPassStands(stored, "m", evidence))
				}
				return nil
			})
		})
	}
}
