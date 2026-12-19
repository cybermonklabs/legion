package api

// Tree close no longer has a linger deadline. Issue views omit lingerUntil, settings omit
// linger_hours, and requests no longer return TREE_LINGERING.
const treeClosesAfterRetrosContract = 20261219231601

func init() {
	registerEntry(contractEntry{id: treeClosesAfterRetrosContract, slug: "tree-closes-after-retros"})
}
