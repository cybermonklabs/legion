package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// Previous completion data can trigger a rejoin but cannot decide the replacement run.
func beforeRejoin(linked bool) State {
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true, Type: TypeImplementation}
	review := LineStep{Phase: Reviewing, Role: Reviewer, Claim: "v", Attests: true, Type: TypeReview}
	s := State{
		Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect", Attests: true, MovedAt: 100,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "c1", Repo: "o/r", Number: 12, Task: "c", MergeState: MergeStateClean},
		Tasks: []Task{
			{ID: "a", Line: []LineStep{impl}, At: 1, State: TaskPassed, Pass: 1, PassedHead: "a1", JoinedHead: "a1",
				JoinedInputs: []Input{{Key: "head:a", Head: "a1"}}, PullState: PullRequestOpen, PullHead: "a1"},
			{ID: "c", Line: []LineStep{review}, At: 1, State: TaskRunning, Needs: []string{"a"}, AttestationTargets: []string{"a"}, Wait: WaitAttestation,
				JoinedHead: "c1", JoinedInputs: []Input{{Key: "a", Head: "a1"}}, JoinAttempt: 1, PullState: PullRequestOpen, PullHead: "c1"},
		},
		Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 2, Given: true},
			{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Entry: 1, Given: true}},
		Rows: []Row{{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Commit: "c1", Summary: "review", Record: "c-review",
			Version: 1, Report: `{"review":1}`, Session: "s-rev", Completed: 50, Verdict: VerdictFail,
			Decision: ReviewDecision{State: DecisionChangesRequested, Head: "c1", Body: `{"review":1}`, Entry: 1}}},
		Evidence: []Attestation{{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1, SourceHead: "a1",
			ReadHead: "c1", Verdict: VerdictFail, Report: "c-review"}},
	}
	if linked {
		s.Linked = []PullRequest{{State: PullRequestOpen, Head: "l1", Repo: "o/l", Number: 3,
			Decision: ReviewDecision{State: DecisionChangesRequested, Head: "l1", Person: true}}}
	}
	return s
}

func rejoined(t *testing.T, linked bool) State {
	t.Helper()
	s, effects := Step(beforeRejoin(linked), NewSettle(200))
	if c := s.Tasks[1]; c.Wait != WaitJoin || c.JoinAttempt != 2 || c.Pass != 1 || len(effects) == 0 || effects[len(effects)-1].Kind != EffectJoin {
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

func TestTheRejoinClearsItsStepsRound(t *testing.T) {
	t.Parallel()
	s := rejoined(t, true)
	want := Row{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Completed: 50, Verdict: VerdictFail}
	if row, _ := rowOf(s.Rows, "c", 1, Reviewer); !reflect.DeepEqual(row, want) {
		t.Errorf("c's reviewer's row after the rejoin = %+v, want %+v", row, want)
	}
	if d := s.Linked[0].Decision; !reflect.DeepEqual(d, ReviewDecision{}) {
		t.Errorf("the linked pull request's decision after the rejoin = %+v, want none", d)
	}
}

// A tester row without a report must not trigger the review-specific rejoin.
func TestAnUnreportedTesterRowIsNotRejoined(t *testing.T) {
	t.Parallel()
	test := LineStep{Phase: Testing, Role: Tester, Claim: "t"}
	merge := LineStep{Phase: Merging, Role: Merger, Claim: "m"}
	s := State{Attests: true, Generation: 3, RunningAgentsKnown: true,
		Tasks: []Task{{ID: "m", Line: []LineStep{test, merge}, At: 1, State: TaskRunning, Wait: WaitAttestation}},
		Rows:  []Row{{Task: "m", Place: 1, Role: Tester, Completed: 5, Verdict: VerdictPass}},
		Runs:  []Run{{Task: "m", Place: 1, Role: Tester, Claim: "t", Entry: 1, Given: true, Phase: Testing}}}
	out, effects := Step(s, NewSettle(300))
	if m := out.Tasks[0]; m.Wait == WaitJoin || m.JoinAttempt != 0 || slices.Contains(kindsOf(effects), EffectJoin) {
		t.Errorf("the settle of m left it wait %q, attempt %d (%v); want it not joined again: a tester's row is no kept completion",
			m.Wait, m.JoinAttempt, kindsOf(effects))
	}
}

func TestAfterARejoinOnlyTheCurrentCompletionDecides(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		legacy     ReviewDecision
		head       string
		reportHead string
	}{
		{name: "legacy approval cannot approve a moved head", legacy: ReviewDecision{State: DecisionApproved, Head: "c1", Person: true},
			head: "c2", reportHead: "c1"},
		{name: "fresh verdict decides after a legacy approval", legacy: ReviewDecision{State: DecisionApproved, Head: "c1", Person: true},
			head: "c2", reportHead: "c2"},
		{name: "fresh verdict decides after a legacy rejection", legacy: ReviewDecision{State: DecisionChangesRequested, Head: "c1", Person: true},
			head: "c1", reportHead: "c1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := rejoined(t, false)
			s.Tasks[1].Wait = WaitAttestation
			row, _ := rowOf(s.Rows, "c", 1, Reviewer)
			row.Decision = tc.legacy
			s.Rows = putRow(s.Rows, row)
			s.Evidence = putAttestation(s.Evidence, Attestation{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 2,
				SourceHead: "a1", ReadHead: "c1", Verdict: VerdictFail})
			out, effects := Step(s, NewSettle(300))
			c := out.Tasks[1]
			end, _ := rowOf(out.Rows, "c", 1, Reviewer)
			if c.Wait != WaitJoin || c.JoinAttempt != 3 || c.State != TaskRunning || c.At != 1 ||
				len(effects) == 0 || effects[len(effects)-1].Kind != EffectJoin {
				t.Fatalf("after the input is ready, c=%+v, effects=%v; want a third join", c, kindsOf(effects))
			}
			want := Row{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Completed: 50, Verdict: VerdictFail}
			if !reflect.DeepEqual(end, want) {
				t.Fatalf("rejoined row=%+v; want %+v without the old decision", end, want)
			}

			out.PullRequest.Head, out.Tasks[1].PullHead, out.Tasks[1].JoinedHead = tc.head, tc.head, tc.head
			out.Tasks[1].Wait = ""
			out.Runs = putRun(out.Runs, Run{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Entry: 2, MovedBack: true, Given: true})
			report := msReviewerReport("c", tc.reportHead, "c-review-2", VerdictPass)
			report.Entry = 2
			got, effects := Step(out, NewReport(400, report))
			a, c := got.Tasks[0], got.Tasks[1]
			end, _ = rowOf(got.Rows, "c", 1, Reviewer)
			if a.State != TaskPassed || a.Pass != 1 {
				t.Errorf("a=%+v, effects=%v; the old decision returned the input", a, kindsOf(effects))
			}
			if tc.reportHead != tc.head {
				if c.State != TaskRunning || c.At != 1 || !reflect.DeepEqual(end.Decision, ReviewDecision{}) || len(effects) != 1 ||
					effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != "REVIEW_HEAD_MOVED" {
					t.Errorf("stale completion: c=%+v, row=%+v, effects=%v; want a refusal without a new decision", c, end, effects)
				}
			} else if c.State != TaskPassed || c.PassedHead != tc.head || end.Decision.State != DecisionApproved ||
				end.Decision.Head != tc.head || end.Decision.Entry != 2 {
				t.Errorf("current completion: c=%+v, row=%+v, effects=%v; want a pass at %s from entry 2", c, end, effects, tc.head)
			}
		})
	}
}
