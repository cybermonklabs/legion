package workflow

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func leftChild() pods.IdleView {
	v := idleChild()
	v.Phase, v.Status = phase.Done, "done"
	return v
}

func TestTheCloseOfALeftPodNamesItsLiveRoles(t *testing.T) {
	t.Parallel()
	failedImplementer := func() pods.IdleView {
		v := leftChild()
		v.PodUID = "pod-a"
		v.Claims[0].State = supervise.StateFailed
		return v
	}
	for _, tc := range []struct {
		name  string
		view  pods.IdleView
		want  IdleHold
		roles []claim.Role
	}{
		{name: "every condition holds", view: leftChild(), roles: []claim.Role{claim.RoleImplementer}},
		{
			name: "a role is in a turn",
			view: func() pods.IdleView { v := leftChild(); v.Claims[0].State = supervise.StateWorking; return v }(),
			want: IdleHoldInTurn,
		},
		{name: "no live claim", view: failedImplementer()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := LeftPodClose(tc.view)
			if got.Hold != tc.want || got.Close != (tc.want == IdleHoldNone) {
				t.Fatalf("decision = %+v, want hold %s and a close only where nothing holds", got, tc.want)
			}
			var roles []claim.Role
			for _, c := range got.Claims {
				roles = append(roles, c.Role)
			}
			if !slices.Equal(roles, tc.roles) {
				t.Fatalf("roles = %v, want %v", roles, tc.roles)
			}
		})
	}
}
