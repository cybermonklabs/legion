package api

import (
	"maps"
	"testing"
	"time"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  tasksContract,
		states: func(t *testing.T) []State { return []State{withTaskFixture(populatedState(t))} },
		carry:  withTaskFixture,
	})
}

// withTaskFixture puts a task view with every wire key on an issue for contract shaping tests.
func withTaskFixture(state State) State {
	const key = "LEGION-208"
	state.Issues = maps.Clone(state.Issues)
	issue := state.Issues[key]
	readAt := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	issue.Tasks = []TaskView{
		{ID: "a", State: "stopped", Needs: []string{"b", "c", "d", "e"}, Kind: "step", Position: 1,
			Phase: "implementing", Branch: "legion/LEGION-208", Role: "implementer", Agent: "implementer",
			StoppedReason: "its owner stopped it", Counts: TaskCountsView{Pass: 3, Rounds: 2}},
		{ID: "b", State: "running", Needs: []string{}, Kind: "step", Position: 2, Phase: "reviewing",
			Branch: "legion/LEGION-208.b", Role: "reviewer", Agent: "reviewer",
			PullRequest: &PullRequestView{Repo: "acme/widgets", Number: 1251, Head: "head-b", State: "open",
				MergeState: "blocked", ReviewDecision: "approved"},
			MergeWait: &MergeWaitView{WaitsOn: "head-b", MergeState: "blocked", StateReadAt: &readAt,
				HeadUpdatedAt: &readAt, CheckRuns: 2, ToldHead: "head-b", ToldState: "blocked"}},
		{ID: "c", State: "running", Needs: []string{}, Kind: "step", Position: 1, Phase: "implementing",
			Branch: "legion/LEGION-208.c", Role: "implementer", Agent: "k", Wait: "agent",
			WaitsFor: &AgentStepView{Agent: "k", Task: "d", Position: 1}},
		{ID: "d", State: "running", Needs: []string{}, Kind: "step", Position: 1, Phase: "implementing",
			Branch: "legion/LEGION-208.d", Role: "implementer", Agent: "k"},
		{ID: "e", State: "held", Needs: []string{}, Kind: "step", Position: 1, Phase: "implementing",
			Branch: "legion/LEGION-208.e", Role: "implementer", Agent: "implementer-2", HoldReason: "escalated"},
	}
	state.Issues[key] = issue
	return state
}

func TestIssueTaskRecordGolden(t *testing.T) {
	stateGolden(t, "issue-task-record.json", withTaskFixture(populatedState(t)).Issues["LEGION-208"])
}
