package workflow

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

func TestAStatusMoveNamesTheControllersOwnSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fact intake.DispatchIssue
		want string
	}{
		{name: "the controller's own session", fact: intake.DispatchIssue{Requester: claim.RoleController, ActorSession: "session-controller"},
			want: "the controller through session session-controller"},
		{name: "the controller's request the daemon wrote", fact: intake.DispatchIssue{Requester: claim.RoleController, DaemonActor: true},
			want: "the controller (through Legion)"},
		{name: "an unmarked session", fact: intake.DispatchIssue{ActorSession: "session-worker"}, want: "session session-worker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := movedBy(tc.fact); got != tc.want {
				t.Fatalf("movedBy(%+v) = %q, want %q", tc.fact, got, tc.want)
			}
		})
	}
}
