package api

import "github.com/cybermonklabs/legion/packages/daemon/internal/runtime"

// 20261226215213 locator-task-repository: every claim view of `GET /legion/v1/state` and of `GET
// /legion/v1/issues/{key}/record` (`api.ClaimView.Locator`), and the claim the operator's claim
// routes answer (`api.OperatorClaim.Locator`), gain `locator.sandbox.taskRepository`: the
// repository a task pod was launched for, `owner/name`
// (`runtime.SandboxLocator.TaskRepository`). The sandbox runtime writes it on the locator of a
// pod it launches for a task of another issue's repository and on no other pod
// (runtime/sandbox/relaunch.go), and the supervisor reads it back as the claim's working
// repository when it adopts that pod's process (supervise.Machine.AdoptTaskProcess). The field
// arrived with the task-taking work (#13811) and no entry recorded it, so each caller's record
// said the claim views carried no such key while the daemon could write it.
//
// Why: a reader of an older contract parses a claim view with a strict schema and refuses the
// whole body for a key it does not name, so a caller whose contract (the one it states, else the
// daemon's own) is below this entry is served every claim view of both state routes without the
// key (the entry's band, `withoutLocatorTaskRepository`). The operator's claim routes leave the
// key out for a caller that states no contract or one below this entry since entry
// 20261231152433 (operator-claim-locator-keys). The value is a repository's `owner/name`, which
// no reader enumerates, so the entry adds no enumerated field.
// `packages/contracts/src/legion-api.ts` mirrors the key on the locator's sandbox member,
// optional and a non-empty string. No route, no request field and no other key or value of any
// answer moves.
const locatorTaskRepositoryContract = 20261226215213

func init() {
	registerEntry(contractEntry{
		id: locatorTaskRepositoryContract, slug: "locator-task-repository",
		bands: []stateNarrowing{{
			contract: locatorTaskRepositoryContract, issue: withoutLocatorTaskRepository,
			dropped: "the claim views' locator.sandbox.taskRepository",
		}},
	})
}

func withoutLocatorTaskRepository(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		view.Locator = locatorWithoutTaskRepository(view.Locator)
		return view
	})
}

func locatorWithoutTaskRepository(locator *runtime.Locator) *runtime.Locator {
	if locator == nil || locator.Sandbox == nil || locator.Sandbox.TaskRepository == "" {
		return locator
	}
	narrowed := *locator
	sandbox := *narrowed.Sandbox
	sandbox.TaskRepository = ""
	narrowed.Sandbox = &sandbox
	return &narrowed
}
