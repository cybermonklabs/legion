package daemon

// podkeep.go is R7 of #5285: an update round replaces a pod only over a clean read
// of its workspace, and a replacement that still takes a disk says what it took. The read itself
// is readPodWorkspace (podupdate.go), made before every replacement a round makes; this file is
// what the read decides, the record of a pod a round kept, the read that may end that record, and
// the architect's notice of what a replacement took.

import (
	"context"
	"fmt"
	"slices"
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
// the round is over a drift the pod's roles can keep working under (its recorded reasons, which
// reasons is, do not open on runtime.BreakingDrift: runtime.Breaks). That is so of a round the
// project's controller asked for, and of a round the walk opened only for a start or a claim of a
// role the pod was built without (runtime.DriftRoles), or for a start that waits on a slot whose
// launcher was built before the credential wait (runtime.DriftCredentialWait), each a kind that
// drains and that a start waits on: every role the pod was built with keeps working in it, and only
// the waiting start cannot run until the pod is replaced. A kept volume that the issue's next pod
// mounts is no exception: R7 keeps such a pod as it keeps any other, since a replacement would stop
// the turn that runs at the bound and its subagents although the volume keeps the files.
// A round over a drift that breaks the pod (a reason of a kind runtime.DriftDeclarations declares
// breaks, which the round records opening on runtime.BreakingDrift: the pod's service account, its
// exchange identity where a launch into the pod is refused until its round replaces it, spec v23
// and v26, a pod built from a repository the issue's record has left, R3 of #3712, and the kinds
// dispatch://INFRA-4754 declares) is replaced whatever
// the read found, since no role can keep working in that pod, and the issue's architect is told
// what the replacement took (roundReplaced). A round is read by the reasons it recorded at its
// open: a drift that breaks the pod and comes while a round is open is the next round's, which the
// keep of this round's read holds back no more than any other.
func roundKeeps(reasons string, read workspaceRead) bool {
	return !read.clean() && !runtime.Breaks(reasons)
}

// keepPodForRound ends round with no replacement, because the read before its replacement found
// work that no branch or tag on origin holds, or could not be made, over a drift the pod's roles
// can keep working under (roundKeeps). It first records the keep as a release's decline is
// recorded (recordPodKept): the pod, the work and the moment, and whom it told. Only once that row
// is written does it end the round (endPodUpdates): each claim that answered gets the task the
// round held (supervise.PodUpdateEnded), and the pod and its roles keep working on the old image
// and settings, a turn that runs at the bound included. The walk opens a round over the pod for a
// drift that breaks it (dispatch://INFRA-4754), which no keep holds back, and for a start that
// waits on it (waitingStartDrift), which the keep holds back while it stands (podKeepStands): once
// a claim of the issue starts or runs a turn after the read, or the pod moves, the walk opens that
// round again, and its read replaces the pod or keeps it again. The idle release reads the same row
// as its own decline. The project's controller's request (requestPodUpdate) can still open a round,
// and that round's own read before its replacement keeps the pod again where it still finds such
// work or fails. A write that fails ends nothing: the round stays open, and the next sweep reads
// the workspace again. group is the issue's claims, the round's members among them.
func (s *supervision) keepPodForRound(ctx context.Context, issue, round, pod, reasons string, read workspaceRead, group []supervise.Claim) {
	keep, err := s.supervisor.store.PodKeepOf(ctx, s.plan.project, issue)
	if err == nil {
		var told bool
		if told, err = s.recordPodKept(ctx, issue, round, pod, reasons, read, group, keep); err == nil {
			s.log.Info("supervise: the read of this update round's pod found work that no branch or tag on origin holds, or could not be made; the round ends with no replacement, and the pod and its roles keep working on the old image and settings",
				append([]any{"issue", issue, "round", round, "pod", pod, "reasons", reasons, "told", told}, read.attrs()...)...)
			s.endPodUpdates(issue, group, round)
			return
		}
	}
	if ctx.Err() == nil {
		s.log.Error("supervise: record the update round's keep of its pod; nothing was replaced, the round stays open, and the next sweep reads the workspace again",
			append([]any{"issue", issue, "round", round, "pod", pod, "error", err}, read.attrs()...)...)
	}
}

// podKeepStands is whether the issue's decline row still holds pod at now: the record of an
// earlier round's keep of it (recordPodKept), or of the idle release's own decline of it, which is
// the same row. It reads the row (store.Store.IdleDeclineOf) by the one rule that ends a decline
// (pods.IdleDecline.Stands): a start of a claim of the issue after the last read, a turn that a
// live claim of it started after that read, another pod than the one read, or, for a read that
// failed, pods.DeclineUnreadRetry since it. group is the issue's claims as the sweep read them
// (podUpdateGroups, which leaves the retired out: they run nothing that could change the
// workspace). The walk asks it only where nothing but a start that waits on the pod would open a
// round over it (reconcileIssuePodUpdate); no row is no keep.
func (s *supervision) podKeepStands(ctx context.Context, issue, pod string, group []supervise.Claim, now time.Time) (bool, error) {
	declined, err := s.supervisor.store.IdleDeclineOf(ctx, s.plan.project, issue)
	if err != nil {
		return false, err
	}
	view := pods.IdleView{Issue: issue, PodUID: pod, Claims: make([]pods.IdleClaim, 0, len(group))}
	for _, c := range group {
		view.Claims = append(view.Claims, pods.IdleClaim{Token: c.Token, Role: c.Role, State: c.State, LastStartRow: c.LastStartRow, LastTurnStart: c.LastTurnStart})
	}
	return declined.Stands(view, now), nil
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
// The worker of an open step (openPhaseWorker: the claim the record gives the step of the role of
// one of the issue's steps that take work, workflow.OpenStepsOf of where keep stands) is told, where
// that claim has a
// process in the pod and is not gone, and the read could read: by a role message that the pod
// waits for the push of the work (podKeptMessage). Otherwise the issue's architect is told, by the
// workspace-kept notice (record.WorkspaceKeptNotice, roundKeptMessage) on the decline a launcher's
// read records too (keptNoticeDecline), with each claim's state and what the read found or why it
// failed. Each is told once: the store queues a role's message only where the decline names other
// work than the row on record, and the architect's notice once for each pod (store's
// recordDecline). So a read after a turn that finds the same work moves the row's moment and tells
// nobody.
func (s *supervision) recordPodKept(ctx context.Context, issue, round, pod, reasons string, read workspaceRead, group []supervise.Claim, keep store.PodKeep) (bool, error) {
	after, err := s.supervisor.Claims(ctx)
	if err != nil {
		return false, fmt.Errorf("read the claims of %s once the read of its pod is made: %w", issue, err)
	}
	at := keptMoment(read.at, append(slices.Clone(group), s.noticeGroup(claimsOf(after, issue))...))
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
// and is not gone: the one claim a round's keep tells by a message of its own (recordPodKept). The
// worker is a claim, not a role: two claims of one issue can hold the role — the agent of a key on
// its step, beside the role's own claim of an earlier version of the plan — and only the claim the
// record gives the role's step works it (workflow.OpenWorkers, read in a transaction of its own).
func (s *supervision) openPhaseWorker(ctx context.Context, issue string, group []supervise.Claim, round string,
	keep store.PodKeep) (supervise.Claim, bool, error) {
	standing := record.IssueStanding(issue, keep.Phase, keep.HeldFrom, keep.Planned, keep.Running)
	if len(workflow.OpenStepsOf(standing)) == 0 {
		return supervise.Claim{}, false, nil
	}
	var workers []claim.Token
	if err := store.TransactWith(ctx, s.supervisor.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		workers, err = workflow.OpenWorkers(ctx, record.NewStore(), tx, s.plan.project, standing)
		return err
	}); err != nil {
		return supervise.Claim{}, false, fmt.Errorf("read the workers of %s's open steps: %w", issue, err)
	}
	for _, worker := range workers {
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
// must start and that the pod lacks, or whose slot's launcher was built before the credential wait,
// only again after a role of the issue starts or runs a turn
// (podKeepStands), that the project's controller can still ask for a round over the kept pod
// (requestPodUpdate), which keeps the pod again where its read still finds work or fails, what the
// idle release reads before it releases the pod, and how the work is pushed. The architect reads it
// in its session and people read it in its history, so it follows ASD-STE100. The read's error is
// the far side's text as the daemon keeps it (readError).
func roundKeptMessage(issue, pod, reasons string, claims store.ClaimStates, work runtime.WorkspaceWork, failed error) string {
	opening := fmt.Sprintf("The daemon did not replace the pod of %s (pod %s) for an update round. The round read the workspace before the replacement.", issue, pod)
	return keptNotice(issue, claims, work, failed, opening, "The read failed",
		keptEnded("The pod and its disk stay, and the roles keep working in the pod on its old image and settings.", reasons),
		"The daemon does not push this work and does not save it. "+
			"The daemon opens an update round of its own over the pod for a change that stops each role from working in it. "+
			"It also opens one for a role that must start in the pod but that the pod does not have, and for a role that must start in a slot whose launcher cannot change to that role. "+
			"It opens that round again only after a role of the issue starts or runs a turn, and that round also keeps the pod if its read still finds work that origin does not hold, or if the read fails. "+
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
// made of pod although the read of its workspace before it found work that no branch or tag on
// origin holds (work, failed nil), or failed (failed): why the round replaced the pod, the roles of
// named with their states, what the read found, and whether the work is gone or on a kept volume
// (kept, read once the replacement is made; a kept volume the replacement found failed and marked
// for a reset is not kept, the Legion reviewer's point 9). A round over a drift its roles can keep
// working under replaces the pod only over its own clean read (roundKeeps), whatever the disk, so
// where such a round's notice tells of work or of a failed read, that read is another act's on the
// same pod, which the round's finish took with its own (tellingRecord), and the notice says so.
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
// The architect reads it in its session and people read it in its history, so it follows
// ASD-STE100. The read's error is the far side's text as the daemon keeps it (readError).
func workspaceTakenMessage(issue, round, pod, reasons string, named []supervise.Claim, work runtime.WorkspaceWork, failed error, kept bool,
	moved repositoryMove) string {
	unpushed := "Work that is not on a branch " + podOrigin(moved)
	why := "The round was over a drift that breaks the pod, so no role could keep working in the pod."
	if !runtime.Breaks(reasons) {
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
		parts = append(parts, "These roles had not answered the round, and no process of these roles ran in the pod: "+roleStates(named)+".")
	}
	parts = append(parts, readFound(work, failed, podOrigin(moved)), lost,
		pushedWorkMessage(moved)+" You are told this once for this replacement.")
	return strings.Join(parts, " ")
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
