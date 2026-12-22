package api

// 20261222042451 ci-fix-attempt: a completion of the current CI repair attempt
// may report verdict "fail", using the same claim and entry as an ordinary step.
// The failure ends that attempt without making the task done. Review submission
// during a repair may name the commit pinned to the review. A merger's backward
// move for a task with no implementer wakes its attesting agent with the reason.
// Existing request members and response shapes do not change.
const ciFixAttemptContract = 20261222042451

func init() {
	registerEntry(contractEntry{id: ciFixAttemptContract, slug: "ci-fix-attempt"})
}
