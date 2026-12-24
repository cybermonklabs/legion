package api

// 20261224054716 started-root-close: a root architect ends its own root after its work started,
// where its work moved into another issue, already merged, or needed no change: before, every such
// root was refused `409 CLOSE_AFTER_PHASE_STARTED` or `409 CLOSE_AFTER_MERGE`, and only a person
// could end it. `POST /legion/v1/roots/close` takes an optional `carrier`, the key of the issue that
// carries the root's work (`400 INVALID_CARRIER` where it is no issue key). A root past its first
// phase, held after its work ran, or merged closes where no worker of its tree is in a turn, no pull
// request of its tree is open, no issue beneath it is in the workflow and no Dispatch child of it is
// open, it does not hold the label `person-request`, no defect of it is open, and its work merged,
// a carrier is named, or no pull request of its tree was ever opened. Each other such close is
// refused `409 CLOSE_AFTER_PHASE_STARTED`, or `409 CLOSE_AFTER_MERGE` for a merged root, naming what
// is in the way. A named carrier must be another issue of the root's project, that the daemon has
// read from Dispatch and that is not in icebox; else the close is refused `409 CLOSE_CARRIER_INVALID`.
// The close posts "Closed by its architect <when>: <reason>", where <when> is "before its first
// phase", "before its work ran", "after its work started", "after its work merged" or "after its
// work started, with no pull request ever opened", and a named carrier adds ", folded into
// dispatch://<carrier>"; it writes `done` and lingers the tree as every close_root does. A plugin
// below this entry sends no carrier, and its closes are judged as they were except that a started
// root it closes may be taken where nothing above stands in the way. No answer shape changes.
const startedRootCloseContract = 20261224054716

func init() {
	registerEntry(contractEntry{id: startedRootCloseContract, slug: "started-root-close"})
}
