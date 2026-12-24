package api

// 20261224054716 started-root-close: a root architect ends its own root after its work started,
// where its work folded into another open issue, already merged, or needed no change: before, every
// such root was refused `409 CLOSE_AFTER_PHASE_STARTED` or `409 CLOSE_AFTER_MERGE`, and only a
// person could end it. `POST /legion/v1/roots/close` takes an optional `carrier`, the key of the
// open issue the root folds into (`400 INVALID_CARRIER` where it is no issue key). A close that
// names a carrier, at any phase, is refused `409 CLOSE_CARRIER_INVALID` unless the carrier is
// another issue of the root's project that the daemon has read from Dispatch, whose Dispatch status
// is not done, retro or icebox, and that the daemon does not record as closed or leaving the
// workflow, as it records a carrier that closed folded into this root before Dispatch shows it.
// Such a close is refused `409 CLOSE_DEPENDENTS_OPEN` while an open issue of the root's own project
// is blocked_by the root, whose done would start it before the carrier is done; the words name each
// such issue and the blocker moves that put it onto the carrier, or, where the carrier itself is
// blocked_by the root, the removal of that blocker. A dependent in another project is not checked,
// since the daemon keeps no current copy of another project's issues; that project's daemon sees the close at its next
// re-read. Both are judged from the record before any read. For a root past its first phase, held,
// or on a next change, the route reads each branch of its plan on GitHub before it writes anything,
// as it read a held root's before: the commits the branch holds that the default branch lacks,
// whether the default branch holds the branch's changes by content, its head, and the pull requests
// open on it (`502 CLOSE_BRANCHES_UNREAD` where GitHub does not answer). A branch whose head the
// head of the root's recorded merge holds counts as merged, as a squash merge leaves the branch it
// merged and each task branch made at a commit of it. Such a root closes only where, with a carrier
// or without, no branch of its plan holds commits whose changes the default branch lacks, no pull
// request of its tree is open in the record or on GitHub, no worker of its tree is in a turn, no
// issue beneath it is in the workflow and no Dispatch child of it is open, it does not hold the
// label `person-request` and no defect of it is open; and where it names a carrier, its work
// merged, or no pull request of its tree was ever opened. Each other such close is refused
// `409 CLOSE_AFTER_PHASE_STARTED`, `409 CLOSE_AFTER_MERGE` for a merged root, or
// `409 CLOSE_BRANCHES_UNREAD` where the read misses a branch, with words that name what is in the
// way. The close posts "Closed by its architect <when>: <reason>", where <when> is "before its first
// phase", "before its work ran", "after its work started", "after its work merged" or "after its
// work started, with no pull request ever opened", and a named carrier adds ", folded into
// dispatch://<carrier>" to <when> and posts on the carrier "dispatch://<root> was closed by its
// architect, folded into this issue, which carries its requirement now: <reason>";
// `400 CLOSE_REASON_TOO_LONG` measures the longest comment the close can post. It writes `done` and
// lingers the tree as every close_root does. A plugin below this entry sends no carrier. No answer
// shape changes.
const startedRootCloseContract = 20261224054716

func init() {
	registerEntry(contractEntry{id: startedRootCloseContract, slug: "started-root-close"})
}
