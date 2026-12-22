package api

// Pod release records include a controller delivery receipt only when the
// database holds one. Readers already accept an absent receipt; the daemon
// does not use a zero outbox ID to represent a notice it never queued.
const optionalControllerPodReleaseReceiptContract = 20261222141838

func init() {
	registerEntry(contractEntry{id: optionalControllerPodReleaseReceiptContract, slug: "optional-controller-pod-release-receipt"})
}
