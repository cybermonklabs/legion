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
// exact issue, claim and normalized commit. A completion it accepts in merging gets no mark. The
// route's own completion keys there are no evidence that a completion was accepted: the intake
// marks a fact's key processed before the workflow judges the fact, so a refused completion can
// spend its key too (the intake unmarks the key only for a refusal the workflow leaves unspent),
// and the mark is a key of its own.
//
// The route answers a retry from a merger claim that serves no run
// `409 HANDOFF_ALREADY_RECORDED`, as a confirmed merger's retry is, only on positive evidence that
// the workflow accepted that completion in verifying, and only while the issue stays in verifying
// on that completion's generation. For a completion a daemon of this entry accepted, the evidence
// is its mark. For one a daemon below this entry accepted, which carries no mark, it is the
// merger's current phases row: the row holds the same claim's completion at the same commit, with
// a completion time after the issue's newest entry into verifying, a time the workflow writes only
// when it accepts a completion. The retry takes the generation and the entry the mark or the row
// names, and the route applies nothing for it. The route reads neither for any other claim.
//
// A retry with no such evidence whose newest mark is of an earlier generation, as the next
// change's start moves the issue on, is refused `409 HANDOFF_NO_RUN` with a reason that names the
// mark's generation and the issue's generation, and nothing is written. Any other retry from such
// a claim keeps the code and reason it had below this entry. A completion accepted in merging, by
// a daemon of any release, is one: it carries no mark, and its row's completion time is earlier
// than the issue's newest entry into verifying, which the merge made after it, while a later send
// the workflow refuses writes no completion time. So is a completion with no mark whose issue has
// left its generation: the route rebuilds no earlier acceptance, even where other records the
// daemon keeps could show one. A completion a daemon of this entry accepts in verifying carries
// its mark, so this limit never reaches it.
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
