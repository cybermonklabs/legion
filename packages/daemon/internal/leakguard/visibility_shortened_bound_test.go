package leakguard

import (
	"context"
	"testing"
	"time"
)

// A bound the caller's deadline shortened (ghReadContext), as the capability report's `github` row
// shortens it through LEGION_GH_DEADLINE, can be a second or two, and a gh slowed by a busy CPU
// alone passes it after GitHub's status line reached it. That stop leaves curlReserve of the
// caller's bound, so the read goes on to curl as a stop by that bound does where gh heard nothing,
// and the call is answered within the caller's deadline: it is not refused. The guard's whole bound
// (ghReadBound) is a minute here, so only the caller's deadline of 12 s less a reserve of 9 s stops
// gh, 3 s in.
func TestAShortenedBoundsStopOfAGhThatHeardGitHubGoesOnToCurl(t *testing.T) {
	t.Parallel()
	caller := 12 * time.Second
	rig := newTransportRig(t, "printf 'HTTP/2.0 200 OK\\r\\ncontent-type: application/json; charset=utf-8\\r\\n\\r\\n'\nexec sleep 30\n",
		noGraphQL, curlAnswers("private"), answersTheRefs)
	rig.guard.opts.ghReadBound, rig.guard.opts.curlReserve = time.Minute, 9*time.Second
	ctx, cancel := context.WithTimeout(context.Background(), caller)
	t.Cleanup(cancel)
	began := time.Now()
	visibility, err := rig.guard.Visibility(ctx, theRepo)
	if took := time.Since(began); took >= caller {
		t.Errorf("the call answered after %s, want within the caller's %s", took.Round(time.Millisecond), caller)
	}
	if err != nil || visibility != Private {
		t.Fatalf("read %q, %v; want curl's private: the caller's deadline left curlReserve for curl after the shortened bound's stop", visibility, err)
	}
}
