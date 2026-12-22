package pods

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A claim whose session the daemon ended stands queued with no process, and holds no place in the
// pod, as a failed or a retired claim does: what the desired state wants starts it again, in a pod
// of its own. A claim that runs, or whose launch is under way, holds its place.
func TestOnlyAClaimThatRunsOrIsLaunchingHoldsItsPlaceInThePod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state supervise.ClaimState
		live  bool
	}{
		{supervise.StateQueued, false},
		{supervise.StateFailed, false},
		{supervise.StateQueued, false},
		{supervise.StateLaunching, true},
		{supervise.StateShimConnected, true},
		{supervise.StateRegistered, true},
		{supervise.StateReady, true},
		{supervise.StateWorking, true},
		{supervise.StateIdle, true},
	} {
		if got := (IdleClaim{State: tc.state}).Live(); got != tc.live {
			t.Errorf("a %s claim holds its place in the pod: %t, want %t", tc.state, got, tc.live)
		}
	}
}
