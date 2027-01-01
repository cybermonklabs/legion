package api

// 20261231053728 plan-of-another-architect: `POST /legion/v1/plans/register` answers `403
// ISSUE_NOT_OWNED` for a recorded issue whose owning architect is not the grant's: the issue's own
// architect while it runs, else the nearest running architect above it, else the tree root's. The
// error names the operation, the issue, the issue of its owning architect and the grant's issue, and
// nothing changes. It also names each task of the selected plan that the version changes or removes,
// where the daemon reads both from Dispatch. Before, any architect of the tree passed: a child's
// architect could give its parent's plan, and a parent's architect the plan of a child that runs its
// own architect; where Dispatch held the plan's custody the plan's write answered `502
// DISPATCH_UNAVAILABLE`, and where it held none the plan was taken. A plan of an issue the daemon has
// not recorded, and a plan whose custody Dispatch gave the
// grant's team, pass as before. No route, request field or answer key moves; the code is the one
// sign_off and close_root answer. Why: a child with its own architect has its own plan, and a
// parent reaches its work through a task that names the child.
const planOfAnotherArchitectContract = 20261231053728

func init() {
	registerEntry(contractEntry{id: planOfAnotherArchitectContract, slug: "plan-of-another-architect"})
}
