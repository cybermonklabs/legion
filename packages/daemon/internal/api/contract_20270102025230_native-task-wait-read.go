package api

import "slices"

// 20270102025230 native-task-wait-read: issue records and full state show Dispatch task waits
// beside the daemon's retained waits. taskWaitsUnavailable marks an incomplete Dispatch read
// without hiding the local record. The retained-waits view of an issue record lists, as
// taskLaunchClaims, the claim of each launch of the issue's tasks that this daemon holds, read
// from its own database alone. Older callers keep the previous list and get no new key.
// A task wait's reason is the one Dispatch lets every reader of the project see, and
// "Wait reason withheld" where Dispatch gives none.
const nativeTaskWaitReadContract = 20270102025230

func init() {
	registerEntry(contractEntry{id: nativeTaskWaitReadContract, slug: "native-task-wait-read", bands: []stateNarrowing{
		{contract: nativeTaskWaitReadContract, issue: withoutNativeTaskWaits, dropped: "the issue's native task waits, their read status and their launches' claims"},
	}})
}

func withoutNativeTaskWaits(issue Issue) (Issue, bool) {
	changed := issue.TaskWaitsUnavailable || issue.TaskLaunchClaims != nil
	issue.TaskWaitsUnavailable = false
	issue.TaskLaunchClaims = nil
	native := func(wait *WaitView) bool { return wait.Kind == "task" }
	if slices.ContainsFunc(issue.Waits, native) {
		issue.Waits = slices.DeleteFunc(slices.Clone(issue.Waits), native)
		changed = true
	}
	return issue, changed
}
