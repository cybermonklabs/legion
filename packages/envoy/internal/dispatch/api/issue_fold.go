package api

const issueFoldDescription = "To cancel a child whose work moves to another issue the caller can read, the proven architect of its current parent, or of an ancestor that manages it, sends status done, folded_into and fold_reason with expected_sequence from the child's read. " +
	"To close a child whose work ended without delivery, the same architect sends status done and fold_reason with expected_sequence and no folded_into: an ended close names no carrier. " +
	"A fold or an ended close accepts no other edits, skips 409 ISSUE_CHECKS_NOT_PASSING and keeps the child's check results. It records the reason, and a fold's target, on the cancelled close, never as a pass. " +
	"An exact retry from the same proven session returns the already closed issue even after later edits. A retry with an old sequence after reopening changes nothing (409 ISSUE_CHANGED). "
