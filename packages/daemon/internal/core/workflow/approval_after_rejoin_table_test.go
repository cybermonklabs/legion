package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// The rejoin enters its step, so it clears the step's round as an entry does, but for the completion's
// time and verdict, which only the settle's rejoin of a waiting task reads.
//
// beforeRejoin sets up a task a that implements and passed again at a1 after the review returned it;
// c reviews a and implements nothing, and waits for its attestation at its reviewer's place, its join of a
// current at a1; its reviewer's row is completed at c1 (record c-review) and holds the maintainer's request
// for changes at c1, with which the review returned a. linked adds a linked pull request whose decision the
// maintainer requested changes on.
func beforeRejoin(linked bool) State {
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true, Type: TypeImplementation}
	review := LineStep{Phase: Reviewing, Role: Reviewer, Claim: "v", Attests: true, Type: TypeReview}
	s := State{
		Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect", Attests: true, MovedAt: 100,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "c1", Repo: "o/r", Number: 12, Task: "c", MergeState: MergeStateClean},
		Tasks: []Task{
			{ID: "a", Line: []LineStep{impl}, At: 1, State: TaskPassed, Pass: 1, PassedHead: "a1", JoinedHead: "a1",
				JoinedInputs: []Input{{Key: "head:a", Head: "a1"}}, PullState: PullRequestOpen, PullHead: "a1"},
			{ID: "c", Line: []LineStep{review}, At: 1, State: TaskRunning, Needs: []string{"a"}, Wait: WaitAttestation,
				JoinedHead: "c1", JoinedInputs: []Input{{Key: "a", Head: "a1"}}, JoinAttempt: 1, PullState: PullRequestOpen, PullHead: "c1"},
		},
		Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 2, Given: true},
			{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Entry: 1, Given: true}},
		Rows: []Row{{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Commit: "c1", Summary: "review", Record: "c-review",
			Version: 1, Report: `{"review":1}`, Session: "s-rev", Completed: 50,
			Decision: ReviewDecision{State: DecisionChangesRequested, Head: "c1", Body: "fix a", Person: true}}},
		Evidence: []Attestation{{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1, SourceHead: "a1",
			ReadHead: "c1", Verdict: VerdictFail, Report: "c-review"}},
	}
	if linked {
		s.Linked = []PullRequest{{State: PullRequestOpen, Head: "l1", Repo: "o/l", Number: 3,
			Decision: ReviewDecision{State: DecisionChangesRequested, Head: "l1", Person: true}}}
	}
	return s
}

// rejoined is the settle of beforeRejoin: c's work stands and requested changes, so it is joined again.
func rejoined(t *testing.T, linked bool) State {
	t.Helper()
	s, effects := Step(beforeRejoin(linked), NewSettle(200))
	if c := s.Tasks[1]; c.Wait != "" || c.JoinAttempt != 2 || c.Pass != 1 || len(effects) == 0 || effects[len(effects)-1].Kind != EffectStartCarriedTask {
		t.Fatalf("setup: the settle left c = %+v with %v; want it joined again at attempt 2", c, kindsOf(effects))
	}
	return s
}

func kindsOf(effects []Effect) []EffectKind {
	var kinds []EffectKind
	for _, e := range effects {
		kinds = append(kinds, e.Kind)
	}
	return kinds
}

// TestTheRejoinClearsItsStepsRound: the row of c's reviewer as the rejoin leaves it holds its claim and, of its
// report, only the completion's time and verdict; no decision; and a reviewer's rejoin drops each linked pull
// request's decision, as a reviewer's start does.
func TestTheRejoinClearsItsStepsRound(t *testing.T) {
	t.Parallel()
	s := rejoined(t, true)
	want := Row{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Completed: 50}
	if row, _ := rowOf(s.Rows, "c", 1, Reviewer); !reflect.DeepEqual(row, want) {
		t.Errorf("c's reviewer's row after the rejoin = %+v, want %+v", row, want)
	}
	if d := s.Linked[0].Decision; !reflect.DeepEqual(d, ReviewDecision{}) {
		t.Errorf("the linked pull request's decision after the rejoin = %+v, want none", d)
	}
}

