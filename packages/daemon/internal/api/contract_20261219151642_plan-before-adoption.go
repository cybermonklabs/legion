package api

// 20261219151642 plan-before-adoption: `register_plan` (`POST /legion/v1/plans/register`) takes a
// plan from an architect for an issue the daemon records in another tree, where Dispatch's parent
// chain of the issue reaches the architect's tree and that tree's `release_children` would adopt
// the issue into a run that starts at a first step. Such an issue is a member of a parked tree
// that a person moved under the architect's tree, a member of a closed tree that never started a
// phase, or a queued root that never ran. Before, the route answered `403 ISSUE_OUTSIDE_TREE`.
// The plan is taken at generation 0, where it waits as the plan of an issue the daemon has not
// recorded waits, and the first step of the run the release starts takes it as the newest plan
// its owner gave. The answer is the plan taken, with no task running. The route decides as the
// release does: a member whose record is todo enters the tree at a first step, and any other runs
// again at one where a request for new work on it runs as today. So a member whose merge history
// shows its merge, whose release starts a next change, one whose record is done or whose request
// already waits for its merge read, whose release waits for that read, and a member of a live tree
// keep `403 ISSUE_OUTSIDE_TREE`. A member Dispatch shows done, which no release takes, is answered
// `409 ISSUE_ALREADY_RELEASED`. Why: the release of a parked tree's member started the member's
// first step at once, on a plan of the tree it left, and the architect could give its own plan
// only after that, as a later version against a task that was already running. The same holds for
// a child of the architect's own tree parked at done, which an adoption leaves of each record it
// moves beneath a released member and a person's backlog leaves of a child: where its next todo,
// from release_children or rerun_child, runs it again at a first step, its plan is taken at
// generation 0 and that step runs it, where it answered `409 PLAN_REFUSED` ("started its work
// before Legion took plans") or `409 TASK_DONE`. Each such plan is the first plan of that run, so
// it keeps entry 20261218021824 (plan-task-work-kept): it is refused `409 PLAN_REFUSED` where it
// leaves out a task with an earlier run's implementation work, of the plan that step would carry
// without it, the owners of a released issue judged in the tree its release leaves. No request or
// answer shape changes, and no value table widens.
const planBeforeAdoptionContract = 20261219151642

func init() {
	registerEntry(contractEntry{id: planBeforeAdoptionContract, slug: "plan-before-adoption"})
}
