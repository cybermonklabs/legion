//go:build linux

package executor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// RightOutcome is how the log holds one call attempt's launch right closed, one value per closed_reason.
type RightOutcome int

const (
	RightHandedOff  RightOutcome = iota + 1 // closed_reason 'handoff': this incarnation's close, or an adoption
	RightDischarged                         // 'discharged': a fence or an answered drain closed a consumed right
	RightRevoked                            // 'revoked': a fence closed a right that was never consumed
	RightAborted                            // 'abort' or 'no_fork'
	RightExecFailed                         // 'exec_failed'
)

// RightSettlement is the log's row, read after the last close try, and its outcome.
type RightSettlement struct {
	Outcome RightOutcome
	Right   sessionlog.LaunchRight
}

var (
	// ErrNoRight: the log holds no right for the attempt in the session (sessionlog.ErrNoTicket on the read).
	ErrNoRight = errors.New("executor: the log holds no launch right for that attempt")
	// ErrRightHeldElsewhere: the right is open under another executor or incarnation. close_launch_ticket
	// takes only the holder's own incarnation, so only that holder, an adoption, or a fence or drain can
	// close it. Returned at once, with the row in the settlement.
	ErrRightHeldElsewhere = errors.New("executor: the launch right is open under another incarnation")
	// ErrRightOpen: ctx or the executor ended while this incarnation's right was still open. Wraps the
	// last close error. The close is kept again for retryCloses.
	ErrRightOpen = errors.New("executor: the launch right is still open")
)

// outcomeOf is the outcome of a closed right's closed_reason.
func outcomeOf(reason string) (RightOutcome, error) {
	switch reason {
	case "handoff":
		return RightHandedOff, nil
	case "discharged":
		return RightDischarged, nil
	case "revoked":
		return RightRevoked, nil
	case "abort", "no_fork":
		return RightAborted, nil
	case "exec_failed":
		return RightExecFailed, nil
	}
	return 0, fmt.Errorf("executor: the log closed a launch right for %q, a reason this executor does not know", reason)
}

// settleRight closes one call attempt's launch right when this incarnation holds it open, and reads
// back from the log how the right is closed.
//
// The outcome always comes from the row read after the last try, never from the close's own
// answer: the log answers ErrNoTicket also for a right another close already took, and an answer
// can be lost after its commit. A closed right never reopens, so an outcome read once stays true.
//
// It takes no session lock, and it must not be called with e.mu held. It holds the attempt's kept
// close while it tries it, so retryCloses does not try the same close at once; EndProcesses then
// reads the right as open from the log and reports the incarnation as owing.
func (e *Executor) settleRight(ctx context.Context, sid, attempt uuid.UUID) (RightSettlement, error) {
	var s RightSettlement
	right, err := e.cfg.Log.LaunchRight(ctx, sid, attempt)
	if errors.Is(err, sessionlog.ErrNoTicket) {
		return s, fmt.Errorf("%w: attempt %s in session %s: %w", ErrNoRight, attempt, sid, err)
	}
	if err != nil {
		return s, fmt.Errorf("executor: read the launch right of attempt %s: %w", attempt, err)
	}
	s.Right = right
	if right.State == "closed" {
		s.Outcome, err = outcomeOf(right.ClosedReason)
		return s, err
	}
	if right.ExecutorID != e.cfg.ID || right.Incarnation.String() != e.incarnationID() {
		return s, fmt.Errorf("%w: attempt %s is %s under %s/%s", ErrRightHeldElsewhere, attempt, right.State,
			right.ExecutorID, right.Incarnation)
	}

	c, kept := e.closes.takeAttempt(sid, attempt)
	if kept {
		defer e.closes.done(c)
	} else {
		// The generation is held through the close, so an idle release cannot retire it while its
		// reaper is asked about the attempt.
		var gen *generation
		if held, err := e.holdGeneration(ctx, sid); err == nil && held != nil {
			defer e.releaseUse(sid, held)
			if held.number == right.Generation {
				gen = held
			}
		}
		c = ticketClose{session: sid, gen: gen, attempt: attempt, launcher: right.LauncherID, what: "call " + right.CallID}
	}
	wait := retryFirst
	for {
		// Each try ends with ctx: a caller that gives up is answered ErrRightOpen at once, with the
		// close kept for retryCloses, rather than after closeTimeout.
		last := e.closeWithin(ctx, c)
		read, err := e.cfg.Log.LaunchRight(ctx, sid, attempt)
		switch {
		case err != nil:
			last = errors.Join(last, err)
		case read.State == "closed":
			s.Right = read
			s.Outcome, err = outcomeOf(read.ClosedReason)
			return s, err
		default:
			s.Right = read
		}
		if last == nil {
			last = fmt.Errorf("the log still holds the right %s", read.State)
		}
		e.cfg.Logf("executor: settle the launch right of %s (attempt %s), again in %s: %v", c.what, attempt, wait, last)
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
			wait = min(wait*2, retryLast)
			continue
		case <-ctx.Done():
		case <-e.ctx.Done():
		}
		timer.Stop()
		e.closes.keep(c)
		return s, fmt.Errorf("%w: attempt %s: %w", ErrRightOpen, attempt, last)
	}
}

