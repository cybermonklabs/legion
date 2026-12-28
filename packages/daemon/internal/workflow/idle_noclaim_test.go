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

func unownedIssue() pods.IdleView {
	return pods.IdleView{
		Issue: "LEGION-310", Tree: "LEGION-310", Found: true,
		StepStanding: pods.StepStanding{Phase: phase.Implementing}, Status: "in_progress", Generation: 4,
		Root: pods.IdleRoot{Phase: phase.Implementing, Status: "in_progress", Generation: 4},
		Claims: []pods.IdleClaim{
			{Role: claim.RoleArchitect, State: supervise.StateFailed},
			{Role: claim.RolePlanner, State: supervise.StateQueued},
			{Role: claim.RoleImplementer, State: supervise.StateQueued},
		},
	}
}

func TestTheDiskHoldOfAPodNoRoleRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		view pods.IdleView
		kept bool
		want IdleHold
	}{
		{
			name: "no decline on record", view: unownedIssue(), want: IdleHoldNone,
		},
		{
			name: "a decline for unpushed work on the pod's disk",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork, StartedRow: 5}
				v.Claims[2].LastStartRow = 5
				return v
			}(),
			want: IdleHoldUnownedUnpushedWork,
		},
		{
			name: "a turn start after the decline's check ends it",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.Claims[2].LastTurnStart = idleNow.Add(-20 * time.Minute)
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), CheckedAt: idleNow.Add(-30 * time.Minute),
					Reason: pods.DeclineUnpushedWork, PodUID: "pod-a"}
				v.PodUID = "pod-a"
				return v
			}(),
			want: IdleHoldNone,
		},
		{
			name: "the project is paused and a decline holds the pod",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.Paused = true
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork}
				return v
			}(),
			want: IdleHoldUnownedUnpushedWork,
		},
		{
			name: "a start row after the decline in the same pod ends it",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PodUID = "pod-a"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork, StartedRow: 5, PodUID: "pod-a"}
				v.Claims[2].LastStartRow = 6
				return v
			}(),
			want: IdleHoldNone,
		},
		{
			name: "a decline in the same pod with no start and no turn since keeps it",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PodUID = "pod-a"
				v.Claims[2].LastStartRow, v.Claims[2].LastTurnStart = 5, idleNow.Add(-40*time.Minute)
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork, StartedRow: 5, PodUID: "pod-a"}
				return v
			}(),
			want: IdleHoldUnownedUnpushedWork,
		},
		{
			name: "a start row after a decline that names no pod lets the pod go",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PodUID = "pod-a"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork, StartedRow: 5}
				v.Claims[2].LastStartRow = 6
				return v
			}(),
			want: IdleHoldNone,
		},
		{
			name: "a start row after the decline where the runtime names no pod lets the pod go",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork, StartedRow: 5, PodUID: "pod-a"}
				v.Claims[2].LastStartRow = 6
				return v
			}(),
			want: IdleHoldNone,
		},
		{
			name: "a decline read in another pod than the one the runtime holds now",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PodUID = "pod-b"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork, PodUID: "pod-a"}
				return v
			}(),
			want: IdleHoldNone,
		},
		{
			name: "a decline for a workspace the check could not read after a read that found work",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PodUID = "pod-a"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineWorkspaceUnread, PodUID: "pod-a", Work: true}
				return v
			}(),
			want: IdleHoldUnownedUnpushedWork,
		},
		{
			name: "a decline for a workspace the check could not read and no work on record",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PodUID = "pod-a"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineWorkspaceUnread, PodUID: "pod-a"}
				return v
			}(),
			want: IdleHoldUnownedWorkspaceUnread,
		},
		{
			name: "a decline for a workspace the check could not read, past its retry",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PodUID = "pod-a"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-pods.DeclineUnreadRetry - time.Minute), Reason: pods.DeclineWorkspaceUnread, PodUID: "pod-a"}
				return v
			}(),
			want: IdleHoldNone,
		},
		{
			name: "a kept volume and a decline for a workspace the check could not read",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PodUID = "pod-a"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineWorkspaceUnread, PodUID: "pod-a"}
				return v
			}(),
			kept: true, want: IdleHoldNone,
		},
		{
			name: "a decline of a pod no path can read, past the retry of a failed read",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PodUID = "pod-a"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-2 * pods.DeclineUnreadRetry), Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a"}
				return v
			}(),
			want: IdleHoldUnownedWorkspaceNoReader,
		},
		{
			name: "a kept volume and a decline of a pod no path can read",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PodUID = "pod-a"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a"}
				return v
			}(),
			kept: true, want: IdleHoldNone,
		},
		{
			name: "a decline of a pod no path can read and a confirmation that holds",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PodUID = "pod-a"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a",
					Confirmation: pods.ReleaseConfirmation{ID: 1, PodUID: "pod-a"}}
				return v
			}(),
			want: IdleHoldNone,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := tc.view
			got := NoRoleDiskHold(view, idleNow)
			if (IdleDecision{Hold: got}).TurnsOnKeptVolume() {
				view.KeptVolume = tc.kept
				got = NoRoleDiskHold(view, idleNow)
			}
			if got != tc.want {
				t.Fatalf("hold = %s, want %s", got, tc.want)
			}
		})
	}
}

