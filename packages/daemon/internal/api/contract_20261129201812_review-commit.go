package api

// 20261129201812 review-commit: `POST /legion/v1/signoff` and `POST /legion/v1/phase/backward`
// take an optional `commit`, the commit the caller read, 40 lower-case hexadecimal characters as
// GitHub spells a head. A `commit` of any other shape, the empty string among them, answers `400
// INVALID_COMMIT` and records nothing. The daemon reads it on the owner's own sign_off and
// request_backward_move of a review step of its own (an `acceptance:owner`, a `reviewer:owner`)
// that waited for a merge forward that landed, while that step was told (the merge forward asked of
// the owner, or of another implementer, at that step): the commit is recorded as the step's reviewed
// commit, which the step's next run names. A `commit` that names the head such a merge replaced
// answers `409 HANDOFF_HEAD_MERGED_FORWARD` naming the head it landed, and a call that names none
// there answers `409 OWNER_COMMIT_REQUIRED`, naming the field, from a caller whose claim recorded a
// plugin contract at or above this entry; a caller below it cannot send the field, and its call
// with no `commit` is taken as before, recording the pull request's head. Neither refusal records
// anything. The field is additive: a client that sends none reads both routes as before, and no
// answer moves. Why: only the caller knows which head it read, and a sign-off sent at the head a
// merge forward replaced can reach the daemon after the merge landed (dispatch://INFRA-4382, P6,
// "The commit a caller names").
//
// The same change answers `409 OWNER_STEP_WAITS_FOR_MERGE_FORWARD`, recording nothing, to the
// owner's complete_step, sign_off and request_backward_move of a step of its own told before a
// merge forward was asked of the owner, while that ask is open: the owner's slot holds the
// implement App then, and the step is told again once the ask ends.
//
// reviewCommitContract is this entry's id, never a contract number: each build numbers the entry by
// its place in main's merge order (entryNumber). A caller at or above that number is held to name
// `commit` where its step waited for a landed merge forward (commitRequired).
const reviewCommitContract = 20261129201812

func init() {
	registerEntry(contractEntry{id: reviewCommitContract, slug: "review-commit"})
}
