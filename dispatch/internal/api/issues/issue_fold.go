package issues

const issueFoldDescription = "To cancel a child whose work moves to another issue the caller can read, its current parent's proven architect sends status done, folded_into and fold_reason with expected_sequence from the child's read. " +
	"A fold accepts no other edits. It records the target and reason with the cancelled close and keeps the child's check results. " +
	"An exact retry from the same proven session returns the already closed issue even after later edits. A retry with an old sequence after reopening changes nothing (409 ISSUE_CHANGED). "
