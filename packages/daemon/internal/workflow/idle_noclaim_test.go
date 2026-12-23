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
			{
				Role: claim.RoleArchitect, State: supervise.StateFailed,
				UpdatedAt: idleNow.Add(-90 * time.Minute),
			},
			{
				Role: claim.RolePlanner, State: supervise.StateRetired,
				UpdatedAt: idleNow.Add(-60 * time.Minute),
			},
			{
				Role: claim.RoleImplementer, State: supervise.StateSuspended,
				SuspendedBy: supervise.SuspendedByDaemon,
				UpdatedAt:   idleNow.Add(-40 * time.Minute),
			},
		},
	}
}

// The pod of an issue every claim of which has stopped is released, and each condition that
// keeps such a pod standing is one row here, holding it under a hold of its own. The rows below
// the holds prove what this rule is deliberately not held by: a decline that says nothing of the
// disk the pod holds now (a read that failed, a start row after it, a pod made again since), and
// the two suspensions that are the daemon's own rather than an operator's. The rule is pure, so
// each row is the view, the clock, the idle period and whether the runtime holds the issue's
// Sandbox, and nothing else.
func TestTheRuleForAnIssueWithNoLiveClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		view    pods.IdleView
		sandbox bool
		kept    bool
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
				v.Claims[2].State, v.Claims[2].SuspendedBy = supervise.StateIdle, ""
				return v
			}(),
			sandbox: true, want: IdleHoldUnownedClaimLive,
		},
		{
			name: "a claim is suspended by an operator",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.Claims[2].SuspendedBy = supervise.SuspendedByOperator
				return v
			}(),
			sandbox: true, want: IdleHoldUnownedSuspensionHolds,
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
			name:    "the resume left an unused pod held",
			view:    func() pods.IdleView { v := unownedIssue(); v.PauseHeld = true; v.PauseUnused = true; return v }(),
			sandbox: true, want: IdleHoldNone,
		},
		{
			name: "a pause still holds the pod",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PauseHeld, v.Paused = true, true
				return v
			}(),
			sandbox: true, want: IdleHoldUnownedPauseHeld,
		},
		{
			name:    "a held row or an owed launch keeps the post-pause pod",
			view:    func() pods.IdleView { v := unownedIssue(); v.PauseHeld = true; return v }(),
			sandbox: true, want: IdleHoldUnownedPauseHeld,
		},
		{
			name: "an update round owns the unused post-pause pod",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PauseHeld, v.PauseUnused, v.Claims[0].UpdateRound = true, true, "pod:round"
				return v
			}(),
			sandbox: true, want: IdleHoldUnownedPauseHeld,
		},
		{
			name: "a post-pause claim still records its process",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PauseHeld, v.Claims[0].HasProcess = true, true
				return v
			}(),
			sandbox: true, want: IdleHoldUnownedClaimProcess,
		},
		{
			name: "a post-pause role waits for a slot",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PauseHeld, v.Claims[0].State = true, supervise.StateQueued
				return v
			}(),
			sandbox: true, want: IdleHoldUnownedClaimLive,
		},
		{
			name: "a post-pause role is launching",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PauseHeld, v.Claims[0].State = true, supervise.StateLaunching
				return v
			}(),
			sandbox: true, want: IdleHoldUnownedClaimLive,
		},
		{
			name:    "the project is paused and no pause holds the pod",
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
		{
			name: "a decline for unpushed work on the pod's disk",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork, StartedRow: 5}
				v.Claims[2].LastStartRow = 5
				return v
			}(),
			sandbox: true, want: IdleHoldUnownedUnpushedWork,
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
			sandbox: true, want: IdleHoldNone,
		},
		{
			name: "the project is paused and a decline holds the pod",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.Paused = true
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork}
				return v
			}(),
			sandbox: true, want: IdleHoldUnownedUnpushedWork,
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
			sandbox: true, want: IdleHoldNone,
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
			sandbox: true, want: IdleHoldUnownedUnpushedWork,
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
			sandbox: true, want: IdleHoldNone,
		},
		{
			name: "a start row after the decline where the runtime names no pod lets the pod go",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork, StartedRow: 5, PodUID: "pod-a"}
				v.Claims[2].LastStartRow = 6
				return v
			}(),
			sandbox: true, want: IdleHoldNone,
		},
		{
			name: "a decline read in another pod than the one the runtime holds now",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PodUID = "pod-b"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork, PodUID: "pod-a"}
				return v
			}(),
			sandbox: true, want: IdleHoldNone,
		},
		{
			name: "a decline for a workspace the check could not read after a read that found work",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PodUID = "pod-a"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineWorkspaceUnread, PodUID: "pod-a", Work: true}
				return v
			}(),
			sandbox: true, want: IdleHoldUnownedUnpushedWork,
		},
		{
			name: "a decline for a workspace the check could not read and no work on record",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PodUID = "pod-a"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineWorkspaceUnread, PodUID: "pod-a"}
				return v
			}(),
			sandbox: true, want: IdleHoldUnownedWorkspaceUnread,
		},
		{
			name: "a decline for a workspace the check could not read, past its retry",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PodUID = "pod-a"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-pods.DeclineUnreadRetry - time.Minute), Reason: pods.DeclineWorkspaceUnread, PodUID: "pod-a"}
				return v
			}(),
			sandbox: true, want: IdleHoldNone,
		},
		{
			name: "a kept volume and a decline for a workspace the check could not read",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PodUID = "pod-a"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineWorkspaceUnread, PodUID: "pod-a"}
				return v
			}(),
			sandbox: true, kept: true, want: IdleHoldNone,
		},
		{
			name: "a decline of a pod no path can read, past the retry of a failed read",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PodUID = "pod-a"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-2 * pods.DeclineUnreadRetry), Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a"}
				return v
			}(),
			sandbox: true, want: IdleHoldUnownedWorkspaceNoReader,
		},
		{
			name: "a kept volume and a decline of a pod no path can read",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.PodUID = "pod-a"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a"}
				return v
			}(),
			sandbox: true, kept: true, want: IdleHoldNone,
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
			sandbox: true, want: IdleHoldNone,
		},
		{
			name: "a claim an earlier release suspended",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.Claims[2].SuspendedBy = supervise.SuspendedByReleased
				return v
			}(),
			sandbox: true, want: IdleHoldNone,
		},
		{
			name: "a claim suspended before the source was recorded",
			view: func() pods.IdleView {
				v := unownedIssue()
				v.Claims[2].SuspendedBy = supervise.SuspendedByUnknown
				return v
			}(),
			sandbox: true, want: IdleHoldNone,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := tc.view
			got := UnownedPodRelease(view, idleNow, idlePeriod, tc.sandbox)
			if got.TurnsOnKeptVolume() {
				view.KeptVolume = tc.kept
				got = UnownedPodRelease(view, idleNow, idlePeriod, tc.sandbox)
			}
			if got.Hold != tc.want {
				t.Fatalf("hold = %s, want %s", got.Hold, tc.want)
			}
			if want := tc.want == IdleHoldNone; got.Release != want {
				t.Fatalf("release = %v, want %v (hold %s)", got.Release, want, got.Hold)
			}
			if want := got.Release && !tc.kept; got.Read != want {
				t.Fatalf("read = %v, want %v: a release reads the disk it deletes, and a kept volume is not deleted", got.Read, want)
			}
			if len(got.Roles()) != 0 {
				t.Fatalf("roles = %v, want none: this release suspends no role", got.Roles())
			}
		})
	}
}

