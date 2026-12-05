package supervise

import "context"

// heldLands is whether the claim holds a suspension that lands where its caller lands a held
// suspension: at the agent's ready (ready, reready), at the end of the turn or the compaction it
// was held for (turnEnded, compactEnded), at a prompt retirement (chargePrompt), and over a process
// that ended or is replaced (died, replaceNow, wakeNow, relaunchAgain).
//
// A held suspension a re-role asked (RequestSuspend.Rerole, the daemon's reroleForStep) gives way
// instead where the claim holds a task of the work of the role it holds (earlierRolesWork) that no
// turn has taken and whose work still stands (pendingWorkHolds): one another start queued after the
// re-role's own judgment let the suspension be asked (Machine.ReroleWaits), such as the retro's
// task its start queues on a claim whose launch a look's start asked to suspend once its agent is
// ready, or one a death took back from its turn. Landed, the suspension would stop the claim
// before the task is sent, the claim would hold it running nothing, and the re-role would retire
// it unsent (Rerole). So the hold is dropped and the caller goes on as over no hold: the ready
// sends the task, the turn's end sends it at once, and a process that ended is relaunched to send
// it. The start that asked the suspension waits on its row, and on its next try waits for that
// task's turn (ReroleWaits) and asks the suspension again once a turn has taken the task, which
// holds it for that turn's end. A read of the task's work that fails gives way too: the start asks
// again, where a landed suspension could lose the task.
//
// Every other hold lands as it is: the re-role's is the one a start asks only to give the claim
// another role, and a hold another suspension also asked is no re-role's (holdSuspension,
// holdSuspendUntilReady).
func (m *Machine) heldLands(ctx context.Context) bool {
	if m.held == nil || !m.held.Rerole {
		return m.held != nil
	}
	p := m.claim.Pending
	if !earlierRolesWork(p) {
		return true
	}
	stands, err := m.pendingWorkHolds(ctx)
	if err == nil && !stands {
		return true
	}
	if err != nil {
		m.log.Warn("supervise: the read of whether the task the claim holds is still its work failed; the held suspension a re-role asked gives way to it", "delivery", p.ID, "error", err)
	}
	m.log.Info("supervise: the held suspension a re-role asked gives way to the task of the role the claim holds, which no turn has taken; the task goes first",
		"delivery", p.ID, "issue", m.claim.Issue, "role", m.claim.Role, "reason", m.held.Reason, "state", m.claim.State)
	m.dropHeld()
	return false
}
