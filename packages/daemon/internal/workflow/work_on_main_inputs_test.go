package workflow

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// C reviews A alone and implements nothing. A passed at head-a, and the base of its branch holds
// head-a: A's work is already on main, so every input C's review step attests is on main, and the
// report of C's reviewer alone decides C's step (LEGION's ruling of 2026-12-20 18:41Z: for an
// attester the work is its inputs; INFRA-3570 spec v135, "A review round"). C's reviewer has not
// completed. The review App approves C's pull request for C's reviewer, its own review. The approval
// attests nothing and passes nothing (githubDecides false, read in settleReview as the workflow
// core's settle waits for the report): C keeps its state, its place, its wait and its passes, and
// no pass of A by C is recorded. C's reviewer's completion, its verdict pass, then moves C on. The
// control has no answer of the read of the base: A's work is not on main, GitHub decides C's step,
// and the approval records C's pass of A and moves C on.
//
// The fault it catches is githubDecides read on the attester's own work alone, which lets GitHub's
// approval pass a step whose every input is on main before its reviewer reported.
func TestAnApprovalOfAnAttesterWhoseInputsAreOnMainPassesNothingBeforeItsReport(t *testing.T) {
	t.Parallel()
	for _, onBase := range []bool{true, false} {
		name := "a's passed head on the base"
		if !onBase {
			name = "control: no answer of the read of the base"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			// The reviewer's own review names the head it read in its Legion footer, spelled as GitHub
			// spells one, so C's pull request and its joined head stand at headOne.
			pullC := f.pulls["c"]
			pullC.HeadSHA = headOne
			seedPR(t, f.pool, pullC)
			f.pulls["c"] = pullC
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				stored, err := records.Plan(t.Context(), tx, f.issue.Key, 1)
				if err != nil {
					return err
				}
				inputs, _ := stored.JoinInputs("c")
				return records.SetJoinedHeads(t.Context(), tx, f.issue.Key, 1, "c", headOne, inputs)
			})
			if onBase {
				seedPassedHeadOnBase(t, f, "a", "head-a")
			}
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleReviewer)
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			apply := applyFactsRaw(t, f.pool, f.engine)
			mustTake(t, "C's reviewer's own approval", apply("c-approval",
				joinWaitReviewersOwn(t, f.pool, f.engine, f.issue.Key, "c", pullC, 1, "approved", headOne)))
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			stayed := c.State == before.State && c.Place == before.Place && c.StepWait == before.StepWait && c.Counts.Pass == before.Counts.Pass
			passes := attestationsOf(t, f, "a", "c", "pass")
			if !onBase {
				if stayed || passes != 1 {
					t.Fatalf("with A's work not on main, after the approval C = state %s, place %+v, wait %q, and %d passes of A by C are recorded; "+
						"want C moved on and one pass of A: GitHub decides the step", c.State, c.Place, c.StepWait, passes)
				}
				return
			}
			if !stayed || passes != 0 {
				t.Fatalf("with every input on main, after the approval before the reviewer's completion C = state %s (was %s), place %+v (was %+v), "+
					"wait %q (was %q), pass %d (was %d), and %d passes of A by C are recorded; want C as it was and none: no review on GitHub "+
					"decides a step whose every input is on main", c.State, before.State, c.Place, before.Place, c.StepWait, before.StepWait,
					c.Counts.Pass, before.Counts.Pass, passes)
			}
			done := completedBy(t, f.issue.Key, claim.RoleReviewer, "rev-c", "c", "pass")
			done.Commit, done.HandoffRecord = headOne, "c-review"
			done.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer).Entry.Entry
			mustTake(t, "C's reviewer's report", apply("c-review", done))
			if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State == before.State && c.Place == before.Place && c.StepWait == before.StepWait {
				t.Fatalf("after its reviewer's report C = state %s, place %+v, wait %q; want it moved on: the report decides its step", c.State, c.Place, c.StepWait)
			}
		})
	}
}

