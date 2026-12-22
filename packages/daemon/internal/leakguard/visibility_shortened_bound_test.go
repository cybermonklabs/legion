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
// gh, at 3 s or less. The bound is held (readAfterAShortenedBoundsStop) and passed once the stand-in
// gh has printed GitHub's response: a stop before the response would go on to curl too, and would
// not test this case. The caller's deadline stays real.
func TestAShortenedBoundsStopOfAGhThatHeardGitHubGoesOnToCurl(t *testing.T) {
	t.Parallel()
	_, visibility, err := readAfterAShortenedBoundsStop(t, "", curlAnswers("private"), answersTheRefs)
	if err != nil || visibility != Private {
		t.Fatalf("read %q, %v; want curl's private: the caller's deadline left curlReserve for curl after the shortened bound's stop", visibility, err)
	}
}

// readAfterAShortenedBoundsStop runs a visibility read whose stand-in gh prints before, then
// GitHub's response, and hangs, with the rig's curl and git. The caller's deadline is 12 s, the
// guard's ghReadBound a minute and its curlReserve 9 s, so only the caller's deadline less the
// reserve bounds gh, at 3 s or less. The bound is held (readHeld) and passed once the stand-in gh
// has printed GitHub's response, so the stop comes after it however late a loaded machine starts
// gh. It checks that the guard bounded gh at most there and that the call answered within the
// caller's deadline, and returns the rig and the read's answer.
func readAfterAShortenedBoundsStop(t *testing.T, before, curl, git string) (*transportRig, Visibility, error) {
	t.Helper()
	caller := 12 * time.Second
	heard := filepath.Join(t.TempDir(), "heard")
	rig := newTransportRig(t, before+"printf 'HTTP/2.0 200 OK\\r\\ncontent-type: application/json; charset=utf-8\\r\\n\\r\\n'\n: >"+shQuote(heard)+"\nexec sleep 30\n",
		noGraphQL, curl, git)
	rig.guard.ghReadBound, rig.guard.curlReserve = time.Minute, 9*time.Second
	ctx, cancel := context.WithTimeout(context.Background(), caller)
	t.Cleanup(cancel)
	began := time.Now()
	read := readHeld(t, rig, heard, "the stand-in gh's response", func() (Visibility, error) { return rig.guard.Visibility(ctx, theRepo) })
	if took := time.Since(began); took >= caller {
		t.Errorf("the call answered after %s, want within the caller's %s", took.Round(time.Millisecond), caller)
	}
	if most := caller - rig.guard.curlReserve; read.bound > most {
		t.Errorf("the guard bounded gh's read at %s, want at most the caller's %s less the reserve, %s", read.bound, caller, most)
	}
	return rig, read.visibility, read.err
}
