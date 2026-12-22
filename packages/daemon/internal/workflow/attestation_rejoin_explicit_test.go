package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func explicitReviewFixture(t *testing.T, state record.TaskState) *attestationFixture {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer", "reviewer", "tester"}, agents: []claim.Agent{"impl-c", "rev-c", "test-c"}, needs: []string{"a"}, attests: []string{"a"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, store, key := t.Context(), f.engine.store, f.issue.Key
		if err := store.SetPassedHead(ctx, tx, key, 1, "c", "head-c"); err != nil {
			return err
		}
		return store.MoveTask(ctx, tx, storedTaskID(t, tx, store, key, 1, "a"), stepPlace(1), state)
	})
	return f
}

func TestEngineRejoinsAllAttestersOfAChangedListedInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fail bool
	}{
		{name: "test failure followed by repair", fail: true},
		{name: "test read made stale before application"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := explicitReviewFixture(t, record.TaskPassed)
			key := f.issue.Key
			r := rejoinedReviewer{f: f, apply: applyFactsRaw(t, f.pool, f.engine)}
			review := func(id string, reviewID int64, head, inputHead string) {
				t.Helper()
				deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
				done := completedBy(t, key, claim.RoleReviewer, "rev-c", "c", "")
				done.Commit, done.HandoffRecord = head, id
				done.Entry = taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer).Entry.Entry
				task := tasksOf(t, f.pool, f.engine, key)["c"]
				done.AttestationRead = &intake.AttestationRead{Task: "c", Position: 2, Entry: done.Entry,
					Attempt: task.JoinAttempt, Head: head, Inputs: map[string]string{"a": inputHead, "c": task.PassedHead}}
				mustTake(t, "the review report", r.apply(id, done))
				mustTake(t, "the review approval", r.apply(id+"-approval", r.review(reviewID, head, "approved", "Looks good.")))
			}
			review("first-review", 1, "head-c", "head-a")
			deliverStart(t, f.pool, key, "c", claim.RoleTester)
			before := tasksOf(t, f.pool, f.engine, key)["c"]
			if tc.fail {
				mustTake(t, "the test finding only A failed", f.complete("c", claim.RoleTester, "test-c", "fail", "failed-a", "a"))
				assertTask(t, tasksOf(t, f.pool, f.engine, key), "a", record.TaskRunning, stepPlace(1))
				deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
				a := f.pulls["a"]
				mustTake(t, "the repaired A head", r.apply("a-push", intake.PullRequestSynchronized{
					Repo: a.Repo, Number: a.Number, Branch: a.Branch, Before: a.HeadSHA, HeadSHA: "head-a2"}))
				fix := completedBy(t, key, claim.RoleImplementer, "impl-a", "a", "")
				fix.Commit, fix.HandoffRecord = "head-a2", "a-fixed"
				fix.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RoleImplementer).Entry.Entry
				mustTake(t, "A's repair", r.apply("a-fixed", fix))
			} else {
				pass := completedBy(t, key, claim.RoleTester, "test-c", "c", "pass")
				pass.Entry = taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleTester).Entry.Entry
				pass.AttestationRead = &intake.AttestationRead{Task: "c", Position: 3, Entry: pass.Entry,
					Attempt: before.JoinAttempt, Head: pass.Commit, Inputs: map[string]string{"a": "head-a", "c": "head-c"}}
				// A's pass reached the store after this report read its inputs, but before the fact applied.
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					ctx, store := t.Context(), f.engine.store
					if err := store.SetPassedHead(ctx, tx, key, 1, "a", "head-a2"); err != nil {
						return err
					}
					return store.SetJoinedHeads(ctx, tx, key, 1, "a", "head-a2", nil)
				})
				result := r.apply("stale-test", pass)
				if result.Refusal == nil || result.Refusal.Code != "ATTESTATION_STALE_READ" || !result.Unspent {
					t.Fatalf("the stale report was not refused unspent: %+v, refusal %+v", result, result.Refusal)
				}
			}
			after := tasksOf(t, f.pool, f.engine, key)["c"]
			if after.State != record.TaskRunning || after.Place != stepPlace(2) || after.StepWait != record.StepWaitJoin ||
				after.JoinAttempt != before.JoinAttempt+1 || after.PassedHead != before.PassedHead {
				t.Fatalf("C's rejoin should rerun the review without returning its implementation: %+v", after)
			}
			pr := f.pulls["c"]
			mustTake(t, "the push of C's rejoin", r.apply("c-rejoin-push", intake.PullRequestSynchronized{
				Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, Before: pr.HeadSHA, HeadSHA: "head-c2"}))
			mustTake(t, "C's new mergeability", r.apply("c-rejoin-mergeability", intake.PullRequestMergeability{
				Repo: pr.Repo, Number: pr.Number, HeadSHA: "head-c2", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}))
			joinEnds(t, f.pool, f.engine, key, "c")
			review("review-of-rejoin", 2, "head-c2", "head-a2")
			deliverStart(t, f.pool, key, "c", claim.RoleTester)
			pass := completedBy(t, key, claim.RoleTester, "test-c", "c", "pass")
			pass.Commit, pass.HandoffRecord = "head-c2", "test-of-rejoin"
			pass.Entry = taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleTester).Entry.Entry
			task := tasksOf(t, f.pool, f.engine, key)["c"]
			pass.AttestationRead = &intake.AttestationRead{Task: "c", Position: 3, Entry: pass.Entry,
				Attempt: task.JoinAttempt, Head: pass.Commit, Inputs: map[string]string{"a": "head-a2", "c": task.PassedHead}}
			mustTake(t, "the test of the rejoined head", r.apply("test-of-rejoin", pass))
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				evidence, err := f.engine.store.Attestations(t.Context(), tx, key, 1)
				if err != nil {
					return err
				}
				for _, position := range []int{2, 3} {
					if a, ok := evidenceOf(evidence, "a", "c", position); !ok || a.SourceHead != "head-a2" || a.Verdict != "pass" {
						t.Errorf("C's step %d did not pass A at head-a2: %+v", position, a)
					}
				}
				return nil
			})
		})
	}
}

func TestEngineReviewReturnsAFailedDoneListedInputNotOnMain(t *testing.T) {
	t.Parallel()
	f := explicitReviewFixture(t, record.TaskDone)
	key := f.issue.Key
	r := rejoinedReviewer{f: f, apply: applyFactsRaw(t, f.pool, f.engine)}
	deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
	mustTake(t, "the review report naming the failed input", f.complete("c", claim.RoleReviewer, "rev-c", "", "failed-review", "a"))
	mustTake(t, "the maintainer's rejection", r.apply("rejected-review", r.review(1, "head-c", "changes_requested", "A fails.")))
	current := tasksOf(t, f.pool, f.engine, key)
	assertTask(t, current, "a", record.TaskRunning, stepPlace(1))
	assertWaits(t, current, "c", stepPlace(2), record.StepWaitAttestation)
	if a := current["a"]; a.Counts.Pass != 1 || len(startsOfTask(t, f.pool, key, claim.RoleImplementer, "a")) != 1 {
		t.Fatalf("the failure did not return the done input exactly once: %+v", a)
	}
}
