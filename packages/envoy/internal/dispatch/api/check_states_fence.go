package api

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	schedule := s.checkStatesSchedule
	deadline := time.Now().Add(schedule.fenceWait)
	fenceCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	unsettled := func() error {
		return errorf(apicode.CheckStatesUnsettled,
			"the check states the results of %s changed are not all published %s after this handoff began, so nothing was recorded: write the handoff again",
			issue, schedule.fenceWait)
	}
	// readFailed is the answer to a read that failed: the refusal where the wait's deadline ended
	// it while the caller still waits, else the read's own failure.
	readFailed := func(err error, what string) error {
		if ctx.Err() == nil && fenceCtx.Err() != nil {
			return unsettled()
		}
		return fmt.Errorf("%s of %s: %w", what, issue, err)
	}
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	marks, _, err := dueMarksOf(fenceCtx, pool, issue)
	if err != nil {
		return readFailed(err, "read the check states marks a test handoff waits for")
	}
	if !time.Now().Before(deadline) {
		return unsettled()
	}
	told := false
	// timer is the pause between asks, on the wall clock as the deadline is: made at the first
	// pause, once that ask and its hook are done, and reset only after it has delivered, so each
	// pause is a whole fencePoll after the work before it. It is stopped however the wait ends.
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for len(marks) > 0 {
		var left bool
		if err := pool.QueryRow(fenceCtx, `select exists (select 1 from check_states_owed where id = any($1))`, marks).Scan(&left); err != nil {
			return readFailed(err, "read the check states marks a test handoff waits for left")
		}
		// A last mark settled at or past the deadline is still a wait that ran out.
		if !time.Now().Before(deadline) {
			return unsettled()
		}
		if !left {
			break
		}
		if !told {
			told = true
			if hook := s.checkStatesHooks.fenceWaits; hook != nil {
				hook(issue)
			}
		}
		if timer == nil {
			timer = time.NewTimer(schedule.fencePoll)
		} else {
			timer.Reset(schedule.fencePoll)
		}
		select {
		case <-fenceCtx.Done():
			if err := ctx.Err(); err != nil {
				return err
			}
			return unsettled()
		case <-timer.C:
		}
	}
	return nil
}
