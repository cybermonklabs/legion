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

// leftChild is idleChild once the child left the workflow while its tree runs on: its phase done
// and its status done, its root still in the workflow, and its implementer still live and quiet.
// That is the pod a close takes (LeftPodClose), and each row below changes one thing about it.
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
	// failedImplementer is leftChild with no live claim: its implementer failed and records no
	// process, its tester suspended beside it.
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
			// The decline's conjunct is after the quiet one, as in the idle rule.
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
			// The implementer failed after a check found one commit on this pod's disk, and no
			// role is left to read it again: the close would delete the work.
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
			// A role came back into the pod after that check and failed again: its process can
			// have pushed the work, so the close reads the disk again (the Legion reviewer's point
			// 2 on R6).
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
			// The same for a turn since the check, of a claim that records no process now.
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
			// R6: the pod's launcher could not read the disk, and that decline stands.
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
			if got.Hold != tc.want || got.Close != (tc.want == IdleHoldNone) {
				t.Fatalf("decision = %+v, want hold %s and a close only where nothing holds", got, tc.want)
			}
			if !slices.Equal(got.Roles(), tc.roles) {
				t.Fatalf("roles = %v, want %v", got.Roles(), tc.roles)
			}
			// R6: a close with no live role has the pod's launcher read the disk first; one with a
			// live role reads through that role.
			if want := got.Close && len(tc.roles) == 0; got.Read != want {
				t.Fatalf("read = %v, want %v", got.Read, want)
			}
		})
	}

	t.Run("after the check", func(t *testing.T) {
		// turnStart is the newest turn start of the pass that queued the check.
		turnStart := idleNow.Add(-time.Minute)
		// The check found nothing: its own queued row and the decline it replaces hold nothing.
		v := leftChild()
		v.WorkspaceCheckQueued, v.Declined = true, standing
		v.Claims[0].LastTurnStart = turnStart
		if got := LeftPodCloseAfterCheck(v, turnStart); !got.Close || !slices.Equal(got.Roles(), []claim.Role{claim.RoleImplementer}) {
			t.Fatalf("decision after a clean read = %+v, want the close of the implementer", got)
		}
		// A turn that started after the pass, of a claim that is no longer live as much as of a
		// live one, is one the read may not have seen, even where it began before the read and
		// ended while it ran: the next pass reads again.
		for i := range v.Claims {
			turned := v
			turned.Claims = slices.Clone(v.Claims)
			turned.Claims[i].LastTurnStart = turnStart.Add(time.Second)
			if got := LeftPodCloseAfterCheck(turned, turnStart); got.Close || got.Hold != IdleHoldNotIdle {
				t.Fatalf("decision after a clean read with the %s's turn since = %+v, want %s", turned.Claims[i].Role, got, IdleHoldNotIdle)
			}
		}
		// A role in a turn now holds the close for the next pass's read.
		v.Claims[0].State = supervise.StateWorking
		if got := LeftPodCloseAfterCheck(v, turnStart); got.Close || got.Hold != IdleHoldInTurn {
			t.Fatalf("decision after a clean read with a turn running = %+v, want %s", got, IdleHoldInTurn)
		}
	})
}
