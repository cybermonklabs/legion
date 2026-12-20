package workflow

import (
	"reflect"
	"testing"
)

// LEGION's decision of 2026-12-18 08:34Z (#10082), on ProgressProof's exclusions PullMovedAfterPass and
// ApprovalNotAtHead: the settle's last pass returns a task that implements, passed or at the merge's gate, whose own
// pull request moved after its pass (returnsLacking), rejoins such a task that implements nothing (rejoinsUnread), and
// the settle's attestation pass enters again the review of a task waiting there whose row holds no approval of its
// pull request's head (reenterReview, R13's stale-pass rerun). Each case is field for field the Lean theorem of the same
// name in Cores/Workflow/Witnesses/PullHead.lean (infra-6532/pull-moved-after-pass): the sheet's state, then the
// Settle event.

func pullHeadImpl() LineStep {
	return LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}
}

func pullHeadReviewPlain() LineStep { return LineStep{Phase: Reviewing, Role: Reviewer, Claim: "r"} }

func pullHeadMerge() LineStep { return LineStep{Phase: Merging, Role: Merger, Claim: "m"} }

func pullHeadDone() Task {
	return Task{ID: "d", Line: []LineStep{pullHeadImpl()}, At: 1, State: TaskDone, PassedHead: "hd", JoinedHead: "hd"}
}

// pullHeadMoved is the sheet's pullMoved: a implements, passed at h1, the read of its own head h1 stands, and its own
// pull request is open at h2.
func pullHeadMoved() State {
	return State{Attests: true, RunningAgentsKnown: true,
		Tasks: []Task{{ID: "a", Line: []LineStep{pullHeadImpl()}, At: 1, State: TaskPassed, PassedHead: "h1",
			JoinedHead: "h1", JoinedInputs: []Input{{Key: "head:a", Head: "h1"}}, ReadComparedKnown: true,
			PullState: PullRequestOpen, PullHead: "h2"}},
		Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true, Phase: Implementing}}}
}

// pullHeadMovedUnready is pullHeadMoved where a also needs n, which implements and runs again: a's join is not ready, so
// a read or a start of a would read an input that has not passed (LEGION 2026-12-20 01:54:16Z).
func pullHeadMovedUnready() State {
	s := pullHeadMoved()
	s.Tasks[0].Needs = []string{"n"}
	s.Tasks[0].JoinedInputs = []Input{{Key: "head:a", Head: "h1"}, {Key: "n", Head: "hn"}}
	s.Tasks = append([]Task{{ID: "n", Line: []LineStep{pullHeadImpl()}, At: 1, State: TaskRunning, Pass: 1,
		PassedHead: "hn", JoinedHead: "hn"}}, s.Tasks...)
	s.Runs = append(s.Runs, Run{Task: "n", Place: 1, Role: Implementer, Claim: "i-n", Entry: 2, Given: true, Phase: Implementing})
	return s
}

// pullHeadBehind is the sheet's approvalBehind: m needs d and waits at its gate at its review, approved at h1, while
// its own pull request stands at h2.
func pullHeadBehind() State {
	return State{Attests: true, RunningAgentsKnown: true,
		Tasks: []Task{pullHeadDone(), {ID: "m", Line: []LineStep{pullHeadReviewPlain(), pullHeadMerge()}, At: 1,
			State: TaskRunning, Wait: WaitAttestation, Needs: []string{"d"}, JoinedHead: "h1",
			JoinedInputs:      []Input{{Key: "d", Head: "hd"}, {Key: "head:m", Head: "h1"}},
			ReadComparedKnown: true, ReadCompared: []Input{{Key: "d", Head: "hd"}}, PullHead: "h2"}},
		Runs: []Run{{Task: "m", Place: 1, Role: Reviewer, Claim: "r", Entry: 1, Given: true, Phase: Reviewing}},
		Rows: []Row{{Task: "m", Place: 1, Role: Reviewer, Completed: 5, Commit: "h1",
			Decision: ReviewDecision{State: DecisionApproved, Head: "h1"}}}}
}

