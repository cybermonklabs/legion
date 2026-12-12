package daemon

// podkeep.go is R7 of #5285: an update round replaces a pod only over a clean read
// of its workspace, and a replacement that still takes a disk says what it took. The read itself
// is readPodWorkspace (podupdate.go), made before every replacement a round makes; this file is
// what the read decides, the record of a pod a round kept, the read that may end that record, and
// the architect's notice of what a replacement took.

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// roundKeeps is whether read, the read of the workspace before one of a round's replacements,
// keeps the pod: it found work that no branch or tag on origin holds, or it could not be made, and
// the round is over a drift the pod's roles can keep working under, or the read
// protects an unused post-pause disk even over breaking drift (read.allHeads).
// The roles can keep working under the drift of a round the project's controller asked for, and
// of a round the walk opened only for a start or a claim waiting for a slot, role or task-branch
// adoption the pod lacks (runtime.DriftRoles), or for a launcher runtime.DriftCredentialWait
// names. Each kind drains and a start waits on it: every role the pod was built with keeps
// working in it, and only the waiting start cannot run until the pod is replaced.
// A kept volume that the next pod mounts is no exception: R7 keeps the pod since a replacement
// would stop the turn that runs at the bound and its subagents although the volume keeps the files.
// Except for an unused post-pause disk, a round over breaking drift replaces
// whatever the ordinary read found, since no role can keep working in that pod;
// the architect is told what it took. The unused disk's all-head proof still
// keeps unpushed or unreadable work. The round uses the reasons it recorded at
// its open, not drift that arrived later.
func roundKeeps(reasons string, read workspaceRead) bool {
	return !read.clean() && (read.allHeads || !runtime.Breaks(reasons))
}

// keepPodForRound records why the disk stays and then ends the round with no
// replacement (roundKeeps). Live roles keep working with their held tasks. An
// unused post-pause pod stays stopped, with its durable disk hold and no notice
// that would wake its architect. A controller request can open another round, and
// so can later breaking drift, except over a held pod a waiting launch needs whose
// keep the controller was told of, while that keep stands
// (podHolds.keptForWaitingLaunch); that round's own read decides whether the pod
// can go. Whether the keep holds back a round for a start or a claim that waits on
// the pod is podKeepStands' to say. The idle release reads the same row as its own
// decline. A failed record write leaves the round open for another sweep. group
// holds its claims. A read that found no path of the pod that can read it is kept
// with the record of that read and its two notices (recordPodKept), and its line
// says so.
func (s *supervision) keepPodForRound(ctx context.Context, issue, round, pod, reasons string, read workspaceRead, group []supervise.Claim) {
	keep, err := s.supervisor.store.PodKeepOf(ctx, s.plan.project, issue)
	if err == nil {
		var told bool
		if told, err = s.recordPodKept(ctx, issue, round, pod, reasons, read, group, keep); err == nil {
			line, why := "supervise: the read of this update round's pod found work that no branch or tag on origin holds, or could not be made; the round ends with no replacement, and the pod and its roles keep working on the old image and settings",
				[]any{"told", told}
			switch {
			case noReaderOf(read.err) != nil:
				line = "supervise: no path of this update round's pod can read its workspace, and no person's confirmation of the pod holds; the round ends with no replacement, and the pod stays on the old image and settings with no timer to read it again"
				if read.allHeads {
					why = append(why, "cause", "post_pause_round_keep")
				}
			case read.allHeads:
				line, why = "supervise: kept an unused pod after its project's pause; its complete disk read found unpushed work or failed, and the round ended without starting a role",
					[]any{"cause", "post_pause_round_keep"}
			}
			attrs := append([]any{"issue", issue, "round", round, "pod", pod, "reasons", reasons}, why...)
			s.log.Info(line, append(attrs, read.attrs()...)...)
			s.endPodUpdates(issue, group, round)
			return
		}
	}
	if ctx.Err() == nil {
		s.log.Error("supervise: record the update round's keep of its pod; nothing was replaced, the round stays open, and the next sweep reads the workspace again",
			append([]any{"issue", issue, "round", round, "pod", pod, "error", err}, read.attrs()...)...)
	}
}

