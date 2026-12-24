package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

var (
	idleNow      = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	idlePeriod   = 10 * time.Minute
	idleContract = 47
	idlePod      = "9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22"
)

func idleChild() pods.IdleView {
	return pods.IdleView{
		Issue: "LEGION-209", Project: "legion", Tree: "LEGION-208", Found: true,
		StepStanding: pods.StepStanding{Phase: phase.Implementing, Planned: true,
			Running: []pods.RunningRow{{Task: "default", Kind: "step", Position: 2, Role: "implementer", Agent: "implementer"}}},
		Status: "in_progress", Generation: 3,
		Root: pods.IdleRoot{Phase: phase.Admitted, Status: "in_progress", Generation: 2},
		Claims: []pods.IdleClaim{
			{
				Token: "legion-legion-legion-209-implementer", Role: claim.RoleImplementer,
				State: supervise.StateIdle, PluginContract: idleContract, ServingGeneration: 3,
				ServingEntry: 3, RowEntry: 3,
				WorkTask: "default", WorkRole: claim.RoleImplementer, WorkPhase: phase.Implementing,
				LastTurnAt: idleNow.Add(-20 * time.Minute),
				ActivityAt: idleNow.Add(-15 * time.Minute), UpdatedAt: idleNow.Add(-15 * time.Minute),
			},
			{
				Token: "legion-legion-legion-209-tester", Role: claim.RoleTester, State: supervise.StateSuspended,
				PluginContract: 11, UpdatedAt: idleNow.Add(-40 * time.Minute),
			},
		},
	}
}

func idleRoot() pods.IdleView {
	view := idleChild()
	view.Issue, view.Tree, view.Phase = "LEGION-208", "LEGION-208", phase.Admitted
	view.Generation = 2
	view.Claims = view.Claims[:1]
	view.Claims[0].Token, view.Claims[0].Role = "legion-legion-legion-208-architect", claim.RoleArchitect
	view.Claims[0].ServingGeneration = 2
	view.Planned, view.Running = false, nil
	view.Claims[0].WorkTask, view.Claims[0].WorkRole, view.Claims[0].WorkPhase = "", "", ""
	return view
}

func idleRetroChild() pods.IdleView {
	view := idleChild()
	view.Phase, view.Status, view.RetroHolds = phase.Done, "done", true
	view.Claims[1] = view.Claims[0]
	view.Claims[1].Role = claim.RoleTester
	return view
}

func idleRetroRoot() pods.IdleView {
	view := idleRoot()
	view.Phase, view.Status, view.RetroHolds = phase.Done, "done", true
	view.Root.Phase, view.Root.Status = phase.Done, "done"
	view.Claims = append(view.Claims, view.Claims[0])
	view.Claims[1].Role = claim.RoleTester
	return view
}

type idleRuleRow struct {
	name    string
	view    pods.IdleView
	image   runtime.PodImage
	drifted bool
	want    IdleHold
	roles   []claim.Role
}

func decideIdleRows(t *testing.T, rows []idleRuleRow) {
	t.Helper()
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			got := IdleRelease(tc.view, idleNow, idlePeriod, tc.image, tc.drifted)
			if got.Hold != tc.want {
				t.Fatalf("hold = %s, want %s", got.Hold, tc.want)
			}
			if want := tc.want == IdleHoldNone; got.Release != want {
				t.Fatalf("release = %v, want %v (hold %s)", got.Release, want, got.Hold)
			}
			if len(got.Roles()) != len(tc.roles) {
				t.Fatalf("roles = %v, want %v", got.Roles(), tc.roles)
			}
			for i, role := range tc.roles {
				if got.Roles()[i] != role {
					t.Fatalf("roles = %v, want %v", got.Roles(), tc.roles)
				}
			}
		})
	}
}