func leftChild() pods.IdleView {
	v := idleChild()
	v.Phase, v.Status = phase.Done, "done"
	return v
}

func TestTheCloseOfAParkedVerifyingChildsPod(t *testing.T) {
	t.Parallel()
	parkedChild := func(change func(v *pods.IdleView)) pods.IdleView {
		v := leftChild()
		v.Phase, v.Status, v.CheckOpen = phase.Verifying, "backlog", true
		v.Claims[0].State = supervise.StateQueued
		change(&v)
		return v
	}
	for _, tc := range []struct {
		name string
		view pods.IdleView
		want IdleHold
	}{
		{name: "in backlog", view: parkedChild(func(*pods.IdleView) {})},
		{name: "in icebox", view: parkedChild(func(v *pods.IdleView) { v.Status = "icebox" })},
		{name: "a look open", view: parkedChild(func(v *pods.IdleView) { v.CheckLookOpen = true }), want: IdleHoldTreeNotLive},
		{name: "a retro open", view: parkedChild(func(v *pods.IdleView) { v.RetroHolds = true }), want: IdleHoldTreeNotLive},
		{name: "a role stop queued", view: parkedChild(func(v *pods.IdleView) { v.RoleStopQueued = true }), want: IdleHoldTreeNotLive},
		{name: "a suspension queued", view: parkedChild(func(v *pods.IdleView) { v.IssueSuspendQueued = true }), want: IdleHoldTreeNotLive},
		{name: "still in the workflow", view: parkedChild(func(v *pods.IdleView) { v.Status = "testing" }), want: IdleHoldTreeNotLive},
		{name: "a tree root", view: parkedChild(func(v *pods.IdleView) { v.Tree = v.Issue }), want: IdleHoldTreeNotLive},
		{name: "the project paused", view: parkedChild(func(v *pods.IdleView) { v.Paused = true }), want: IdleHoldPaused},
		{name: "a delivery waiting", view: parkedChild(func(v *pods.IdleView) { v.Waiting = true }), want: IdleHoldDelivery},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := LeftPodClose(tc.view, idleNow)
			if closes := tc.want == IdleHoldNone; got.Hold != tc.want || got.Close != closes || got.Read != closes {
				t.Fatalf("decision = %+v, want hold %s and a read before the close only where nothing holds", got, tc.want)
			}
		})
	}
}