// podKeepStands is the one statement of when a decline of pod, the issue's pod, holds back at now
// the round that only a start or a claim that waits on the pod would open
// (waitingStartDrift, rolesDrift): a round over drift that breaks nothing, whose read would keep a
// pod that holds work (roundKeeps). The decline holds that round back where both
// are so:
//
//   - the decline still stands for pod (pods.IdleDecline.Stands, which says what ends one): a
//     round opened before it ends would ask every role again, and its read would find the same
//     work;
//   - the decline's last read began at since or after it (pods.IdleDecline.CheckedSince), where
//     since is when the oldest wait on the pod began (waitBegan): a read made before every such
//     wait began was made for nothing that waits now, and no round has asked the roles to push
//     for these waits, so the round opens, and its own read keeps the pod again or replaces it.
//
// The decline is the one row of the issue (store.Store.IdleDeclineOf), whoever wrote it: an
// earlier round's keep of the pod (recordPodKept), the idle release's own decline of it, or the
// close of a left pod. No row is no keep. No decline holds back a round over drift that breaks the
// pod, which the walk opens without asking this (reconcileIssuePodUpdate), or a round the
// project's controller asks for (requestPodUpdate). group is the issue's claims as the sweep read
// them (podUpdateGroups, which leaves the retired out: they run nothing that could change the
// workspace).
func (s *supervision) podKeepStands(ctx context.Context, issue, pod string, group []supervise.Claim, since, now time.Time) (bool, error) {
	declined, err := s.supervisor.store.IdleDeclineOf(ctx, s.plan.project, issue)
	if err != nil {
		return false, err
	}
	return declined.Stands(declineView(issue, pod, group), now) && declined.CheckedSince(since), nil
}

// declineView is the view of issue's pod the decline rule reads (pods.IdleDecline.Stands): the pod,
// and of each claim of group what can end a decline, its role, state, newest start row and newest
// turn.
func declineView(issue, pod string, group []supervise.Claim) pods.IdleView {
	view := pods.IdleView{Issue: issue, PodUID: pod, Claims: make([]pods.IdleClaim, 0, len(group))}
	for _, c := range group {
		view.Claims = append(view.Claims, pods.IdleClaim{Role: c.Role, State: c.State, LastStartRow: c.LastStartRow, LastTurnStart: c.LastTurnStart})
	}
	return view
}

