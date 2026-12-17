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
)

// idleNow is the moment every row of the table decides at, and idlePeriod the idle period it
// decides against: a pod that has recorded nothing for ten minutes is released. idleContract is
// the plugin contract a claim on the daemon's contract records; the rule itself reads no contract.
// idlePod is the pod the issue's roles run in, which an update round over that pod is named for.
var (
	idleNow      = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	idlePeriod   = 10 * time.Minute
	idleContract = 47
	idlePod      = "9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22"
)

// idleChild is a child issue's pod that every condition of the rule holds for: in the workflow
// under a live root, on the configured image, one live implementer on the daemon's contract that
// finished its turn twenty minutes ago and reported five minutes later that it runs no background
// work with no reminder armed, and that owes its phase (record.PhaseOwed): it serves the issue's
// run and the entry its phases row stands on, which records no completion, and no merge forward
// holds it. Beside it is a tester the daemon suspended, and nothing is queued for either. Each
// row of the table below changes exactly one thing about it.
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

// idleRoot is the same pod as its tree's root, which is the only shape a root's own wait on a
// person holds.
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

// idleRetroChild is a merged child closed as done in testing under a root still in the workflow,
// whose retro after the close holds its pod (pods.IdleView.RetroHolds): its implementer, the
// retro's agent, and its tester, the production check's role, are both live and idle, each
// reported no background work after its last turn, and the pod has been quiet past the idle
// period. Only the retro's hold keeps the pod live: the ordinary rule
// (pods.InWorkflowNotLingering with RetroHolds false) is false for it.
func idleRetroChild() pods.IdleView {
	view := idleChild()
	view.Phase, view.Status, view.RetroHolds = phase.Done, "done", true
	view.Claims[1] = view.Claims[0]
	view.Claims[1].Role = claim.RoleTester
	return view
}

// idleRetroRoot is a root closed as done that does not linger, whose tree takes the wake of a
// retro's finding (pods.IdleView.RetroHolds: a retro after a close in its tree is open, or the
// last one ended within the hour), with its architect and its tester live and idle as
// idleRetroChild's roles are. Only the retro's hold keeps it live as well.
func idleRetroRoot() pods.IdleView {
	view := idleRoot()
	view.Phase, view.Status, view.RetroHolds = phase.Done, "done", true
	view.Root.Phase, view.Root.Status = phase.Done, "done"
	view.Claims = append(view.Claims, view.Claims[0])
	view.Claims[1].Role = claim.RoleTester
	return view
}

// idleRuleRow is one row of a table of the idle rule: the view, the read of the pod's image and
// the repository verdict it decides with, the hold it names and the live roles a release names.
// image is the runtime's three-way read of the pod's image (runtime.PodImage), and drifted whether
// the pod was built from a repository the issue's record has left. Each row names its image read:
// the zero read is runtime.PodImageUnread, which holds the pod.
type idleRuleRow struct {
	name    string
	view    pods.IdleView
	image   runtime.PodImage
	drifted bool
	want    IdleHold
	roles   []claim.Role
}

// decideIdleRows decides each row at idleNow against idlePeriod, and fails a row whose hold,
// release or roles differ from the row's own.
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

