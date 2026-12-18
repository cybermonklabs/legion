package workflow

import (
	"slices"
	"testing"
)

// mergerAgent is the agent the merger's claim of mergerAgentBusy runs as.
const mergerAgent = "merger-agent"

// mergerAgentBusy is m standing at its merge, whose merger's claim is the agent mergerAgent, while o
// runs a step under that agent, as the record's running agents say (CHECK's Faults/MergerAgentFree,
// busyCase).
func mergerAgentBusy() (State, LineStep) {
	merge := LineStep{Phase: Merging, Role: Merger, Claim: mergerAgent}
	return State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, RunningAgentsKnown: true,
		RunningAgents: []AgentOccupant{{Task: "o", Agent: mergerAgent, ClaimAgent: mergerAgent}},
		Tasks: []Task{
			{ID: "m", At: 2, State: TaskRunning, Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "im", Implements: true}, merge}},
			{ID: "o", At: 1, State: TaskRunning, Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: mergerAgent, Implements: true}}},
		}}, merge
}

// A merge waits for its merger's agent as any step waits for its agent (LEGION's rule of 2026-12-18,
// agreed 03:02Z as one rule with no special case for a merge; CHECK's Faults/MergerAgentFree): m's
// merge finds its merger's agent busy while o runs a step under it, and is free once o runs nothing
// there; and the merger's own run occupies its agent. The task-identity guard stays: on a run with no
// plan rows the core's one task has the id "" and the record lists its merger as task "default", so
// that task does not wait for its own merger.
//
// The fault is the rule of the release before, under which agentRunning, rememberRunningAgent and
// agentBusy skipped a merging step: m's merge started while its merger worked o's step, and the
// merger's run reserved nothing.
func TestAMergeWaitsForItsMergersAgent(t *testing.T) {
	t.Parallel()
	s, merge := mergerAgentBusy()
	m := s.Tasks[0]
	if !agentBusy(s, m, merge, mergerAgent) {
		t.Fatal("m's merge is free while o runs a step under its merger's agent; want it to wait for that agent")
	}
	free := with(s, func(s *State) { s.RunningAgents = nil })
	if agentBusy(free, m, merge, mergerAgent) {
		t.Fatal("m's merge waits with no step under its merger's agent; want it free: the wait is o's run, not the rule")
	}
	st := &stepping{s: free}
	st.rememberRunningAgent(m, merge, mergerAgent)
	if !slices.ContainsFunc(st.s.RunningAgents, func(o AgentOccupant) bool { return o.Task == "m" }) {
		t.Fatalf("m's merger's run left the running agents %+v; want it to occupy its agent", st.s.RunningAgents)
	}
	noPlanRows := State{Issue: issueKey, Generation: 3, RunningAgentsKnown: true,
		RunningAgents: []AgentOccupant{{Task: "default", Agent: mergerAgent, ClaimAgent: mergerAgent}},
		Tasks:         []Task{{ID: "", At: 1, State: TaskRunning, Line: []LineStep{merge}}}}
	if agentBusy(noPlanRows, noPlanRows.Tasks[0], merge, mergerAgent) {
		t.Fatal("the one task of a run with no plan rows waits for its own merger; want it to start: the task-identity guard")
	}
}

// Two tasks of one plan that merge by themselves and share one merger agent never start that agent
// twice (CHECK's guarantee 2, one live start per agent, without the contract of one merging task
// per plan that this release lifts): a stands at its merge while its merger works it, and b's
// implementer passes, which moves b into its own merge. b's merge waits for the merger's agent: no
// start of b's merge is owed while a's merge runs. Once a's merge ends (a done, and its merger no
// longer among the record's running agents), the agent is free, and b's merge start is owed, once.
// It holds both where the core reads occupancy from its tasks and where it reads the record's
// running agents, as the loader gives them (RunningAgentsKnown).
//
// The fault it catches is the merge that marks no agent busy (the release before: agentRunning,
// rememberRunningAgent and agentBusy skip a merging step), under which b's merge is owed at once,
// beside a's, two live starts of one merger agent.
func TestTwoMergesOfOnePlanShareTheirMergersAgentOneAtATime(t *testing.T) {
	t.Parallel()
	line := func(impl string) []LineStep {
		return []LineStep{{Phase: Implementing, Role: Implementer, Claim: impl, Implements: true}, {Phase: Merging, Role: Merger, Claim: mergerAgent}}
	}
	pass := Report{Key: "impl-b-pass", Claim: cImplB, Role: Implementer, Task: "b", Generation: 3, Serving: 3, Entry: 1,
		Commit: "b1", Write: WriteWritten, Record: "rec-impl-b", Version: 1, Body: `{"head":"b1"}`, Session: "s-impl-b"}
	owedMerges := func(effects []Effect, task string) int {
		n := 0
		for _, f := range effects {
			if f.Kind == EffectOweTask && f.Owe.Task == task && f.Owe.Place == 2 {
				n++
			}
		}
		return n
	}
	for _, known := range []bool{false, true} {
		t.Run(map[bool]string{false: "occupancy read from the tasks", true: "occupancy read from the record's running agents"}[known], func(t *testing.T) {
			t.Parallel()
			s := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, MovedAt: 100,
				PullRequest: PullRequest{State: PullRequestOpen, Head: "b1"},
				Tasks: []Task{
					{ID: "a", Line: line(cImplA), At: 2, State: TaskRunning, PassedHead: "a1"},
					{ID: "b", Line: line(cImplB), At: 1, State: TaskRunning},
				},
				Runs: []Run{
					{Task: "a", Place: 2, Role: Merger, Claim: mergerAgent, Entry: 1, Given: true},
					{Task: "b", Place: 1, Role: Implementer, Claim: cImplB, Entry: 1, Given: true},
				},
				LastEffect: 10,
			}
			if known {
				s.RunningAgentsKnown = true
				s.RunningAgents = []AgentOccupant{{Task: "a", ClaimAgent: mergerAgent}, {Task: "b", ClaimAgent: cImplB}}
			}
			waiting, effects := Step(s, NewReport(200, pass))
			b, _ := taskOf(waiting.Tasks, "b")
			if b.At != 2 || b.Wait != WaitAgent || owedMerges(effects, "b") != 0 {
				t.Fatalf("b after its pass stands at place %d waiting %q, its merge owed %d times; want it at its merge waiting for the merger's agent, nothing owed: a's merge runs on that agent; effects = %+v",
					b.At, b.Wait, owedMerges(effects, "b"), effects)
			}
			freed := with(waiting, func(s *State) {
				ai, _ := taskIndex(s.Tasks, "a")
				s.Tasks[ai].State = TaskDone
				s.RunningAgents = slices.DeleteFunc(slices.Clone(s.RunningAgents), func(o AgentOccupant) bool { return o.Task == "a" })
			})
			started, effects := Step(freed, NewAgentAvailable(300, 3))
			b, _ = taskOf(started.Tasks, "b")
			if n := owedMerges(effects, "b"); n != 1 || b.Wait != "" {
				t.Fatalf("once a's merge ended, b's merge start was owed %d times, b waiting %q; want it owed once and b no longer waiting; effects = %+v", n, b.Wait, effects)
			}
		})
	}
}
