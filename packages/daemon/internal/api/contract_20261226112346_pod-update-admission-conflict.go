package api

// 20261226112346 pod-update-admission-conflict: `POST /legion/v1/issues/pod-update` answers
// `409 POD_UPDATE_ADMISSION_CONFLICT` when an issue's selection in `codex_issues` disagrees with
// its recorded admission. The refusal says which selection restores agreement and opens no round.
// It answers `409 POD_UPDATE_DISK_INCOMPATIBLE` when the current scoped pod keeps a disk
// that the configured storage class or size cannot reuse. The refusal preserves the pod
// and disk and opens no round.
// If the issue has no live claim the route answers `404 NO_CLAIM`, including an issue selected
// before admission. If the claims run no worker the round can ask and hold no round to return, it
// answers `404 NO_POD`. A failed claim or admission read answers `500 POD_UPDATE_FAILED`.
// These refusals carry the existing failure shape.
//
// `POST /legion/v1/operator/claims` answers 409 in its existing claim refusal shape
// if scoped Codex admission disagrees with the selected issue when opening the
// tree or admitting the claim. A failed admission read still answers 500.
const podUpdateAdmissionConflictContract = 20261226112346

func init() {
	registerEntry(contractEntry{id: podUpdateAdmissionConflictContract, slug: "pod-update-admission-conflict"})
}
