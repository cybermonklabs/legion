package api

// The state and issue record show an open root's goal so a reader can see when it began
// and when the daemon checks it next. The state settings show the configured interval.
const goalCheckContract = 20261222072834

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
