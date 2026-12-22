package api

// Pod release records include a controller delivery receipt only when the
// database holds one. Readers already accept an absent receipt; the daemon
// does not use a zero outbox ID to represent a notice it never queued.
// State lists the latest waits observed by the pod sweep that need no operator fault.
const optionalControllerPodReleaseReceiptContract = 20261222141838

func init() {
	registerEntry(contractEntry{id: optionalControllerPodReleaseReceiptContract, slug: "optional-controller-pod-release-receipt", bands: []stateNarrowing{{
		contract: optionalControllerPodReleaseReceiptContract, state: withoutPodUpdateWaits, dropped: "podUpdateWaits",
	}}})
}

func withoutPodUpdateWaits(state State) (State, bool) {
	had := len(state.PodUpdateWaits) != 0
	state.PodUpdateWaits = nil
	return state, had
}
