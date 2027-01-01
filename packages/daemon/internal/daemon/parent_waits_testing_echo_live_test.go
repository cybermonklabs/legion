//go:build e2e

package daemon

func (r *parentWaitsCloseLive) parentKeeps(before parentWaitsWork, mark int64, what string) {
	r.t.Helper()
	for range 3 {
		r.tick()
		if got := r.parentWork(); got != before {
			r.t.Fatalf("%s: got %+v, want %+v", what, got, before)
		}
		r.noParentEffects(mark)
	}
}
