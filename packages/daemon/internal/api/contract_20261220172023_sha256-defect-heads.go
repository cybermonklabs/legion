package api

// 20261220172023 sha256-defect-heads: `POST /legion/v1/defects/report` takes the head of a pull
// request in a SHA-256 repository, a whole commit id of 64 lowercase hex digits as GitHub names
// it, beside a SHA-1 repository's 40 (commitid.Valid), and records it as it records a 40-digit
// one (migration `20261221053340_defect_head_sha256`, which is no part of this number, widens the
// defects table's check to match); any other length and upper case are still `400
// DEFECT_HEAD_REQUIRED`. pi-shared's report_defect sends a 64-digit head from this entry on, and
// refuses it below, where the daemon would answer that 400. Why: Legion records the pull requests
// an issue links in a SHA-256 repository (theorem-labs/verified-software-internal), and a role can
// see a defect at one of their heads. No other route, request, key or value moves in this entry.
// Review assignment and submission take 64-digit heads from sha256-review-heads. The workspace-work
// frame's mergedHeads takes either format, including origin-held commits; commit-id-formats
// also includes 64-digit heads in the daemon's issue-record merged-head query.
const sha256DefectHeadsContract = 20261220172023

func init() {
	registerEntry(contractEntry{id: sha256DefectHeadsContract, slug: "sha256-defect-heads"})
}
