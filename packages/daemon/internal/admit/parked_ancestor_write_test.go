package admit

import "testing"

func TestPersonCanMoveChildUnderParkedAncestor(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 3)
	seedMirrorChild(t, pool, cfFirst, "backlog", cfRoot)
	applyArchitectTodo(t, pool, admission, "release-parent", cfFirst, cfRoot, 2)
	seedMirrorChild(t, pool, cfSecond, "backlog", cfFirst)
	applyArchitectTodo(t, pool, admission, "release-child", cfSecond, cfFirst, 2)
	moveChild(t, pool, admission, "park-parent", cfFirst, cfRoot, "backlog", 3)
	moveChild(t, pool, admission, "park-child", cfSecond, cfFirst, "backlog", 3)
	if got := issue(t, pool, cfSecond); got.Status != "backlog" {
		t.Fatalf("child's status = %q, want backlog after the person's move under its parked parent", got.Status)
	}
}
