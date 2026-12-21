package api

// Design completion replaces gate registration. A call to register a gate receives 410.
// A first worker then waits only for its issue's design report; implementation waits for
// any required approval of the design its task cites.
// State and issue records omit designGate and gatedSteps instead of reporting a gate that
// no longer governs work. Older readers allow both keys to be absent.
const gateRegistrationRemovedContract = 20261221085142

func init() {
	registerEntry(contractEntry{
		id: gateRegistrationRemovedContract, slug: "gate-registration-removed",
		removedRoutes: map[string]int{"POST /legion/v1/gates/register": gateRegistrationRemovedContract},
	})
}
