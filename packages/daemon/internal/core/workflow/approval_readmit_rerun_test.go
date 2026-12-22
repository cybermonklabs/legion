package workflow

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// A stale step pending across a re-admission (Main's decision D of 2026-12-20, INFRA-6532 S3 on
// main). A re-admission carried the plan into a new generation (raNew) while task a stood idle at
// its merge, place 4 of a line of planner, implementer, tester 3 and merger 4, with the tester's
// step at place 3 stale (Reruns [3]), the approval reading no and the merger told to hold. The rerun
// is carried in the old generation (raOld) only: the open run at place 3 is of the old generation, a
// held start of it is of the old generation, Runs are empty, and only a start still owed (Owed)
// carries over. The core then steps the settle, an agent_available of the new generation and the
// start work point of the old held start.
//
// The settle ends the old run at place 3 as over (runOver: of another generation) and withdraws the
// start still owed for it as its run's end, and the agent_available withdraws the old held start as
// its run's end. Before oweCarriedReruns, nothing then owed, held or ran the tester at place 3 in
// the new generation, the merge was not taken, and the task stayed idle at its merge with Reruns [3]
// (CHECK's S3OnMain finding of 2026-12-20 18:16Z, whose witness this was). Now the settle starts the
// stale step again in place (oweCarriedReruns), so the tester at place 3 is started in the new
// generation, while the merge stays untaken and the task stays idle at its merge with Reruns [3].
//
// Its control is the same state with no re-admission (the open run at place 3 of the issue's own
// generation): the settle keeps the rerun's run (runOver's rerun exception), which runs it, and owes
// no second start.

const (
	raOld int64 = 3
	raNew int64 = 4
)

// raLine is the line of task a: planner 1, implementer 2, tester 3, merger 4.
func raLine() []LineStep {
	return append(slices.Clone(line()[:3]), LineStep{Phase: Merging, Role: Merger, Claim: cMerger})
}

// raHeld is the tester's start at place 3 held for its busy agent in the old generation, its start
// obligation episode 6.
func raHeld() AgentWaiter {
	return AgentWaiter{Generation: raOld, Task: "a", Place: 3, Role: Tester, Claim: cTester, ClaimAgent: cTester, Since: 200,
		Episode: 6, Start: Owe{Claim: cTester, Role: Tester, Task: "a", Place: 3, Phase: Testing}}
}

// raAtMerge is the state the loader gives after the re-admission, as change leaves it: task a idle
// at its merge (place 4) with Reruns [3], the approval no after a new commit (h3), the merger told
// to hold at h3, no run of the new generation, and the open run of the tester's rerun at place 3
// (entry 2) of the old generation.
func raAtMerge(change func(*State)) State {
	pr := abGitHub("h3")
	pr.ResetWhy, pr.MergerTold = abWhyNewWork, "hold@h3"
	s := State{
		Issue: issueKey, Tree: treeKey, Generation: raNew, Owner: owner,
		PullRequest: pr,
		MovedAt:     100,
		Tasks:       []Task{{ID: "a", Line: raLine(), At: 4, State: TaskRunning, Reruns: []int64{3}, PullRepo: "o/r", PullNumber: 7}},
		Rows:        []Row{plannedRow(), implementedRow(), testedRow(150)},
		OpenRuns:    []OpenRun{{Generation: raOld, Task: "a", Place: 3, Role: Tester, Claim: cTester, Entry: 2}},
		LastEffect:  7,
	}
	change(&s)
	return s
}

// raStarts is each way s and effects start task a's tester at place 3 in s's generation: an
// owe_task or await_agent of it among effects, a start s still owes there (any entry, the one
// carried over among them), a held start of the generation, an open run of the generation, or a run
// raised there.
func raStarts(s State, effects []Effect) []string {
	var starts []string
	for _, f := range effects {
		if (f.Kind == EffectOweTask || f.Kind == EffectAwaitAgent) && f.Owe.Task == "a" && f.Owe.Place == 3 {
			starts = append(starts, fmt.Sprintf("%s effect %d", f.Kind, f.ID))
		}
	}
	for _, o := range s.Owed {
		if o.Task == "a" && o.Place == 3 {
			starts = append(starts, fmt.Sprintf("owed entry %d (effect %d)", o.Entry, o.Effect))
		}
	}
	for _, w := range s.AgentWaiters {
		if w.Task == "a" && w.Place == 3 && w.Generation == s.Generation {
			starts = append(starts, fmt.Sprintf("held (episode %d)", w.Episode))
		}
	}
	for _, r := range s.OpenRuns {
		if r.Task == "a" && r.Place == 3 && r.Generation == s.Generation {
			starts = append(starts, fmt.Sprintf("open run entry %d", r.Entry))
		}
	}
	for _, r := range s.Runs {
		if r.Task == "a" && r.Place == 3 {
			starts = append(starts, fmt.Sprintf("run entry %d", r.Entry))
		}
	}
	return starts
}

