package admit

import "testing"

// A person's move of a child under a parked parent lands: the parked ancestor stops the
// background work of its tree, never a person's status write.
func TestPersonCanMoveChildUnderParkedAncestor(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 3)
	seedMirrorChild(t, pool, cfFirst, "backlog", cfRoot)
	releaseChild(t, pool, admission, "release-parent", cfFirst, cfRoot, 2)
	seedMirrorChild(t, pool, cfSecond, "backlog", cfFirst)
	releaseChild(t, pool, admission, "release-child", cfSecond, cfFirst, 2)
	moveChild(t, pool, admission, "park-parent", cfFirst, cfRoot, "backlog", 3)
	moveChild(t, pool, admission, "park-child", cfSecond, cfFirst, "backlog", 3)
	if got := issue(t, pool, cfSecond); got.Status != "backlog" {
		t.Fatalf("child's status = %q, want backlog after the person's move under its parked parent", got.Status)
	}
}
