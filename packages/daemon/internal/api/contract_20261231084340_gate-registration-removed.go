package api

// 20261231084340 gate-registration-removed: `POST /legion/v1/gates/register` (register_gate) answers
// every request 410 ROUTE_REMOVED, as the other removed routes do. Dispatch reads the approval of an
// issue's documents itself, so there is nothing to register: the route reads no body, applies no
// fact, reads nothing of Dispatch and has no success answer. Earlier contracts' request records
// remain readable. The removal changes no key or value of another route.
const gateRegistrationRemovedContract = 20261231084340

func init() {
	registerEntry(contractEntry{id: gateRegistrationRemovedContract, slug: "gate-registration-removed",
		removedRoutes: map[string]int{"POST /legion/v1/gates/register": gateRegistrationRemovedContract}})
}