// pullHeadGate is the trace: m = [review, merge] needs d and waits at its review for the merge's gate, joined at h1,
// its own pull request open at head, its reviewer row approved at head (by a person where person).
func pullHeadGate(head string, person bool) State {
	return State{Attests: true, RunningAgentsKnown: true,
		Tasks: []Task{pullHeadDone(), {ID: "m", Line: []LineStep{pullHeadReviewPlain(), pullHeadMerge()}, At: 1,
			State: TaskRunning, Wait: WaitAttestation, Needs: []string{"d"}, JoinedHead: "h1",
			JoinedInputs: []Input{{Key: "d", Head: "hd"}, {Key: "head:m", Head: "h1"}}, PullState: PullRequestOpen,
			ReadComparedKnown: true, ReadCompared: []Input{{Key: "d", Head: "hd"}}, PullHead: head}},
		Runs: []Run{{Task: "m", Place: 1, Role: Reviewer, Claim: "r", Entry: 1, Given: true, Phase: Reviewing}},
		Rows: []Row{{Task: "m", Place: 1, Role: Reviewer, Completed: 5, Commit: "h1",
			Decision: ReviewDecision{State: DecisionApproved, Head: head, Person: person}}}}
}

func pullHeadHeld(person bool, commit, approvedAt string) State {
	return State{Generation: 3, Attests: true, RunningAgentsKnown: true,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "h1", Repo: "o/r", Number: 12, Task: "z", MergeState: MergeStateClean},
		Tasks: []Task{{ID: "z", Line: []LineStep{pullHeadImpl(), pullHeadReviewPlain(), pullHeadMerge()}, At: 2,
			State: TaskRunning, Wait: WaitAttestation, PassedHead: "h1", JoinedHead: "h1",
			JoinedInputs: []Input{{Key: "head:z", Head: "h1"}}, ReadComparedKnown: true,
			PullState: PullRequestOpen, PullHead: "h1"}},
		Runs: []Run{{Task: "z", Place: 2, Role: Reviewer, Claim: "r", Entry: 1, Given: true, Phase: Reviewing}},
		Rows: []Row{{Task: "z", Place: 2, Role: Reviewer, Completed: 5, Commit: commit,
			Decision: ReviewDecision{State: DecisionApproved, Head: approvedAt, Person: person}}}}
}

func pullHeadOwes(s State, task string, place int64, role string) bool {
	for _, o := range s.Owed {
		if o.Task == task && o.Place == place && o.Role == role {
			return true
		}
	}
	return false
}

func pullHeadJoins(effects []Effect, task string) bool {
	for _, e := range effects {
		if e.Kind == EffectJoin && e.Join.Task == task {
			return true
		}
	}
	return false
}