// C reviews A and B and implements nothing. Each passed, at head-a and head-b, and the base of each
// one's branch holds its passed head: every input C's review step attests is on main. A maintainer
// requests changes on C's pull request, naming no task: the record holds no failure of either by C.
// No review on GitHub decides a step whose every input is on main (githubDecides false; LEGION's
// ruling of 2026-12-20 18:41Z): the request records nothing and returns nothing, and C's reviewer is
// told once, as the workflow core tells it (core/workflow's tellRequestOnMain), in the core's words
// (inputsRequestOnMainWords) naming every input the step attests, [a b], under the core's told record
// (attestation-failure-on-main, keyed issue:generation:task:entry:join attempt:pull:head): the verdict
// of its completion decides. It is not asked to name the failed inputs
// (clarifyAttestationFailure), the ask of a failure GitHub decides. A second request tells nothing
// more. The control has B's work off main: GitHub decides C's step, and the request, naming neither
// input of the two, asks C's reviewer to name them and tells nothing of main.
//
// The fault it catches is the request on a step whose every input is on main judged as GitHub's: it
// asks the reviewer to name inputs no return can take back, in words the core never sends, under a
// record of its own, so the core's tell at the reviewer's completion tells the reviewer a second time.
func TestARequestForChangesOfAnAttesterWhoseInputsAreOnMainIsToldOnceInTheCoresWords(t *testing.T) {
	t.Parallel()
	for _, bothOnBase := range []bool{true, false} {
		name := "a's and b's passed heads on the base"
		if !bothOnBase {
			name = "control: b's work off main"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a", "b"}, state: record.TaskRunning, place: stepPlace(1)})
			seedPassedHeadOnBase(t, f, "a", "head-a")
			if bothOnBase {
				seedPassedHeadOnBase(t, f, "b", "head-b")
			}
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)
			pr := f.pulls["c"]
			request := func(body string) intake.PullRequestReview {
				return intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested", CommitID: pr.HeadSHA, HeadSHA: pr.HeadSHA,
					Author: "maintainer", AuthorCanWrite: true, Body: body}
			}
			apply := applyFactsRaw(t, f.pool, f.engine)
			mustTake(t, "the request for changes", apply("request", request("C fails.")))
			told, asked := inputsOnMainTells(t, f)
			if !bothOnBase {
				if len(told) != 0 || asked != 1 {
					t.Fatalf("with B's work off main, C's reviewer was told %q of main and asked %d times to name the failed inputs; "+
						"want nothing of main and one ask: GitHub decides the step", told, asked)
				}
				return
			}
			if len(told) != 1 || asked != 0 {
				t.Fatalf("with every input on main, C's reviewer was told %q and asked %d times to name the failed inputs; want one tell in the core's "+
					"words and no ask", told, asked)
			}
			want := fmt.Sprintf("A review of task c's pull request at head %s requested changes in task c's step, and every task the request fails, [a b], "+
				"is already on main, so no return can take that work back. Nothing was sent back. Complete this step with your verdict: a pass records "+
				"nothing, and a fail records a defect of the issue for each task it fails, which the issue's next change carries; name the tasks it "+
				"fails where the step attests more than one.", pr.HeadSHA)
			if told[0] != want {
				t.Fatalf("C's reviewer was told %q, want the core's words %q", told[0], want)
			}
			prefix := fmt.Sprintf("%s:%d:c:", f.issue.Key, f.issue.Generation)
			if keys := processedKeys(t, f, "attestation-failure-on-main", prefix); len(keys) != 1 ||
				!strings.HasSuffix(keys[0], ":task c's pull request:"+pr.HeadSHA) || strings.Count(keys[0], ":") != 6 {
				t.Fatalf("the told records = %q, want one, the core's: %s<entry>:<join attempt>:task c's pull request:%s", keys, prefix, pr.HeadSHA)
			}
			after := tasksOf(t, f.pool, f.engine, f.issue.Key)
			for _, id := range []string{"a", "b"} {
				if got := after[id]; got.State != before[id].State || got.Place != before[id].Place || got.Counts.Pass != before[id].Counts.Pass {
					t.Fatalf("%s after the request = state %s, place %+v, pass %d; want it as it was: state %s, place %+v, pass %d",
						id, got.State, got.Place, got.Counts.Pass, before[id].State, before[id].Place, before[id].Counts.Pass)
				}
				if fails := failsOf(t, f, id, "c"); fails != 0 {
					t.Fatalf("the request recorded %d fails of %s by C, want none", fails, id)
				}
			}
			if c := after["c"]; c.State != before["c"].State || c.Place != before["c"].Place || c.StepWait != before["c"].StepWait {
				t.Fatalf("C after the request = state %s, place %+v, wait %q; want it as it was: state %s, place %+v, wait %q",
					c.State, c.Place, c.StepWait, before["c"].State, before["c"].Place, before["c"].StepWait)
			}
			mustTake(t, "a second request for changes", apply("request-2", request("C still fails.")))
			if again, _ := inputsOnMainTells(t, f); len(again) != 1 {
				t.Fatalf("after a second request C's reviewer was told %q, want once", again)
			}
		})
	}
}

// inputsOnMainTells is the bodies of the prompts to C's reviewer (agent rev-c) that say every task a
// request for changes fails is already on main (the core's inputsRequestOnMainWords), and the count
// of those that ask it to name the failed inputs (clarifyAttestationFailure).
func inputsOnMainTells(t *testing.T, f *attestationFixture) ([]string, int) {
	t.Helper()
	var told []string
	asked := 0
	for _, message := range attestationMessages(t, f.pool, f.issue.Key) {
		if message.Claim != agentClaim(t, f.issue.Key, "rev-c") {
			continue
		}
		if strings.Contains(message.Body, "is already on main, so no return can take that work back") {
			told = append(told, message.Body)
		}
		if strings.Contains(message.Body, "Complete the review with failed_tasks listing every failed input") {
			asked++
		}
	}
	return told, asked
}

// attestationsOf counts the attestations of task by attester whose verdict is verdict, on f's issue.
func attestationsOf(t *testing.T, f *attestationFixture, task, attester, verdict string) int {
	t.Helper()
	n := 0
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		evidence, err := f.engine.store.Attestations(t.Context(), tx, f.issue.Key, f.issue.Generation)
		for _, a := range evidence {
			if a.Task == task && a.Attester == attester && a.Verdict == verdict {
				n++
			}
		}
		return err
	})
	return n
}
