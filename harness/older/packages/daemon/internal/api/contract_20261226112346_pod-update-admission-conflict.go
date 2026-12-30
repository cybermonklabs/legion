package api

// 20261226112346 pod-update-admission-conflict: `POST /legion/v1/issues/pod-update` answers
// `409 POD_UPDATE_ADMISSION_CONFLICT` when an issue's selection in `codex_issues` disagrees with
// its recorded admission. The refusal says which selection restores agreement.
// It answers `409 POD_UPDATE_DISK_INCOMPATIBLE` when the daemon reads the pod the request
// checks as the issue's current pod and the configured storage class or size cannot reuse that
// pod's retained scoped disk. A pod that is gone or cannot be read gives no disk refusal.
// Neither request opens a new round, replaces the pod or deletes its disk,
// but either can end a round that is already open.
// An independent deletion can still end the pod.
// If the issue has no live claim the route answers `404 NO_CLAIM`, including an issue selected
// before admission. If the claims run no worker the round can ask and hold no round to return, it
// answers `404 NO_POD`. A failed claim or admission read answers `500 POD_UPDATE_FAILED`.
// These refusals carry the existing failure shape.
//
// `POST /legion/v1/operator/claims` answers 409 in its existing claim refusal shape
// if scoped Codex admission disagrees with the selected issue when opening the
// tree or admitting the claim. A failed admission read still answers 500.
//
// When the receiving claim has a recorded working repository, `POST /legion/v1/claims/task`
// uses it for the checkout in generated worker resume and owner tasks.
// When the pod's workspace is known, the answer follows its native or virtual layout.
// This gives an issue admitted under `codex_issues` its retained native checkout even
// when its repository defaults to virtual.
const podUpdateAdmissionConflictContract = 20261226112346

func init() {
	registerEntry(contractEntry{id: podUpdateAdmissionConflictContract, slug: "pod-update-admission-conflict"})
}
