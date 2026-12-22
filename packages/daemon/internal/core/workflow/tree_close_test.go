package workflow

import "testing"

// A tree whose root left closes at once unless a retro after a close or a production check of it
// is open; no case answers a deadline. Each row fails where TreeCloseOf reads one input less.
func TestATreeClosesAtOnceUnlessARetroOrACheckStillWorksInIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		retroOpen, checkOpen bool
		want                 TreeClose
	}{
		{false, false, TreeCloseNow},
		{true, false, TreeCloseAfterRetros},
		{false, true, TreeCloseAfterChecks},
		{true, true, TreeCloseAfterRetros},
	} {
		if got := TreeCloseOf(c.retroOpen, c.checkOpen); got != c.want {
			t.Errorf("TreeCloseOf(retro open %t, check open %t) = %q, want %q", c.retroOpen, c.checkOpen, got, c.want)
		}
	}
}

// A request on a child never makes it a root: it runs in its live tree, reopens the tree of a
// closed root, or waits for a parked root's return.
func TestARequestOnAChildStaysInItsOwnTree(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		treeLive, rootClosed bool
		want                 ChildRequest
	}{
		{true, false, ChildRequestInTree},
		{true, true, ChildRequestInTree},
		{false, true, ChildRequestReopensTree},
		{false, false, ChildRequestWaitsForRoot},
	} {
		if got := ChildRequestOf(c.treeLive, c.rootClosed); got != c.want {
			t.Errorf("ChildRequestOf(tree live %t, root closed %t) = %q, want %q", c.treeLive, c.rootClosed, got, c.want)
		}
	}
}
