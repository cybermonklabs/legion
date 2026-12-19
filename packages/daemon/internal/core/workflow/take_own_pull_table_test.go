package workflow

import (
	"reflect"
	"testing"
)

// The move into a merge decides from, and names, the moving task's own pull request, never the pull
// request the loader gives the state for the event's task. The state is the one-merge trace of
// Cores/Workflow/Faults/MergeTakenOffMain.lean: m, the one task that merges, needs x and waits at its
// merge's gate; x's implementer completes, x is done, and the settle of the same step moves m into its
// merge. The loader gives the state x's own pull request #31; m's own is #32.

func takeOwnImplStep(claim string) LineStep {
	return LineStep{Phase: Implementing, Role: Implementer, Claim: claim, Implements: true, Type: TypeImplementation}
}

// takeOwnState is the issue at x's report, x's own pull request #31 in state xPull and m's own #32 in
// state mPull.
func takeOwnState(xPull, mPull string) State {
	return State{Issue: "LEG-7", Tree: "LEG-1", Generation: 3, Owner: "LEG-1/architect", Attests: true, MovedAt: 100,
		PullRequest: PullRequest{State: xPull, Head: "x1", Repo: "o/r", Number: 31, Task: "x"},
		Tasks: []Task{
			{ID: "x", Line: []LineStep{takeOwnImplStep("LEG-7/impl-x")}, At: 1, State: TaskRunning,
				PassedHead: "x1", JoinedHead: "x1", JoinedInputs: []Input{{Key: "head:x", Head: "x1"}}, ReadComparedKnown: true,
				PullState: xPull, PullHead: "x1", PullRepo: "o/r", PullNumber: 31},
			{ID: "m", Line: []LineStep{takeOwnImplStep("LEG-7/impl-m"), {Phase: Merging, Role: Merger, Claim: "LEG-7/merger"}},
				At: 1, State: TaskRunning, Wait: WaitAttestation, Needs: []string{"x"}, PassedHead: "m1", JoinedHead: "m1",
				JoinedInputs: []Input{{Key: "head:m", Head: "m1"}, {Key: "x", Head: "x1"}}, JoinAttempt: 1,
				ReadCompared: []Input{{Key: "x", Head: "x1"}}, ReadComparedKnown: true,
				PullState: mPull, PullHead: "m1", PullRepo: "o/r", PullNumber: 32},
		},
		Runs: []Run{{Task: "x", Place: 1, Role: Implementer, Claim: "LEG-7/impl-x", Entry: 1, Given: true},
			{Task: "m", Place: 1, Role: Implementer, Claim: "LEG-7/impl-m", Entry: 1, Given: true}},
		Rows: []Row{{Task: "m", Place: 1, Role: Implementer, Claim: "LEG-7/impl-m", Commit: "m1", Completed: 90,
			Record: "rec-m", Version: 1}},
	}
}

// takeOwnReport is x's implementer completing at x1.
var takeOwnReport = Report{Key: "impl-x", Claim: "LEG-7/impl-x", Role: Implementer, Task: "x", Generation: 3, Serving: 3,
	Entry: 1, Commit: "x1", Body: "{}", Write: WriteWritten, Record: "rec-x", Version: 1, Session: "s-x"}

func TestTakeMergeReadsTheMovingTasksOwnPullRequest(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name         string
		xPull, mPull string
		want         TaskState
		take         *PullRequestKey // the merge take_merge names, or nil where m's merger is owed
	}{
		// x's own #31 merged to main, m's own #32 open: m's work is not on main, so its merger is owed.
		{name: "event_pull_request_merged_own_open", xPull: PullRequestMerged, mPull: PullRequestOpen, want: TaskRunning},
		// m's own #32 merged to main while the state holds x's open #31: the move takes #32.
		{name: "own_pull_request_merged_event_open", xPull: PullRequestOpen, mPull: PullRequestMerged, want: TaskVerifying,
			take: &PullRequestKey{Repo: "o/r", Number: 32}},
		// The control: both open, m's merger is owed under either reading.
		{name: "both_open", xPull: PullRequestOpen, mPull: PullRequestOpen, want: TaskRunning},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(takeOwnState(c.xPull, c.mPull), NewReport(200, takeOwnReport))
			if x := taskIn(t, got, "x"); x.State != TaskDone {
				t.Fatalf("x after its implementer's completion is %s, want done", x.State)
			}
			m := taskIn(t, got, "m")
			if m.State != c.want || m.At != 2 {
				t.Errorf("m after x's completion is %s at %d, want %s at 2", m.State, m.At, c.want)
			}
			var takes []PullRequestKey
			owed := false
			for _, e := range effects {
				switch {
				case e.Kind == EffectTakeMerge:
					if e.Step.Task != "m" || e.Step.Place != 2 || e.Step.Role != Merger {
						t.Errorf("take_merge names %s at %d to %s, want m at 2 to the merger", e.Step.Task, e.Step.Place, e.Step.Role)
					}
					takes = append(takes, e.Merge)
				case e.Kind == EffectOweTask && e.Owe.Task == "m" && e.Owe.Role == Merger:
					owed = true
				}
			}
			if c.take == nil {
				if len(takes) != 0 || !owed {
					t.Errorf("the step took %v and owed m's merger %v, want no take and m's merger owed", takes, owed)
				}
				return
			}
			if !reflect.DeepEqual(takes, []PullRequestKey{*c.take}) || owed {
				t.Errorf("the step took %v and owed m's merger %v, want the take of %v alone", takes, owed, *c.take)
			}
		})
	}
}
