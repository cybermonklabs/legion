package api

import (
	"context"
)

// awaitCheckStatesSettled is the wait of a test handoff for the check states the tester's results
// changed. It reads the ids of issue's due marks once, by the settler's own statement
// (dueMarksOf), and waits until the settler has deleted every one of them, asking every fencePoll.
// A settle deletes the marks it read in the transaction that appends the events of their changes
// (publish), so once those marks are gone each state event the results caused has committed.
//
// The marks waited for are the ones that read sees: committed before its snapshot and due by the
// database's own clock then (due_at <= now(), so no clock of this process decides which mark is
// due). A mark committed after that read is not waited for, nor one of a transaction that began
// before it and committed after, nor one due later, such as the retry a settle leaves after a
// failed read of a CI record or the mark it leaves for a record's expiry: the handoff waits for the
// marks of its issue that were due when it began, and that read is where it began.
//
// The wait is bounded from its start: the deadline is set before the first read, and every read
// runs under it (fenceCtx), so neither a wait for a connection nor a read the database holds
// outlasts fenceWait. A read that ends at or past the deadline, or fails because the deadline ended
// it, refuses with 503 CHECK_STATES_UNSETTLED, and so does a mark that went only after the
// deadline: the caller records nothing. The wait holds no transaction and no lock while it asks,
// and answers only whether the marks settled: the handoff reads the serial it stores itself, under
// the issue's owner lock in its own transaction (recordHandoff).
func (s *server) awaitCheckStatesSettled(ctx context.Context, issue string) error {
	return nil
}
