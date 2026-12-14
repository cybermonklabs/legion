package api

// 20261214081458 linger-and-promotion-deleted: a tree no longer lingers after its root leaves the
// workflow, and no member is handed over to a root of its own when the tree closes
// (dispatch://INFRA-3570). A root's done closes its tree at once; a root's backlog, icebox or
// triage parks the tree until the root comes back or closes. So `GET /legion/v1/state` serves no
// issue `lingerUntil`, to any caller: a caller below this entry read its absence as a tree that
// does not linger, which every tree now is. `GET /legion/v1/settings` serves no `linger_hours`,
// and the daemon warns of the key in legion.yaml and ignores it. The refusal of a request on a
// tree whose root has left the workflow (rerun_child, stop_task, give_plan, the defect calls) is
// `409 TREE_LEFT_WORKFLOW`, which was `409 TREE_LINGERING`; every plugin reads a refusal's code
// as text, so DaemonAPIFloor does not move.
const lingerAndPromotionDeletedContract = 20261214081458

func init() {
	registerEntry(contractEntry{id: lingerAndPromotionDeletedContract, slug: "linger-and-promotion-deleted"})
}