// The settle reads a kept completion on a reviewer's row alone: a tester's row with a completion and no
// Commit or Record is no kept completion. Task m waits at its merge gate with such a tester row.
// The settle asks for a read of m's head and leaves it waiting rather than rejoining it.
func TestAnUnreportedTesterRowIsNotRejoined(t *testing.T) {
	t.Parallel()
	test := LineStep{Phase: Testing, Role: Tester, Claim: "t"}
	merge := LineStep{Phase: Merging, Role: Merger, Claim: "m"}
	s := State{Attests: true, Generation: 3, RunningAgentsKnown: true,
		Tasks: []Task{{ID: "m", Line: []LineStep{test, merge}, At: 1, State: TaskRunning, Wait: WaitAttestation}},
		Rows:  []Row{{Task: "m", Place: 1, Role: Tester, Completed: 5, Verdict: VerdictPass}},
		Runs:  []Run{{Task: "m", Place: 1, Role: Tester, Claim: "t", Entry: 1, Given: true, Phase: Testing}}}
	out, effects := Step(s, NewSettle(300))
	if m := out.Tasks[0]; m.JoinAttempt != 0 || slices.Contains(kindsOf(effects), EffectStartCarriedTask) {
		t.Errorf("the settle of m left it wait %q, attempt %d (%v); want it not joined again: a tester's row is no kept completion",
			m.Wait, m.JoinAttempt, kindsOf(effects))
	}
}

// A request for changes after the rejoin returns a and puts c in its attestation wait.
// A later approval of c1 waits on the new reviewer's report. When a passes again, the
// settle starts c with fresh input pins but no proved head. The approval decides the round
// only when the new report proves it read those inputs at c1. A report at c2 still needs
// a decision at c2; a second request for changes is cleared as the reviewer starts again.
func TestAPersonsApprovalAfterTheRejoinWaitsForTheReviewersReport(t *testing.T) {
	t.Parallel()
	approval := ReviewDecision{State: DecisionApproved, Head: "c1", Body: "ok", Person: true}
	for _, tc := range []struct {
		name     string
		decision ReviewDecision
		held     ReviewDecision
		moved    bool
	}{
		{name: "a person's approval on the report before the rejoin", decision: approval, held: approval},
		{name: "control: c's pull request moves, and the held approval of c1 decides nothing", decision: approval,
			held: approval, moved: true},
		{name: "control: (2a), a request for changes after the rejoin joins c again",
			decision: ReviewDecision{State: DecisionChangesRequested, Head: "c1", Body: "again", Person: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := rejoined(t, false)
			s.Tasks[0].State, s.Tasks[0].Pass = TaskRunning, 2
			s.Tasks[1].Wait = WaitAttestation
			row, _ := rowOf(s.Rows, "c", 1, Reviewer)
			row.Decision = tc.decision
			s.Rows = putRow(s.Rows, row)
			s.Evidence = putAttestation(s.Evidence, Attestation{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 2,
				SourceHead: "a1", ReadHead: "c1", Verdict: VerdictFail})
			s.Tasks[0].State = TaskPassed
			out, effects := Step(s, NewSettle(300))
			c := out.Tasks[1]
			end, _ := rowOf(out.Rows, "c", 1, Reviewer)
			t.Logf("after a passed again: effects %v; a = %+v; c = state %s, place %d, wait %q, pass %d, join attempt %d, joined head %q, joined inputs %v; c's reviewer's row: commit %q, record %q, completed %d, verdict %q, decision %+v; owed %v; held starts %v",
				kindsOf(effects), out.Tasks[0], c.State, c.At, c.Wait, c.Pass, c.JoinAttempt, c.JoinedHead, c.JoinedInputs, end.Commit,
				end.Record, end.Completed, end.Verdict, end.Decision, out.Owed, out.AgentWaiters)
			if c.Wait != "" || c.JoinAttempt != 3 || c.State != TaskRunning || c.At != 1 ||
				len(effects) == 0 || effects[len(effects)-1].Kind != EffectStartCarriedTask {
				t.Fatalf("after a passed again, c = %+v (%v); want it joined again at attempt 3", c, kindsOf(effects))
			}
			want := Row{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Completed: 50, Decision: tc.held}
			if !reflect.DeepEqual(end, want) {
				t.Errorf("c's reviewer's row after the rejoin = %+v, want %+v", end, want)
			}
			if tc.held.State == "" {
				return
			}
			// The reviewer starts at entry 2. Changing the pull request does not prove
			// ancestry at its new head; the completion must bring that proof.
			head := "c1"
			if tc.moved {
				head = "c2"
				out.PullRequest.Head, out.Tasks[1].PullHead = head, head
			}
			out.Runs = putRun(out.Runs, Run{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Entry: 2, MovedBack: true, Given: true})
			report := Report{Key: "c-review-2", Claim: "v", Role: Reviewer, Task: "c", Generation: 3, Serving: 3, Entry: 2,
				Commit: head, Summary: "review", Body: `{"review":2}`, Record: "c-review-2", Version: 2, Session: "s-rev"}
			refused := func(r Report, code string) {
				t.Helper()
				next, effects := Step(out, NewReport(400, r))
				if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != code || !slices.Equal(next.Applied, out.Applied) {
					t.Fatalf("report with missing or stale proof: effects %+v, applied %v; want unspent %s", effects, next.Applied, code)
				}
			}
			refused(report, "ATTESTATION_OLD_HEAD")
			report.Read = AttestationRead{Task: "c", Position: 1, Entry: 2, Attempt: 2, Head: head,
				Inputs: []Input{{Key: "a", Head: "a1"}}}
			refused(report, "ATTESTATION_STALE_READ")
			report.Read.Attempt = 3
			passed, effects := Step(out, NewReport(400, report))
			c = passed.Tasks[1]
			end, _ = rowOf(passed.Rows, "c", 1, Reviewer)
			t.Logf("after c's reviewer's report at %s: effects %v; c = state %s, place %d, wait %q, passed head %q; c's reviewer's row: commit %q, decision %+v",
				head, kindsOf(effects), c.State, c.At, c.Wait, c.PassedHead, end.Commit, end.Decision)
			if end.Commit != head || end.Record != report.Record || c.JoinedHead != head {
				t.Fatalf("the review at %s was not recorded with its proved head: row %+v, task %+v, effects %v", head, end, c, kindsOf(effects))
			}
			if tc.moved {
				if c.State != TaskRunning || c.At != 1 || c.Wait != "" {
					t.Errorf("after c's reviewer's report at the moved head c2, c = state %s, place %d, wait %q (%v); want it running at its reviewer: the held approval of c1 approves nothing at c2",
						c.State, c.At, c.Wait, kindsOf(effects))
				}
				return
			}
			if c.State != TaskPassed || c.PassedHead != "c1" {
				t.Errorf("after c's reviewer's report on the new join, c = state %s, place %d, wait %q, passed head %q (%v); want it passed at c1 on the held approval",
					c.State, c.At, c.Wait, c.PassedHead, kindsOf(effects))
			}
		})
	}
}