// recordPodKept writes the record of a round's keep of pod, the issue's pod of round, for read
// (store.Store.DeclinePodReplacement), and answers whether it queued the message that tells of the
// keep. The record is the issue's decline row (store's idle_release_declines), as #4869 records a
// release's decline: the pod, the work the read found or that it failed, the moment (keptMoment),
// and the role told. The idle rule reads the same row, so the idle release of the kept pod waits
// as for its own decline (pods.IdleDecline).
//
// The moment is read.at, taken before the claims the keep was decided on were read (group), moved
// before the start of every turn that ran at the read: a turn group shows running, and a turn the
// claims read again once the read is made show running with a start no later than read.at. Such a
// turn may have changed the workspace after the read, and the idle release's read owes it once it
// has ended (pods.IdleDecline.TurnedSince). A turn that started after read.at owes that read
// anyway (the Legion reviewer's point 1).
//
// An unused post-pause disk records a silent keep: no role is woken only to end the hold. Where a
// launch waits on the round over this pod (awaitsRoundPod), which only the round's replacement lets
// go into a pod, the keep is the controller's decline instead (claim.RoleController) and carries an
// update-stalled notice to it that names the pod, the waiting claims and what the read found
// (waitingLaunchKept). The store queues that notice in the decline's own transaction unless the
// controller was told of the same pod and the same result already, whatever any role was told
// (store's recordDecline); and the sweep opens no other round over the pod while that read stands
// (podHolds.keptForWaitingLaunch), so a person decides what becomes of the work. Otherwise the
// live worker of an open step (openPhaseWorker: workflow.StepWorker reads the claim of each step's
// stored run, over workflow.OpenStepsOf where keep stands, and selects the first whose claim has a
// process in the pod and is not gone) is told by a role message when the read succeeds; the
// architect receives a workspace-kept notice in every other case. The store deduplicates each
// message by the work or pod it names.
//
// A read that found no path of the pod that can read the workspace (noReaderOf) records the
// decline of a pod no path can read (noReaderDecline) for the update round, in place of every
// message above: the record of that read and its two notices, to the issue's architect and the
// project's controller, queued once for the pod (store's recordNoReader), which say what the round
// was opened for, that a project's pause held the pod where the read covered every head of an
// unused disk, which launches wait on the round (roundNoReaderFacts), and the work the decline on
// record keeps for the pod (store.Store.DeclinedWorkOf). No role is told: it can push nothing on
// the word of a read that could not be made. The idle release and the sweep read the same row: no
// timer reads the pod again (pods.IdleDecline.RetryDue), and a person's confirmation of the pod
// ends the keep where the row keeps no work (pods.IdleDecline.Confirmed).
func (s *supervision) recordPodKept(ctx context.Context, issue, round, pod, reasons string, read workspaceRead, group []supervise.Claim, keep pods.StepStanding) (bool, error) {
	after, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		return false, fmt.Errorf("read the claims of %s once the read of its pod is made: %w", issue, err)
	}
	at := keptMoment(read.at, append(slices.Clone(group), s.noticeGroup(claimsOf(after, issue))...))
	if noReader := noReaderOf(read.err); noReader != nil {
		kept, err := s.supervisor.store.DeclinedWorkOf(ctx, s.plan.project, issue, noReader.PodUID)
		if err != nil {
			return false, err
		}
		decline, err := noReaderDecline(issue, cmp.Or(read.role, claim.RoleArchitect), store.PodReleaseUpdateRound, at, noReader, kept,
			roundNoReaderFacts(round, reasons, read, group)...)
		if err != nil {
			return false, err
		}
		return s.supervisor.store.DeclinePodReplacement(ctx, s.plan.project, issue, decline)
	}
	if read.allHeads {
		decline := silentKeptDecline(pod, at, read.work, read.err)
		if waiting := roundPodWaiters(group, round); len(waiting) > 0 {
			message, err := record.NewOutboxRow(issue, record.ControllerNotice{Kind: record.UpdateStalledNotice,
				Reason: waitingLaunchKept(issue, pod, waiting, read.work, read.err),
				Update: &record.UpdateStalled{Round: round, Pod: pod, Reasons: reasons, Waiting: waitingOf(round, waiting)}}, at)
			if err != nil {
				return false, fmt.Errorf("encode the controller's notice of %s's kept pod: %w", issue, err)
			}
			decline.Role = claim.RoleController
			decline.Message = &store.IdleReleaseRow{Kind: string(message.Kind), Payload: message.Payload}
		}
		return s.supervisor.store.DeclinePodReplacement(ctx, s.plan.project, issue, decline)
	}
	worker, live, err := s.openPhaseWorker(ctx, issue, group, round, keep)
	if err != nil {
		return false, err
	}
	if live && read.err == nil {
		message, err := record.NewOutboxRow(issue, record.RoleMessage{Role: string(worker.Token), Body: podKeptMessage(issue, pod, reasons, read.work)}, at)
		if err != nil {
			return false, fmt.Errorf("encode the message of %s's kept pod: %w", issue, err)
		}
		decline := declineOf(worker.Role, pod, at, read.work, read.err)
		decline.Claim = worker.Token
		decline.Message = &store.IdleReleaseRow{Kind: string(message.Kind), Payload: message.Payload}
		return s.supervisor.store.DeclinePodReplacement(ctx, s.plan.project, issue, decline)
	}
	claims, err := s.supervisor.store.ClaimStatesIn(ctx, s.plan.project, issue)
	if err != nil {
		return false, err
	}
	decline, err := keptNoticeDecline(issue, pod, at, read.work, read.err, roundKeptMessage(issue, pod, reasons, claims, read.work, read.err))
	if err != nil {
		return false, err
	}
	return s.supervisor.store.DeclinePodReplacement(ctx, s.plan.project, issue, decline)
}

