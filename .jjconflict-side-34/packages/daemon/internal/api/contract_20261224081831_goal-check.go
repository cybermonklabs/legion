package api

// 20261224081831 goal-check: the state and an issue's record show an open root's goal, when it
// opened and when the daemon checks it next, and the state's settings show the goal check interval.
const goalCheckContract = 20261224081831

func init() {
	registerEntry(contractEntry{
		id:   goalCheckContract,
		slug: "goal-check",
		bands: []stateNarrowing{
			{contract: goalCheckContract, state: withoutGoalCheckInterval, issue: withoutGoal, dropped: "the issues' goal and the goal check interval"},
		},
		typedSettings: []TypedSetting{{Key: "goal_check_interval_minutes", Since: goalCheckContract}},
	})
}

func withoutGoalCheckInterval(state State) (State, bool) {
	moved := state.Settings.GoalCheckIntervalMinutes != 0
	state.Settings.GoalCheckIntervalMinutes = 0
	return state, moved
}

func withoutGoal(issue Issue) (Issue, bool) {
	moved := issue.Goal != nil
	issue.Goal = nil
	return issue, moved
}
