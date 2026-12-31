package api

const issueFoldDescription = "To cancel a child whose work moves to another issue the caller can read, its current parent's proven architect sends status done, folded_into and fold_reason with expected_sequence from the child's read. " +
	"To close a child whose work ended without delivery, an architect sends status done and fold_reason with expected_sequence and no folded_into: an ended close names no carrier. " +
	"An ended close takes the proven architect of the child's current parent, or the proven architect of the nearest issue above the child in the same project, up to its Legion root, that has a proven architect, when the child has no other proven architect. " +
	"The walk up stops at an issue that the Legion daemon reports as its own tree root. " +
	"An ended close of an issue with a direct child that is not done is 409 CLOSE_CHILD_OPEN in every project. " +
	"A fold or an ended close accepts no other edits, skips 409 ISSUE_CHECKS_NOT_PASSING and keeps the child's check results. It records the reason, and a fold's target, on the cancelled close, never as a pass. " +
	"An exact retry from the same proven session returns the already closed issue even after later edits. A retry with an old sequence after reopening changes nothing (409 ISSUE_CHANGED). "
