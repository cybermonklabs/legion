package api

// 20261220091612 pause-stopped-pod-confirmation: both routes that record a person's confirmation
// that the workspace of an issue pod no path can read may go (`POST
// /legion/v1/issues/pod-release-confirmation`, the controller's, and `POST
// /legion/v1/operator/issues/pod-release-confirmation`, the operator's) record valid consent and
// answer 200 with the unchanged records body. If a recorded pause stop covers the pod while the
// workflow or a retro keeps it live, they add one `Legion-Pod-Release-Warning` header and log the
// would-be refusal `POD_PAUSE_STOPPED`, the issue, pod, confirmation and whether it was recorded
// or already existed. The header says that idle release, update round and launch cannot use this
// confirmation; only a later left-pod close may use it once the issue has left the workflow and
// no retro holds the pod. It points to
// `docs/kubernetes/carrying-unpushed-work-out-of-an-issues-pod.md`, `Carrying unpushed work out of
// an issue's pod`, to preserve work. All pre-existing refusals still apply before warning-success.
// Repeats at the same pod and fence return the original record and any applicable warning again.
// Owed-only stops do not warn, and every act keeps its own safety fences, including for stops
// recorded after confirmation. There is no automatic later enforcement. An older client may
// ignore the header and still parse the unchanged 200 response; no JSON field is added.
const pauseStoppedPodConfirmationContract = 20261220091612

func init() {
	registerEntry(contractEntry{id: pauseStoppedPodConfirmationContract, slug: "pause-stopped-pod-confirmation"})
}
