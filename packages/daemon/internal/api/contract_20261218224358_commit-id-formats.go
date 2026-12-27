package api

// 20261218224358 commit-id-formats: the daemon's issue-record merged-head query includes full
// commit ids of either object format: 40 lower-case hex digits for a SHA-1 repository or 64 for
// a SHA-256 repository. It reads the form from commitid.Pattern. The workspace-work frame's
// mergedHeads already takes either format, including origin-held commits. Review assignment
// and submission take either format from sha256-review-heads, not this entry. Why: workspace
// reads must also leave out 64-digit merged heads recorded on the issue. No request or answer
// shape changes, and no value table widens.
const commitIdFormatsContract = 20261218224358

func init() {
	registerEntry(contractEntry{id: commitIdFormatsContract, slug: "commit-id-formats"})
}
