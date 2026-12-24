package api

// 20261201105125 retro-beside-merge: for a run that walks the retro beside the merge, the pass of
// its task's last step moves the issue into `merging` and gives the implementer the retro as a task
// of no phase beside the merger, and `POST /legion/v1/handoff/complete` takes that retro's report
// while its issue stands in `merging` or is held from it (`phase: held`, `heldFrom: merging`, where
// a failed merger's claim leaves it), and after the merge while the issue waits in `verifying` for
// its close on its checks, where the retro goes on (record.RetroTaskHolds). A completion from the
// implementer's claim that serves the
// retro beside the merge (the task of no phase that the retro's start row carries,
// supervise.Claim.ServingRetro) is that retro's report, as the report of the retro after a close is
// (20261126014218): answered 200 with the empty body (`HandoffCompleteResponse`) and recorded as
// `intake.RetroReport`, with no status write and no read of GitHub. It carries `summary`,
// `planRating` and `planReason` and no verdict. A `commit`, `handoffId` and `handoffVersion` in it
// are taken and ignored: nothing records them, so the report of a plugin of the release before,
// whose `legion` tool reads the implementer in `merging` as in its retro and sends the `@-` its
// workspace stands on, and reads the implementer held from merging as in implementing and sends
// the implement record's handoff id, version and head, is answered as the report of a plugin at
// this contract, which sends none of them. The daemon and the plugins do not deploy together, and
// a refusal of those fields would end each such retro at its bound with no rating. A move of the
// issue out of `merging` back into its steps stops an open retro beside the merge
// (`record.RetroEndReturn`), and so does the start of a next change of the issue, which takes it
// out of `verifying` into a new generation (`record.RetroEndNextChange`); a late report of such a
// retro is refused `409 RETRO_NOT_OPEN`, naming the stop. `400 RETRO_COMMIT_UNEXPECTED` and
// `409 HANDOFF_RECORD_MISMATCH` still refuse a commit and
// a handoff record in the report of a retro after a close, whose issue is out of the workflow, and
// every other refusal of a retro's report stays as 20261126014218 lists it.
//
// No shape moves, so the entry adds no row to a table the daemon serves from: the request and the
// answer keep their schemas, and the codes are values of a refusal's `code`, which no reader
// enumerates. The number moves for the skew. A plugin at this contract or later posts the
// implementer's completion with a rating and no verdict on an issue in `merging`, or held from it,
// with no commit, which a daemon below it reads as the implementer's phase completion and refuses
// `400 MISSING_FIELD` for its commit, so the boot gate holds the daemon and the plugin to one
// number.
const retroBesideMergeContract = 20261201105125

func init() {
	registerEntry(contractEntry{id: retroBesideMergeContract, slug: "retro-beside-merge"})
}
