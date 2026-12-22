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
	// ChildRequestReopensTree starts the child in a new lifecycle without a new run of the root.
	ChildRequestReopensTree ChildRequest = "reopens_tree"
)

func ChildRequestOf(treeLive bool) ChildRequest {
	if treeLive {
		return ChildRequestInTree
	}
	return ChildRequestReopensTree
}
