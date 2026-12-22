package leakguard

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// A bound the caller's deadline shortened (ghReadContext), as the capability report's `github` row
// shortens it through LEGION_GH_DEADLINE, can be a second or two, and a gh slowed by a busy CPU
// alone passes it after GitHub's status line reached it. That stop leaves curlReserve of the
// caller's bound, so the read goes on to curl as a stop by that bound does where gh heard nothing,
// and the call is answered within the caller's deadline: it is not refused. The guard's whole bound
// (ghReadBound) is a minute here, so only the caller's deadline of 12 s less a reserve of 9 s bounds
// gh, at 3 s or less. The bound is a stand-in deadline (holdGhReadBound) that the test passes once
// the stand-in gh has printed GitHub's response: a stop before the response would go on to curl
// too, and would not test this case. The caller's deadline stays real.
func TestAShortenedBoundsStopOfAGhThatHeardGitHubGoesOnToCurl(t *testing.T) {
	t.Parallel()
	caller := 12 * time.Second
	heard := filepath.Join(t.TempDir(), "heard")
	rig := newTransportRig(t, "printf 'HTTP/2.0 200 OK\\r\\ncontent-type: application/json; charset=utf-8\\r\\n\\r\\n'\n: >"+shQuote(heard)+"\nexec sleep 30\n",
		noGraphQL, curlAnswers("private"), answersTheRefs)
	rig.guard.ghReadBound, rig.guard.curlReserve = time.Minute, 9*time.Second
	made := holdGhReadBound(rig)
	ctx, cancel := context.WithTimeout(context.Background(), caller)
	t.Cleanup(cancel)
	began := time.Now()
	read := startRead(func() (Visibility, error) { return rig.guard.Visibility(ctx, theRepo) })
	held := read.heldBound(t, made)
	if most := caller - rig.guard.curlReserve; held.bound > most {
		t.Errorf("the guard bounded gh's read at %s, want at most the caller's %s less the reserve, %s", held.bound, caller, most)
	}
	read.written(t, "the stand-in gh's response", heard)
	held.pass(nil)
	visibility, err := read.answer(t, "the visibility read whose gh heard GitHub and then hung")
	if took := time.Since(began); took >= caller {
		t.Errorf("the call answered after %s, want within the caller's %s", took.Round(time.Millisecond), caller)
	}
	if err != nil || visibility != Private {
		t.Fatalf("read %q, %v; want curl's private: the caller's deadline left curlReserve for curl after the shortened bound's stop", visibility, err)
	}
}
