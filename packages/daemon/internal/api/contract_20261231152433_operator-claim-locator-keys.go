package api

import (
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// 20261231152433 operator-claim-locator-keys: the claim the operator's claim routes answer
// (`api.OperatorClaim.Locator`, each claim of `GET /legion/v1/operator/claims` and the claim of
// every other operator claim route) leaves out `locator.sandbox.taskRepository` for a caller that
// states no contract or one below entry 20261226215213 (locator-task-repository), and
// `locator.outsideTask` for a caller that states no contract or one below entry 20261231133701
// (locator-outside-task) (`operatorClaimLocator`). A caller at or above an entry is served its
// key as before.
//
// Why: those two entries left the operator's claim routes whole, on the ground that the operator's
// own `legion` of the same release reads the keys, and no band narrows these routes. A `legion`
// released before its operator commands stated their contract (until #14617) sends no
// `Legion-Plugin-Contract` and reads each claim with a strict decoder, and so does the release an
// operator rolls back to, which states its contract but names neither key or only the first: one
// claim with such a key made the whole list unreadable. No route, no request field and no key of
// any other answer moves.
const operatorClaimLocatorKeysContract = 20261231152433

func init() {
	registerEntry(contractEntry{id: operatorClaimLocatorKeysContract, slug: "operator-claim-locator-keys"})
}

// operatorClaimLocator is the locator a caller of the operator's claim routes is served: it leaves
// out each key, and the locator of a claim in an actor (entry 20270101132254, actor-runtime), that
// arrived at an entry above the caller's stated contract, and all of them for a caller that states
// none.
func operatorClaimLocator(r *http.Request, locator *runtime.Locator) *runtime.Locator {
	contract, stated := statedContract(r)
	if !stated || contract < entryNumber(locatorTaskRepositoryContract) {
		locator = locatorWithoutTaskRepository(locator)
	}
	if !stated || contract < entryNumber(locatorOutsideTaskContract) {
		locator = locatorWithoutOutsideTask(locator)
	}
	if !stated || contract < entryNumber(actorRuntimeContract) {
		locator = locatorWithoutActor(locator)
	}
	if !stated || contract < entryNumber(locatorPreparedOnContract) {
		locator = locatorWithoutPreparedOn(locator)
	}
	return locator
}
