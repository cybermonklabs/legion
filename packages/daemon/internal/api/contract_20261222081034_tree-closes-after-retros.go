package api

// The linger deadline was optional in the issue views. No tree lingers, so its absence
// is true for older readers too. The settings omit linger_hours and no request returns
// TREE_LINGERING.
const treeClosesAfterRetrosContract = 20261222081034

func init() {
	registerEntry(contractEntry{id: treeClosesAfterRetrosContract, slug: "tree-closes-after-retros"})
}
