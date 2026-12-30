package daemon

import "testing"

func dropArchitectStarts(t *testing.T, r *mainPathRig) {
	t.Helper()
	tag, err := r.pool.Exec(r.ctx, `delete from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'architect'`, r.key)
	if err != nil {
		t.Fatalf("drop the architect start rows of %s: %v", r.key, err)
	}
	if tag.RowsAffected() == 0 {
		t.Fatalf("no architect start row of %s to drop: the premise of this proof is a start the lane never ran", r.key)
	}
}
