package api

import "slices"

// 20261228203803 task-wait-event: a worker with a native task can name the Envoy topic and
// expected workflow run and attempt or check head in wakeOn when it declares a wait.
// The wait and owed answers include its task attempt, launch, wake time and wakeOn.
// The wait-news route accepts a matching signal and delivery key for that wait's bound
// session and launch. A deadline can end a native wait without an Envoy signal.
const taskWaitEventContract = 20261228203803

func init() {
	registerEntry(contractEntry{
		id: taskWaitEventContract, slug: "task-wait-event",
		bands: []stateNarrowing{
			{contract: taskWaitEventContract, issue: withoutIssueTaskWaitFields,
				dropped: "the issue waits' taskAttempt, taskLaunch and wakeOn"},
		},
	})
}

func withoutTaskWaitFields(wait *WaitView) *WaitView {
	if wait == nil || (wait.TaskAttempt == "" && wait.TaskLaunch == 0 && wait.WakeOn == nil) {
		return wait
	}
	older := *wait
	older.TaskAttempt, older.TaskLaunch, older.WakeOn = "", 0, nil
	return &older
}

func withoutIssueTaskWaitFields(issue Issue) (Issue, bool) {
	var changed bool
	for i, wait := range issue.Waits {
		older := withoutTaskWaitFields(wait)
		if older == wait {
			continue
		}
		if !changed {
			issue.Waits = slices.Clone(issue.Waits)
			changed = true
		}
		issue.Waits[i] = older
	}
	return issue, changed
}
