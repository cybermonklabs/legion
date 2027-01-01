package api

import "github.com/cybermonklabs/legion/packages/daemon/internal/runtime"

// 20261231133701 locator-outside-task: every claim view of `GET /legion/v1/state` and of `GET
// /legion/v1/issues/{key}/record` (`api.ClaimView.Locator`), and the claim the operator's claim
// routes answer (`api.OperatorClaim.Locator`), gain `locator.outsideTask`: `true` on the locator
// of a worker the runtime launched for a task of another issue, such as a task a team took with
// Take (`runtime.Locator.OutsideTask`). The tmux runtime (runtime/tmux/spawn.go) and the sandbox
// runtime (runtime/sandbox/relaunch.go) write it on that worker's locator from the launch's task
// scope, and the GitHub credential renewal reads it to mint for the original task's repository
// and role (appauth.Bundles.ReadOutsideTask). The key is left out where it is false. It arrived
// with the repository access of a taken task and no entry recorded it, so each caller's record
// said the claim views carried no such key while the daemon could write it.
//
// Why: a reader of an older contract parses a claim view with a strict schema and refuses the
// whole body for a key it does not name, so a caller whose contract (the one it states, else the
// daemon's own) is below this entry is served every claim view of both state routes without the
// key (the entry's band, `withoutLocatorOutsideTask`). The operator's claim routes leave the key
// out for a caller that states no contract or one below this entry since entry 20261231152433
// (operator-claim-locator-keys). The value is a boolean, which no reader enumerates, so the entry
// adds no enumerated field. `packages/contracts/src/legion-api.ts`
// mirrors the key on both members of the locator, optional and a boolean. No route, no request
// field and no other key or value of any answer moves.
const locatorOutsideTaskContract = 20261231133701

func init() {
	registerEntry(contractEntry{
		id: locatorOutsideTaskContract, slug: "locator-outside-task",
		bands: []stateNarrowing{{
			contract: locatorOutsideTaskContract, issue: withoutLocatorOutsideTask,
			dropped: "the claim views' locator.outsideTask",
		}},
	})
}

func withoutLocatorOutsideTask(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		view.Locator = locatorWithoutOutsideTask(view.Locator)
		return view
	})
}

func locatorWithoutOutsideTask(locator *runtime.Locator) *runtime.Locator {
	if locator == nil || !locator.OutsideTask {
		return locator
	}
	narrowed := *locator
	narrowed.OutsideTask = false
	return &narrowed
}
