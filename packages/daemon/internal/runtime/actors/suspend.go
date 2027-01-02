package actors

// The holds that SuspendHold names.
const (
	// HoldOwnJob: an agent of the actor has an open declared wait for its own job.
	HoldOwnJob = "an agent of the actor waits for its own job"
	// HoldNoOwnJobRead: the runtime has no read of such waits, so it cannot tell that none is open.
	HoldNoOwnJobRead = "the runtime has no read of the agents' waits for their own jobs"
)

// SuspendHold names what keeps the actor of the issue from a suspend, and is empty when nothing that
// the runtime reads does. The suspend decision calls it before it suspends an issue's actor.
//
// It reads one hold: an agent of the actor has an open declared wait for its own job
// (`task_wait.own_job`). Options.OwnJobWaits answers that from the daemon's one read of such waits,
// the read that also keeps a Legion v2 pod from sleep, so a pod and an actor follow one rule. A
// runtime built with no such read holds every actor, so that no actor suspends while an agent in it
// may wait for its own job.
func (r *Runtime) SuspendHold(issue string) string {
	switch {
	case r.ownJobWaits == nil:
		return HoldNoOwnJobRead
	case r.ownJobWaits(issue):
		return HoldOwnJob
	}
	return ""
}
