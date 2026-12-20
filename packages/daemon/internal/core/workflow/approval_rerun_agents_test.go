package workflow

import (
	"slices"
	"testing"
)

// Two tasks of one issue stand at their merges with stale steps, and their reruns cross two agents
// (CHECK's S3OnMain sequence of 2026-12-20 10:58Z; Main's ruling). u reruns its tester under claim
// A, then its reviewer under claim B; v reruns its tester under B, then its reviewer under A. Both
// testers run. u's tester passes: u's reviewer waits for B, which v's tester holds. v's tester
// passes: v's reviewer must start, since u's tester run ended and A is free, and the agent-available
// pass that follows must start u's reviewer, since v's tester run ended too. Before the fix
// rerunPassed kept each task's running agent, so v's reviewer waited for A and u's for B, and no
// pass of the core's own state could start either.

const (
	crossA = "LEG-7/agent-a"
	crossB = "LEG-7/agent-b"
)

// crossTask is task a of abAtMerge as task id, its tester's and reviewer's claims tester and
// reviewer, standing at its merge with both steps stale, its tester's rerun of entry 2 running.
func crossTask(s State, id, tester, reviewer string) State {
	base := s.Tasks[0]
	t := base
	t.ID = id
	t.Line = slices.Clone(base.Line)
	t.Line[2].Claim, t.Line[3].Claim = tester, reviewer
	t.Reruns = []int64{3, 4}
	s.Tasks = append(s.Tasks, t)
	for _, r := range s.Rows {
		if r.Task == base.ID {
			r.Task = id
			switch r.Place {
			case 3:
				r = Row{Task: id, Place: 3, Role: Tester, Claim: tester}
			case 4:
				r.Claim = reviewer
			}
			s.Rows = append(s.Rows, r)
		}
	}
	for _, r := range s.Runs {
		if r.Task == base.ID {
			r.Task = id
			s.Runs = append(s.Runs, r)
		}
	}
	s.Runs = append(s.Runs, Run{Task: id, Place: 3, Role: Tester, Claim: tester, Entry: 2, Given: true})
	s.RunningAgents = append(s.RunningAgents, AgentOccupant{Task: id, Place: 3, ClaimAgent: tester})
	return s
}

// crossStart is u and v at their merges, each tester's rerun running, as crossTask builds them from
// abAtMerge's task a, which crossClean then drops with its rows and runs.
func crossStart() State {
	s := abAtMerge(abYes("h2"))
	s.PullRequest.Approval.Yes, s.PullRequest.MergerTold = false, "hold@h2"
	s.RunningAgentsKnown, s.RunningAgents = true, nil
	s = crossTask(s, "u", crossA, crossB)
	s = crossTask(s, "v", crossB, crossA)
	return crossClean(s)
}

// crossClean drops abAtMerge's task a and its rows and runs, which crossTask copied.
func crossClean(s State) State {
	s.Tasks = slices.DeleteFunc(slices.Clone(s.Tasks), func(t Task) bool { return t.ID == "a" })
	s.Rows = slices.DeleteFunc(slices.Clone(s.Rows), func(r Row) bool { return r.Task == "a" })
	s.Runs = slices.DeleteFunc(slices.Clone(s.Runs), func(r Run) bool { return r.Task == "a" })
	return s
}

// crossTesterPass is the tester's pass of task id's rerun of entry 2 under claim.
func crossTesterPass(id, claim string) Report {
	r := testerPass()
	r.Key, r.Task, r.Claim, r.Entry = "tester-"+id, id, claim, 2
	return r
}

// crossStarted says whether effects owe task id's reviewer at place 4.
func crossStarted(effects []Effect, id string) bool {
	return slices.ContainsFunc(effects, func(f Effect) bool {
		return f.Kind == EffectOweTask && f.Owe.Task == id && f.Owe.Place == 4 && f.Owe.Role == Reviewer
	})
}

// crossHeld says whether s holds task id's reviewer at place 4 for its agent.
func crossHeld(s State, id string) bool {
	return slices.ContainsFunc(s.AgentWaiters, func(w AgentWaiter) bool { return w.Task == id && w.Place == 4 && w.Role == Reviewer })
}

func TestCrossedRerunsDoNotHoldEachOthersAgents(t *testing.T) {
	t.Parallel()
	s := crossStart()
	s, effects := rrStep(t, s, NewReport(300, crossTesterPass("u", crossA)))
	if !crossHeld(s, "u") || crossStarted(effects, "u") {
		t.Fatalf("after u's tester passed, u's reviewer is held %v and started %v; want held for B, which v's tester holds: %v",
			crossHeld(s, "u"), crossStarted(effects, "u"), effectKinds(effects))
	}
	s, effects = rrStep(t, s, NewReport(310, crossTesterPass("v", crossB)))
	vStarted := crossStarted(effects, "v")
	s, effects = rrStep(t, s, NewAgentAvailable(320, s.Generation))
	uStarted := crossStarted(effects, "u")
	if !vStarted || !uStarted || crossHeld(s, "u") || crossHeld(s, "v") {
		t.Fatalf("v's reviewer started at its tester's pass %v; u's reviewer started at the agent-available pass %v; still held: u %v, v %v; occupants %+v",
			vStarted, uStarted, crossHeld(s, "u"), crossHeld(s, "v"), s.RunningAgents)
	}
}

// A settle keeps the open run of the stale step that runs again in place while its task stands at
// its merge (CHECK's S3OnMain finding of 2026-12-20 11:25Z). runOver read the task's standing place,
// its merge, so the next settle ended the rerun's run at place 4, wrote its end_step and withdrew its
// owe as its run's end, and the rerun could no longer pass. The task stands at its merge with the
// reviewer's rerun at 4 of entry 2 delivered and open; any fact's settle runs. Its control: the same
// run at place 3, where no rerun stands, is over and ended.
func TestASettleKeepsTheRerunsOpenRun(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		place int64
		role  string
		claim string
		kept  bool
	}{
		{"the reviewer's rerun at 4, the task's first rerun place", 4, Reviewer, cReviewer, true},
		{"control: a run at 3, no rerun place, is over", 3, Tester, cTester, false},
	} {
		s := abRerunOwed()
		s.OpenRuns = []OpenRun{{Generation: s.Generation, Task: "a", Place: c.place, Role: c.role, Claim: c.claim, Entry: 2}}
		s, effects := rrStep(t, s, NewSettle(400))
		ended := slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectEndStep && f.Step.Place == c.place })
		mooted := slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectMoot })
		if kept := !ended && len(s.OpenRuns) == 1; kept != c.kept || c.kept && mooted {
			t.Errorf("%s: the settle ended the run %v, withdrew a start %v, and left the open runs %+v; want kept %v: %v",
				c.name, ended, mooted, s.OpenRuns, c.kept, effectKinds(effects))
		}
	}
}