// The reviewer completes at c1 with proof for its new run. With no current decision, the
// request for changes from the earlier attempt must not send a back. The reviewer's own
// approval at c1 before the same completion passes c.
func TestTheRejoinedReviewersReportIsNotRejectedByTheDecisionBeforeTheRejoin(t *testing.T) {
	t.Parallel()
	report := Report{Key: "c-review-2", Claim: "v", Role: Reviewer, Task: "c", Generation: 3, Serving: 3, Entry: 2,
		Commit: "c1", Summary: "review", Body: `{"review":2}`, Record: "c-review-2", Version: 2, Session: "s-rev"}
	for _, tc := range []struct {
		name   string
		own    bool
		passes bool
	}{
		{name: "the reviewer's completion with no new decision"},
		{name: "control: the reviewer's own approval, then its completion", own: true, passes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := rejoined(t, false)
			report := report
			report.Read = AttestationRead{Task: "c", Position: 1, Entry: 2, Attempt: 2, Head: "c1",
				Inputs: []Input{{Key: "a", Head: "a1"}}}
			s.Runs = putRun(s.Runs, Run{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Entry: 2, MovedBack: true, Given: true})
			if tc.own {
				row, _ := rowOf(s.Rows, "c", 1, Reviewer)
				row.Decision = ReviewDecision{State: DecisionApproved, Head: "c1", Body: "lgtm"}
				s.Rows = putRow(s.Rows, row)
			}
			out, effects := Step(s, NewReport(300, report))
			a, c := out.Tasks[0], out.Tasks[1]
			row, _ := rowOf(out.Rows, "c", 1, Reviewer)
			evidence, ok := evidenceOf(out.Evidence, "a", "c", 1)
			if row.Commit != "c1" || row.Record != report.Record || !ok || evidence.Entry != 2 || evidence.Attempt != 2 ||
				evidence.SourceHead != "a1" || evidence.ReadHead != "c1" {
				t.Fatalf("the current review was not recorded with its ancestry proof: row %+v, evidence %+v, effects %v", row, evidence, kindsOf(effects))
			}
			if a.State != TaskPassed || a.Pass != 1 {
				t.Errorf("after c's reviewer's report on the new join, a = state %s, pass %d (%v); want it passed at pass 1: the request for changes before the rejoin rejected the new round",
					a.State, a.Pass, kindsOf(effects))
			}
			if tc.passes {
				if c.State != TaskPassed || c.PassedHead != "c1" || evidence.Verdict != VerdictPass {
					t.Errorf("after the reviewer's own approval and report, c = %s at head %q with evidence %+v; want a pass at c1", c.State, c.PassedHead, evidence)
				}
				return
			}
			if c.State != TaskRunning || c.At != 1 || c.Wait != "" || evidence.Verdict != VerdictRead {
				t.Errorf("after c's report with no new decision, c = %s at step %d waiting for %q with evidence %+v; want it still reviewing with only a read recorded",
					c.State, c.At, c.Wait, evidence)
			}
		})
	}
}
