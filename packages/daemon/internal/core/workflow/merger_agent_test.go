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
