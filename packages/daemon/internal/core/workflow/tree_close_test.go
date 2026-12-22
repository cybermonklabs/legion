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

// A child starts in its own tree whether or not the tree needs to reopen.
func TestARequestOnAChildStaysInItsOwnTree(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		treeLive bool
		want     ChildRequest
	}{
		{true, ChildRequestInTree},
		{false, ChildRequestReopensTree},
	} {
		if got := ChildRequestOf(c.treeLive); got != c.want {
			t.Errorf("ChildRequestOf(tree live %t) = %q, want %q", c.treeLive, got, c.want)
		}
	}
}
