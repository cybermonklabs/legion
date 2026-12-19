package api

// 20261219151642 plan-before-adoption: `register_plan` (`POST /legion/v1/plans/register`) takes a
// plan from an architect for an issue the daemon records in another tree, where Dispatch's parent
// chain of the issue reaches the architect's tree and that tree's `release_children` would adopt
// the issue into a run that starts at a first step. Such an issue is a member of a parked tree
// that a person moved under the architect's tree, a member of a closed tree that never started a
// phase, or a queued root that never ran. Before, the route answered `403 ISSUE_OUTSIDE_TREE`.
// The plan is taken at generation 0, where it waits as the plan of an issue the daemon has not
// recorded waits, and the first step of the run the release starts takes it as the newest plan
// its owner gave. The answer is the plan taken, with no task running. A member whose work merged,
// whose release starts a next change, and a member of a live tree keep `403 ISSUE_OUTSIDE_TREE`.
// Why: the release of a parked tree's member started the member's first step at once, on a plan
// of the tree it left, and the architect could give its own plan only after that, as a later
// version against a task that was already running. No request or answer shape changes, and no
// value table widens.
const planBeforeAdoptionContract = 20261219151642

func init() {
	registerEntry(contractEntry{id: planBeforeAdoptionContract, slug: "plan-before-adoption"})
}
