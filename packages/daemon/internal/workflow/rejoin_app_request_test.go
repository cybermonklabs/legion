package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheReviewAppsRequestOfTheEntryBeforeARejoinDecidesNothingInTheNewRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		reportsFirst bool
	}{
		{"the reviewer's late report rejoins C", false},
		{"control: the reviewer reported before A passed again", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"c"}, state: record.TaskWaiting})
			key, pr := f.issue.Key, f.pulls["c"]
			pr.HeadSHA = headOne
			seedPR(t, f.pool, pr)
			f.pulls["c"] = pr
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				stored, err := records.Plan(t.Context(), tx, key, 1)
				if err != nil {
					return err
				}
				inputs, _ := stored.JoinInputs("c")
				return records.SetJoinedHeads(t.Context(), tx, key, 1, "c", headOne, inputs)
			})
			r := rejoinedReviewer{f: f, apply: applyFactsRaw(t, f.pool, f.engine)}
			run := taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer)
			request := r.review(1, pr.HeadSHA, "changes_requested", "A fails.")
			replayAuthorityPostApp(t, f.pool, key, &request, run.Claim, run.Entry.Entry, pr.HeadSHA)
			f.engine.cfg.Clock = func() time.Time { return request.SubmittedAt }
			mustTake(t, "the reviewer's App request", r.apply("app-request", request))
			returned := tasksOf(t, f.pool, f.engine, key)
			if returned["a"].State != record.TaskRunning || returned["c"].StepWait != record.StepWaitAttestation {
				t.Fatalf("setup: after the App's request A = %+v, C = %+v; want A back at its implementation and C waiting for its attestation",
					returned["a"], returned["c"])
			}
			report := completedBy(t, key, claim.RoleReviewer, "rev-c", "c", "")
			report.Commit, report.HandoffRecord = pr.HeadSHA, "c-review"
			report.Entry = run.Entry.Entry
			if tc.reportsFirst {
				mustTake(t, "C's reviewer's report", r.apply("c-review", report))
			}
			deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
			done := completedBy(t, key, claim.RoleImplementer, "impl-a", "a", "")
			done.Commit, done.HandoffRecord = "head-a", "a-again"
			done.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RoleImplementer).Entry.Entry
			f.engine.cfg.Clock = func() time.Time { return rejoinedFixtureStart }
			mustTake(t, "A's implementation again", r.apply("a-again", done))
			if !tc.reportsFirst {
				mustTake(t, "C's reviewer's late report", r.apply("c-review", report))
			}
			rejoined := tasksOf(t, f.pool, f.engine, key)
			if c := rejoined["c"]; c.State != record.TaskRunning || c.StepWait != record.StepWaitNone || c.Counts.Pass != 1 ||
				c.JoinAttempt <= returned["c"].JoinAttempt {
				t.Fatalf("setup: after A passed again and C's reviewer reported, C = %+v; want a direct rejoin", c)
			}
			t.Logf("the App's request was of reviewer entry %d; the reviewer now stands at entry %d",
				run.Entry.Entry, taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer).Entry.Entry)
			if got := decisionWords(reviewerRowOf(t, f.pool, key, "c").Decision); got != "none" {
				t.Errorf("after the rejoin C's reviewer holds %s; want none: the App's request is of the entry before the rejoin", got)
			}
			settleOnce(t, f.pool, f.engine, key)
			after := tasksOf(t, f.pool, f.engine, key)
			if a := after["a"]; a.State != record.TaskPassed || a.Counts.Pass != rejoined["a"].Counts.Pass {
				t.Errorf("A after a settle of C's new round = state %s, pass %d (was %d); want it passed: the earlier entry's request returned it already",
					a.State, a.Counts.Pass, rejoined["a"].Counts.Pass)
			}
			if c := after["c"]; c.State != record.TaskRunning || c.StepWait != record.StepWaitNone {
				t.Errorf("C after a settle of its new round = state %s, wait %q; want it reviewing with no wait", c.State, c.StepWait)
			}
		})
	}
}
