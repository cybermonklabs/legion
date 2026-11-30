package leakguard

import (
	"context"
	"testing"
	"time"
)

// R12 of dispatch://INFRA-3562: a bound the caller's deadline shortened (ghReadContext), as the
// capability report's `github` row shortens it through LEGION_GH_DEADLINE, can be a second or two,
// and a gh slowed by a busy CPU alone passes it after GitHub's status line reached it. That stop
// leaves curlReserve of the caller's bound, so the read goes on to curl as a stop by that bound
// does where gh heard nothing, and the call is answered within the caller's deadline: it is not
// refused. The guard's whole bound (ghReadBound) is a minute here, so only the caller's deadline
// of 12 s less a reserve of 9 s stops gh, 3 s in.
//
// In this issue's pod on 2026-11-30, three of twenty guarded calls of the row's shape under five
// busy loops exited 2 after 3.1 s with `LEAK CHECK SETUP ERROR: the gh call: the visibility of
// theorem-labs/agent-infra could not be read: gh ran 1 s and was stopped by its bound of 1 s`;
// `legion gh` with a stand-in gh that printed `HTTP/2.0 200 OK` and then answered 6 s later
// exited 2 the same way under a deadline 13 s ahead, and answered under no deadline.
func TestAShortenedBoundsStopOfAGhThatHeardGitHubGoesOnToCurl(t *testing.T) {
	shorten(t, &ghReadBound, time.Minute)
	shorten(t, &curlReserve, 9*time.Second)
	caller := 12 * time.Second
	rig := newTransportRig(t, "printf 'HTTP/2.0 200 OK\\r\\ncontent-type: application/json; charset=utf-8\\r\\n\\r\\n'\nexec sleep 30\n",
		noGraphQL, curlAnswers("private"), answersTheRefs)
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
