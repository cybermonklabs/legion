package api

// 20261215125644 claim-registration-view: every claim view of `GET /legion/v1/state` and of `GET
// /legion/v1/issues/{key}/record` (`api.ClaimView`) whose claim's process a machine watches for
// registration gains three keys: `registrationDeadline`, when the daemon retires and relaunches
// that process if its agent has not registered and said it is ready by then; `launchFailures`, how
// many of the claim's launches failed since its agent was last ready or the claim was last retried,
// zero included (a production check's retry of a claim whose launches ran out keeps it one short
// of the limit); and `launchFailureLimit`, `launch_failure_limit`, the count at which the claim
// fails. The deadline and the limit are the machine's (supervise.RegistrationWatch, which the
// machine publishes beside its view): from the launch, the base bound with the runtime's
// provisioning bound beside it; from the shim's first hello, the base bound alone; from the
// agent's registration, the base bound again. The count is the stored claim's
// (supervise.Budgets.LaunchFailures). The daemon lays a deadline over a claim view only where the
// stored claim records the incarnation the deadline watches (WithRegistrations), so a deadline of
// another launch of the claim never shows on it. All three are absent while no deadline is armed:
// a launch that waits in the pacing or for its pod's start, an agent that said it is ready, and a
// claim that records no process. Why: a reader of a starting agent sees when the daemon gives up on
// it and how many more launches it has, which the state did not show; until now only the operator's
// claim routes showed the count, and only the failure record of a claim that had already failed.
// A caller whose contract (the one it states, else its pod's) is below this entry is served each
// claim view without the three keys (the entry's band, `withoutRegistrationView`), since a reader
// of an older contract parses the issue with a strict schema and would refuse the whole body for a
// key it does not name. The observed view (`?view=observed`) carries each claim's state alone and
// none of them. `packages/contracts/src/legion-api.ts` mirrors the three keys, each optional. No
// route, no request, no enumerated field and no other key or value of any answer moves.
//
// PluginFloor names this entry, the newest of its release (the integration ruling that the floor
// names the release's newest entry): a session whose plugin speaks a contract below it is
// relaunched onto the current plugin rather than served. No release carries a plugin at any entry
// of this release below it.
const claimRegistrationViewContract = 20261215125644

func init() {
	registerEntry(contractEntry{
		id: claimRegistrationViewContract, slug: "claim-registration-view",
		bands: []stateNarrowing{{
			contract: claimRegistrationViewContract, issue: withoutRegistrationView,
			dropped: "the claim views' registrationDeadline, launchFailures and launchFailureLimit",
		}},
	})
}

// withoutRegistrationView is issue with no claim view carrying the three keys
// claimRegistrationViewContract added to the state's routes; nothing else of that contract is on
// them.
func withoutRegistrationView(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		view.RegistrationDeadline, view.LaunchFailures, view.LaunchFailureLimit = nil, nil, 0
		return view
	})
}
