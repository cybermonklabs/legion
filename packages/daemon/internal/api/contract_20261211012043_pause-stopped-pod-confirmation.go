package api

// 20261211012043 pause-stopped-pod-confirmation: both routes that record a person's confirmation
// that the workspace of an issue pod no path can read may go (`POST
// /legion/v1/issues/pod-release-confirmation`, the controller's, and `POST
// /legion/v1/operator/issues/pod-release-confirmation`, the operator's) refuse a pod in which a
// project's pause stopped a role, whose recorded stop covers it, while the workflow or a retro
// keeps its pod live, with 409 `POD_PAUSE_STOPPED`, a Failure that records nothing. Only a read of
// every head of such a pod's disk that finds nothing that origin lacks lets the idle release, an
// update round or a launch take it, so none of them uses a confirmation of it. Its left-pod close
// can use one once neither the workflow nor a retro needs the pod. The refusal comes after
// `POD_NOT_NO_READER` and before `POD_IN_TURN`, and no body shape changes. The refusal checks also
// apply to a repeat at the same pod and fence: a newly recorded stop can refuse it while the
// original confirmation stays on file. A stop that is only owed, or that lands after the
// confirmation, is not read at the call: each act reads the stops again. The skew: a daemon older
// than this entry records such a confirmation and answers 200, and no act but the close uses it.
// A client older than it reads the 409 as any other refusal of the route, whose message says why.
const pauseStoppedPodConfirmationContract = 20261211012043

func init() {
	registerEntry(contractEntry{id: pauseStoppedPodConfirmationContract, slug: "pause-stopped-pod-confirmation"})
}
