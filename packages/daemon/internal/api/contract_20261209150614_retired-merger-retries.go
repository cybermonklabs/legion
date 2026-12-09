package api

// 20261209150614 retired-merger-retries: `POST /legion/v1/handoff/complete` answers a merger's
// retry of a completion the daemon accepted in verifying from that completion and its generation,
// not from the task the claim holds. No wire shape or schema changes, and deployed clients read
// each answer without an update.
//
// The unread-merger-completion entry (unreadMergerCompletionContract) records the completion of a
// merger claim that has served no run from its unread merging task in verifying. At the claim's
// next send, supervise drops a task of a phase the issue has left (dropPhaseLeft), so a retry
// after that found a claim that holds no task and was refused `409 HANDOFF_NO_RUN`, "this claim
// holds no task at all". That refusal tells the merger to end its turn and tell its architect,
// though its completion stands recorded.
//
// When the workflow accepts a merger's completion in verifying, it now writes a mark of its own
// into processed_events in the same transaction: that completion's generation and entry, for the
// exact issue, claim and normalized commit. The route's own completion keys there do not show that
// a completion was accepted, since a refused fact is marked processed too, so the mark is a key
// of its own.
//
// The route reads the mark only for a merger claim that serves no run. While the issue stays in
// verifying on the mark's generation, the retry takes that generation and the mark's entry, and
// it is answered `409 HANDOFF_ALREADY_RECORDED`, as a confirmed merger's retry is, only where its
// exact completion key is already processed: the mark never admits a completion that would apply
// a new fact. Once the issue is on a later generation, as the next change's start moves it, the
// retry is refused `409 HANDOFF_NO_RUN` with a reason that names the mark's generation and the
// issue's generation, and nothing is written.
//
// A completion a daemon below this entry accepted carries no mark. While its issue stays in
// verifying on that completion's generation, the route takes the retry's entry from the merger's
// current phases row, under the same exact-key rule. Once the issue has left that generation,
// the retry keeps the code and reason it had below this entry: the route rebuilds no earlier
// acceptance, even where other records the daemon keeps could show one. A completion a daemon of
// this entry accepts carries its mark, so this limit never reaches it.
//
// A merger claim with no recorded completion of the issue keeps the code and reason it had below
// this entry, and so does each case the unread-merger-completion entry names: the first
// completion, answered 200, a held merging task of another entry or of another generation, a held
// task of another phase, another role's claim, and a merger holding its merging task while the
// issue stands in implementing. No other role's or phase's completion changes. Both codes are
// ones the route already answers a merger, so the floor does not move: DaemonAPIFloor stays the
// reviewer-own-clone entry (reviewerOwnCloneContract).
const retiredMergerRetriesContract = 20261209150614

func init() {
	registerEntry(contractEntry{id: retiredMergerRetriesContract, slug: "retired-merger-retries"})
}
