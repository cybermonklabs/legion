package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// suspendToLeave makes machine's claim run nothing where work, the start's, leaves the session the
// claim records and the claim still runs a process (recordsLeftSession, and not RunsNothing, of one
// read of the claim): that process runs the session of the key whose name the start's agent took,
// which the agent must not resume. mark, when set, is the leave mark the start row placed on
// machine before its first read of the claim (supervise.Machine.MarkLeave): a suspension sent here
// carries it so Handle takes that same mark back as its decision takes the lock without setting a
// second one, and every return path releases mark itself (defer) so no mark stands past this call
// into the bring-back that follows. It asks the claim to suspend, as the daemon and keeping its
// session, naming the session it leaves (supervise.RequestSuspend.LeavesSession), so a start of
// the claim that registers before the suspension's decision is cut short rather than let through
// to resume that session (supervise's stopStart). It is a wait (wait.ErrWaiting) while the claim
// still runs a process: a claim in a turn holds the suspension for the turn's end and a launching
// one until its agent is ready (supervise's suspend rows), so the work before it is not cut off
// mid-turn, and the start waits on the row's backoff. A suspension the machine holds
// (supervise.ErrSuspendHeld) or refuses for the state it is in is no failure: the claim's state
// answers. The start then brings the claim back, and the decision that does leaves the session
// (supervise's revive). A start that leaves no session asks nothing and reads no claim, and one
// the claim no longer records, and a claim that already runs nothing, ask nothing.
func suspendToLeave(ctx context.Context, machine *supervise.Machine, token claim.Token, issue string,
	role claim.Role, work supervise.StartWork, mark *supervise.LeaveMark) error {
	defer mark.Release()
	if work.LeaveSession == "" {
		return nil
	}
	if held := machine.Claim(); !recordsLeftSession(held, work) || held.RunsNothing() {
		return nil
	}
	reason := fmt.Sprintf("its agent's step on %s starts in a session of its own, which leaves session %s", issue, work.LeaveSession)
	err := machine.Handle(ctx, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByDaemon, Reason: reason,
		LeavesSession: work.LeaveSession, LeaveMark: mark})
	var refused *supervise.RefusedError
	if err != nil && !errors.Is(err, supervise.ErrSuspendHeld) && !errors.As(err, &refused) {
		return fmt.Errorf("suspend claim %s to leave session %s: %w", token, work.LeaveSession, err)
	}
	if !machine.Claim().RunsNothing() {
		return wait.Errorf("the %s step of %s waits for its claim %s to end its turn in session %s, which it leaves", role, issue, token, work.LeaveSession)
	}
	return nil
}

// recordsLeftSession is whether held, one read of the claim (supervise.Machine.Claim, which
// answers the claim it published while a reread of its row is owed), still records the session
// work leaves: work names a session to leave and held records that session. The start asks it of
// one read each time, so that no two reads of the claim can disagree. Before the start brings the
// claim back, a claim that records the session and also runs a process is suspended first
// (suspendToLeave). Once it has brought the claim back, before it gives the claim the step's task
// (the outbox's supervise), the start asks it alone: a bring-back that leaves the session forgets
// it within the request's own decision (supervise's revive, which in the window after a refused
// claim write answers such a request a wait rather than postpone it), so a claim that still
// records it there was not brought back leaving it, whether it runs a process or not, and a task
// given to it would reach that session: a claim that runs works it there, and a suspended one the
// rule may resume is resumed in it for the task (supervise's deliverResuming).
func recordsLeftSession(held supervise.Claim, work supervise.StartWork) bool {
	return work.LeaveSession != "" && held.Session == work.LeaveSession
}