func leftChild() pods.IdleView {
	v := idleChild()
	v.Phase, v.Status = phase.Done, "done"
	return v
}

// A close with a live claim deletes a disk a role worked on, so it reads that disk first, as the
// idle release does: the decision names the live roles and the daemon queues one workspace check,
// which queues the stops only where it finds nothing unpushed. A decline that stands keeps the pod
// with its work, and while the check waits the pod is the daemon's own act under way. A pod with
// no live claim has no role to read through, so the decline on record is the one word the daemon
// has of its disk: where it says the disk holds work (pods.IdleDecline.HoldsUnpushedWork), the pod
// is kept as the release of a pod no claim owns keeps it, and otherwise it is closed.
// LeftPodCloseAfterCheck is the check's own decision once its read found nothing, and reads no
// decline and no queued check: it is that check. It reads the moment the read began, and a turn
// that started after it, by any claim, is one the read may not have seen.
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
			name: "a live role, a standing decline and a pod that recorded something inside the period",
			view: func() pods.IdleView {
				v := leftChild()
				v.Declined = standing
				v.Claims[0].UpdatedAt = idleNow.Add(-time.Minute)
				return v
			}(),
			want: IdleHoldNotIdle,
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
			got := LeftPodClose(tc.view, idleNow, idlePeriod)
			if got.Hold != tc.want || got.Close != (tc.want == IdleHoldNone) || got.Release {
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
