package api

// 20261205210926 merged-new-work-requests: the daemon records a request for new work on an issue
// whose work merged, which entry 20261203053527 defect-request-of-a-person named and which the
// daemon of that entry never recorded. A person's, an operator's or the controller's `todo`; an
// architect's `rerun_child`, or its `release_children` of a parked child; and a person's approval
// of a parked root's spec, on such an issue start one next change of it, whose reason is of kind
// `request` with its role, who asked (`person`, `controller` or `architect`). So the
// `409 DEFECT_REQUEST_OF_A_PERSON` refusal of `POST /legion/v1/defects/withdraw` is now answered:
// the owning architect's withdrawal of a request a person made meets it, and the architect asks the
// person instead. A route that writes such a status in Dispatch records who asked before its write
// (the store's table `own_write_askers`, of migration `20261205184157_request_asker`), so the
// write's event keeps that asker whichever of the event and the route's own record the daemon
// applies first. A write through the operator's grant confirms no never-merged work, since under
// `controller: operator` the controller's agent holds the operator token too: only a person's
// `backlog` in Dispatch does. No request or answer shape of any route changes, and no state key
// arrives.
const mergedNewWorkRequestsContract = 20261205210926

func init() {
	registerEntry(contractEntry{id: mergedNewWorkRequestsContract, slug: "merged-new-work-requests"})
}