// waitingLaunchKept is the reason of the controller's update-stalled notice of a held pod that a
// round kept while launches waited on that round (recordPodKept): the launch cannot start until the
// round replaces the pod, and the read of every head of the pod's disk found work or failed, so the
// pod stays and no round replaces it by itself. It says what the read found and what a person can
// do. The controller reads it and tells a person, so it follows ASD-STE100. The read's error is the
// far side's text as the daemon keeps it (readError).
func waitingLaunchKept(issue, pod string, waiting []supervise.Claim, work runtime.WorkspaceWork, failed error) string {
	var found, remedy string
	if failed != nil {
		found = fmt.Sprintf("The read could not be made. The error of the read, in quotes, is: %s. The daemon can open another round after %.0f minutes to read the disk again.",
			readError(failed), pods.DeclineUnreadRetry.Minutes())
		remedy = "If the launcher still cannot read the disk, see “Carrying unpushed work out of an issue's pod” in docs/kubernetes.md. Repeating replace_pod will not make the same read succeed."
	} else {
		found = "The read found work that no branch or tag on origin holds. " +
			strings.Join(workSentences(work, "held", "that no branch or tag on origin holds"), " ")
		remedy = "Push the work from the pod's disk before you request another round with replace_pod. That round replaces the pod only if the read finds nothing that origin lacks."
	}
	return fmt.Sprintf("A project's pause held pod %s of %s. The launch of %s waits for this pod's update round. The round tried to read every head of the pod's disk. %s The round kept the pod and its disk, and ended. The daemon pushes and saves nothing. %s",
		pod, issue, strings.Join(namesOf(waiting), ", "), found, remedy)
}

// roundNoReaderFacts is what the two notices of a pod no path can read say of the round that kept
// it (recordPodKept): that the round ended with no replacement and what it was opened for
// (keptEnded); where the read covered every head of an unused disk a project's pause held
// (read.allHeads), that the pause held the pod; and the launches that wait on the round
// (awaitsRoundPod), which cannot start until a replacement, in place of the controller's
// update-stalled notice of a held pod that a waiting launch needs (waitingLaunchKept). They follow
// ASD-STE100, as the notices do.
func roundNoReaderFacts(round, reasons string, read workspaceRead, group []supervise.Claim) []string {
	stays := "The pod and its disk stay, and the roles keep working in the pod on its old image and settings."
	if read.allHeads {
		stays = "The pod and its disk stay. A project's pause held the pod, so the round read every head of its disk."
	}
	facts := []string{keptEnded(stays, reasons)}
	if waiting := roundPodWaiters(group, round); len(waiting) > 0 {
		facts = append(facts, fmt.Sprintf("The launch of %s waits for this pod's update round, and it cannot start until a round replaces the pod.",
			strings.Join(namesOf(waiting), ", ")))
	}
	return facts
}

// roundPodWaiters is each claim of group whose launch waits on round over its pod (awaitsRoundPod),
// which only the round's replacement lets go into a pod (recordPodKept, roundNoReaderFacts).
func roundPodWaiters(group []supervise.Claim, round string) []supervise.Claim {
	var waiting []supervise.Claim
	for _, c := range group {
		if awaitsRoundPod(c, round) {
			waiting = append(waiting, c)
		}
	}
	return waiting
}

// keptMoment is the moment a round's keep records (recordPodKept): the read's own, readAt, or,
// where a claim of the issue was in a turn at the read, a microsecond before the start of the
// earliest such turn. A turn that runs past the bound runs on in the kept pod and can change the
// workspace after the read, so it is a turn after the record, and the idle release's read that may
// end the record is made once it has ended (pods.IdleDecline.TurnedSince).
func keptMoment(readAt time.Time, group []supervise.Claim) time.Time {
	at := readAt
	for _, c := range group {
		if c.State == supervise.StateWorking && !c.LastTurnStart.IsZero() && !c.LastTurnStart.After(at) {
			at = c.LastTurnStart.Add(-time.Microsecond)
		}
	}
	return at
}

// openPhaseWorker is the claim of the worker of one of the steps that take work of an issue
// standing where keep says (workflow.OpenStepsOf of the issue the keep reads,
// record.IssueStanding), the first in task id order whose claim records a process in round's pod
// and is not gone. Each step selects its own stored run, so another task of the same role
// cannot hide its live claim.
func (s *supervision) openPhaseWorker(ctx context.Context, issue string, group []supervise.Claim, round string,
	keep pods.StepStanding) (supervise.Claim, bool, error) {
	steps := workflow.OpenStepsOf(record.IssueStanding(issue, keep))
	if len(steps) == 0 {
		return supervise.Claim{}, false, nil
	}
	var runs []record.Run
	if err := store.TransactWith(ctx, s.supervisor.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		runs, err = record.NewStore().OpenRuns(ctx, tx, []string{issue})
		return err
	}); err != nil {
		return supervise.Claim{}, false, fmt.Errorf("read the workers of %s's open steps: %w", issue, err)
	}
	for _, step := range steps {
		worker, err := workflow.StepWorker(s.plan.project, issue, step, runs)
		if err != nil {
			return supervise.Claim{}, false, fmt.Errorf("the %s of %s: %w", step.Role, issue, err)
		}
		for _, c := range group {
			if c.Token == worker && inRoundPod(c, round) && !c.Gone() {
				return c, true, nil
			}
		}
	}
	return supervise.Claim{}, false, nil
}

