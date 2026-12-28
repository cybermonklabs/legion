package api

// 20261218224358 commit-id-formats: the daemon's issue-record merged-head query includes full
// commit ids of either object format: 40 lower-case hex digits for a SHA-1 repository or 64 for
// a SHA-256 repository. It reads the form from commitid.Pattern. The workspace-work frame's
// mergedHeads already takes either format, including origin-held commits. A shim or launcher
// made before sha256-review-heads refuses a workspace-work or read-unpushed frame carrying a
// 64-digit merged head. When a reader refuses the first read for that width, the daemon asks it
// once more without the SHA-256 heads, retaining the SHA-1 heads. A later read that adds the
// commits origin holds is not asked again when it is refused. A shim that refuses a workspace read
// for a 64-digit side head gives the read to the pod's launcher, which can answer it. Other
// failures, including a refused retry, remain failures. Workspace-read results report the merged
// heads the successful read used. Review assignment and submission take either format from
// sha256-review-heads, not this entry. Why: workspace reads must leave out recorded merged heads
// without preventing an older supported pod from being read. No request or answer shape changes,
// and no value table widens.
const commitIdFormatsContract = 20261218224358

func init() {
	registerEntry(contractEntry{id: commitIdFormatsContract, slug: "commit-id-formats"})
}
