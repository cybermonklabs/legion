package api

// 20261224171419 pod-slot-credentials: The worker image must copy each slot's files from the issue pod's one credential projection and accept later credential refreshes on the slot's worker stream. An earlier launcher needs the individual mounts, so it cannot start a pod of this layout. The existing image probe pairs the worker image with the daemon by their contract. The floor does not change; kept pods continue to use the layout they were built with.
const podSlotCredentialsContract = 20261224171419

func init() {
	registerEntry(contractEntry{id: podSlotCredentialsContract, slug: "pod-slot-credentials"})
}
