package daemon

// podkeep.go is R7 of #5285: an update round replaces a pod only over a clean read
// of its workspace, and a replacement that still takes a disk says what it took. The read itself
// is readPodWorkspace (podupdate.go), made before every replacement a round makes; this file is
// what the read decides, the record of a pod a round kept, and the architect's notice of what a
// replacement took.

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/texts"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// roundKeeps is whether read, the read of the workspace before one of a round's replacements,
// keeps the pod: it found work that no branch or tag on origin holds, or it could not be made, and
// the round is over a drift the pod's roles can keep working under (its recorded reasons, which
// reasons is, do not open on runtime.BreakingDrift: runtime.Breaks). A kept volume that the issue's
// next pod mounts is no exception: R7 keeps such a pod as it keeps any other, since a replacement
// would stop the turn that runs at the bound and its subagents although the volume keeps the files.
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
// and settings, a turn that runs at the bound included. The walk opens a round over the pod only
// for a drift that breaks it (dispatch://INFRA-4754), which no keep holds back, and the idle
// release reads the same row as its own decline. The project's controller's request
// (requestPodUpdate) can still open one, and that round's own read before its replacement keeps
// the pod again where it still finds such work or fails. A write that fails ends nothing: the round stays open, and the next
// sweep reads the workspace again. group is the issue's claims, the round's members among them.
func (s *supervision) keepPodForRound(ctx context.Context, issue, round, pod, reasons string, read workspaceRead, group []supervise.Claim) {
	keep, err := s.supervisor.store.PodKeepOf(ctx, s.plan.project, issue)
	if err == nil {
		var told bool
		if told, err = s.recordPodKept(ctx, issue, round, pod, reasons, read, group, keep.Phase); err == nil {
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
// The open phase's worker (workflow.OpenPhaseRole of issuePhase) is told, where its claim has a
// process in the pod and is not gone, and the read could read: by a role message that the pod
// waits for the push of the work (podKeptRecord). Otherwise the issue's architect is told, by the
// workspace-kept notice (record.WorkspaceKeptNotice, roundKeptNotice) on the decline a launcher's
// read records too (keptNoticeDecline), with each claim's state and what the read found or why it
// failed. Each is told once: the store queues a role's message only where the decline names other
// work than the row on record, and the architect's notice once for each pod (store's
// recordDecline). So a read after a turn that finds the same work moves the row's moment and tells
// nobody.
func (s *supervision) recordPodKept(ctx context.Context, issue, round, pod, reasons string, read workspaceRead, group []supervise.Claim, issuePhase phase.Phase) (bool, error) {
	after, err := s.supervisor.Claims(ctx)
	if err != nil {
		return false, fmt.Errorf("read the claims of %s once the read of its pod is made: %w", issue, err)
	}
	at := keptMoment(read.at, append(slices.Clone(group), s.noticeGroup(claimsOf(after, issue))...))
	if worker, live := openPhaseWorker(group, round, issuePhase); live && read.err == nil {
		message, err := record.NewRoleMessage(string(worker.Token), podKeptRecord(issue, pod, reasons, read.work), texts.UrgencyOf(texts.PodKept, worker.Role, texts.Variant{}))
		if err != nil {
			return false, fmt.Errorf("encode the message of %s's kept pod: %w", issue, err)
		}
		row, err := record.NewOutboxRow(issue, message, at)
		if err != nil {
			return false, fmt.Errorf("encode the message of %s's kept pod: %w", issue, err)
		}
		decline := declineOf(worker.Role, pod, at, read.work, read.err)
		decline.Message = &store.IdleReleaseRow{Kind: string(row.Kind), Payload: row.Payload}
		return s.supervisor.store.DeclinePodReplacement(ctx, s.plan.project, issue, decline)
	}
	claims, err := s.supervisor.store.ClaimStatesIn(ctx, s.plan.project, issue)
	if err != nil {
		return false, err
	}
	decline, err := keptNoticeDecline(issue, pod, at, read.work, read.err, roundKeptNotice(issue, pod, reasons, claims, read.work, read.err))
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

// openPhaseWorker is the claim of the open phase's worker of an issue in issuePhase
// (workflow.OpenPhaseRole), where that claim records a process in round's pod and is not gone: the
// one role a round's keep tells by a message of its own (recordPodKept).
func openPhaseWorker(group []supervise.Claim, round string, issuePhase phase.Phase) (supervise.Claim, bool) {
	role := workflow.OpenPhaseRole(issuePhase)
	if role == "" {
		return supervise.Claim{}, false
	}
	for _, c := range group {
		if c.Role == role && inRoundPod(c, round) && !c.Gone() {
			return c, true
		}
	}
	return supervise.Claim{}, false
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

// podKeptRecord is what the open phase's worker is told when a round kept the issue's pod, pod,
// because the read of its workspace found work that no branch or tag on origin holds (work): the
// pod, what the read found, and what the round was opened for (reasons, "" where the daemon
// recorded none). That the pod waits for the push of the work, which the idle release reads again
// after a turn of a role of the issue before it releases the idle pod (pods.IdleDecline), and
// what the role does are its prompt's.
func podKeptRecord(issue, pod, reasons string, work runtime.WorkspaceWork) texts.PodKeptRecord {
	return texts.PodKeptRecord{RoleHead: texts.RoleHead{Kind: texts.PodKept, Issue: issue}, Pod: pod, Drift: reasons,
		WorkFound: workFoundOf(work, nil)}
}

// roundKeptNotice is the issue's architect's workspace-kept notice (record.WorkspaceKeptNotice,
// in keptRecord's shape) for a pod a round kept (recordPodKept): the read of its workspace before
// the round's replacement found work that no branch or tag on origin holds (failed nil), or could
// not be made (failed). It names the pod, what the read found or why it failed, the state of each
// claim of the issue and what the round was opened for. That the daemon opens a round of its own
// over the pod only for a drift that breaks it, that the project's controller can still ask for a
// round over the kept pod (requestPodUpdate), which keeps the pod again where its read still finds
// work or fails, what the idle release reads before it releases the pod, and how the work is
// pushed are the architect's prompt's.
func roundKeptNotice(issue, pod, reasons string, claims store.ClaimStates, work runtime.WorkspaceWork, failed error) texts.WorkspaceKeptRecord {
	return keptRecord(issue, texts.KeepRound, pod, reasons, claims, work, failed)
}

// claimsNamed is claims as a workspace-taken notice names the claims that had not answered a
// round: the role and the state of each.
func claimsNamed(claims []supervise.Claim) []texts.ClaimState {
	named := make([]texts.ClaimState, len(claims))
	for i, c := range claims {
		named[i] = texts.ClaimState{Role: c.Role, State: string(c.State)}
	}
	return named
}

// workspaceTakenNotice is the issue's architect's workspace-taken notice for a replacement round
// made of pod although the read of its workspace before it found work that no branch or tag on
// origin holds (work, failed nil), or failed (failed): the round and the drift it was opened for
// (reasons, "" where the daemon recorded none), whether that drift breaks the pod
// (runtime.Breaks), the roles of named with their states, what the read found, and whether the
// disk is a kept volume that is still there (kept, read once the replacement is made; a kept
// volume the replacement found failed and marked for a reset is not kept, the Legion reviewer's
// point 9). A round over a drift its roles can keep working under replaces the pod only over its
// own clean read (roundKeeps), whatever the disk, so where such a round's notice tells of work or
// of a failed read, that read is another act's on the same pod, which the round's finish took with
// its own (tellingRecord); that is the architect's prompt's, with the breaks_pod word it reads.
//
// moved is the repository the round's pod was built from against the one the issue's record holds
// when the notice is queued (roundMove). Where it is a move, or the record could not be read
// (repositoryMove.unread), "at origin" would send a role to the wrong place: the read ran in the
// round's pod, whose origin was the repository the pod was built from, and every push a role made
// before the replacement is on that repository's issue branch, while the new pod's origin is the
// record's repository. So the notice names the pod's repository (Repo), the record's (MovedTo,
// or MovedToUnread where the record could not be read) and, for a kept volume, the path of the
// old repository's workspace on it (OldWorkspace, keptDiskMessage's path). No move names none of
// them, and every sentence of the architect's prompt reads for an issue that never moved.
func workspaceTakenNotice(issue, round, pod, reasons string, named []supervise.Claim, work runtime.WorkspaceWork, failed error, kept bool,
	moved repositoryMove) texts.WorkspaceTakenRecord {
	taken := texts.WorkspaceTakenRecord{NoticeHead: texts.NoticeHead{Kind: texts.WorkspaceTaken, Issue: issue}, TakenBy: texts.TakenByRound,
		Pod: pod, Round: round, Drift: reasons, BreaksPod: runtime.Breaks(reasons), VolumeKept: kept, WorkFound: workFoundOf(work, failed)}
	if len(named) > 0 {
		taken.NotAnswered = claimsNamed(named)
	}
	if moved != (repositoryMove{}) {
		taken.Repo = moved.from.String()
		if moved.unread() {
			taken.MovedToUnread = true
		} else {
			taken.MovedTo = moved.to.String()
		}
		if kept {
			if old, err := sandbox.WorkspaceDir(moved.from, issue); err == nil {
				taken.OldWorkspace = old
			}
		}
	}
	return taken
}

// launchTakenNotice is the issue's architect's workspace-taken notice for a launch's own
// replacement of an issue pod (runtime.TakenPod): the agent whose launch made it and why (the
// launch could not start the role in the pod where the launch says no more), the pod and its disk,
// or, for an act that takes the volume (runtime.TakesVolume), the issue's Sandbox, named by its
// uid, and the kept volume it owned, with whether the live pod of that Sandbox went with them
// (runtime.TakenPod.WithPod) and the last pod known to have used the volume where there is one,
// and what the read of its workspace through the pod's launcher found before the replacement, or
// why no read could be made. Repo is the replaced pod's repository, which the notice directs roles
// to rather than to the origin of a later workspace, absent where the daemon cannot name it.
func launchTakenNotice(taken runtime.TakenPod) texts.WorkspaceTakenRecord {
	// The claim is named by its slot, its agent's name, which is its role's name for the role's own
	// claim (claim.Token.Slot); a token that names no slot is named by the token itself.
	agent := claim.Agent(taken.Claim)
	if slot, ok := taken.Claim.Slot(); ok {
		agent = slot
	}
	notice := texts.WorkspaceTakenRecord{NoticeHead: texts.NoticeHead{Kind: texts.WorkspaceTaken, Issue: taken.Issue}, TakenBy: texts.TakenByLaunch,
		Pod: taken.PodUID, Agent: agent, Why: cmp.Or(taken.Why, "the launch could not start the role in that pod"), WorkFound: workFoundOf(taken.Work, taken.Err)}
	if taken.Act.Takes == runtime.TakesVolume {
		notice.Sandbox, notice.WithPod = taken.Act.Target, taken.WithPod
	}
	if repo, err := ghrepo.Parse("pod repository", taken.Repository); err == nil {
		notice.Repo = repo.String()
	}
	return notice
}
