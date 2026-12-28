package api

// 20261220172023 sha256-defect-heads: `POST /legion/v1/defects/report` takes the head of a pull
// request in a SHA-256 repository, a whole commit id of 64 lowercase hex digits as GitHub names
// it, beside a SHA-1 repository's 40 (commitid.Valid), and records it as it records a 40-digit
// one (migration `20261221053340_defect_head_sha256`, which is no part of this number, widens the
// defects table's check to match); any other length and upper case are still `400
// DEFECT_HEAD_REQUIRED`. pi-shared's report_defect sends a 64-digit head from this entry on, and
// refuses it below, where the daemon would answer that 400. Why: Legion records the pull requests
<<<<<<< 8958ed3aa09a8f4455593fa862403b9818efe757^1
// an issue links in a SHA-256 repository (theorem-labs/verified-software-internal), and a role can
// see a defect at one of their heads. No other route, request, key or value moves in this entry.
// Review assignment and submission take 64-digit heads from sha256-review-heads. The workspace-work
// frame's mergedHeads takes either format, including origin-held commits; commit-id-formats
// also includes 64-digit heads in the daemon's issue-record merged-head query.
=======
// an issue links in a SHA-256 repository, and a role can
// see a defect at one of their heads. No other route, request, key or value moves: the review
// assignment's head stays 40 digits (`400 INVALID_HEAD`; reviewround.IsHead says why), and the
// merged heads a workspace read is sent stay 40 digits, since the workspace read is jj's in the
// issue's SHA-1 clone.
>>>>>>> 8958ed3aa09a8f4455593fa862403b9818efe757^2
const sha256DefectHeadsContract = 20261220172023

func init() {
	registerEntry(contractEntry{id: sha256DefectHeadsContract, slug: "sha256-defect-heads"})
}
