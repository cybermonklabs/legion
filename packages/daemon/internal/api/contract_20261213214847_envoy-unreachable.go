package api

// 20261213214847 envoy-unreachable: claim views on state and issue-record answers, operator
// claims, and the controller locator gain envoyUnreachable: {since, lastSeen?}. Since dates
// the count's origin, not discovery; lastSeen is absent if no registration was observed.
// The additive mark changes no claim state. Older callers receive neither the mark nor
// its nested times, so their existing readers retain the state they understand.
const envoyUnreachableContract = 20261213214847

func init() {
	registerEntry(contractEntry{
		id: envoyUnreachableContract, slug: "envoy-unreachable",
		bands: []stateNarrowing{{
			contract: envoyUnreachableContract,
			state:    withoutControllerEnvoyUnreachable,
			issue:    withoutEnvoyUnreachable,
			dropped:  "the claim views' and controllerLocator's envoyUnreachable",
		}},
	})
}

func withoutEnvoyUnreachable(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		view.EnvoyUnreachable = nil
		return view
	})
}

func withoutControllerEnvoyUnreachable(state State) (State, bool) {
	if state.ControllerLocator == nil || state.ControllerLocator.EnvoyUnreachable == nil {
		return state, false
	}
	locator := *state.ControllerLocator
	locator.EnvoyUnreachable = nil
	state.ControllerLocator = &locator
	return state, true
}