// turnsSince is the role of every claim of group that started a turn after at, the moment a read
// of the workspace began: such a turn can have made work the read did not see, so the last word
// on a replacement refuses it (replacementDue, issueReplacementDue).
func turnsSince(group []supervise.Claim, at time.Time) []string {
	var turned []string
	for _, c := range group {
		if c.LastTurnStart.After(at) {
			turned = append(turned, string(c.Role))
		}
	}
	return turned
}

// podKeptMessage is what the open phase's worker is told when a round kept the issue's pod, pod,
// because the read of its workspace found work that no branch or tag on origin holds (work): what
// the read found, that the round ended with no replacement and the role keeps working in the pod,
// what the round was opened for, and that the pod waits for the push of the work, which the idle
// release reads again after a turn of a role of the issue (pods.IdleDecline). The role reads it in
// its session and people read it in its history, so it follows ASD-STE100.
func podKeptMessage(issue, pod, reasons string, work runtime.WorkspaceWork) string {
	opening := fmt.Sprintf("The daemon did not replace this issue's pod (pod %s) for an update round. "+
		"The read of the workspace before the replacement found work that no branch or tag on origin holds.", pod)
	found := append([]string{opening}, workFound(work)...)
	found = append(found, keptEnded("The pod and its disk stay, and you keep working in this pod on its old image and settings.", reasons),
		fmt.Sprintf("The daemon does not push for you. Push the work that you keep to legion/%s, and abandon the work that you do not keep. "+
			"After each turn of a role of this issue, the daemon reads the workspace again before it releases the idle pod. "+
			"You are told this once.", issue))
	return strings.Join(found, " ")
}

// roundKeptMessage is the issue's architect's workspace-kept notice (record.WorkspaceKeptNotice,
// in keptNotice's shape) for a pod a round kept (recordPodKept): the read of its workspace before
// the round's replacement found work that no branch or tag on origin holds (failed nil), or could
// not be made (failed). It names the pod, what the read found or why it failed, the state of each
// claim of the issue, what the round was opened for, that the daemon pushes and saves nothing, that
// the daemon opens a round of its own over the pod for a drift that breaks it, and for a role that
// must start and that the pod lacks, or whose slot's launcher is one runtime.DriftCredentialWait
// names,
// again only after a role of the issue starts or runs a turn, an hour after a read that failed, or
// once the pod moves, where that role waited before this read, while a role that begins to wait
// after it opens the round at once (podKeepStands), that the project's controller can still ask for
// a round over the kept pod (requestPodUpdate), which keeps the pod again where its read still
// finds work or fails, what the idle release reads before it
// releases the pod, and how the work is pushed. The architect reads it in its session and people
// read it in its history, so it follows ASD-STE100. The read's error is the far side's text as the
// daemon keeps it (readError).
func roundKeptMessage(issue, pod, reasons string, claims store.ClaimStates, work runtime.WorkspaceWork, failed error) string {
	opening := fmt.Sprintf("The daemon did not replace the pod of %s (pod %s) for an update round. The round read the workspace before the replacement.", issue, pod)
	return keptNotice(issue, claims, work, failed, opening, "The read failed",
		keptEnded("The pod and its disk stay, and the roles keep working in the pod on its old image and settings.", reasons),
		"The daemon does not push this work and does not save it. "+
			"The daemon opens an update round of its own over the pod for a change that stops each role from working in it. "+
			"It also opens one for a role that must start in the pod but that the pod does not have, and for a role that must start in a slot whose launcher cannot change to that role. "+
			"If such a role waited before this read, the daemon opens that round again only after a role of the issue starts or runs a turn, "+
			"one hour after the read if the read failed, or when the pod moves. "+
			"If no role waited before this read, a role that starts to wait after it opens that round at once. "+
			"The project's controller can still ask for a round. That round keeps the pod again if its read still finds work that origin does not hold, or if the read fails. "+
			"After a role of the issue starts or runs a turn, the daemon reads the workspace again before it releases the idle pod.",
		fmt.Sprintf("To keep the work, have a role of %s push it to legion/%s. If no role of %s runs, start one in this pod, for example with `legion claims resume` or `legion claims retry`. "+
			"You are told this once for this pod.", issue, issue, issue))
}

