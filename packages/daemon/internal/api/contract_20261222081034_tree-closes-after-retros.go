package api

// The linger deadline was optional in the issue views. No tree lingers, so its absence
// is true for older readers too. The settings omit linger_hours and no request returns
// TREE_LINGERING.
// An ended phase run cannot advance a task that still names its place. Its completion receives
// the existing unspent 409 HANDOFF_NOT_CURRENT_STEP, and the owed route does not remind it.
// A historical report already allowed, including a late review of failed attestation, stays allowed.
const treeClosesAfterRetrosContract = 20261222081034

func init() {
	registerEntry(contractEntry{id: treeClosesAfterRetrosContract, slug: "tree-closes-after-retros"})
}
