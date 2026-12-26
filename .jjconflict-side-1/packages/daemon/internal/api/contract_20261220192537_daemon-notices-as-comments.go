package api

// 20261220192537 daemon-notices-as-comments: the daemon posts each notice, each status reason and
// each fence of its own status writes as a comment on the issue (`POST
// /api/v1/issues/{key}/comments`, a `comment.created` event), where it posted a Dispatch message,
// since Dispatch keeps one record of plain text and its next release writes each post as a
// comment. So the `409` of entry 20261205210926 merged-new-work-requests first posts a comment on
// the issue that fences the write holding the caller's reading, the reason of `close_root` and of
// a basis's registration and a worker's backward move are posted as comments, and the `502
// DISPATCH_FAILED` of `sign_off` and `close_root` whose fence cannot be posted names the comment
// that fences that write. The refusals `CLOSE_REASON_DECISION_BLOCK`, `CLOSE_REASON_TOO_LONG`,
// `REASON_HOLDS_DECISION_BLOCK`, `BACKWARD_REASON_DECISION_BLOCK`, `BACKWARD_REASON_TOO_LONG`,
// and `DEFECT_TEXT_TOO_LONG` and `DEFECT_REASON_TOO_LONG` of entry 20261203053525 defect-calls,
// whose words name Dispatch's bounds of a message, say comment where they said message, and each
// still measures the post the daemon makes, which Dispatch bounds as a comment as it bounded it as
// a message. A party address in a post
// (`dispatch://agent/<session>`, `dispatch://role/…`, `dispatch://person/…`) is written
// `dispatch\://…`, so Dispatch reads no mention in it and the post delivers to nobody; a reference
// to an agent's document is written as it stands. Before each notice the daemon reads the issue's
// `comment.created` and `message.created` events for the notice's marker, so a notice that a
// daemon of an earlier release posted as a message is not posted again. No request or answer
// shape and no code of any route changes, and no state key arrives.
const daemonNoticesAsCommentsContract = 20261220192537

func init() {
	registerEntry(contractEntry{id: daemonNoticesAsCommentsContract, slug: "daemon-notices-as-comments"})
}
