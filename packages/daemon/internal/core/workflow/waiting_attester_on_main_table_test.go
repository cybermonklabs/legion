package workflow

import (
	"slices"
	"strings"
	"testing"
)

// LEGION's decision of 2026-12-19 02:28:59Z (INFRA-3570): the rule of 2026-12-18 20:16Z covers the
// settle's waiting branch. An attester (a task that implements nothing) that waits for its
// attestation, whose row failed or whose join is no longer current, is joined again whether or not
// its own work is on main, as main's engine joins it (6ad3bb3e workflow/attestation.go:719): it
// keeps its id, its pull request, its on-main facts and its passed head, and sends none of its
// merged work back. Each case runs with m's own pull request merged and again open, the control,
// and both answer the same rejoin. A task that implements is no case of the clause: the last case
// is today's answer for one, with and without the rule.

// wrWaiting: a passed again at a2. m tests a and never passed (its passed head ""); it waits for
// its attestation at place 1, where its tester's row completed with verdict, and its join holds a
// at joinedA. m's own pull request is in state pull.
func wrWaiting(pull, verdict, joinedA string) State {
	s := msBase()
	s.PullRequest = msOwnPull(pull, "m", "m1")
	s.Tasks = []Task{
		{ID: "a", Line: []LineStep{msImplStep("i")}, At: 1, State: TaskPassed, Pass: 1, PassedHead: "a2", JoinedHead: "a2",
			JoinedInputs: []Input{{Key: "head:a", Head: "a2"}}, PullState: PullRequestOpen, PullHead: "a2"},
		{ID: "m", Line: []LineStep{msTestStep}, At: 1, State: TaskRunning, Wait: WaitAttestation, Needs: []string{"a"},
			JoinedHead: "m1", JoinedInputs: []Input{{Key: "a", Head: joinedA}}, JoinAttempt: 1, PullState: pull, PullHead: "m1"}}
	s.Runs = []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 2, Given: true},
		{Task: "m", Place: 1, Role: Tester, Claim: "t", Entry: 1, Given: true}}
	s.Rows = []Row{{Task: "m", Place: 1, Role: Tester, Claim: "t", Commit: "m1", Verdict: verdict, Completed: 250}}
	if verdict == VerdictFail {
		s.Evidence = []Attestation{{Task: "a", Attester: "m", Position: 1, Entry: 1, Attempt: 1, SourceHead: "a1", ReadHead: "m1",
			Verdict: VerdictFail}}
	}
	return s
}

// wrImplementer: x implements, needs a, and waits for its attestation at its implementation, its
// row completed at x1; its join holds a at a1 while a passed again at a2, and its own pull request
// merged.
func wrImplementer() State {
	s := wrWaiting(PullRequestMerged, VerdictPass, "a1")
	s.PullRequest = msOwnPull(PullRequestMerged, "x", "x1")
	s.Tasks[1] = Task{ID: "x", Line: []LineStep{msImplStep("ix")}, At: 1, State: TaskRunning, Wait: WaitAttestation, Needs: []string{"a"},
		JoinedHead: "x0", JoinedInputs: []Input{{Key: "a", Head: "a1"}}, JoinAttempt: 1, PullState: PullRequestMerged, PullHead: "x1"}
	s.Runs[1] = Run{Task: "x", Place: 1, Role: Implementer, Claim: "ix", Entry: 1, Given: true}
	s.Rows = []Row{{Task: "x", Place: 1, Role: Implementer, Claim: "ix", Commit: "x1", Completed: 250}}
	return s
}

// wrDump is mergedStandsDump less the ancestry read of a's head that the settle's finish asks, or
// not, by what the tree's State holds of a's last read (readStands; ownHeadCovered at 1f57adef): a
// is no case of the clause, and its read is the same whatever the settle does with m.
func wrDump(s State, effects []Effect) []string {
	return mergedStandsDump(s, slices.DeleteFunc(slices.Clone(effects), func(e Effect) bool {
		return e.Kind == EffectReadInputs && e.Inputs.Task == "a"
	}))
}

func TestWaitingAttesterOnMainTable(t *testing.T) {
	t.Parallel()
	const aPassed = "task a: at=1 state=passed wait= pass=1 pull=open joinAttempt=0"
	for _, c := range []struct {
		name             string
		verdict, joinedA string
	}{
		// m's tester failed a; a passed again at the head m's join holds, so only the failed row
		// joins m again.
		{name: "a_failed_row", verdict: VerdictFail, joinedA: "a2"},
		// m's tester passed a at a1; a passed again at a2, so only the stale join joins m again.
		{name: "a_stale_join", verdict: VerdictPass, joinedA: "a1"},
		// Both, as the engine's facts reach it: m failed a, and a passed again at a new head.
		{name: "a_failed_row_and_a_stale_join", verdict: VerdictFail, joinedA: "a1"},
	} {
		for _, pull := range []string{PullRequestMerged, PullRequestOpen} {
			t.Run(c.name+"_own_pull_request_"+pull, func(t *testing.T) {
				t.Parallel()
				start := wrWaiting(pull, c.verdict, c.joinedA)
				got, effects := Step(start, NewSettle(300))
				was, m := start.Tasks[1], got.Tasks[1]
				if m.State != TaskRunning || m.At != firstAttesting(was) || m.Wait != WaitJoin || m.Pass != was.Pass+1 ||
					m.JoinAttempt != was.JoinAttempt+1 || m.PassedHead != was.PassedHead || m.PullState != pull {
					t.Errorf("m, its own pull request %s, after the settle: state %s, at %d, wait %q, pass %d (was %d), join attempt %d (was %d), "+
						"passed head %q (was %q), pull %s; want it joined again: running at its first attesting place %d, waiting for its join "+
						"at the next attempt, one pass counted, its passed head unchanged, its pull request %s still",
						pull, m.State, m.At, m.Wait, m.Pass, was.Pass, m.JoinAttempt, was.JoinAttempt, m.PassedHead, was.PassedHead,
						m.PullState, firstAttesting(was), pull)
				}
				want := []string{aPassed, "task m: at=1 state=running wait=join pass=1 pull=" + pull + " joinAttempt=2"}
				if c.verdict == VerdictFail {
					want = append(want, "evidence a<-m fail")
				}
				want = append(want, "effect join task=m attempt=2")
				if dump := wrDump(got, effects); !slices.Equal(dump, want) {
					t.Errorf("the settle answered\n  %s\nwant\n  %s", strings.Join(dump, "\n  "), strings.Join(want, "\n  "))
				}
			})
		}
	}
	// x implements: the clause never takes it, so it moves on past its implementation (passed past
	// its last place), as today; the rule changes nothing of it. a, which no task attests here, is left
	// out: whether the finish makes it done turns on what the tree reads of a's last read, not on x.
	t.Run("an_implementer_on_main_is_no_case_of_the_clause", func(t *testing.T) {
		t.Parallel()
		got, effects := Step(wrImplementer(), NewSettle(300))
		want := []string{"task x: at=1 state=passed wait= pass=0 pull=merged joinAttempt=1",
			"effect notice", "effect end_step task=x result=passed returnedTo=0"}
		dump := slices.DeleteFunc(wrDump(got, effects), func(line string) bool { return strings.HasPrefix(line, "task a:") })
		if !slices.Equal(dump, want) {
			t.Errorf("the settle answered\n  %s\nwant\n  %s", strings.Join(dump, "\n  "), strings.Join(want, "\n  "))
		}
	})
}
