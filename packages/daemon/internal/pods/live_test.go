package pods

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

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