func TestTheIdleRuleNamesTheOneConditionThatHeldEachPod(t *testing.T) {
	t.Parallel()
	decideIdleRows(t, []idleRuleRow{
		{
			name: "every condition holds", view: idleChild(), image: runtime.PodImageConfigured, want: IdleHoldNone,
			roles: []claim.Role{claim.RoleImplementer},
		},
		{
			name:  "the record holds no such issue",
			view:  func() pods.IdleView { v := idleChild(); v.Found = false; return v }(),
			image: runtime.PodImageConfigured, want: IdleHoldNoPod,
		},
		{
			name: "the pod has no live claim",
			view: func() pods.IdleView {
				v := idleChild()
				v.Claims[0].State = supervise.StateRetired
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNoLiveClaim,
		},
		{
			name:  "a release of the pod is already in progress",
			view:  func() pods.IdleView { v := idleChild(); v.Releasing = true; return v }(),
			image: runtime.PodImageConfigured, want: IdleHoldReleasing,
		},
		{
			name:  "the issue has left the workflow",
			view:  func() pods.IdleView { v := idleChild(); v.Status = "backlog"; return v }(),
			image: runtime.PodImageConfigured, want: IdleHoldTreeNotLive,
		},
		{
			name:  "the tree root lingers",
			view:  func() pods.IdleView { v := idleChild(); v.Root.LingerUntil = &idleNow; return v }(),
			image: runtime.PodImageConfigured, want: IdleHoldTreeNotLive,
		},
		{
			name:  "a retro after the close holds a closed child's pod while a look of its check is open",
			view:  func() pods.IdleView { v := idleRetroChild(); v.CheckLookOpen = true; return v }(),
			image: runtime.PodImageConfigured, want: IdleHoldTreeNotLive,
		},
		{
			name: "a retro after the close holds a closed child's pod and no look of its check is open",
			view: idleRetroChild(), image: runtime.PodImageConfigured, want: IdleHoldNone,
			roles: []claim.Role{claim.RoleImplementer, claim.RoleTester},
		},
		{
			name:  "a closed root's tree takes a retro's wake while a look of the root's check is open",
			view:  func() pods.IdleView { v := idleRetroRoot(); v.CheckLookOpen = true; return v }(),
			image: runtime.PodImageConfigured, want: IdleHoldTreeNotLive,
		},
		{
			name: "a closed root's tree takes a retro's wake and no look of the root's check is open",
			view: idleRetroRoot(), image: runtime.PodImageConfigured, want: IdleHoldNone,
			roles: []claim.Role{claim.RoleArchitect, claim.RoleTester},
		},
		{
			name: "a look is open on a pod the ordinary rule makes live",
			view: func() pods.IdleView {
				v := idleRoot()
				v.RetroHolds, v.CheckOpen, v.CheckLookOpen = true, true, true
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNone, roles: []claim.Role{claim.RoleArchitect},
		},
		{
			name:  "the project is paused",
			view:  func() pods.IdleView { v := idleChild(); v.Paused = true; return v }(),
			image: runtime.PodImageConfigured, want: IdleHoldPaused,
		},
		{
			name:  "a pause holds the pod",
			view:  func() pods.IdleView { v := idleChild(); v.PauseHeld = true; return v }(),
			image: runtime.PodImageConfigured, want: IdleHoldPauseHeld,
		},
		{
			name: "the project is paused and its pod holds no live claim",
			view: func() pods.IdleView {
				v := idleChild()
				v.Paused, v.Claims[0].State = true, supervise.StateSuspended
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldPaused,
		},
		{
			name: "the root waits on a person who has not answered",
			view: func() pods.IdleView {
				v := idleRoot()
				v.Phase, v.Root.Phase, v.Root.AwaitingPerson = phase.AwaitingPerson, phase.AwaitingPerson, true
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldAwaitingPerson,
		},
		{
			name: "the root's person has answered and it waits only for the pass that resumes it",
			view: func() pods.IdleView {
				v := idleRoot()
				v.Phase, v.Root.Phase = phase.AwaitingPerson, phase.AwaitingPerson
				v.Root.AwaitingPerson, v.Root.Answered = true, true
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNone, roles: []claim.Role{claim.RoleArchitect},
		},
		{
			name: "a child of a root that waits on a person",
			view: func() pods.IdleView {
				v := idleChild()
				v.Root.Phase, v.Root.AwaitingPerson = phase.AwaitingPerson, true
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNone, roles: []claim.Role{claim.RoleImplementer},
		},
		{
			name: "the pod's image could not be read", view: idleChild(), image: runtime.PodImageUnread, want: IdleHoldImage,
		},
		{
			name: "the pod runs another image than the configured one", view: idleChild(), image: runtime.PodImageOther,
			want: IdleHoldNone, roles: []claim.Role{claim.RoleImplementer},
		},
		{
			name: "the pod was built from a repository the issue has left", view: idleChild(),
			image: runtime.PodImageConfigured, drifted: true, want: IdleHoldRepository,
		},
		{
			name: "a pod on another image and behind on its repository", view: idleChild(),
			image: runtime.PodImageOther, drifted: true, want: IdleHoldRepository,
		},
		{
			name: "a pod whose image could not be read and behind on its repository", view: idleChild(),
			image: runtime.PodImageUnread, drifted: true, want: IdleHoldImage,
		},
		{
			name:  "a live claim speaks an older plugin contract",
			view:  func() pods.IdleView { v := idleChild(); v.Claims[0].PluginContract = idleContract - 1; return v }(),
			image: runtime.PodImageConfigured, want: IdleHoldNone, roles: []claim.Role{claim.RoleImplementer},
		},
		{
			name: "an update round of the pod is open on a live claim",
			view: func() pods.IdleView {
				v := idleChild()
				v.Claims[0].UpdateRound = supervise.PodRound(idlePod)
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldUpdateRound,
		},
		{
			name: "only a suspended claim records an update round",
			view: func() pods.IdleView {
				v := idleChild()
				v.Claims[1].UpdateRound = supervise.PodRound(idlePod)
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNone, roles: []claim.Role{claim.RoleImplementer},
		},
		{
			name:  "a role is in a turn",
			view:  func() pods.IdleView { v := idleChild(); v.Claims[0].State = supervise.StateWorking; return v }(),
			image: runtime.PodImageConfigured, want: IdleHoldInTurn,
		},
		{
			name:  "a role's launch is not yet known",
			view:  func() pods.IdleView { v := idleChild(); v.Claims[0].State = supervise.StateLaunchUncertain; return v }(),
			image: runtime.PodImageConfigured, want: IdleHoldInTurn,
		},
		{
			name: "a task waits for delivery to a role of the pod",
			view: func() pods.IdleView {
				v := idleChild()
				v.Waiting = true
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldDelivery,
		},
		{
			name: "a live role's session reported background work of its own",
			view: func() pods.IdleView {
				v := idleChild()
				v.Claims[0].ActivityBackground = true
				v.Claims[0].ActivityKinds = []string{"async-job"}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldBackgroundWork,
		},
		{
			name:  "a live role's session has reported nothing",
			view:  func() pods.IdleView { v := idleChild(); v.Claims[0].ActivityAt = time.Time{}; return v }(),
			image: runtime.PodImageConfigured, want: IdleHoldUnreported,
		},
		{
			name: "a live role's report predates its last turn",
			view: func() pods.IdleView {
				v := idleChild()
				v.Claims[0].ActivityAt = v.Claims[0].LastTurnAt.Add(-time.Minute)
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldUnreported,
		},
		{
			name: "an open phase's reminder is due after the period",
			view: func() pods.IdleView {
				v := idleChild()
				v.Claims[0].ActivityNextReminderAt = idleNow.Add(5 * time.Minute)
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNone, roles: []claim.Role{claim.RoleImplementer},
		},
		{
			name: "a reminder of a worker whose phase is not open",
			view: func() pods.IdleView {
				v := idleChild()
				v.Phase = phase.Reviewing
				v.Running = []pods.RunningRow{{Task: "default", Kind: record.PlaceStep, Position: 4, Role: "reviewer", At: 4}}
				v.Claims[0].ActivityNextReminderAt = idleNow.Add(-time.Minute)
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNone, roles: []claim.Role{claim.RoleImplementer},
		},
		{
			name: "a reminder of a worker serving an earlier generation",
			view: func() pods.IdleView {
				v := idleChild()
				v.Claims[0].ServingGeneration = 2
				v.Claims[0].ActivityNextReminderAt = idleNow.Add(-time.Minute)
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNone, roles: []claim.Role{claim.RoleImplementer},
		},
		{
			name: "the pod recorded something inside the idle period",
			view: func() pods.IdleView {
				v := idleChild()
				v.Claims[0].UpdatedAt = idleNow.Add(-time.Minute)
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNotIdle,
		},
		{
			name: "a decline for unpushed work stands",
			view: func() pods.IdleView {
				v := idleChild()
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldUnpushedWork,
		},
		{
			name: "a turn that started before the decline does not end it",
			view: func() pods.IdleView {
				v := idleChild()
				v.Claims[0].LastTurnStart = idleNow.Add(-40 * time.Minute)
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldUnpushedWork,
		},
		{
			name: "a live role's turn after the decline ends it",
			view: func() pods.IdleView {
				v := idleChild()
				v.Claims[0].LastTurnStart = idleNow.Add(-20 * time.Minute)
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNone, roles: []claim.Role{claim.RoleImplementer},
		},
		{
			name: "a turn start of a claim that is not live does not end the decline",
			view: func() pods.IdleView {
				v := idleChild()
				v.Claims[1].LastTurnStart = idleNow.Add(-20 * time.Minute)
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldUnpushedWork,
		},
		{
			name: "a start row higher than the decline's ends it",
			view: func() pods.IdleView {
				v := idleChild()
				v.Claims[1].LastStartRow = 6
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork, StartedRow: 5}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNone, roles: []claim.Role{claim.RoleImplementer},
		},
		{
			name: "a decline for a workspace the check could not read stands inside its retry",
			view: func() pods.IdleView {
				v := idleChild()
				v.Declined = pods.IdleDecline{At: idleNow.Add(-pods.DeclineUnreadRetry + time.Minute), Reason: pods.DeclineWorkspaceUnread}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldWorkspaceUnread,
		},
		{
			name: "a decline for a workspace the check could not read ends after its retry",
			view: func() pods.IdleView {
				v := idleChild()
				v.Declined = pods.IdleDecline{At: idleNow.Add(-pods.DeclineUnreadRetry), Reason: pods.DeclineWorkspaceUnread}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNone, roles: []claim.Role{claim.RoleImplementer},
		},
		{
			name: "a decline for a workspace the check could not read retries from its last check",
			view: func() pods.IdleView {
				v := idleChild()
				v.Declined = pods.IdleDecline{At: idleNow.Add(-2 * pods.DeclineUnreadRetry), CheckedAt: idleNow.Add(-30 * time.Minute),
					Reason: pods.DeclineWorkspaceUnread}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldWorkspaceUnread,
		},
		{
			name: "a decline of a pod no path can read stands past the retry of a failed read",
			view: func() pods.IdleView {
				v := idleChild()
				v.PodUID = "pod-a"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-2 * pods.DeclineUnreadRetry), Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a"}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldWorkspaceNoReader,
		},
		{
			name: "a confirmation that holds ends a decline of a pod no path can read",
			view: func() pods.IdleView {
				v := idleChild()
				v.PodUID = "pod-a"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-2 * pods.DeclineUnreadRetry), Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a",
					Confirmation: pods.ReleaseConfirmation{ID: 1, PodUID: "pod-a"}}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNone, roles: []claim.Role{claim.RoleImplementer},
		},
		{
			name: "a confirmation a start has passed does not end a decline of a pod no path can read",
			view: func() pods.IdleView {
				v := idleChild()
				v.PodUID = "pod-a"
				v.Claims[1].LastStartRow = 6
				v.Declined = pods.IdleDecline{At: idleNow.Add(-2 * pods.DeclineUnreadRetry), Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a",
					StartedRow: 6, Confirmation: pods.ReleaseConfirmation{ID: 1, PodUID: "pod-a", StartedRow: 5}}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldWorkspaceNoReader,
		},
		{
			name: "a confirmation of another pod does not end a decline of a pod no path can read",
			view: func() pods.IdleView {
				v := idleChild()
				v.PodUID = "pod-a"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-2 * pods.DeclineUnreadRetry), Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a",
					Confirmation: pods.ReleaseConfirmation{ID: 1, PodUID: "pod-b"}}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldWorkspaceNoReader,
		},
		{
			name: "a turn after the decline but before its last check does not end it",
			view: func() pods.IdleView {
				v := idleChild()
				v.Claims[0].LastTurnStart = idleNow.Add(-20 * time.Minute)
				v.Declined = pods.IdleDecline{At: idleNow.Add(-50 * time.Minute), CheckedAt: idleNow.Add(-18 * time.Minute),
					Reason: pods.DeclineUnpushedWork}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldUnpushedWork,
		},
		{
			name: "a turn after the decline's last check ends it",
			view: func() pods.IdleView {
				v := idleChild()
				v.Claims[0].LastTurnStart = idleNow.Add(-20 * time.Minute)
				v.Declined = pods.IdleDecline{At: idleNow.Add(-50 * time.Minute), CheckedAt: idleNow.Add(-25 * time.Minute),
					Reason: pods.DeclineUnpushedWork}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNone, roles: []claim.Role{claim.RoleImplementer},
		},
		{
			name: "a decline read in another pod than the one the runtime holds now ends",
			view: func() pods.IdleView {
				v := idleChild()
				v.PodUID = "pod-b"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork, PodUID: "pod-a"}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNone, roles: []claim.Role{claim.RoleImplementer},
		},
		{
			name: "a decline read in the pod the runtime holds now stands",
			view: func() pods.IdleView {
				v := idleChild()
				v.PodUID = "pod-a"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork, PodUID: "pod-a"}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldUnpushedWork,
		},
		{
			name: "a decline stands where the runtime names no pod",
			view: func() pods.IdleView {
				v := idleChild()
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork, PodUID: "pod-a"}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldUnpushedWork,
		},
		{
			name: "a decline that names no pod stands",
			view: func() pods.IdleView {
				v := idleChild()
				v.PodUID = "pod-b"
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldUnpushedWork,
		},
		{
			name: "a declined pod that recorded something inside the idle period",
			view: func() pods.IdleView {
				v := idleChild()
				v.Claims[0].UpdatedAt = idleNow.Add(-time.Minute)
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNotIdle,
		},
	})
}

// entry, since no reminder comes to a claim that owes nothing and such a hold would not end.
// The same holds of a
func TestIdleOfAClaimThatOwesNothingHoldsNoPodOnItsReminder(t *testing.T) {
	t.Parallel()
	decideIdleRows(t, []idleRuleRow{
		{
			name: "the control: an open phase's reminder is due inside the period",
			view: func() pods.IdleView {
				v := idleChild()
				v.Claims[0].ActivityNextReminderAt = idleNow.Add(-time.Minute)
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldReminder,
		},
		{
			name: "a reminder of a worker whose row records its completion",
			view: func() pods.IdleView {
				v := idleChild()
				v.Claims[0].RowCompleted = true
				v.Claims[0].ActivityNextReminderAt = idleNow.Add(-time.Minute)
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNone, roles: []claim.Role{claim.RoleImplementer},
		},
		{
			name: "a reminder of a worker a merge forward holds",
			view: func() pods.IdleView {
				v := idleChild()
				v.Claims[0].MergeForwardHeld = true
				v.Claims[0].ActivityNextReminderAt = idleNow.Add(-time.Minute)
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNone, roles: []claim.Role{claim.RoleImplementer},
		},
		{
			name: "a reminder of a worker behind its entry",
			view: func() pods.IdleView {
				v := idleChild()
				v.Claims[0].ServingEntry = 2
				v.Claims[0].ActivityNextReminderAt = idleNow.Add(-time.Minute)
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNone, roles: []claim.Role{claim.RoleImplementer},
		},
		{
			name: "a reminder of a merger in merging whose pull request is merged",
			view: func() pods.IdleView {
				v := idleChild()
				v.Phase, v.Claims[0].Role, v.Claims[0].Token = phase.Merging, claim.RoleMerger, "legion-legion-legion-209-merger"
				v.Running = []pods.RunningRow{{Task: "default", Kind: "merge", Role: "merger", Agent: "merger"}}
				v.Claims[0].WorkRole, v.Claims[0].WorkPhase = claim.RoleMerger, phase.Merging
				v.Claims[0].MergedInMerging = true
				v.Claims[0].ActivityNextReminderAt = idleNow.Add(-time.Minute)
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNone, roles: []claim.Role{claim.RoleMerger},
		},
		{
			name: "the control: a reminder of a merger in merging whose pull request is not merged",
			view: func() pods.IdleView {
				v := idleChild()
				v.Phase, v.Claims[0].Role, v.Claims[0].Token = phase.Merging, claim.RoleMerger, "legion-legion-legion-209-merger"
				v.Running = []pods.RunningRow{{Task: "default", Kind: "merge", Role: "merger", Agent: "merger"}}
				v.Claims[0].WorkRole, v.Claims[0].WorkPhase = claim.RoleMerger, phase.Merging
				v.Claims[0].ActivityNextReminderAt = idleNow.Add(-time.Minute)
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldReminder,
		},
		{
			name: "a reminder of a fresh claim whose first task of the run is not yet delivered",
			view: func() pods.IdleView {
				v := idleChild()
				fresh := supervise.Claim{Role: claim.RoleImplementer, State: supervise.StateIdle,
					Pending: &supervise.Delivery{ID: "outbox:42", Task: "the phase's next step", Generation: v.Generation,
						Entry: v.Claims[0].RowEntry, Phase: v.Phase, QueuedAt: idleNow.Add(-time.Hour), Prompted: true,
						SendFailures: 1, LastSendFailureAt: idleNow.Add(-59 * time.Minute)}}
				v.Claims[0].ServingGeneration, v.Claims[0].ServingEntry = 0, 0
				v.Claims[0].ReadServing(fresh, v.Generation, v.Phase)
				v.Claims[0].LastTurnAt = time.Time{}
				v.Claims[0].ActivityNextReminderAt = idleNow.Add(-time.Minute)
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldReminder,
		},
	})
}

func TestTheIdleRuleReleasesNoPodOfAnIssueAnotherProjectRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store over the test pool: %v", err)
	}
	t.Cleanup(st.Close)
	const issue = "OTHER-8"
	seedAt(t, pool, record.Issue{Key: issue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: issue, Project: "OTHER", Title: "OTHER's root", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Implementing)
	token, err := claim.NewToken("legion", issue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue,
		Role: claim.RoleArchitect, Generation: 1, State: supervise.StateIdle, PluginContract: idleContract}); err != nil {
		t.Fatalf("seed the operator's spawn of %s: %v", issue, err)
	}
	now := idleNow
	if _, err := pool.Exec(ctx, `update claims set updated_at = $2, activity_at = $2, activity_background = false,
		activity_kinds = '', activity_next_reminder_at = null where token = $1`, string(token), now.Add(-2*idlePeriod)); err != nil {
		t.Fatalf("backdate the spawn: %v", err)
	}

	var decided IdleDecision
	marked, err := st.ReleaseIdleIssue(ctx, "legion", issue, func(view pods.IdleView) (store.IdleReleaseMark, error) {
		decided = IdleRelease(view, now, idlePeriod, runtime.PodImageConfigured, false)
		if !decided.Release {
			return store.IdleReleaseMark{}, nil
		}
		return store.IdleReleaseMark{Generation: view.Generation, Role: decided.Roles()[0], Rows: []store.IdleReleaseRow{
			{Kind: "issue_bundle", Payload: []byte(`{"tree":"OTHER-8","generation":1,"treeGeneration":1,"role":"architect"}`)},
			{Kind: "supervise", Payload: []byte(`{"op":"release","tree":"OTHER-8","role":"architect","generation":1}`), Boundary: true},
			{Kind: "issue_release", Payload: []byte(`{"tree":"OTHER-8","generation":1,"treeGeneration":1}`)},
		}}, nil
	}, nil)
	if err != nil {
		t.Fatalf("decide the pod of %s: %v", issue, err)
	}
	if marked || decided.Hold != IdleHoldNoPod {
		t.Fatalf("the idle rule over the pod of %s = marked %t, hold %s; want no release and %s: OTHER's record is no record of this daemon's",
			issue, marked, decided.Hold, IdleHoldNoPod)
	}
	var rows, marks int
	if err := pool.QueryRow(ctx, `select (select count(*) from outbox where issue = $1),
		(select count(*) from issue_releases where issue = $1)`, issue).Scan(&rows, &marks); err != nil {
		t.Fatal(err)
	}
	if rows != 0 || marks != 0 {
		t.Fatalf("after the idle rule's decision %d outbox rows are keyed %s and %d release marks name it, want none of either",
			rows, issue, marks)
	}
}
