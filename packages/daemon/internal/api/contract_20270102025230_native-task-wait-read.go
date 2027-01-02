package api

import "slices"

// 20270102025230 native-task-wait-read: issue records and full state show Dispatch task waits
// beside the daemon's retained waits. taskWaitsUnavailable marks an incomplete Dispatch read
// without hiding the local record. Older callers keep the previous list and get no new key.
// A task wait's reason is the one Dispatch lets every reader of the project see, and
// "Wait reason withheld" where Dispatch gives none.
const nativeTaskWaitReadContract = 20270102025230

func init() {
	registerEntry(contractEntry{id: nativeTaskWaitReadContract, slug: "native-task-wait-read", bands: []stateNarrowing{
		{contract: nativeTaskWaitReadContract, issue: withoutNativeTaskWaits, dropped: "the issue's native task waits and their read status"},
	}})
}

func withoutNativeTaskWaits(issue Issue) (Issue, bool) {
	changed := issue.TaskWaitsUnavailable
	issue.TaskWaitsUnavailable = false
	native := func(wait *WaitView) bool { return wait.Kind == "task" }
	if slices.ContainsFunc(issue.Waits, native) {
		issue.Waits = slices.DeleteFunc(slices.Clone(issue.Waits), native)
		changed = true
	}
	return issue, changed
}
