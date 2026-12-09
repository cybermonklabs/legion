package scratchreview

import "testing"

func TestRecent(t *testing.T) {
	if got := Recent([]int{1, 2, 3, 4, 5, 6}); got != 4 {
		t.Fatalf("Recent = %d, want 4", got)
	}
}
