package api

// 20261204104720 claim-by-plan-task: `POST /legion/v1/operator/claims` (`api.SpawnRequest`, the
// operator's spawn) and every action of the controller's agent door (`api.ClaimRequest`:
// `POST /legion/v1/agents/{stop,retry,suspend,resume}`, `POST /legion/v1/claims/fresh-session` and
// `POST /legion/v1/claims/compact`) each gain an optional `planTask` field naming the task
// of the issue's plan whose step of the request's role the claim works. Why: when an issue's plan
// runs several tasks, each step of a role is its own task's agent, the agent the plan names for
// that step, and the issue and the role no longer say which agent a request means.
//
// A request that names no `planTask` reaches the claim of the one open run of its role
// (workerToken), and the role's own claim where no open run is its role's; where two or more open
// runs are its role's and it names neither a `planTask` nor (at the agent door) a `claim`, it is
// refused `409` naming those tasks and records nothing: the spawn with its sentence alone
// (`spawn refused: the implementer works a step of each of tasks a, b of <KEY> ...`), the agent
// door with the code `TASK_REQUIRED`. A request that names a `planTask` reaches the agent of that
// task's step of its role, whatever the plan's count of tasks. A `planTask` on an issue with no
// registered plan, one that is no task of the plan, or one whose task has no step of the role (the
// plan names none for it and the issue runs none of the role's on it), is refused `409` the same
// way, naming the plan's tasks or the tasks that have a step of the role, and records nothing: the
// spawn with its sentence alone (`spawn refused: planTask bb is no task of the plan of <KEY> ...`),
// the agent door with the code `PLAN_TASK_NOT_OF_ROLE`, a `claim` in the body or not
// (planTaskOfRole). Neither reads the role's phases row, which names whichever task's agent
// completed last.
//
// A request with no `planTask` is byte for byte the request of the release before (`omitempty`),
// so a caller built before this entry speaks to this daemon as it always has while at most one
// running step of the role it names stands; `readBody` refuses unknown fields, so a caller that
// sends `planTask` requires a daemon at or above this entry. No answer shape, key path or domain
// value moves.
const claimByPlanTaskContract = 20261204104720

func init() {
	registerEntry(contractEntry{id: claimByPlanTaskContract, slug: "claim-by-plan-task"})
}
