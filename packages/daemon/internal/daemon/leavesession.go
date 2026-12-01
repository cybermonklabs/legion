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
// claim records (supervise.Machine.Leaves, the one test of that) and the claim still runs a
// process: that process runs the session of the key whose name the start's agent took, which the
// agent must not resume. It asks the claim to suspend, as the daemon and keeping its session, and
// is a wait (wait.ErrWaiting) while the claim still runs a process: a claim in a turn holds the
// suspension for the turn's end and a launching one until its agent is ready (supervise's suspend
// rows), so the work before it is not cut off mid-turn, and the start waits on the row's backoff. A
// suspension the machine holds (supervise.ErrSuspendHeld) or refuses for the state it is in is no
// failure: the claim's state answers. The start then brings the claim back, and the decision that
// does leaves the session (supervise's revive). A start that leaves no session, or one the claim no
// longer records, and a claim that already runs nothing, ask nothing.
func suspendToLeave(ctx context.Context, machine *supervise.Machine, token claim.Token, issue string,
	role claim.Role, work supervise.StartWork) error {
	if !machine.Leaves(work) || machine.Claim().RunsNothing() {
		return nil
	}
	reason := fmt.Sprintf("its agent's step on %s starts in a session of its own, which leaves session %s", issue, work.LeaveSession)
	err := machine.Handle(ctx, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByDaemon, Reason: reason})
	var refused *supervise.RefusedError
	if err != nil && !errors.Is(err, supervise.ErrSuspendHeld) && !errors.As(err, &refused) {
		return fmt.Errorf("suspend claim %s to leave session %s: %w", token, work.LeaveSession, err)
	}
	if !machine.Claim().RunsNothing() {
		return wait.Errorf("the %s step of %s waits for its claim %s to end its turn in session %s, which it leaves", role, issue, token, work.LeaveSession)
	}
	return nil
}