// resultSettleBound is how long a follower holds its call's result while it tries to close the
// call's launch right. Past it the result is sent with the right still open. The close stays kept,
// for retryCloses and EndProcesses to try again. The log refuses a fresh attempt of the call while
// the right is open (agentsession_reserve_tool_attempt), and the incarnation owes evidence until
// the right closes or a drain or a fence discharges it (agentsession_settle_reaper), so no stop
// completes on the early result. Holding the result longer would hold the turn for a right the
// log may never take, such as a clone whose reaper names no child and no empty leaf.
const resultSettleBound = 2 * closeTimeout

// settleBeforeResult settles the launch right of the follower's call before its result is sent, so
// no result of a call reaches the log while this incarnation still holds the call's right open,
// for up to resultSettleBound. The attempt is the one this executor kept beside the call's record;
// it is removed only once the result is durable. A call with no kept attempt, or whose right the
// log does not hold, is settled already. A right held open under another incarnation closes
// through its holder, an adoption or a fence, never here, so the result does not wait for it. A
// read that fails is read again, within the same bound.
func (o *output) settleBeforeResult() error {
	kept, ok := o.e.keptAttempt(o.sid, o.call)
	if !ok || kept.Attempt == uuid.Nil || o.e.skipResultSettle {
		return nil
	}
	bound := resultSettleBound
	if o.e.resultSettleBound > 0 {
		bound = o.e.resultSettleBound
	}
	ctx, cancel := context.WithTimeout(o.e.ctx, bound)
	defer cancel()
	wait := retryFirst
	for {
		_, err := o.e.settleRight(ctx, o.sid, kept.Attempt)
		switch {
		case err == nil, errors.Is(err, ErrNoRight), errors.Is(err, ErrRightHeldElsewhere):
			return nil
		case o.e.ctx.Err() != nil:
			return err
		case ctx.Err() != nil:
			o.boundPassed(kept.Attempt, bound, err)
			return nil
		}
		o.e.cfg.Logf("executor: settle the launch right of %s/%s before its result, again in %s: %v", o.sid, o.call, wait, err)
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
			wait = min(wait*2, retryLast)
		case <-ctx.Done():
			timer.Stop()
			if err := o.e.ctx.Err(); err != nil {
				return err
			}
			o.boundPassed(kept.Attempt, bound, err)
			return nil
		}
	}
}

// boundPassed says that the follower sends its call's result with the call's right still open.
func (o *output) boundPassed(attempt uuid.UUID, bound time.Duration, err error) {
	o.e.cfg.Logf("executor: send the result of %s/%s with its launch right (attempt %s) still open after %s; its close is kept, and the incarnation owes evidence until the right closes: %v",
		o.sid, o.call, attempt, bound, err)
}
