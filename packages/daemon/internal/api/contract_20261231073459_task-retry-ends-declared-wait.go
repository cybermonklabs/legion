package api

// 20261231073459 task-retry-ends-declared-wait: a retry of a phase worker that holds a task launch, by
// `POST /legion/v1/operator/claims/{token}/retry`, `POST /legion/v1/agents/retry` or
// `POST /legion/v1/claims/fresh-session`, asks Dispatch for the current waits of that launch
// whenever the daemon saved the launch, and ends them before it ends the launch: entry
// 20261231065926 asked only while the daemon had stored the wait's deadline, so a retry between the
// worker's declaration and the daemon's next pass, or after a deadline Dispatch did not take,
// answered `202` and started nothing. Entry 20261231065926 says that each refusal changes nothing.
// That holds only for a refusal before the retry ends the wait. A `409` after that leaves the wait
// ended, and one after the launch ended leaves the launch ended. A `503` can leave the wait ended
// too, when Dispatch ended it and its answer was lost. In each case the worker stays stopped, and
// the next retry starts its next launch. No route, request field or answer key moves;
// TestARetryOfAStoppedTaskWorkerEndsTheWaitItsLaunchDeclaredBeforeItEndsTheLaunch holds it. Why: a
// wait that stands keeps the next launch from starting.
const taskRetryEndsDeclaredWaitContract = 20261231073459

func init() {
	registerEntry(contractEntry{id: taskRetryEndsDeclaredWaitContract, slug: "task-retry-ends-declared-wait"})
}
