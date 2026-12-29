package api

// 20261221084027 retry-or-escalate-removed: `POST /legion/v1/phase/retry` answers older plugins
// with 410 ROUTE_REMOVED, as the removed child route does. It reads no body, applies no fact and
// has no success answer. A new plugin does not call it: the architect asks the controller with
// `escalate`, and the controller or operator can retry the worker by claim. Earlier contracts'
// request records remain readable. The removal changes no key or value of another route.
const retryOrEscalateRemovedContract = 20261221084027

func init() {
	registerEntry(contractEntry{
		id: retryOrEscalateRemovedContract, slug: "retry-or-escalate-removed",
		removedRoutes: map[string]int{"POST /legion/v1/phase/retry": retryOrEscalateRemovedContract},
	})
}