// Every condition of the idle rule is one row here: it holds the pod and names the hold the
// daemon records, and the pod with every condition met is released with its live roles named.
// The rule is pure, so each row is the view, the clock, the idle period, the read of the pod's
// image and the repository verdict, and nothing else. The reminder hold's rows that ask whether
// the claim owes its phase, with that hold's own row, are
// TestIdleOfAClaimThatOwesNothingHoldsNoPodOnItsReminder's.
//
// The condition this branch left out until sjawhar/legion#2538 landed — "no INFRA-484 update
// round open on the pod" — is the two rows below the image's: #2538 is on main now, and the rule
// reads supervise.Claim.UpdateRound with supervise.IsPodRound.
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
			// The look runs in the tester's session, and its end is the close that stops the
			// tester and deletes the Sandbox, which LeftPodClose keeps a left pod for. A release
			// would suspend the tester, and a wake brings back a released claim of a closed
			// issue only where it is the retro's agent (RetroWakeOf), so a message to the tester
			// would wake nothing.
			name:  "a retro after the close holds a closed child's pod while a look of its check is open",
			view:  func() pods.IdleView { v := idleRetroChild(); v.CheckLookOpen = true; return v }(),
			image: runtime.PodImageConfigured, want: IdleHoldTreeNotLive,
		},
		{
			// With no look open the retro's agent is released once its turn ends, for a message to
			// its role to wake it, and so is the tester beside it.
			name: "a retro after the close holds a closed child's pod and no look of its check is open",
			view: idleRetroChild(), image: runtime.PodImageConfigured, want: IdleHoldNone,
			roles: []claim.Role{claim.RoleImplementer, claim.RoleTester},
		},
		{
			// The root's own look holds its pod while its tree takes a retro's wake, as a child's
			// look holds the child's: a wake brings back only the root's architect.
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
			// The ordinary rule makes the pod live, so a look holds nothing here, whatever the
			// retro's hold says: a root back in the workflow inside its tree's retro hour, say,
			// with a look of its check still open.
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
			// The resume ended the pause, and no role of the pod has been ready since.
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
			// A pod on another image keeps working on it until its idle release, and its next pod
			// takes the configured image.
			name: "the pod runs another image than the configured one", view: idleChild(), image: runtime.PodImageOther,
			want: IdleHoldNone, roles: []claim.Role{claim.RoleImplementer},
		},
		{
			// Dispatch moved the issue, the daemon's record followed it, and the pod still
			// running is a clone of the repository the issue has left. The pod is the update
			// round's to replace with a pod of the repository the record holds, not a release's
			// to take.
			name: "the pod was built from a repository the issue has left", view: idleChild(),
			image: runtime.PodImageConfigured, drifted: true, want: IdleHoldRepository,
		},
		{
			// A pod on another image is held for its repository all the same: the image holds
			// nothing, and the repository's drift breaks the pod.
			name: "a pod on another image and behind on its repository", view: idleChild(),
			image: runtime.PodImageOther, drifted: true, want: IdleHoldRepository,
		},
		{
			// The image is read first, as the rule reads it: a pod whose image could not be read
			// and that is behind on its repository is one hold, the first one named.
			name: "a pod whose image could not be read and behind on its repository", view: idleChild(),
			image: runtime.PodImageUnread, drifted: true, want: IdleHoldImage,
		},
		{
			// A claim on another plugin contract holds nothing: its next pod takes the daemon's
			// plugins.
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
			// A round the suspended tester still records is the round of a pod it is no longer
			// in: it holds nothing, exactly as its state and its contract hold nothing.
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
			// The row above is its control: the same claim and reminder, with no fix beside the
			// review, is released.
			name: "a reminder of the implementer of a fix beside the review",
			view: func() pods.IdleView {
				v := idleChild()
				v.Phase, v.RunningFix = phase.Reviewing, 1
				v.Claims[0].ActivityNextReminderAt = idleNow.Add(-time.Minute)
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldReminder,
		},
		{
			// The implementer owes the fix whatever its phases row records, as the owed answer
			// says, so the completion its row keeps from its implementing step holds nothing back:
			// the reminder holds the pod. Its control is "a reminder of a worker whose row records
			// its completion", which runs no fix and is released.
			name: "a reminder of the implementer of a fix beside the review whose row records its completion",
			view: func() pods.IdleView {
				v := idleChild()
				v.Phase, v.RunningFix = phase.Reviewing, 1
				v.Claims[0].RowCompleted = true
				v.Claims[0].ActivityNextReminderAt = idleNow.Add(-time.Minute)
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldReminder,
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
			// The release's check found work that no branch or tag on origin holds, and no role
			// has started a turn or a process since.
			name: "a decline for unpushed work stands",
			view: func() pods.IdleView {
				v := idleChild()
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldUnpushedWork,
		},
		{
			// A turn that started before the decline is the turn the check already read.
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
			// A live role started a turn after the decline: the turn is what can change the
			// workspace, so the pass marks a release again and its check reads the workspace again.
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
			// The suspended tester's turn start is a record of a process that is gone: it changes
			// nothing in the workspace now, so it ends nothing.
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
			// A start row above the decline's is a role process started again, which can run in a
			// pod whose workspace was made again.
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
			// A read that failed can have a cause that clears by itself, so the pod is asked again
			// once the retry has passed, with no turn and no start.
			name: "a decline for a workspace the check could not read ends after its retry",
			view: func() pods.IdleView {
				v := idleChild()
				v.Declined = pods.IdleDecline{At: idleNow.Add(-pods.DeclineUnreadRetry), Reason: pods.DeclineWorkspaceUnread}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldNone, roles: []claim.Role{claim.RoleImplementer},
		},
		{
			// The retry counts from the last check, not from the decline's first moment: a check
			// that could not read the workspace thirty minutes ago is not asked again yet, however
			// long ago the first unread check was.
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
			// No path of the pod can read its workspace: the same read of the same pod gets the
			// same answer, so no time ends the decline, and the pod is held past the retry a failed
			// read has, with no turn and no start.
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
			// A person confirmed that the pod's workspace may go, and nothing of the issue moved
			// since: the pass marks the release again, and its check finds the confirmation.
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
			// A claim started after the person confirmed: what the start left in the workspace is no
			// part of that word.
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
			// A later check read the same work again after the turn, so the turn is one a check
			// has already read: the decline keeps its first moment and still stands.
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
			// Control for the row above: the same turn after the last check is one no check read.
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
			// A relaunch built the issue's pod again: the disk the check read went with the pod it
			// read, and the work the decline names with it, so the pass asks the new pod.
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
			// The runtime could not say which pod it holds: a pass that cannot tell keeps the pod
			// a decline says holds work.
			name: "a decline stands where the runtime names no pod",
			view: func() pods.IdleView {
				v := idleChild()
				v.Declined = pods.IdleDecline{At: idleNow.Add(-30 * time.Minute), Reason: pods.DeclineUnpushedWork, PodUID: "pod-a"}
				return v
			}(),
			image: runtime.PodImageConfigured, want: IdleHoldUnpushedWork,
		},
		{
			// The check could not say which pod it read: the same rule keeps the pod.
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
			// The decline is the rule's last condition: a declined pod that recorded something
			// inside the period is held as not idle, which is what it is first.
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

// An idle pod on another image than the configured one is released as any other idle pod is
// (dispatch://INFRA-4754 R2). Its roles kept working on that image for as long as they had work,
// and the pod the issue's next start makes runs the configured image. The pod here is idleChild,
// which every other condition of the rule releases, read as the Sandbox runtime's IssuePodImage
// answers a pod on another image.
func TestIdleReleaseTakesAPodOnAnOlderImage(t *testing.T) {
	t.Parallel()
	got := IdleRelease(idleChild(), idleNow, idlePeriod, runtime.PodImageOther, false)
	if !got.Release || got.Hold != IdleHoldNone {
		t.Fatalf("the idle pod on another image: release %t, hold %s; want it released", got.Release, got.Hold)
	}
	if len(got.Roles()) != 1 || got.Roles()[0] != claim.RoleImplementer {
		t.Fatalf("roles = %v, want the live implementer the release suspends", got.Roles())
	}
}

// An idle pod whose live claim is on another plugin contract than the daemon's is released as any
// other idle pod is (R2), for an Oh My Pi claim and for a Claude Code claim. The claim's next pod
// takes the daemon's plugins. The view the rule reads carries no claim's backend (pods.IdleClaim
// holds none): a role's backend is the daemon's configuration (config.Config.BackendFor), which
// the rule never reads. So the two cases are claims of two roles. The implementer stands for an Oh
// My Pi claim. The reviewer stands for a Claude Code claim, as it does in the daemon's own tests of
// the stale-plugin lane (internal/daemon's refreshNoInstallRole).
func TestIdleReleaseTakesAPodWithAClaimOnAnotherContract(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		backend string
		role    claim.Role
	}{
		{backend: "an Oh My Pi claim", role: claim.RoleImplementer},
		{backend: "a Claude Code claim", role: claim.RoleReviewer},
	} {
		t.Run(tc.backend, func(t *testing.T) {
			view := idleChild()
			view.Claims[0].Role = tc.role
			view.Claims[0].PluginContract = idleContract - 1
			got := IdleRelease(view, idleNow, idlePeriod, runtime.PodImageConfigured, false)
			if !got.Release || got.Hold != IdleHoldNone {
				t.Fatalf("the idle pod whose %s claim is on plugin contract %d: release %t, hold %s; want it released",
					tc.role, idleContract-1, got.Release, got.Hold)
			}
			if len(got.Roles()) != 1 || got.Roles()[0] != tc.role {
				t.Fatalf("roles = %v, want the live %s the release suspends", got.Roles(), tc.role)
			}
		})
	}
}

// The idle release still holds an idle pod whose image the runtime could not read (R2): the
// Sandbox runtime's IssuePodImage answers runtime.PodImageUnread for no Sandbox, no pod, a foreign
// pod, an ended pod, a key with no Sandbox name and a failed store read. Nothing then says which
// pod the release would take. The hold is IdleHoldImage, recorded under the name `image` that the
// daemon's release records have always carried for it (pod_holds.reason). Unread is the zero value
// of the answer, so an answer nobody set holds the pod too.
func TestIdleReleaseHoldsAPodWhoseImageIsNotReadable(t *testing.T) {
	t.Parallel()
	if runtime.PodImageUnread != runtime.PodImage(0) {
		t.Fatalf("runtime.PodImageUnread = %d, want the zero value, which an answer nobody set holds", runtime.PodImageUnread)
	}
	got := IdleRelease(idleChild(), idleNow, idlePeriod, runtime.PodImageUnread, false)
	if got.Release || got.Hold != IdleHoldImage {
		t.Fatalf("the idle pod whose image is not readable: release %t, hold %s; want it held as %s", got.Release, got.Hold, IdleHoldImage)
	}
	if name := got.Hold.String(); name != "image" {
		t.Fatalf("the hold is recorded as %q, want %q", name, "image")
	}
	if len(got.Roles()) != 0 {
		t.Fatalf("roles = %v, want none: the pod is not released", got.Roles())
	}
}

// dispatch://INFRA-2746 R1 (check c-idle-keeps-nothing-for-a-claim-that-owes-nothing, its
// workflow row): the idle release holds a pod for a phase reminder that is due only of a claim
// that owes its phase, by the rule the owed answer reads (record.PhaseOwed). A live implementer
// whose reported reminder wake is a minute past due is held reminder_due while it owes its
// phase, which is the control; its pod is released, with that past-due wake, when its row
// records its completion of the entry, when a merge forward holds it, and when it is behind its
// entry, since no reminder comes to a claim that owes nothing and the silence sweep does not
// nudge a role whose completion stands, so such a hold would never end. The same holds of a
// merger in merging whose pull request is merged (record.MergedInMerging), whose merging that
// merge finished before it moves the issue on to verifying (closeMerged); its
// control, the same merger with its pull request not merged, owes the merge and is held. A fresh
// claim, which has retired no run, holding the first task of the issue's run and phase with its
// send failed before any turn, serves that task's run and entry as the owed answer reads them
// (supervise.Claim.ServingAt, which the store fills the view's claim with through
// pods.IdleClaim.ReadServing, as this row does), so it owes its phase and is held too.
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
				// The merger's stored open run supplies its work projection.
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
				// The view carries what the store fills it with from that claim, and nothing of its own.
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

// The idle rule decides a pod from the view the release's own transaction reads
// (store.Store.ReleaseIdleIssue), and that view counts an issue's record only where its project
// is the daemon's. The operator's spawn makes a claim of another project's issue under the
// daemon's token, and a database the daemon shares with that project's daemon holds that
// daemon's record of the issue. Read as this pod's issue, it would let the rule release the pod
// with rows keyed by the other project's issue, which this daemon's outbox never runs, under a
// mark that never clears. It is no record of this daemon's, so the rule holds the pod as one of
// an issue the record does not hold (IdleHoldNoPod), and nothing is marked or queued.
func TestTheIdleRuleReleasesNoPodOfAnIssueAnotherProjectRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	st, err := store.Open(ctx, pool.Config().ConnString())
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
	// The spawn has been quiet for twice the idle period, and its session reported after its last
	// turn that it runs no background work with no reminder armed.
	now := time.Now().UTC()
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

// Every hold the rule can report has a name of its own, which is what the daemon records of a pod
// it kept: two holds that printed the same would make the record unreadable.
func TestEveryIdleHoldHasANameOfItsOwn(t *testing.T) {
	t.Parallel()
	seen := map[string]IdleHold{}
	for hold := IdleHoldNone; hold <= IdleHoldUnownedWorkspaceNoReader; hold++ {
		name := hold.String()
		if name == "unknown" {
			t.Fatalf("hold %d has no name", int(hold))
		}
		if other, taken := seen[name]; taken {
			t.Fatalf("holds %d and %d are both %q", int(other), int(hold), name)
		}
		seen[name] = hold
	}
	if got := IdleHold(int(IdleHoldUnownedWorkspaceNoReader) + 1).String(); got != "unknown" {
		t.Fatalf("an unmapped hold prints %q, want unknown", got)
	}
	if IdleHoldWorkspaceNoReader.String() != "workspace_no_reader" || IdleHoldUnownedWorkspaceNoReader.String() != "unowned_workspace_no_reader" {
		t.Fatalf("the holds of a pod no path can read are named %q and %q, want workspace_no_reader and unowned_workspace_no_reader",
			IdleHoldWorkspaceNoReader, IdleHoldUnownedWorkspaceNoReader)
	}
}
