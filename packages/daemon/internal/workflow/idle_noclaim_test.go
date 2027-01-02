package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	lingering := func(edit func(*pods.IdleView)) pods.IdleView {
		v := leftChild()
		until := idleNow.Add(time.Hour)
		v.Root = pods.IdleRoot{Phase: phase.Done, Status: "backlog", Generation: 2, LingerUntil: &until}
		edit(&v)
		return v
	}
	implementer := []claim.Role{claim.RoleImplementer}
	for _, tc := range []struct {
		name  string
		view  pods.IdleView
		want  IdleHold
		roles []claim.Role
	}{
		{name: "every condition holds", view: leftChild(), roles: implementer},
		{
			name: "a role is in a turn",
			view: func() pods.IdleView { v := leftChild(); v.Claims[0].State = supervise.StateWorking; return v }(),
			want: IdleHoldInTurn,
		},
		{name: "no live claim", view: failedImplementer()},
		{name: "the root left after the child had closed", view: lingering(func(*pods.IdleView) {}), roles: implementer},
		{name: "a closed root", view: lingering(func(v *pods.IdleView) {
			v.Issue, v.Root.Status, v.LingerUntil = v.Tree, "done", v.Root.LingerUntil
		}), roles: implementer},
		{name: "a parked root", view: lingering(func(v *pods.IdleView) {
			v.Issue, v.Status, v.LingerUntil = v.Tree, "backlog", v.Root.LingerUntil
		}), want: IdleHoldTreeNotLive},
		{name: "a parked child of a root that left", view: lingering(func(v *pods.IdleView) { v.Status = "backlog" }), want: IdleHoldTreeNotLive},
		{name: "a retro after the root left", view: lingering(func(v *pods.IdleView) { v.RetroHolds = true }), want: IdleHoldTreeNotLive},
		{name: "an open look after the root left", view: lingering(func(v *pods.IdleView) { v.CheckLookOpen = true }), want: IdleHoldTreeNotLive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := LeftPodClose(tc.view, func(c pods.IdleClaim) claim.SessionWork {
				return claim.ReadSessionWork(c.ActivityAt, c.LastTurnAt, c.ActivityBackground)
			})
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
