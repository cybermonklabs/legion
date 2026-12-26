package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func leftChild() pods.IdleView {
	v := idleChild()
	v.Phase, v.Status = phase.Done, "done"
	return v
}

func TestTheCloseOfALeftPodNamesItsLiveClaims(t *testing.T) {
	t.Parallel()
	const (
		implementer = "legion-legion-legion-209-implementer"
		agent       = "legion-legion-legion-209-implementer-2"
	)
	for _, tc := range []struct {
		name   string
		view   pods.IdleView
		want   IdleHold
		claims []store.ReleasedClaim
	}{
		{
			name: "one live claim",
			view: leftChild(),
			claims: []store.ReleasedClaim{
				{Token: implementer, Role: claim.RoleImplementer},
			},
		},
		{
			name: "live claims stay in snapshot order",
			view: func() pods.IdleView {
				v := leftChild()
				named := v.Claims[0]
				named.Token = agent
				named.State = supervise.StateReady
				v.Claims = []pods.IdleClaim{named, v.Claims[1], v.Claims[0]}
				return v
			}(),
			claims: []store.ReleasedClaim{
				{Token: agent, Role: claim.RoleImplementer},
				{Token: implementer, Role: claim.RoleImplementer},
			},
		},
		{
			name: "a queued suspension still needs a live claim to stop",
			view: func() pods.IdleView {
				v := leftChild()
				v.IssueSuspendQueued = true
				return v
			}(),
			claims: []store.ReleasedClaim{{Token: implementer, Role: claim.RoleImplementer}},
		},
		{
			name: "a role is in a turn",
			view: func() pods.IdleView {
				v := leftChild()
				v.Claims[0].State = supervise.StateWorking
				return v
			}(),
			want: IdleHoldInTurn,
		},
		{
			name: "no live claim",
			view: func() pods.IdleView {
				v := leftChild()
				v.Claims[0].State = supervise.StateFailed
				return v
			}(),
		},
		{
			name: "a queued suspension already covers a pod with no live claim",
			view: func() pods.IdleView {
				v := leftChild()
				v.Claims[0].State = supervise.StateFailed
				v.IssueSuspendQueued = true
				return v
			}(),
			want: IdleHoldTreeNotLive,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := LeftPodClose(tc.view)
			if got.Hold != tc.want || got.Close != (tc.want == IdleHoldNone) {
				t.Fatalf("decision = %+v, want hold %s and a close only where nothing holds", got, tc.want)
			}
			if !slices.Equal(got.Claims, tc.claims) {
				t.Fatalf("claims = %v, want %v", got.Claims, tc.claims)
			}
		})
	}
}
