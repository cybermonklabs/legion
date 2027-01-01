package api

// 20261220172023 sha256-defect-heads: `POST /legion/v1/defects/report` takes the head of a pull
// request in a SHA-256 repository, a whole lower-case commit id as GitHub names it, beside a
// SHA-1 repository's (commitid.Valid), and records it as it records a SHA-1 head (migration
// `20261221053340_defect_head_sha256`, which is no part of this number, widens the defects
// table's check to match); any other text, an id cut short or in upper case included, is still
// `400 DEFECT_HEAD_REQUIRED`. pi-shared's report_defect sends a SHA-256 head from this entry on,
// and refuses it below, where the daemon would answer that 400. Why: Legion records the pull
// requests an issue links in a SHA-256 repository, and a role can see a defect at one of their
// heads.
// This entry changes only defect reporting. It does not change review assignments or workspace reads.
const sha256DefectHeadsContract = 20261220172023

func init() {
	registerEntry(contractEntry{id: sha256DefectHeadsContract, slug: "sha256-defect-heads"})
}
