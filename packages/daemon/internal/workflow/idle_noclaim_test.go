package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func unownedIssue() pods.IdleView {
	return pods.IdleView{
		Issue: "LEGION-310", Tree: "LEGION-310", Found: true,
		StepStanding: pods.StepStanding{Phase: phase.Implementing}, Status: "in_progress", Generation: 4,
		Root: pods.IdleRoot{Phase: phase.Implementing, Status: "in_progress", Generation: 4},
		Claims: []pods.IdleClaim{
			{
				Role: claim.RoleArchitect, State: supervise.StateFailed,
				UpdatedAt: idleNow.Add(-90 * time.Minute),
			},
			{
				Role: claim.RolePlanner, State: supervise.StateQueued,
				UpdatedAt: idleNow.Add(-60 * time.Minute),
			},
			{
				Role: claim.RoleImplementer, State: supervise.StateQueued,
				UpdatedAt: idleNow.Add(-40 * time.Minute),
			},
		},
	}
}

func TestTheRuleForAnIssueWithNoLiveClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		view    pods.IdleView
		sandbox bool
		want    IdleHold
	}{
		{
			name: "every condition holds", view: unownedIssue(), sandbox: true, want: IdleHoldNone,
		},
		{
			name: "the merged issue still verifies",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.Phase, v.Status = phase.Verifying, "testing"
				v.Root.Phase, v.Root.Status = phase.Verifying, "testing"
				return v
			}(),
			sandbox: true, want: IdleHoldVerifying,
		},
		{
			name: "a claim of the issue is live",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.Claims[2].State = supervise.StateIdle
				return v
			}(),
			sandbox: true, want: IdleHoldUnownedClaimLive,
		},
		{
			name: "the issue's Sandbox is gone", view: unownedIssue(), sandbox: false,
			want: IdleHoldUnownedSandboxGone,
		},
		{
			name: "a suspended claim still records a process",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.Claims[2].HasProcess = true
				return v
			}(),
			sandbox: true, want: IdleHoldUnownedClaimProcess,
		},
		{
			name:    "a delivery waits for a role of the issue",
			view:    func() pods.IdleView { v := unownedIssue(); v.Waiting = true; return v }(),
			sandbox: true, want: IdleHoldUnownedDelivery,
		},
		{
			name:    "the issue has left the workflow",
			view:    func() pods.IdleView { v := unownedIssue(); v.Status = "backlog"; return v }(),
			sandbox: true, want: IdleHoldUnownedTreeNotLive,
		},
		{
			name:    "the tree lingers after its close",
			view:    func() pods.IdleView { v := unownedIssue(); v.Root.LingerUntil = &idleNow; return v }(),
			sandbox: true, want: IdleHoldUnownedTreeNotLive,
		},
		{
			name:    "the project is paused",
			view:    func() pods.IdleView { v := unownedIssue(); v.Paused = true; return v }(),
			sandbox: true, want: IdleHoldPaused,
		},
		{
			name: "the project is paused and the pod is not idle",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.Paused = true
				v.Claims[0].UpdatedAt = idleNow.Add(-time.Minute)
				return v
			}(),
			sandbox: true, want: IdleHoldUnownedNotIdle,
		},
		{
			name:    "a release of that Sandbox is already under way",
			view:    func() pods.IdleView { v := unownedIssue(); v.Releasing = true; return v }(),
			sandbox: true, want: IdleHoldUnownedReleasing,
		},
		{
			name: "the newest claim write is inside the idle period",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.Claims[0].UpdatedAt = idleNow.Add(-time.Minute)
				return v
			}(),
			sandbox: true, want: IdleHoldUnownedNotIdle,
		},
		{
			name:    "the record holds no claim of the issue",
			view:    func() pods.IdleView { v := unownedIssue(); v.Claims = nil; return v }(),
			sandbox: true, want: IdleHoldUnownedNoClaim,
		},
		{
			name:    "the record does not hold the issue at all",
			view:    func() pods.IdleView { v := unownedIssue(); v.Found = false; return v }(),
			sandbox: true, want: IdleHoldUnownedNoClaim,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := UnownedPodRelease(tc.view, idleNow, idlePeriod, tc.sandbox)
			if got.Hold != tc.want {
				t.Fatalf("hold = %s, want %s", got.Hold, tc.want)
			}
			if want := tc.want == IdleHoldNone; got.Release != want {
				t.Fatalf("release = %v, want %v (hold %s)", got.Release, want, got.Hold)
			}
			if got.Close || len(got.Claims) != 0 {
				t.Fatalf("decision = %+v, want neither a close nor claims to suspend", got)
			}
		})
	}
}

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
			name: "the pod recorded activity inside the quiet period",
			view: func() pods.IdleView {
				v := leftChild()
				v.Claims[0].UpdatedAt = idleNow.Add(-time.Minute)
				return v
			}(),
			want: IdleHoldNotIdle,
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
			got := LeftPodClose(tc.view, idleNow, idlePeriod)
			if got.Hold != tc.want || got.Close != (tc.want == IdleHoldNone) || got.Release {
				t.Fatalf("decision = %+v, want hold %s and a close only where nothing holds", got, tc.want)
			}
			if !slices.Equal(got.Claims, tc.claims) {
				t.Fatalf("claims = %v, want %v", got.Claims, tc.claims)
			}
		})
	}
}
