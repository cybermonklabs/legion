package deadlinecheck

import (
	"testing"
	"time"
)

// The survivor case polls for the calls to read ended after their leaf is killed. Its loop was
// `for time.Now().Before(time.Now().Add(15 * time.Second))`, which compares a moment with a later
// moment on every iteration and is therefore always true: with a leaf that never empties the loop
// spins until the outer target kills the run with no reason printed, and the failure written to
// catch exactly that regression can never be reached.
//
// This is the control for the shape, run where the guest case cannot be: a report that is
// permanently non-empty. The broken form never leaves the loop; the fixed form leaves it at its
// own deadline, so the failure fires and names what is still alive.
func TestThePollLeavesOnItsOwnDeadline(t *testing.T) {
	t.Parallel()
	const bound = 200 * time.Millisecond

	// Planted: the observation never reports empty, as a leaf that never empties would give.
	empty := func() bool { return false }

	t.Run("the broken condition never leaves", func(t *testing.T) {
		t.Parallel()
		started := time.Now()
		left := false
		for time.Now().Before(time.Now().Add(bound)) {
			if empty() {
				left = true
				break
			}
			if time.Since(started) > 2*bound {
				// Proof the condition is always true: well past the intended bound, still here.
				break
			}
			time.Sleep(time.Millisecond)
		}
		if left {
			t.Fatal("the planted report answered empty; the control proves nothing")
		}
		if time.Since(started) <= bound {
			t.Fatal("the broken loop left within its intended bound, so it was not the broken form")
		}
	})

	t.Run("the fixed condition leaves and the failure fires", func(t *testing.T) {
		t.Parallel()
		started := time.Now()
		deadline := time.Now().Add(bound)
		for time.Now().Before(deadline) {
			if empty() {
				t.Fatal("the planted report answered empty; the control proves nothing")
			}
			time.Sleep(time.Millisecond)
		}
		// Reached, which is the whole point: in the survivor case this is the line that fails
		// naming the leaf that is still populated.
		if elapsed := time.Since(started); elapsed < bound || elapsed > 4*bound {
			t.Fatalf("the bounded loop ran for %v; want about its %v deadline", elapsed, bound)
		}
	})
}
