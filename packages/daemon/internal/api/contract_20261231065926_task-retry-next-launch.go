package api

// 20261231065926 task-retry-next-launch: a retry of a stopped or failed phase worker that holds a
// task launch, by `POST /legion/v1/operator/claims/{token}/retry`, `POST /legion/v1/agents/retry` or
// `POST /legion/v1/claims/fresh-session`, ends that launch and answers `202` with the claim queued
// for the next launch of its task: it took the phase path, answered `202` and started nothing. It
// first ends a Dispatch wait that the launch declared. It answers `409` when a stop came in after
// the one it read or the claim moved on, `503` while the daemon stops or when it cannot end that
// wait, and in a new session it refuses as `fresh-session` does when another process holds the
// session and its role or the record no longer asks the claim for its step; each of these answers
// changes nothing. A worker whose process ended keeps the locator of that process and is retried in
// a new session. No route, request field or answer key moves;
// TestAnOperatorRetryOfAStoppedTaskWorkerStartsItsNextLaunch,
// TestARetryOfAStoppedTaskWorkerWhileTheDaemonStopsIsRefusedAndChangesNothing and
// TestARetryOfAStoppedTaskWorkerEndsTheWaitItsLaunchDeclaredBeforeItEndsTheLaunch hold it. Why: the
// daemon starts a phase worker only by a task launch, so a retry that gives no next launch starts
// nothing.
const taskRetryNextLaunchContract = 20261231065926

func init() {
	registerEntry(contractEntry{id: taskRetryNextLaunchContract, slug: "task-retry-next-launch"})
}
