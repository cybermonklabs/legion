package workflow

// TreeClose is when the tree of a root that left the workflow closes (TreeCloseOf). No tree waits
// for a deadline after its root leaves (R41).
type TreeClose string

const (
	// TreeCloseNow closes the tree in the fact of the leave: every claim of every member is closed
	// and every member's workspace removed.
	TreeCloseNow TreeClose = "now"
	// TreeCloseAfterRetros leaves the close to the end of the tree's last open retro after a close:
	// its agent works in its member's pod until it reports.
	TreeCloseAfterRetros TreeClose = "after_retros"
	// TreeCloseAfterChecks leaves the close to the close of the tree's last open production check
	// the close waits on: its looks run in its member's pod.
	TreeCloseAfterChecks TreeClose = "after_checks"
)

// TreeCloseOf decides when a tree whose root left the workflow closes: at once, unless a retro
// after a close of the tree or a production check the close waits on is open. A retro comes first,
// since its end queues the close for the hour Envoy keeps a finding's message, past any check.
func TreeCloseOf(retroOpen, checkOpen bool) TreeClose {
	switch {
	case retroOpen:
		return TreeCloseAfterRetros
	case checkOpen:
		return TreeCloseAfterChecks
	}
	return TreeCloseNow
}

// ChildRequest is where a request for new work on a child starts the child's work (ChildRequestOf).
// Every answer keeps the child in its own tree: no child becomes a root (R41).
type ChildRequest string

const (
	// ChildRequestInTree starts the work in the child's tree, which is live.
	ChildRequestInTree ChildRequest = "in_tree"
	// ChildRequestReopensTree opens the child's tree again under its root's generation and starts
	// the work there: the root closed, and it runs none of its own tasks again.
	ChildRequestReopensTree ChildRequest = "reopens_tree"
	// ChildRequestWaitsForRoot keeps the request until the root's tree runs again: the root is
	// parked, or waits for its own todo, and a parked root's tree runs nothing (R36).
	ChildRequestWaitsForRoot ChildRequest = "waits_for_root"
)

// ChildRequestOf decides where a request on a child starts its work, from whether its tree is live
// and whether its root closed: it left the workflow at done, or Dispatch reopened it to a status
// that is no park and no todo (R41's reopen of the necessary ancestors).
func ChildRequestOf(treeLive, rootClosed bool) ChildRequest {
	switch {
	case treeLive:
		return ChildRequestInTree
	case rootClosed:
		return ChildRequestReopensTree
	}
	return ChildRequestWaitsForRoot
}
