package api

// 20261220030156 linger-and-promotion-deleted: a tree no longer lingers after its root leaves the
// workflow, and no member is handed over to a root of its own when the tree closes
// (dispatch://INFRA-3570). A root's done closes its tree at once; a root's backlog, icebox or
// triage parks the tree until the root comes back or closes. So `GET /legion/v1/state` and the
// issue record serve no issue `lingerUntil` from this entry. A caller below it is served
// `lingerUntil` as the Unix epoch on each root at phase done, whose tree has left the workflow,
// closed or parked (withLingerUntil): such a caller reads the key's presence as a tree whose held
// issues carry no `holdReason`, which stays true. `GET /legion/v1/settings` serves
// no `linger_hours`, and the daemon warns of the key in legion.yaml and ignores it. The refusal of
// a request on a tree whose root has left the workflow (stop_task, register_plan, the defect
// calls) is `409 TREE_LEFT_WORKFLOW`, which was `409 TREE_LINGERING`, and report_defect of an issue
// that closed itself, the closed root among them, stays `409 DEFECT_ISSUE_CLOSED`. Every plugin
// reads a refusal's code as text, so DaemonAPIFloor does not move.
const lingerAndPromotionDeletedContract = 20261220030156

func init() {
	registerEntry(contractEntry{
		id: lingerAndPromotionDeletedContract, slug: "linger-and-promotion-deleted",
		standIns: []standIn{{contract: lingerAndPromotionDeletedContract, issue: withLingerUntil}},
	})
}