// raMerges says whether s and effects take the merge: a take_merge, the merger owed for a merge
// already made, or the merger told it may merge.
func raMerges(s State, effects []Effect) bool {
	return s.MergerOwed || slices.ContainsFunc(effects, func(f Effect) bool {
		return f.Kind == EffectTakeMerge || f.Kind == EffectRoleMessage && strings.HasPrefix(f.Message.Body, abMergeWords)
	})
}

// raShow is effects, one line each, with the fields this test reads.
func raShow(effects []Effect) string {
	if len(effects) == 0 {
		return "none"
	}
	var b strings.Builder
	for _, f := range effects {
		fmt.Fprintf(&b, "\n    %d %s", f.ID, f.Kind)
		switch f.Kind {
		case EffectEndStep:
			fmt.Fprintf(&b, " task %s place %d role %s entry %d result %s generation %d", f.Step.Task, f.Step.Place, f.Step.Role,
				f.Step.Entry, f.Step.Result, f.Step.Generation)
		case EffectMoot:
			fmt.Fprintf(&b, " %s %s episode %d by %s", f.Moot.Kind, f.Moot.Subject, f.Moot.Episode, f.Moot.By)
		case EffectOpen:
			fmt.Fprintf(&b, " %s %s episode %d", f.Open.Kind, f.Open.Subject, f.Open.Episode)
		case EffectClose:
			fmt.Fprintf(&b, " %s %s episode %d %s", f.Close.Kind, f.Close.Subject, f.Close.Episode, f.Close.Outcome)
		case EffectOweTask, EffectAwaitAgent:
			fmt.Fprintf(&b, " task %s place %d role %s entry %d", f.Owe.Task, f.Owe.Place, f.Owe.Role, f.Owe.Entry)
		case EffectRoleMessage:
			fmt.Fprintf(&b, " to %s: %s", f.Message.To, f.Message.Body)
		}
	}
	return b.String()
}

func TestARerunPendingAcrossAReadmissionIsStartedAgain(t *testing.T) {
	t.Parallel()
	held := raHeld()
	for _, c := range []struct {
		name   string
		change func(*State)
		owes   bool
	}{
		{"the rerun's run in flight at the re-admission", func(*State) {}, true},
		{"the rerun's start owed and carried over", func(s *State) {
			s.Owed = []Owed{{Effect: 5, Claim: cTester, Task: "a", Place: 3, Role: Tester, Entry: 2}}
		}, true},
		{"the rerun's start held for its agent in the old generation", func(s *State) {
			s.AgentWaiters = []AgentWaiter{held}
		}, true},
		{"control: no re-admission, the rerun's open run of the issue's own generation", func(s *State) {
			s.OpenRuns[0].Generation = s.Generation
		}, false},
	} {
		s := raAtMerge(c.change)
		var all []Effect
		for _, e := range []Event{NewSettle(400), NewAgentAvailable(410, raNew),
			NewWorkPoint(420, "start", agentWaitSubject(issueKey, held), int64(held.Episode))} {
			var effects []Effect
			s, effects = rrStep(t, s, e)
			t.Logf("%s: %s emitted %s", c.name, e.Kind, raShow(effects))
			all = append(all, effects...)
		}
		a := s.Tasks[0]
		starts := raStarts(s, all)
		owed := slices.ContainsFunc(all, func(f Effect) bool {
			return (f.Kind == EffectOweTask || f.Kind == EffectAwaitAgent) && f.Owe.Task == "a" && f.Owe.Place == 3
		})
		if len(starts) == 0 || owed != c.owes || raMerges(s, all) || a.At != 4 || a.State != TaskRunning || a.Wait != "" ||
			!slices.Equal(a.Reruns, []int64{3}) || s.PullRequest.Approval.Yes {
			t.Errorf("%s: the tester's rerun at place 3 is started by %v (a new start owed or held: %v), the merge taken %v, task a at %d %s wait %q reruns %v, approval yes %v; want it started (a new start %v), the merge not taken, task a idle at its merge (4, running, no wait) with reruns [3], approval no; effects: %s",
				c.name, starts, owed, raMerges(s, all), a.At, a.State, a.Wait, a.Reruns, s.PullRequest.Approval.Yes, c.owes, raShow(all))
		}
	}
}
