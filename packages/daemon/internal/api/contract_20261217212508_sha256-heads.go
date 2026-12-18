package api

// 20261217212508 sha256-heads: POST /legion/v1/defects/report and POST /legion/v1/reviews/assign
// take as head a whole commit id of either object format GitHub names a repository's objects in:
// 40 lowercase hexadecimal digits for SHA-1, as before, or 64 for SHA-256, which they refused
// with DEFECT_HEAD_REQUIRED and INVALID_HEAD. Each other head they refused they still refuse, with
// the same code and status, and each message now names both lengths. Every head an earlier client
// sends is one they take, so DaemonAPIFloor does not move.
const sha256HeadsContract = 20261217212508

func init() {
	registerEntry(contractEntry{id: sha256HeadsContract, slug: "sha256-heads"})
}
