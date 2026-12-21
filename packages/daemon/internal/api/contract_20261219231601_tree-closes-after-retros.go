package api

// 20261219231601 tree-closes-after-retros: no tree lingers after its root leaves the workflow. The
// tree closes in the root's leave, or an hour after the end of the last retro the close opened
// (R41), so `GET /legion/v1/state` and the issue record no longer carry an issue's `lingerUntil`
// (`issues.*.lingerUntil`, `lingerUntil`), the settings no longer carry `linger_hours`, and no
// request is refused TREE_LINGERING. A caller below this entry is served `lingerUntil` on each
// root that left the workflow, as a daemon below it served the key on every closed or parked root
// until its re-admission, holding a moment long past, since such a tree's linger has run out
// (withLegacyLingerUntil). No other route, request, key or value moves.
const treeClosesAfterRetrosContract = 20261219231601

func init() {
	registerEntry(contractEntry{
		id: treeClosesAfterRetrosContract, slug: "tree-closes-after-retros",
		standIns: []standIn{{contract: treeClosesAfterRetrosContract, issue: withLegacyLingerUntil}},
	})
}
