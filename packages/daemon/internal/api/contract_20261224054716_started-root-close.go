package api

// 20261224054716 started-root-close: a root architect ends its own root after its work started,
// where its work moved into another issue, already merged, or needed no change: before, every such
// root was refused `409 CLOSE_AFTER_PHASE_STARTED` or `409 CLOSE_AFTER_MERGE`, and only a person
// could end it. `POST /legion/v1/roots/close` takes an optional `carrier`, the key of the issue that
// carries the root's work (`400 INVALID_CARRIER` where it is no issue key). For a root past its
// first phase, held, or on a next change, the route reads each branch of its plan on GitHub before
// it writes anything, as it read a held root's before: the commits the branch holds that the
// default branch lacks, whether the default branch holds the branch's changes by content, its head,
// and the pull requests open on it (`502 CLOSE_BRANCHES_UNREAD` where GitHub does not answer). Such
// a root closes where no worker of its tree is in a turn, no pull request of its tree is open in the
// record or on GitHub, no issue beneath it is in the workflow and no Dispatch child of it is open,
// it does not hold the label `person-request`, no defect of it is open, and one of these holds: a
// carrier is named and no open issue is blocked_by the root; its work merged; or no pull request of
// its tree was ever opened. Without a carrier, a branch holding changes the default branch lacks is
// refused. Each other such close is refused `409 CLOSE_AFTER_PHASE_STARTED`, `409 CLOSE_AFTER_MERGE`
// for a merged root, or `409 CLOSE_BRANCHES_UNREAD` where the read misses a branch, naming what is
// in the way. A named carrier must be another issue of the root's project that the daemon has read
// from Dispatch, not in icebox, and, where it is done, with a merge of its own recorded; else the
// close is refused `409 CLOSE_CARRIER_INVALID`. The close posts "Closed by its architect <when>:
// <reason>", where <when> is "before its first phase", "before its work ran", "after its work
// started", "after its work merged" or "after its work started, with no pull request ever opened",
// and a named carrier adds ", folded into dispatch://<carrier>" and the words of each branch whose
// changes the default branch lacks; it writes `done` and lingers the tree as every close_root does.
// A plugin below this entry sends no carrier. No answer shape changes.
const startedRootCloseContract = 20261224054716

func init() {
	registerEntry(contractEntry{id: startedRootCloseContract, slug: "started-root-close"})
}
