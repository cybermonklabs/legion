package api

// 20261231085143 release-finish-ends-pause: a project release's pause of its project's starts ends
// when the store records that release's finish, no longer at the daemon's next boot, so the starts
// it held go at once. `POST /legion/v1/claims/task` answers a held task, and the authorization of a
// task delivery no longer refuses it with `TASK_DELIVERY_STALE` for the release, once the project's
// newest release has `finishedAt`, as each did once it had `endedAt`. The `PROJECT_RELEASED`
// refusal's sentence says the release holds every start until it finishes. A claim the release
// stopped whose task is owed is answered starting, with no release mark, once the finish's task
// roster read starts it, where it was answered queued until the next boot. The finish of an earlier
// release ends no later release's pause, and a finish whose notice the process missed ends the
// pause at the next task roster pass, which a gap in Dispatch's event stream requests.
const releaseFinishEndsPauseContract = 20261231085143

func init() {
	registerEntry(contractEntry{id: releaseFinishEndsPauseContract, slug: "release-finish-ends-pause"})
}
