package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAClaimTheProjectReleaseStoppedHoldsItsRoleForTheNoticeRouting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		view supervise.ClaimView
		want bool
	}{
		{name: "stopped by the project release",
			view: supervise.ClaimView{Claim: supervise.Claim{State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByProjectRelease}}, want: true},
		{name: "released by the idle release",
			view: supervise.ClaimView{Claim: supervise.Claim{State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased}}, want: true},
		{name: "stopped by the project release while a stop is in flight",
			view: supervise.ClaimView{Claim: supervise.Claim{State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByProjectRelease}, Stopping: true}},
		{name: "suspended by the daemon",
			view: supervise.ClaimView{Claim: supervise.Claim{State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByDaemon}}},
		{name: "suspended by the operator",
			view: supervise.ClaimView{Claim: supervise.Claim{State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := holdsRole(tc.view); got != tc.want {
				t.Fatalf("holdsRole = %t, want %t", got, tc.want)
			}
		})
	}
}