// keptEnded is what a keep's message says of the round after stays, the sentence that says the pod
// stays and who keeps working in it (podKeptMessage, roundKeptMessage): that the round ended with no
// replacement, and what it was opened for.
func keptEnded(stays, reasons string) string {
	return "The round ended with no replacement. " + stays + " " + roundOpenedFor(reasons)
}

// workspaceTakenMessage is the issue's architect's workspace-taken notice for a replacement round
// made of pod although the read of its workspace before it, told, found work that no branch or tag
// on origin holds (told.work, told.err nil), or failed (told.err): why the round replaced the pod,
// the agents of named, each by its slot (agentStates) with its state, what the read found, and
// whether the work is gone or on a kept volume (kept, read once the replacement is made; a kept
// volume the replacement found failed and marked for a reset is not kept). A round over a drift
// its roles can keep working under replaces the pod only over its own clean read (roundKeeps),
// whatever the disk, so where such a round's notice tells of work or of a failed read, that read
// is another act's on the same pod, which the round's finish took with its own (tellingRecord),
// and the notice says so.
//
// moved is the repository the round's pod was built from against the one the issue's record holds
// when the notice is queued (roundMove). Where it is a move, or the record could not be read
// (repositoryMove.unread), "at origin" would send a role to the wrong place: the read ran in the
// round's pod, whose origin was the repository the pod was built from, and every push a role made
// before the replacement is on that repository's issue branch, while the new pod's origin is the
// record's repository. So each sentence that names the work no branch holds names it by the pod's
// repository (podOrigin), what the notice says of a kept volume names that repository's workspace
// (keptDiskMessage), and the sentence of the pushed work names both repositories
// (pushedWorkMessage), as the message on a gone pod does (podWentMessage). No move leaves every
// sentence as it reads for an issue that never moved.
//
// told.confirmed is the person's confirmation the replacement went on by where the read found no
// path of the pod that can read the workspace (heldRead.Confirmed, roundConfirmed), nil for every
// other read: the notice then says that the round replaced the pod by that confirmation, not over a
// clean read, and names the person, the reference to their word and when the daemon took it
// (confirmedWords).
//
// The architect reads it in its session and people read it in its history, so it follows
// ASD-STE100. The read's error is the far side's text as the daemon keeps it (readError).
func workspaceTakenMessage(issue, round, pod, reasons string, named []supervise.Claim, told recordedRead, kept bool, moved repositoryMove) string {
	unpushed := "Work that is not on a branch " + podOrigin(moved)
	why := "The round was over a drift that breaks the pod, so no role could keep working in the pod."
	switch {
	case runtime.Breaks(reasons):
	case told.confirmed != nil:
		why = "The round was over a drift that the roles can keep working under. No path in the pod could read the workspace, and a person confirmed that the workspace can go, so the round replaced the pod."
	default:
		why = "The round was over a drift that the roles can keep working under. The read that the round made found nothing that is not on a branch " +
			podOrigin(moved) + ", so the round replaced the pod. The read that this notice tells of was made for another act on the same pod."
	}
	gone, lost := "The pod and its disk are gone.", unpushed+" is lost."
	if kept {
		gone = "The pod is gone. Its disk is a kept volume, and the volume is still there."
		lost = keptDiskMessage(issue, unpushed, moved)
	}
	parts := []string{fmt.Sprintf("The daemon replaced the pod of %s (pod %s) for the update round %s. %s %s %s", issue, pod, round, roundOpenedFor(reasons), why, gone)}
	if len(named) > 0 {
		parts = append(parts, "These agents had not answered the round, and no process of these agents ran in the pod: "+agentStates(named)+".")
	}
	parts = append(parts, readFound(told.work, told.err, podOrigin(moved)))
	if told.confirmed != nil {
		parts = append(parts, confirmedWords(*told.confirmed))
	}
	parts = append(parts, lost, pushedWorkMessage(moved)+" You are told this once for this replacement.")
	return strings.Join(parts, " ")
}

