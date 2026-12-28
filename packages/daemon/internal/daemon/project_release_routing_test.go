package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestAClaimTheProjectReleaseStoppedHoldsItsRoleForTheNoticeRouting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		view supervise.ClaimView
		want bool
	}{
		{name: "stopped by the project release",
			view: supervise.ClaimView{Claim: supervise.Claim{State: supervise.StateQueued, ProjectReleaseStopped: true}}, want: true},
		{name: "queued, its session ended by the daemon",
			view: supervise.ClaimView{Claim: supervise.Claim{State: supervise.StateQueued}}, want: true},
		{name: "stopped by the project release while a stop is in flight",
			view: supervise.ClaimView{Claim: supervise.Claim{State: supervise.StateQueued, ProjectReleaseStopped: true}, Stopping: true}},
		{name: "failed",
			view: supervise.ClaimView{Claim: supervise.Claim{State: supervise.StateFailed}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := holdsRole(tc.view); got != tc.want {
				t.Fatalf("holdsRole = %t, want %t", got, tc.want)
			}
		})
	}
}
