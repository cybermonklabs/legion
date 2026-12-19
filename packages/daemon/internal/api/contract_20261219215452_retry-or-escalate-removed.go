package api

// 20261219215452 retry-or-escalate-removed: the architect's retry_or_escalate goes. `POST
// /legion/v1/phase/retry` reads no body, applies no fact and answers every call `410
// ROUTE_REMOVED` with a reason that says what the architect does instead (removedRetryRoute):
// ask the controller with `escalate`, whose retry or fresh session starts a failed worker again.
// `api.PhaseRetryRequest` and its empty answer go, and RemovedRoutes declares the route removed at
// this entry, so the record of this entry and of every later one holds no body for it. The
// `legion` tool loses the operation and `@legion/pi-shared`'s `LegionDaemonClient` loses its
// call. Why: a failed claim holds no task any more (R42: only a gone role or model refuses a
// start), and an escalated hold was a failed claim's hold sent to the controller, so the decision
// has no task to act on. A plugin below this entry still offers the operation, and on a daemon at
// this entry its call gets the refusal as its result, as for the child route that
// childRouteRemovedContract removed. `issues.*.holdReason` keeps `escalated` in its domain, since
// a daemon below this entry may still serve it, and this daemon serves it on no issue. No other
// route, request, key or value moves.
const retryOrEscalateRemovedContract = 20261219215452

func init() {
	registerEntry(contractEntry{
		id: retryOrEscalateRemovedContract, slug: "retry-or-escalate-removed",
		removedRoutes: map[string]int{"POST /legion/v1/phase/retry": retryOrEscalateRemovedContract},
	})
}