func TestTheCloseOfALeftPodReadsTheWorkspaceOfALiveRoleFirst(t *testing.T) {
	t.Parallel()
	standing := pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork}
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
			name: "the close's workspace check is still queued",
			view: func() pods.IdleView { v := leftChild(); v.WorkspaceCheckQueued = true; return v }(),
			want: IdleHoldReleasing,
		},
		{
			name: "a live role and a standing decline for unpushed work",
			view: func() pods.IdleView { v := leftChild(); v.Declined = standing; return v }(),
			want: IdleHoldUnpushedWork,
		},
		{
			name: "a live role and a standing decline for a workspace the check could not read",
			view: func() pods.IdleView {
				v := leftChild()
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineWorkspaceUnread}
				return v
			}(),
			want: IdleHoldWorkspaceUnread,
		},
		{
			name: "no live claim and a decline that says the disk holds work",
			view: func() pods.IdleView {
				v := failedImplementer()
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), CheckedAt: idleNow.Add(-30 * time.Minute),
					Reason: pods.DeclineUnpushedWork, PodUID: "pod-a", Work: true}
				return v
			}(),
			want: IdleHoldUnownedUnpushedWork,
		},
		{
			name: "no live claim, a decline that says the disk holds work, and a start since its check",
			view: func() pods.IdleView {
				v := failedImplementer()
				v.Claims[0].LastStartRow = 7
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), CheckedAt: idleNow.Add(-30 * time.Minute),
					Reason: pods.DeclineUnpushedWork, StartedRow: 6, PodUID: "pod-a", Work: true}
				return v
			}(),
		},
		{
			name: "no live claim, a decline that says the disk holds work, and a turn since its check",
			view: func() pods.IdleView {
				v := failedImplementer()
				v.Claims[0].LastTurnStart = idleNow.Add(-20 * time.Minute)
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), CheckedAt: idleNow.Add(-30 * time.Minute),
					Reason: pods.DeclineUnpushedWork, PodUID: "pod-a", Work: true}
				return v
			}(),
		},
		{
			name: "no live claim and a decline for a workspace the launcher could not read",
			view: func() pods.IdleView {
				v := failedImplementer()
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), CheckedAt: idleNow.Add(-30 * time.Minute),
					Reason: pods.DeclineWorkspaceUnread, PodUID: "pod-a"}
				return v
			}(),
			want: IdleHoldUnownedWorkspaceUnread,
		},
		{
			name: "a live role and a standing decline of a pod no path can read",
			view: func() pods.IdleView {
				v := leftChild()
				v.Declined = pods.IdleDecline{At: idleNow.Add(-2 * pods.DeclineUnreadRetry), Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a"}
				return v
			}(),
			want: IdleHoldWorkspaceNoReader,
		},
		{
			name: "no live claim and a decline of a pod no path can read",
			view: func() pods.IdleView {
				v := failedImplementer()
				v.Declined = pods.IdleDecline{At: idleNow.Add(-2 * pods.DeclineUnreadRetry), CheckedAt: idleNow.Add(-2 * pods.DeclineUnreadRetry),
					Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a"}
				return v
			}(),
			want: IdleHoldUnownedWorkspaceNoReader,
		},
		{name: "no live claim and no decline", view: failedImplementer()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := LeftPodClose(tc.view, idleNow)
			if got.Hold != tc.want || got.Close != (tc.want == IdleHoldNone) {
				t.Fatalf("decision = %+v, want hold %s and a close only where nothing holds", got, tc.want)
			}
			if !slices.Equal(got.Roles(), tc.roles) {
				t.Fatalf("roles = %v, want %v", got.Roles(), tc.roles)
			}
			if want := got.Close && len(tc.roles) == 0; got.Read != want {
				t.Fatalf("read = %v, want %v", got.Read, want)
			}
		})
	}

	t.Run("after the check", func(t *testing.T) {
		turnStart := idleNow.Add(-time.Minute)
		v := leftChild()
		v.WorkspaceCheckQueued, v.Declined = true, standing
		v.Claims[0].LastTurnStart = turnStart
		if got := LeftPodCloseAfterCheck(v, turnStart); !got.Close || !slices.Equal(got.Roles(), []claim.Role{claim.RoleImplementer}) {
			t.Fatalf("decision after a clean read = %+v, want the close of the implementer", got)
		}
		for i := range v.Claims {
			turned := v
			turned.Claims = slices.Clone(v.Claims)
			turned.Claims[i].LastTurnStart = turnStart.Add(time.Second)
			if got := LeftPodCloseAfterCheck(turned, turnStart); got.Close || got.Hold != IdleHoldNotIdle {
				t.Fatalf("decision after a clean read with the %s's turn since = %+v, want %s", turned.Claims[i].Role, got, IdleHoldNotIdle)
			}
		}
		v.Claims[0].State = supervise.StateWorking
		if got := LeftPodCloseAfterCheck(v, turnStart); got.Close || got.Hold != IdleHoldInTurn {
			t.Fatalf("decision after a clean read with a turn running = %+v, want %s", got, IdleHoldInTurn)
		}
	})
}
