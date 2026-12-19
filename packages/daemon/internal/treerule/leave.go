// Package treerule holds two rules of a tree as pure steps: what a tree root's leave from the
// workflow does to its tree, and when a recorded child becomes a root of its own. Each step takes
// the state its caller read and an event, and answers the next state and the effects the caller
// applies in its own transaction.
package treerule

// DoneStatus is the Dispatch status that closes an issue.
const DoneStatus = "done"

// Root is where a tree root stands as its record says.
type Root struct {
	// Left is whether the root has left the workflow (record.Issue.Left).
	Left bool
}

// Leave is the root's move out of the workflow to Status: done, backlog, icebox or triage.
type Leave struct {
	Status string
}

// LeaveEffects is what a root's leave asks its caller to do.
type LeaveEffects struct {
	// SuspendTree suspends the claims of every member of the tree and ends the root's tasks.
	SuspendTree bool
	// CloseTree queues the close of the tree, due at once.
	CloseTree bool
}

// RootLeave is the step of a root's leave. Only a root still in the workflow has a tree to
// suspend. A done closes the tree at once, whether the root was running or parked, while a park
// queues no close, so the parked tree keeps its claims and workspaces until its root comes back or
// closes.
func RootLeave(root Root, leave Leave) (Root, LeaveEffects) {
	return Root{Left: true}, LeaveEffects{SuspendTree: !root.Left, CloseTree: leave.Status == DoneStatus}
}
