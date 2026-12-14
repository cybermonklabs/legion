package sessions

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The drift lists of Defaults are the runtime's declarations: each kind a pod's roles cannot keep
// working under breaks it, and each kind a start waits on opens a replacement while an agent waits.
func TestDefaultsDriftListsAreTheRuntimesDeclarations(t *testing.T) {
	t.Parallel()
	var breaking, startWait []string
	for _, d := range runtime.DriftDeclarations() {
		if !d.Drains {
			breaking = append(breaking, string(d.Kind))
		}
		if d.StartWaits {
			startWait = append(startWait, string(d.Kind))
		}
	}
	if len(breaking) == 0 || len(startWait) == 0 {
		t.Fatalf("the runtime declares %d breaking and %d start-waiting kinds: this test compares nothing", len(breaking), len(startWait))
	}
	slices.Sort(breaking)
	slices.Sort(startWait)
	l := Defaults()
	if !slices.Equal(l.BreakingDrift, breaking) {
		t.Errorf("Defaults().BreakingDrift = %v, want the runtime's breaking kinds %v", l.BreakingDrift, breaking)
	}
	if !slices.Equal(l.StartWaitDrift, startWait) {
		t.Errorf("Defaults().StartWaitDrift = %v, want the runtime's start-waiting kinds %v", l.StartWaitDrift, startWait)
	}
}
