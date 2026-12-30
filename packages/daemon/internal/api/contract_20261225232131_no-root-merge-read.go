package api

// 20261225232131 no-root-merge-read: the daemon serves `admission.held` no row whose `reason` is
// `root_merge_read`, and `GET /legion/v1/issues/{key}/record` names no merge-read wait. The daemon
// makes no GitHub read to decide its workflow, so the outbox kind `merge_read` and the row it kept
// standing on a closed root are gone, and with them the record field that read whether such a row
// stood. No key moves and no route moves: `admission.held` keeps its shape, and `reason` keeps the
// enumeration 20261220050804 gave it, `root_merge_read` among the words a caller may be served.
// This entry removes no word from that enumeration, so a caller's value strip is unchanged and a
// reader that admits the word still admits it; the daemon produces it no more. An issue that read
// `root_merge_read` reads the word its other terms give it, `tree_closed` where its root lingers.
// 20261220050804's stand-in of that word for callers below it (shaping.go's heldReasonStandIn)
// goes with the word; the stand-ins of the other words stand. The change ships no store migration.
const noRootMergeReadContract = 20261225232131

func init() {
	registerEntry(contractEntry{id: noRootMergeReadContract, slug: "no-root-merge-read"})
}
