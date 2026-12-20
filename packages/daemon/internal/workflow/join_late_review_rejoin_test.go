package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// An attester whose input returns and passes again joins again at its own place, and then starts
// its steps again on the input's new head (R25: "When the step before them passed, Legion starts
// each of them at that head"), whether or not a step's report of the earlier round comes late.
// Task c attests and needs a, which passed; c's steps took their starts. A request for changes on
// c's pull request at c's joined head returns a (with c's tester and reviewer joined, once the
// tester has reported too). a passes again at fixed-a. Then c's reviewer reports late, at c's
// joined head and the entry of the run it took (the control sends no late report). After the answer
// to the read of a's new head, the end of any join and a settle, a start of c's step is queued, and
// no apply errors.
//
// The fault it guards against is the one production's engine has (legion-v30.25.4, release gate 3):
// the rejoin moves c to the place it already stands at, which keeps the join's old reports
// (join_reported), so the join's end starts no step it already reported, and c runs with no wait,
// no run and no start, with or without the late report.
func TestAnAttesterJoinedAgainAtItsPlaceStartsItsStepsAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		steps  []string
		agents []claim.Agent
		report bool
	}{
		{name: "the reviewer alone", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, report: true},
		{name: "tester and reviewer joined", steps: []string{"tester", "+reviewer"}, agents: []claim.Agent{"test-c", "rev-c"}, report: true},
		{name: "tester and reviewer joined, no late report", steps: []string{"tester", "+reviewer"}, agents: []claim.Agent{"test-c", "rev-c"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: tc.steps, agents: tc.agents, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			key := f.issue.Key
			joined := len(tc.steps) > 1
			for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
				if len(startsOfTask(t, f.pool, key, role, "c")) == 1 {
					deliverStart(t, f.pool, key, "c", role)
				}
			}
			first := taskRoleRun(t, f.pool, f.engine, key, "c", claim.RoleReviewer)
			if first.Entry.Entry == 0 {
				t.Fatalf("premise: c's reviewer stands on no entry: %+v", first)
			}
			apply := applyFactsRaw(t, f.pool, f.engine)
			pr := f.pulls["c"]
			apply("rejection", intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested",
				CommitID: "head-c", HeadSHA: "head-c", Author: "maintainer", AuthorCanWrite: true, Body: "A is wrong."})
			tasks := tasksOf(t, f.pool, f.engine, key)
			if joined && tasks["a"].Counts.Pass == 0 {
				tested := f.complete("c", claim.RoleTester, "test-c", "pass", "test-report")
				t.Logf("the tester's pass: refusal %+v", tested.Refusal)
				tasks = tasksOf(t, f.pool, f.engine, key)
			}
			if tasks["a"].Counts.Pass != 1 {
				t.Fatalf("premise: the request for changes did not return a once: a %+v, c %+v", tasks["a"], tasks["c"])
			}

			deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
			fixed := completedBy(t, key, claim.RoleImplementer, "impl-a", "a", "")
			fixed.Commit, fixed.HandoffRecord = "fixed-a", "a-repaired"
			fixed.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RoleImplementer).Entry.Entry
			aPull := f.pulls["a"]
			aPull.HeadSHA = fixed.Commit
			seedPR(t, f.pool, aPull)
			mustTake(t, "a's repaired implementation", apply("a-repaired", fixed))

			if tc.report {
				late := completedBy(t, key, claim.RoleReviewer, "rev-c", "c", "")
				late.Commit, late.HandoffRecord, late.Entry = "head-c", "review-report", first.Entry.Entry
				result := apply("late-review", late)
				t.Logf("the late report: refusal %+v unspent %t duplicate %t", result.Refusal, result.Unspent, result.Duplicate)
			}
			owed := func(when string) bool {
				t.Helper()
				c := tasksOf(t, f.pool, f.engine, key)["c"]
				reviewer, tester := len(startsOfTask(t, f.pool, key, claim.RoleReviewer, "c")), len(startsOfTask(t, f.pool, key, claim.RoleTester, "c"))
				t.Logf("%s: c %s at %+v wait %q attempt %d join reported %v; queued starts of c's reviewer %d, tester %d",
					when, c.State, c.Place, c.StepWait, c.JoinAttempt, c.JoinReported, reviewer, tester)
				return reviewer+tester > 0
			}
			if read, queued := f.queuedRead("a"); queued {
				answer := tasksOf(t, f.pool, f.engine, key)["a"]
				result := apply("read-a", intake.TaskJoined{Issue: key, Generation: read.Generation, Task: "a", Branch: answer.BranchOf(key),
					Needs: answer.Needs, Attempt: read.Attempt, Head: "fixed-a", Inputs: map[string]string{"head:a": "fixed-a"},
					SourceHeads: map[string]string{}, ReadAttestations: true, AttestationPosition: read.AttestationPosition,
					AttestationEntry: read.AttestationEntry})
				t.Logf("the answer to the read of a's head: refusal %+v", result.Refusal)
			}
			joinsEndAll(t, f.pool, f.engine)
			if owed("after the read of a's head and the end of any join") {
				return
			}
			applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
				return f.engine.coreEvents.Settle(ctx, tx, key, "settle:"+key+":after-the-rejoin")
			})
			joinsEndAll(t, f.pool, f.engine)
			if !owed("after a settle and the end of any join") {
				t.Fatalf("c's step is owed nothing after a passed again and c joined again: c is %+v", tasksOf(t, f.pool, f.engine, key)["c"])
			}
		})
	}
}