func TestPullHeadTable(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		start State
		check func(t *testing.T, s State, effects []Effect)
	}{
		{name: "pullMoved_moves", start: pullHeadMoved(), check: func(t *testing.T, s State, effects []Effect) {
			if a := s.Tasks[0]; a.State != TaskRunning || a.Wait != "" || a.At != 1 || a.Pass != 1 {
				t.Errorf("the settle left a %s, wait %q, at %d, pass %d; want running, waiting for nothing, at 1, pass 1",
					a.State, a.Wait, a.At, a.Pass)
			}
			if !pullHeadOwes(s, "a", 1, Implementer) {
				t.Errorf("the settle owes no implementer's start of a at 1: %+v", s.Owed)
			}
			// The return carries MovedHead, not Unread: the task has a current run, and its pull request moved.
			found := false
			for _, e := range effects {
				if e.Kind == EffectOweTask && e.Owe.Task == "a" {
					found = true
					if !e.Owe.Failed.MovedHead {
						t.Errorf("the owed start of a carries MovedHead=%v; want true", e.Owe.Failed.MovedHead)
					}
					if e.Owe.Failed.Unread {
						t.Errorf("the owed start of a carries Unread=%v; want false (it has a run)", e.Owe.Failed.Unread)
					}
					break
				}
			}
			if !found {
				t.Errorf("the settle emitted no owe_task for a: %+v", effects)
			}
		}},
		{name: "pullMovedUnready_holdsWhileVerifying", start: func() State {
			s := pullHeadMovedUnready()
			s.Tasks = append(s.Tasks, Task{ID: "v", State: TaskVerifying})
			return s
		}(), check: func(t *testing.T, s State, effects []Effect) {
			a := s.Tasks[1]
			if a.State != TaskPassed || a.At != 1 || a.Pass != 0 || a.Wait != WaitVerifying || a.JoinAttempt != 0 {
				t.Errorf("the settle left a %+v; want its pass held while v verifies", a)
			}
			if pullHeadJoins(effects, "a") || pullHeadOwes(s, "a", 1, Implementer) {
				t.Errorf("the settle started a return for a while v verifies: effects %v, owed %v", effects, s.Owed)
			}
		}},
		{name: "pullMovedUnready_waitsForJoin", start: pullHeadMovedUnready(), check: func(t *testing.T, s State, effects []Effect) {
			a := s.Tasks[1]
			if a.State != TaskRunning || a.At != 1 || a.Pass != 1 || a.Wait != WaitJoin || a.JoinAttempt != 1 {
				t.Errorf("the settle left a %s at %d, pass %d, wait %q, join attempt %d; want it returned to 1, pass 1, "+
					"waiting for its join at attempt 1", a.State, a.At, a.Pass, a.Wait, a.JoinAttempt)
			}
			if pullHeadOwes(s, "a", 1, Implementer) {
				t.Errorf("the settle owes an implementer's start of a while its input n runs: %+v", s.Owed)
			}
			for _, e := range effects {
				if (e.Kind == EffectOweTask || e.Kind == EffectAwaitAgent) && e.Owe.Task == "a" {
					t.Errorf("the settle emitted %s for a while its input n runs; want its start to wait for the join", e.Kind)
				}
			}
			joined := false
			for _, e := range effects {
				if e.Kind == EffectJoin && e.Join.Task == "a" {
					joined = true
					if e.Join.Attempt != 1 || e.Join.Place != 1 || e.Join.Role != Implementer || e.Join.Reason != movedHeadJoinReason {
						t.Errorf("the join of a is %+v; want attempt 1 at place 1 for the implementer, with the moved-head reason", e.Join)
					}
				}
			}
			if !joined {
				t.Errorf("the settle asked no join of a: %v", kindsOf(effects))
			}
		}},
		{name: "approvalBehind_moves", start: pullHeadBehind(), check: func(t *testing.T, s State, _ []Effect) {
			if m := s.Tasks[1]; m.State != TaskRunning || m.Wait != "" || m.At != 1 {
				t.Errorf("the settle left m %s, wait %q, at %d; want running, waiting for nothing, at 1", m.State, m.Wait, m.At)
			}
			if !pullHeadOwes(s, "m", 1, Reviewer) {
				t.Errorf("the settle owes no reviewer's start of m at 1: %+v", s.Owed)
			}
		}},
		{name: "gate_moved_rejoins", start: pullHeadGate("h2", true),
			check: func(t *testing.T, s State, effects []Effect) {
				if m := s.Tasks[1]; m.State != TaskRunning || m.Wait != WaitJoin || m.At != 1 {
					t.Errorf("the settle left m %s, wait %q, at %d; want running, waiting for its join, at 1", m.State, m.Wait,
						m.At)
				}
				if !pullHeadJoins(effects, "m") {
					t.Errorf("the settle asked no join of m: %v", effectKindsOf(effects))
				}
			}},
		// The control: the same trace before the push, its pull request and approval at h1: m moves on to its merge.
		{name: "gate_atHead_moves", start: pullHeadGate("h1", false),
			check: func(t *testing.T, s State, _ []Effect) {
				if m := s.Tasks[1]; m.At != 2 || m.Wait == WaitAttestation {
					t.Errorf("the settle left m at %d, wait %q; want it at its merge, place 2", m.At, m.Wait)
				}
			}},
		{name: "approvalHeld_reenters", start: pullHeadHeld(true, "", "h1"), check: func(t *testing.T, s State, _ []Effect) {
			z := s.Tasks[0]
			if z.State != TaskRunning || z.At != 2 || z.Wait != "" {
				t.Errorf("the settle left z %s, wait %q, at %d; want running at 2 without a wait", z.State, z.Wait, z.At)
			}
			if !pullHeadOwes(s, "z", 2, Reviewer) {
				t.Errorf("the settle owes no reviewer's start of z at 2: %+v", s.Owed)
			}
			row, _ := rowOf(s.Rows, "z", 2, Reviewer)
			want := (ReviewDecision{State: DecisionApproved, Head: "h1", Person: true})
			if !reflect.DeepEqual(row.Decision, want) || row.Completed != 0 {
				t.Errorf("the settle left z's review row completed %d, decision %+v; want 0 and %+v", row.Completed, row.Decision, want)
			}
		}},
		{name: "approvalStale_cleared", start: pullHeadHeld(true, "h0", "h0"), check: func(t *testing.T, s State, _ []Effect) {
			z := s.Tasks[0]
			if z.State != TaskRunning || z.At != 2 || z.Wait != "" {
				t.Errorf("the settle left z %s, wait %q, at %d; want running at 2 without a wait", z.State, z.Wait, z.At)
			}
			if !pullHeadOwes(s, "z", 2, Reviewer) {
				t.Errorf("the settle owes no reviewer's start of z at 2: %+v", s.Owed)
			}
			row, _ := rowOf(s.Rows, "z", 2, Reviewer)
			if !reflect.DeepEqual(row.Decision, ReviewDecision{}) {
				t.Errorf("the settle left z's review decision %+v; want it cleared", row.Decision)
			}
		}},
		{name: "approvalReported_moves", start: pullHeadHeld(true, "h1", "h1"), check: func(t *testing.T, s State, _ []Effect) {
			z := s.Tasks[0]
			if z.At != 3 || z.Wait == WaitAttestation {
				t.Errorf("the settle left z %s, wait %q, at %d; want it at its merge", z.State, z.Wait, z.At)
			}
		}},
		{name: "approvalHeld_decidesReport", start: pullHeadHeld(true, "", "h1"), check: func(t *testing.T, s State, _ []Effect) {
			z := s.Tasks[0]
			if z.State != TaskRunning || z.At != 2 || z.Wait != "" {
				t.Fatalf("the settle left z %s, wait %q, at %d; want review re-entered at 2 without a wait", z.State, z.Wait, z.At)
			}
			if !pullHeadOwes(s, "z", 2, Reviewer) {
				t.Fatalf("the settle owes no reviewer's start of z at 2: %+v", s.Owed)
			}
			row, ok := rowOf(s.Rows, "z", 2, Reviewer)
			want := ReviewDecision{State: DecisionApproved, Head: "h1", Person: true}
			if !ok || row.Completed != 0 || !reflect.DeepEqual(row.Decision, want) {
				t.Fatalf("the settle left z's review row found %t, completed %d, decision %+v; want completion cleared and %+v", ok, row.Completed, row.Decision, want)
			}
			run, ok := entryRun(s.Runs, "z", 2, Reviewer)
			if !ok || !run.Given || run.Entry <= 1 {
				t.Fatalf("the settle left z's reviewer run found %t: %+v; want a given new entry", ok, run)
			}
			report := Report{Key: "z-review-2", Claim: run.Claim, Role: Reviewer, Task: "z", Generation: 3, Serving: 3, Entry: run.Entry,
				Commit: "h1", Summary: "review", Body: `{"review":2}`, Record: "z-review-2", Version: 2, Session: "s-rev"}
			out, effects := Step(s, NewReport(400, report))
			z = out.Tasks[0]
			if z.At <= 2 {
				t.Errorf("the report left z %s, wait %q, at %d, effects %+v; want it past its review", z.State, z.Wait, z.At, effects)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			settled, effects := Step(c.start, NewSettle(300))
			c.check(t, settled, effects)
		})
	}
}