// confirmedWords is what a workspace-taken notice says of the person's confirmation a replacement
// went on by (workspaceTakenMessage): that a person, not a clean read, let the replacement take the
// disk, who confirmed, when the daemon took the confirmation, and the reference to that person's
// word. The person and the reference are the caller's words, so they are quoted as data.
func confirmedWords(confirmed heldConfirmation) string {
	words := fmt.Sprintf("The replacement went on because a person confirmed that the workspace can go, not because a read showed it clean. "+
		"The person, in quotes, is %s. The daemon recorded the confirmation (number %d) at %s.",
		strconv.Quote(confirmed.ConfirmedBy), confirmed.ID, confirmed.ConfirmedAt.UTC().Format(time.RFC3339))
	if confirmed.Source != "" {
		words += " The reference to the word of that person, in quotes, is " + strconv.Quote(confirmed.Source) + "."
	}
	return words
}

// launchTakenMessage is the issue's architect's workspace-taken notice for a launch's own
// replacement of an issue pod (runtime.TakenPod): what its act took and why the launch made it —
// the pod and its disk, or, for an act that takes the volume (runtime.TakesVolume), the issue's
// Sandbox, named by its uid, and the kept volume it owned, with the live pod of that Sandbox that
// went with them, for an act that took that pod too (runtime.TakenPod.WithPod), or else the last
// pod known to have used the volume where there is one — what the read of its workspace through
// the pod's launcher found before the replacement, or why no read could be made. The notice
// directs roles to the replaced pod's repository, not to the origin of a later workspace.
func launchTakenMessage(taken runtime.TakenPod) string {
	// The claim is named by its slot, its agent's name, which is its role's name for the role's own
	// claim (claim.Token.Slot); a token that names no slot is named by the token itself.
	agent := string(taken.Claim)
	if slot, ok := taken.Claim.Slot(); ok {
		agent = string(slot)
	}
	why := taken.Why
	if why == "" {
		why = "the launch could not start the role in that pod"
	}
	took := fmt.Sprintf("A launch of the %s replaced the pod of %s (pod %s) on its own account, because %s. The pod and its disk are gone.",
		agent, taken.Issue, taken.PodUID, why)
	if taken.Act.Takes == runtime.TakesVolume {
		took = fmt.Sprintf("A launch of the %s deleted the Sandbox of %s (uid %s) and the kept volume it owned, which was the disk of the issue's pods, on its own account, because %s.",
			agent, taken.Issue, taken.Act.Target, why)
		switch {
		case taken.WithPod:
			took += fmt.Sprintf(" The Sandbox ran pod %s, and the pod went with it.", taken.PodUID)
		case taken.PodUID != "":
			took += fmt.Sprintf(" The last pod that used the volume was pod %s.", taken.PodUID)
		}
	}
	origin := "of the replaced workspace's repository"
	if repo, err := ghrepo.Parse("pod repository", taken.Repository); err == nil {
		origin = "of the repository `" + repo.String() + "`"
	}
	return strings.Join([]string{
		took,
		readFound(taken.Work, taken.Err, origin),
		"Work that is not on a branch " + origin + " is lost.",
		"To find pushed work, read the issue branch " + origin + ".",
		"You are told this once for this replacement.",
	}, " ")
}

// readFound is what a workspace-taken notice says the read before the replacement found
// (workspaceTakenMessage, launchTakenMessage): the error it failed with, or that no read could be
// made and why, or what the workspace held, in workSentences's sentences. origin names the
// remote whose branches and tags the read checked.
func readFound(work runtime.WorkspaceWork, failed error, origin string) string {
	held := "that no branch or tag " + origin + " holds"
	if failed != nil {
		// The notice is stored and read by the issue's architect, and in its place by the
		// controller, so the read's error, which the shim's or the launcher's jj wrote, is kept in it
		// as the daemon keeps a read's error: bounded, and quoted as data (readError).
		return fmt.Sprintf("No read of the workspace could be made before the replacement. The error of the read, in quotes, is: %s. The daemon does not know if the workspace held work %s.",
			readError(failed), held)
	}
	found := append([]string{"Before the replacement, the daemon read the issue workspace. The read found work " + held + "."},
		workSentences(work, "held", held)...)
	return strings.Join(found, " ")
}
