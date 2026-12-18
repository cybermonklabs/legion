package api

// 20261205210926 merged-new-work-requests: the daemon records a request for new work on an issue
// whose work merged, which entry 20261203053527 defect-request-of-a-person named and which the
// daemon of that entry never recorded. A person's, an operator's or the controller's `todo`; an
// architect's `rerun_child`, or its `release_children` of a child whose tree's root is in backlog or icebox; and a person's approval
// of the spec of a root in backlog, on such an issue start one next change of it, whose reason is of kind
// `request` with its role, who asked (`person`, `controller` or `architect`). So the
// `409 DEFECT_REQUEST_OF_A_PERSON` refusal of `POST /legion/v1/defects/withdraw` is now answered:
// the owning architect's withdrawal of a request a person made meets it, and the architect asks the
// person instead. A route that writes such a status in Dispatch records who asked before its write
// (the store's table `own_write_askers`, of migration `20261207090000_request_asker`), with the
// Idempotency-Key it sends the write under, so the write's event keeps that asker whichever of the
// event and the route's own record the daemon applies first. A later write's event or record, and
// the boot's listing, which names no actor, apply that write's own event first, read from the
// issue's Dispatch event log, so an earlier request keeps its asker. No other write takes or
// writes over that asker while the write may still land: a call for another write at that reading
// is answered `409 ISSUE_CHANGED` and sends no status write, a call for the same write sends it
// again under its key, and `set_status` reads the issue first and writes only at the sequence
// Dispatch shows. Where the write that holds the reading no longer waits on Dispatch's answer, that
// `409` first posts a message on the issue that fences it, after which it has landed or never
// lands, so the caller's next reading is past it. A write through the operator's grant confirms
// no never-merged work, since under `controller: operator` the controller's agent holds the
// operator token too: only a person's `backlog` in Dispatch does. `set_status`, `rerun_child` and
// `release_children` answer `500 RECORD_UNAVAILABLE`, writing nothing, where the daemon cannot
// record who asked before the write, and a `502` with Dispatch's own code where Dispatch answers
// the write under its key with `KEY_IN_FLIGHT`, `KEY_REUSED` or `KEY_COMMITTED`; a `KEY_COMMITTED`
// shows only that an earlier request under the key committed, not whether its status was written.
// Every answer that leaves the write unsettled, so that its row stands, is answered as a write
// that may have landed: a 5xx, a 408 or a 429, an answer lost or naming no key back,
// `KEY_IN_FLIGHT`, `KEY_REUSED`, a fresh refusal of a write sent again under its key, and
// `KEY_COMMITTED`. Its answer carries Dispatch's code, or `DISPATCH_FAILED` where it names none,
// `409` for an `ISSUE_CHANGED` and `502` otherwise; its text says the write may have landed (a
// `KEY_COMMITTED`'s says that an earlier request under its key committed, which alone does not show
// whether the status was written), claims neither that Dispatch refused it nor that nothing was
// written, names, for `release_children`, each child the request wrote todo before it, and tells
// the caller to read the issue again before deciding again, since the same call at the same
// reading, where Dispatch still shows that reading, sends the same write again under its key; and
// its log line is the one of a write whose outcome the daemon cannot tell. `set_status`'s read
// before its write that fails is answered `502` naming that read, with its code or
// `DISPATCH_FAILED`. An acceptance's write back that Dispatch leaves unsettled is named in
// `sign_off`'s and `close_root`'s answer as one that may have landed, and the act's set-back stands;
// a fence of another status write that holds an acceptance's reading, and a read after such a
// reading, that fail are answered `502 DISPATCH_FAILED` naming that fence or that read.
// The record of a route's own write now also reads the issue's Dispatch event log, so `set_status`
// and `rerun_child` answer a failed preparation of that record `502 DISPATCH_FAILED` where they
// answered `502 REPOSITORY_READ_FAILED`, and `release_children` logs that code. No request or
// answer shape of any route changes, and no state key arrives.
const mergedNewWorkRequestsContract = 20261205210926

func init() {
	registerEntry(contractEntry{id: mergedNewWorkRequestsContract, slug: "merged-new-work-requests"})
}
