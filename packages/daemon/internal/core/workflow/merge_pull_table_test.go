package workflow

import (
	"fmt"
	"reflect"
	"testing"
)

// A task's own pull request at its merge answers its merger. The states are the copy's
// Cores/Workflow/Faults/MergePullIgnored.lean mergeAt: m stands at its merge, the only step of its
// line, in generation 3, its pull request #45 open. A new pull request of m's own that opens while
// m's merger run is open tells that merger and starts nothing; the merge of m's own pull request into
// another issue's branch ends that run; a new pull request that opens while no merger run of m is
// open, m running at its merge with no wait, starts the merger on it.

// mergePullState is m at its merge, waiting as wait says; where withRun, its merger's run of entry 1
// is open and owed by effect 2.
func mergePullState(withRun bool, wait string) State {
	s := State{Issue: "LEG-7", Generation: 3, Owner: "LEG-1/architect", RunningAgentsKnown: true, LastEffect: 2,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "h45", Repo: "o/r", Number: 45},
		Tasks:       []Task{{ID: "m", Line: []LineStep{{Phase: Merging, Role: Merger, Claim: "m"}}, At: 1, State: TaskRunning, Wait: wait}},
		Runs:        []Run{{Task: "m", Place: 1, Role: Merger, Claim: "m", Entry: 1, Given: true, Phase: Merging}},
	}
	if withRun {
		s.OpenRuns = []OpenRun{{Generation: 3, Task: "m", Place: 1, Role: Merger, Claim: "m", Entry: 1}}
		s.Owed = []Owed{{Effect: 2, Task: "m", Place: 1, Role: Merger, Entry: 1}}
	}
	return s
}

// mergePullOf is the event of m's pull request number n in state, merged into another issue's branch
// where intoBase, and m's own where own.
func mergePullOf(state string, intoBase, own bool, n int64) Event {
	return NewPullRequest(300, PullRequestEvent{Task: "m", Own: own, PullRequest: PullRequest{State: state,
		MergedIntoIssueBase: intoBase, Head: fmt.Sprintf("h%d", n), Repo: "o/r", Number: n}})
}

func TestATasksOwnPullRequestAtItsMergeAnswersItsMerger(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name            string
		start           State
		event           Event
		kinds           []EffectKind
		openRuns, owed  int
		toldTo, toldFor string // the role message's claim and words, where kinds holds one
	}{
		{name: "opens_beside_the_run_tells_the_merger", start: mergePullState(true, ""),
			event: mergePullOf(PullRequestOpen, false, true, 60), kinds: []EffectKind{EffectRunPullRequest, EffectRoleMessage},
			openRuns: 1, owed: 1,
			toldTo:  "m",
			toldFor: "task m of LEG-7 has a new pull request of its own, o/r#60 at h60: merge that one, not the pull request your task named"},
		{name: "merged_into_another_issues_branch_ends_the_run", start: mergePullState(true, ""),
			event: mergePullOf(PullRequestMerged, true, true, 45), kinds: []EffectKind{EffectMoot, EffectEndStep}},
		{name: "opens_with_no_run_starts_the_merger", start: mergePullState(false, ""),
			event: mergePullOf(PullRequestOpen, false, true, 60), kinds: []EffectKind{EffectOweTask, EffectOpen}, owed: 1},
		// The controls: a pull request that is not the task's own changes nothing, and a task that waits
		// at its merge's gate has no merger yet, so its new pull request starts none.
		{name: "not_own_changes_nothing", start: mergePullState(true, ""),
			event: mergePullOf(PullRequestOpen, false, false, 60), openRuns: 1, owed: 1},
		{name: "waiting_at_the_gate_starts_nothing", start: mergePullState(false, WaitAttestation),
			event: mergePullOf(PullRequestOpen, false, true, 60)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.start, c.event)
			var kinds []EffectKind
			for _, f := range effects {
				kinds = append(kinds, f.Kind)
			}
			if !reflect.DeepEqual(kinds, c.kinds) || len(got.OpenRuns) != c.openRuns || len(got.Owed) != c.owed {
				t.Fatalf("effects %v, open runs %+v, owed %+v; want effects %v, %d open runs and %d owed", kinds, got.OpenRuns,
					got.Owed, c.kinds, c.openRuns, c.owed)
			}
			for _, f := range effects {
				switch f.Kind {
				case EffectRoleMessage:
					if f.Message.To != c.toldTo || f.Message.Role != Merger || f.Message.Body != c.toldFor {
						t.Errorf("the role message is %+v; want the merger at %s told %q", f.Message, c.toldTo, c.toldFor)
					}
				case EffectRunPullRequest:
					want := StepRecord{Task: "m", Place: 1, Role: Merger, Claim: "m", Entry: 1, Generation: 3}
					if f.Step != want || f.Merge != (PullRequestKey{Repo: "o/r", Number: 60}) {
						t.Errorf("run_pull_request names run %+v and pull request %+v; want m's open merger run %+v given o/r#60",
							f.Step, f.Merge, want)
					}
				case EffectEndStep:
					if f.Step.Task != "m" || f.Step.Role != Merger || f.Step.Entry != 1 || f.Step.Result != ResultStopped {
						t.Errorf("the end_step is %+v; want m's merger run of entry 1 stopped", f.Step)
					}
				case EffectOweTask:
					if f.Owe.Task != "m" || f.Owe.Role != Merger || f.Owe.Place != 1 {
						t.Errorf("the owed task is %+v; want m's merger at its merge", f.Owe)
					}
				}
			}
		})
	}
}
