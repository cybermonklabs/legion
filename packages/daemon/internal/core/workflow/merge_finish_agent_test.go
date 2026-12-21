package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// Task a stands at its merge with nothing left to merge, its branch read clear, its merger running as
// agent m-agent, which the record lists among the running agents. Task b's implementer step runs as
// m-agent too, so its start waits for that agent. The merger's report finishes a's merge, so a runs no
// step any more:
// m-agent leaves the running agents, and the hand-on of agents that follows starts b. The fault it
// catches is a finish that keeps a's merger among the running agents, under which b's start waits
// for an agent no step holds, for good.
func TestTheFinishOfAMergeFreesItsMergersAgent(t *testing.T) {
	t.Parallel()
	const implB = "LEG-7/impl-b"
	start := with(retroOwesMerger(atRetro()), func(s *State) {
		s.PullRequest = PullRequest{}
		s.Tasks[0].BranchClear = true
		s.Tasks = append(s.Tasks, Task{ID: "b", At: 1, State: TaskRunning, Wait: WaitAgent,
			Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: implB, Agent: "m-agent", Implements: true}}})
		s.RunningAgentsKnown = true
		s.RunningAgents = []AgentOccupant{{Task: "a", Place: 6, Agent: "m-agent", ClaimAgent: cMerger}}
		s.AgentWaiters = []AgentWaiter{{Generation: 3, Task: "b", Place: 1, Role: Implementer, Claim: implB, Agent: "m-agent",
			ClaimAgent: implB, Since: 100, Episode: 5, Start: Owe{Claim: implB, Role: Implementer, Task: "b", Place: 1, Phase: Implementing}}}
	})
	finished, effects := Step(start, NewReport(400, mergerReport()))
	if !slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectKind("finish_merge") }) {
		t.Fatalf("premise: the merger's report emitted %s; want a's merge finished", encoded(effects))
	}
	if slices.ContainsFunc(finished.RunningAgents, func(a AgentOccupant) bool { return a.Task == "a" }) {
		t.Errorf("after the finish of a's merge the running agents are %+v; want a's merger gone", finished.RunningAgents)
	}
	_, handed := Step(finished, NewAgentAvailable(500, 3))
	subject := agentWaitSubject(issueKey, start.AgentWaiters[0])
	startedB := slices.ContainsFunc(handed, func(f Effect) bool {
		return f.Kind == EffectClose && f.Close.Subject == subject && f.Close.Outcome == core.Started
	})
	owedB := slices.ContainsFunc(handed, func(f Effect) bool { return f.Kind == EffectOweTask && f.Owe.Task == "b" })
	if !startedB || !owedB {
		t.Fatalf("the hand-on of agents after the finish emitted %s; want b's held start closed as started and b's implementer owed", encoded(handed))
	}
}
