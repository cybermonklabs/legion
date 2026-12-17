package api

// 20261217215649 sha256-defect-heads: `POST /legion/v1/defects/report` takes the head of a pull
// request in a SHA-256 repository, a whole commit id of 64 lowercase hex digits as GitHub names
// it, beside a SHA-1 repository's 40 (commitid.Valid), and records it as it records a 40-digit
// one (migration `20261217212751_defect_head_sha256`, which is no part of this number, widens the
// defects table's check to match); any other length and upper case are still `400
// DEFECT_HEAD_REQUIRED`. pi-shared's report_defect sends a 64-digit head from this entry on, and
// refuses it below, where the daemon would answer that 400. Why: Legion records the pull requests
// an issue links in a SHA-256 repository (theorem-labs/verified-software-internal), and a role can
// see a defect at one of their heads. No other route, request, key or value moves: the review
// assignment's head stays 40 digits (`400 INVALID_HEAD`), since a reviewer's launch reads its
// commits through the review object store, which is a SHA-1 repository (reviewround.IsHead), and
// the merged heads a workspace read is sent stay 40 digits, since the workspace read is jj's in
// the issue's SHA-1 clone.
const sha256DefectHeadsContract = 20261217215649

func init() {
	registerEntry(contractEntry{id: sha256DefectHeadsContract, slug: "sha256-defect-heads"})
}
