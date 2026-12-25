package leakguard

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestAShortenedBoundsStopOfAGhThatHeardGitHubGoesOnToCurl(t *testing.T) {
	t.Parallel()
	_, visibility, err := readAfterAShortenedBoundsStop(t, "", curlAnswers("private"), answersTheRefs)
	if err != nil || visibility != Private {
		t.Fatalf("read %q, %v; want curl's private: the caller's deadline left curlReserve for curl after the shortened bound's stop", visibility, err)
	}
}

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
	read := readHeld(t, rig, heard, "the stand-in gh's response", func() (Visibility, error) { return rig.guard.FreshVisibility(ctx, theRepo) })
	if took := time.Since(began); took >= caller {
		t.Errorf("the call answered after %s, want within the caller's %s", took.Round(time.Millisecond), caller)
	}
	if most := caller - rig.guard.curlReserve; read.bound > most {
		t.Errorf("the guard bounded gh's read at %s, want at most the caller's %s less the reserve, %s", read.bound, caller, most)
	}
	return rig, read.visibility, read.err
}
