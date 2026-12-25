package api

// 20261208050656 unread-merger-completion: `POST /legion/v1/handoff/complete` attributes a
// merger's completion to its held merging task after the issue moves to verifying. No request,
// answer or state shape changes. The entry adds no table row, and deployed clients can read
// each answer without an update.
//
// A claim that has served no run can supply its run and entry from an undelivered, unconfirmed
// merging task of the issue's current generation, where the task's entry and the merger's phases
// row's entry do not differ. The route previously refused this case `409 HANDOFF_NO_RUN`.
// The workflow records the completion while record.Issue.MergerCompletionOwed is true, and
// clears that mark. A next change no longer waits for the one-hour bound on that mark.
//
// While the claim still holds that task and the issue stays in verifying on the same generation,
// the same completion sent again reaches its key and answers `409 HANDOFF_ALREADY_RECORDED`.
// A completion under another key after the mark clears reaches the workflow, which refuses it
// `409 HANDOFF_NOT_CURRENT_PHASE`. A retry after the task is dropped or the generation changes
// still answers `409 HANDOFF_NO_RUN`, with the reason for what the claim then holds.
//
// A merger in verifying holding a merging task of another entry than its row's is still refused
// `409 HANDOFF_NO_RUN`. Its reason now names both entries instead of the phase mismatch.
// A task of another generation, a task of another phase, and another role's claim retain their
// refusal code and reason.
const unreadMergerCompletionContract = 20261208050656

func init() {
	registerEntry(contractEntry{id: unreadMergerCompletionContract, slug: "unread-merger-completion"})
}
