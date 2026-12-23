package leakguard

import (
	"context"
	"testing"
	"time"
)

func TestAShortenedBoundsStopOfAGhThatHeardGitHubGoesOnToCurl(t *testing.T) {
	t.Parallel()
	caller := 12 * time.Second
	rig := newTransportRig(t, "printf 'HTTP/2.0 200 OK\\r\\ncontent-type: application/json; charset=utf-8\\r\\n\\r\\n'\nexec sleep 30\n",
		noGraphQL, curlAnswers("private"), answersTheRefs)
	rig.guard.ghReadBound, rig.guard.curlReserve = time.Minute, 9*time.Second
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
