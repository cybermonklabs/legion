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
	"github.com/sjawhar/legion/daemon/internal/pods"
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
// the round is over a drift the pod's roles can keep working under, or the read
// protects an unused post-pause disk even over breaking drift (read.allHeads).
// The roles can keep working under the drift of a round the project's controller asked for, and
// of a round the walk opened only for a start or a claim of a role the pod was built without, or
// for a start on a task's own branch where the pod lacks task-branch adoption (runtime.DriftRoles,
// a kind that drains and that a start waits on): every role the pod was built with keeps working
// in it, and only the start or the claim that waits cannot start until the pod is replaced.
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
// holds its claims.
func (s *supervision) keepPodForRound(ctx context.Context, issue, round, pod, reasons string, read workspaceRead, group []supervise.Claim) {
	keep, err := s.supervisor.store.PodKeepOf(ctx, s.plan.project, issue)
	if err == nil {
		var told bool
		if told, err = s.recordPodKept(ctx, issue, round, pod, reasons, read, group, keep); err == nil {
			line, why := "supervise: the read of this update round's pod found work that no branch or tag on origin holds, or could not be made; the round ends with no replacement, and the pod and its roles keep working on the old image and settings",
				[]any{"told", told}
			if read.allHeads {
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
// the round that only a start or a claim that waits on the pod would open (waitingStartDrift,
// rolesDrift): a round over drift that breaks nothing, whose read would keep a pod that holds work
// (roundKeeps). The decline holds that round back where both are so:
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
// live worker of an open step (openPhaseWorker: the role of one of the issue's steps that take
// work, workflow.OpenWorkers of where keep stands) is told by a role message when the read
// succeeds; the architect receives a workspace-kept notice in every other case. The store
// deduplicates each message by the work or pod it names.
func (s *supervision) recordPodKept(ctx context.Context, issue, round, pod, reasons string, read workspaceRead, group []supervise.Claim, keep pods.StepStanding) (bool, error) {
	after, err := s.supervisor.Claims(ctx)
	if err != nil {
		return false, fmt.Errorf("read the claims of %s once the read of its pod is made: %w", issue, err)
	}
	at := keptMoment(read.at, append(slices.Clone(group), s.noticeGroup(claimsOf(after, issue))...))
	if read.allHeads {
		decline := silentKeptDecline(pod, at, read.work, read.err)
		var waiting []supervise.Claim
		for _, c := range group {
			if awaitsRoundPod(c, round) {
				waiting = append(waiting, c)
			}
		}
		if len(waiting) > 0 {
			notice, err := record.ControllerNoticeOf(waitingLaunchKept(issue, round, pod, reasons, group, waiting, read.work, read.err))
			if err != nil {
				return false, fmt.Errorf("encode the controller's notice of %s's kept pod: %w", issue, err)
			}
			message, err := record.NewOutboxRow(issue, notice, at)
			if err != nil {
				return false, fmt.Errorf("encode the controller's notice of %s's kept pod: %w", issue, err)
			}
			decline.Role = claim.RoleController
			decline.Message = &store.IdleReleaseRow{Kind: string(message.Kind), Payload: message.Payload}
		}
		return s.supervisor.store.DeclinePodReplacement(ctx, s.plan.project, issue, decline)
	}
	if worker, live := openPhaseWorker(issue, group, round, keep); live && read.err == nil {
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

// waitingLaunchKept is the controller's update-stalled notice (texts.UpdateStalledRecord, holds
// pod-kept) of a held pod that a round kept while launches waited on that round (recordPodKept):
// the launch cannot start until the round replaces the pod, and the read of every head of the
// pod's disk found work or failed, so the pod stays and no round replaces it by itself. It is the
// round's notice (updateStalledNotice) of the claims that wait, with that a project's pause held
// the pod, what the read found or why it failed (workFoundOf, the read's error as the far side's
// text, readError), and for a failed read when the daemon can open another round to read the disk
// again (pods.DeclineUnreadRetry). What the daemon pushes and what the controller can do are the
// controller's prompt's.
func waitingLaunchKept(issue, round, pod, reasons string, group, waiting []supervise.Claim, work runtime.WorkspaceWork, failed error) texts.UpdateStalledRecord {
	notice := updateStalledNotice(updateStall{issue: issue, round: round, pod: pod, reasons: reasons, group: group,
		waiting: waitingOf(round, waiting), holds: texts.HoldsPodKept}, "")
	notice.HeldByPause, notice.ReadAllHeads, notice.WorkFound = true, true, workFoundOf(work, failed)
	if failed != nil {
		notice.RetryAfter = pods.DeclineUnreadRetry.String()
	}
	return notice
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
// standing where keep says (workflow.OpenWorkers of the issue the keep reads,
// record.IssueStanding), the first in task id order whose claim records a process in round's pod
// and is not gone: the one role a round's keep tells by a message of its own (recordPodKept).
func openPhaseWorker(issue string, group []supervise.Claim, round string, keep pods.StepStanding) (supervise.Claim, bool) {
	workers := workflow.OpenWorkers(record.IssueStanding(issue, keep))
	if len(workers) == 0 {
		return supervise.Claim{}, false
	}
	for _, role := range workers {
		for _, c := range group {
			if c.Role == role && inRoundPod(c, round) && !c.Gone() {
				return c, true
			}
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
