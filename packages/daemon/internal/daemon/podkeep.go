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
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
// the round is over a drift the pod's roles can keep working under (its recorded reasons, which
// reasons is, do not open on runtime.BreakingDrift: runtime.Breaks). A kept volume that the issue's
// next pod mounts is no exception: R7 keeps such a pod as it keeps any other, since a replacement
// would stop the turn that runs at the bound and its subagents although the volume keeps the files.
// A round over a drift that breaks the pod (today a drift of the pod's service account, or one of
// its exchange identity where a launch into the pod is refused until its round replaces it, which
// the Sandbox runtime's PodDrift marks where it decides it, spec v23 and v26, or a pod built from
// a repository the issue's record has left, which the daemon marks, repositoryReason, R3 of #3712) is replaced whatever
// the read found, since no role can keep working in that pod, and the issue's architect is told
// what the replacement took (roundReplaced). A round is read by the reasons it recorded at its
// open: a drift that breaks the pod and comes while a round is open is the next round's, which the
// keep of this round's read holds back no more than any other (podKeptForWork).
func roundKeeps(reasons string, read workspaceRead) bool {
	return !read.clean() && !runtime.Breaks(reasons)
}

// keepPodForRound ends round with no replacement, because the read before its replacement found
// work that no branch or tag on origin holds, or could not be made, over a drift the pod's roles
// can keep working under (roundKeeps). It first records the keep as a release's decline is
// recorded (recordPodKept): the pod, the work and the moment, and whom it told. Only once that row
// is written does it end the round (endPodUpdates): each claim that answered gets the task the
// round held (supervise.PodUpdateEnded), and the pod and its roles keep working on the old image
// and settings, a turn that runs at the bound included. While the record stands, the walk opens no
// round over the pod (podKeptForWork). The project's controller's request (requestPodUpdate) still
// opens one, and that round's own read before its replacement keeps the pod again where it still
// finds such work or fails. A write that fails ends nothing: the round stays open, and the next
// sweep reads the workspace again. group is the issue's claims, the round's members among them.
func (s *supervision) keepPodForRound(ctx context.Context, issue, round, pod, reasons string, read workspaceRead, group []supervise.Claim) {
	keep, err := s.supervisor.store.PodKeepOf(ctx, s.plan.project, issue)
	if err == nil {
		var told bool
		if told, err = s.recordPodKept(ctx, issue, round, pod, reasons, read, group, keep.Phase, false); err == nil {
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
// turn may have changed the workspace after the read, and the read it owes comes once it has ended
// (keptPodReadDue). A turn that started after read.at owes that read anyway (the Legion
// reviewer's point 1).
//
// The open phase's worker (workflow.OpenPhaseRole of issuePhase) is told, where its claim has a
// process in the pod and is not gone, and the read could read: by a role message that the pod
// waits for the push of the work (podKeptRecord). Otherwise the issue's architect is told, by the
// workspace-kept notice (record.WorkspaceKeptNotice, roundKeptNotice) on the decline a launcher's
// read records too (keptNoticeDecline), with each claim's state and what the read found or why it
// failed. Each is told once: the store queues a role's message only where the decline names other
// work than the row on record, and the architect's notice once for each pod (store's
// recordDecline). So a read after a turn that finds the same work moves the row's moment and tells
// nobody. again is a read that may end an earlier round's keep of the pod, made with no round
// (readKeptPod), whose messages name no round (podKeptRecord, roundKeptNotice).
func (s *supervision) recordPodKept(ctx context.Context, issue, round, pod, reasons string, read workspaceRead, group []supervise.Claim, issuePhase phase.Phase, again bool) (bool, error) {
	after, err := s.supervisor.Claims(ctx)
	if err != nil {
		return false, fmt.Errorf("read the claims of %s once the read of its pod is made: %w", issue, err)
	}
	at := keptMoment(read.at, append(slices.Clone(group), s.noticeGroup(claimsOf(after, issue))...))
	if worker, live := openPhaseWorker(group, round, issuePhase); live && read.err == nil {
		message, err := record.NewRoleMessage(string(worker.Token), podKeptRecord(issue, pod, reasons, read.work, again), texts.UrgencyOf(texts.PodKept, worker.Role, texts.Variant{}))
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
	decline, err := keptNoticeDecline(issue, pod, at, read.work, read.err, roundKeptNotice(issue, pod, reasons, claims, read.work, read.err, again))
	if err != nil {
		return false, err
	}
	return s.supervisor.store.DeclinePodReplacement(ctx, s.plan.project, issue, decline)
}

// keptMoment is the moment a round's keep records (recordPodKept): the read's own, readAt, or,
// where a claim of the issue was in a turn at the read, a microsecond before the start of the
// earliest such turn. A turn that runs past the bound runs on in the kept pod and can change the
// workspace after the read, so it is a turn after the record, and the read that may end the record
// is made once it has ended (keptPodReadDue).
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

// podKeptForWork is whether an earlier round's keep of pod, the pod the issue's claims record, still
// stands, so that the walk opens no round over the pod at this sweep (kept;
// reconcileIssuePodUpdate), and whether the read that may end the keep is due over the sweep's
// snapshot, group (due; keptPodReadDue). The keep is the issue's decline row naming pod
// (keptDeclineOf). reasons is the drift this sweep read of the pod, as a round would record it
// (runtime.RoundReasons). A drift that breaks the pod (runtime.Breaks: today a drift of the pod's
// service account, one of its exchange identity where a launch into the pod is refused until its
// round replaces it, or a pod built from a repository the issue's record has left,
// repositoryReason) is held back by no keep (spec v23 and v26, and R3 of #3712): the round over it
// opens, and replaces the pod after the read, as any round over such a drift does. A store that
// cannot be read keeps the pod for this sweep: a reading nobody took may not open a round that
// deletes a disk.
//
// The keep holds back the walk alone. The project's controller's request (requestPodUpdate) reads
// no keep and still opens a round over the pod, and that round's own read before its replacement
// keeps the pod again where it still finds work that no branch or tag on origin holds, or fails
// (roundKeeps, keepPodForRound).
//
// The read itself is no part of the walk (the Legion reviewer's point 1): the sweep makes it after
// the walk (podUpdateSweep.keptReads, readKeptPod), which reads the claims again, as their
// machines hold them then, before it reads the workspace. A read made on the walk's snapshot would
// miss a turn that started after the snapshot, and would hold every later issue of the walk for as
// long as it runs.
func (s *supervision) podKeptForWork(ctx context.Context, issue string, group []supervise.Claim, pod, reasons string) (kept, due bool) {
	keep, found, err := s.keptDeclineOf(ctx, issue, pod)
	declined := keep.Decline
	switch {
	case err != nil:
		if ctx.Err() == nil {
			s.log.Error("supervise: read whether an update round kept this issue's pod for its disk; this sweep opens no round over the pod",
				"issue", issue, "pod", pod, "error", err)
		}
		return true, false
	case !found:
		return false, false
	case runtime.Breaks(reasons):
		s.log.Info("supervise: this issue's pod is kept for work on its disk, and it has drifted in a way that breaks it; an update round opens over it and replaces it after the read of its workspace",
			"issue", issue, "pod", pod, "reason", declined.Reason, "reasons", reasons)
		return false, false
	case !keptPodReadDue(declined, group, s.plan.clock.Now()):
		s.log.Info("supervise: this issue's pod is kept for work on its disk that no branch or tag on origin holds, or for a read that could not be made; the sweep opens no update round over it until a read finds nothing that origin does not hold",
			"issue", issue, "pod", pod, "reason", declined.Reason)
		return true, false
	}
	return true, true
}

// keptDeclineOf is the issue's keep record (store.Store.PodKeepOf), with its decline row, and
// found, whether that row is an earlier round's keep of pod: a row naming another pod, or none,
// holds nothing of pod, since the runtime holds another pod for the issue.
func (s *supervision) keptDeclineOf(ctx context.Context, issue, pod string) (store.PodKeep, bool, error) {
	keep, err := s.supervisor.store.PodKeepOf(ctx, s.plan.project, issue)
	if err != nil {
		return store.PodKeep{}, false, err
	}
	declined := keep.Decline
	return keep, !declined.At.IsZero() && declined.PodUID != "" && declined.PodUID == pod, nil
}

// keptPodRead is a read that may end an earlier round's keep of issue's pod, which the walk found
// due (podKeptForWork) and the sweep makes after its walk (podUpdateSweep.keptReads,
// readKeptPod): reasons is the drift the sweep read of the pod, as a round would record it.
type keptPodRead struct {
	issue, pod, reasons string
}

// readKeptPod is the read that may end an earlier round's keep of the issue's pod, which the walk
// found due (podKeptForWork), made after the walk. The moment the read records is taken first,
// then the claims are read again as their machines hold them now, and the read is made only where
// it is still due over them (keptPodReadDue): a turn that started since the walk's snapshot runs
// now, and its read comes once it has ended. The read goes through a live role in the pod where
// one runs, else through the pod's launcher (readPodWorkspace). A read that finds nothing that
// origin does not hold forgets the row (store.Store.ForgetIdleDecline), and the next sweep may
// open a round over the pod. A read that finds work, or that cannot be made, writes the row again
// (recordPodKept): the same work moves its moment and tells nobody, so each turn of the issue
// costs one read. A read or a write that fails leaves the row as it stands, and the next sweep
// decides again.
//
// No read is made while a claim of the issue records a pod's update round (openPodRound over the
// claims read again, as the sweep's own group holds them: a retired claim is in no round, and a
// round it still records names a pod long gone). The read runs after the walk and outside its turn
// (podUpdateWalk), so the project's controller's request (requestPodUpdate) can take the turn and
// open a round between the walk's podKeptForWork and this read. That round reads the workspace
// itself before its replacement, and keeps the pod again where it still finds work (roundKeeps),
// so this read reads no workspace, writes no row, forgets none and tells nobody: this closes that
// race. A round whose post no machine has taken yet is recorded on no claim, and the read is made
// as the walk found it due; that round's own read still decides its replacement.
func (s *supervision) readKeptPod(ctx context.Context, step keptPodRead) {
	issue, pod := step.issue, step.pod
	// inPod is the pod's round name, which names the pod to the readers of a round's pod
	// (podProcess, readPodWorkspace, recordPodKept), though no claim records a round over it now.
	inPod := supervise.PodRound(pod)
	at := s.plan.clock.Now()
	claims, err := s.supervisor.Claims(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read this issue's claims again before the read of its kept pod; the pod stays kept, and the next sweep decides again",
				"issue", issue, "pod", pod, "error", err)
		}
		return
	}
	group := s.noticeGroup(claimsOf(claims, issue))
	if round := openPodRound(group); round != "" {
		s.log.Info("supervise: an update round is open over this issue's kept pod, and that round reads the workspace itself before its replacement; the sweep makes no read of the kept pod",
			"issue", issue, "pod", pod, "round", round)
		return
	}
	keep, found, err := s.keptDeclineOf(ctx, issue, pod)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the keep of this issue's pod again before its read; the pod stays kept, and the next sweep decides again",
				"issue", issue, "pod", pod, "error", err)
		}
		return
	}
	if !found {
		return
	}
	if !keptPodReadDue(keep.Decline, group, at) {
		s.log.Info("supervise: the read of this issue's kept pod is not due over its claims as they stand now; a turn of the issue runs, and the read comes once it has ended",
			"issue", issue, "pod", pod, "working", workingClaims(group))
		return
	}
	// A claim whose launch waits on the pod runs no process there to read through (podProcess,
	// awaitsRoundPod), so the pod's launcher reads, as where no claim reaches the pod.
	process, by := runtime.Known{}, viaIssue
	if through, reached := podProcess(group, inPod); reached && !awaitsRoundPod(through, inPod) {
		process, by = podKnown(through), viaProcess
	}
	read := s.readPodWorkspace(ctx, issue, inPod, process, by, at)
	if read.clean() {
		if err := s.supervisor.store.ForgetIdleDecline(ctx, s.plan.project, issue); err != nil {
			if ctx.Err() == nil {
				s.log.Error("supervise: forget the keep of a pod whose read found nothing that origin does not hold; the pod stays kept, and the next sweep decides again",
					"issue", issue, "pod", pod, "error", err)
			}
			return
		}
		s.log.Info("supervise: the read of a kept pod found nothing that no branch or tag on origin holds; the pod is kept no longer, and an update round may open over it",
			append([]any{"issue", issue, "pod", pod}, read.attrs()...)...)
		return
	}
	told, err := s.recordPodKept(ctx, issue, inPod, pod, step.reasons, read, group, keep.Phase, true)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: record the read of a kept pod; the sweep opens no round over the pod, and the next sweep reads the workspace again",
				append([]any{"issue", issue, "pod", pod, "error", err}, read.attrs()...)...)
		}
		return
	}
	s.log.Info("supervise: the read of a kept pod found work that no branch or tag on origin holds, or could not be made; the pod stays kept, and the sweep opens no update round over it",
		append([]any{"issue", issue, "pod", pod, "told", told}, read.attrs()...)...)
}

// keptPodReadDue is whether the read that may end a round's keep of a pod (podKeptForWork) is due
// at now, over declined, the keep's row, and group, the issue's claims: no claim of the issue is
// in a turn, and a claim of the issue ends the row as it ends a release's decline: it started a
// turn since the row's last read, and that turn has ended (pods.IdleDecline.TurnedSince), or its
// process was started again (StartedSince); or, for a read that could not be made,
// pods.DeclineUnreadRetry has passed (pods.IdleDecline.RetryDue). A role changes the workspace
// only in a turn, so the read is made once for each such turn, once that turn has ended.
func keptPodReadDue(declined pods.IdleDecline, group []supervise.Claim, now time.Time) bool {
	if len(workingClaims(group)) > 0 {
		return false
	}
	return declined.RetryDue(now) || slices.ContainsFunc(group, func(c supervise.Claim) bool {
		return declined.StartedSince(c.LastStartRow) || declined.TurnedSince(c.LastTurnStart)
	})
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

// keepOf is the texts.Keep word of a round's keep of a pod: the round's own read, or, where again
// is a read that may end an earlier round's keep, made with no round (readKeptPod), a read made
// again.
func keepOf(again bool) string {
	if again {
		return texts.KeepReadAgain
	}
	return texts.KeepRound
}

// podKeptRecord is what the open phase's worker is told when a round kept the issue's pod, pod,
// because the read of its workspace found work that no branch or tag on origin holds (work): the
// pod, what the read found, and what the round was opened for (reasons, "" where the daemon
// recorded none). again is a read that may end an earlier keep, made with no round
// (readKeptPod): it names no round, and the drift in it is the drift the daemon reads of the pod
// in place of a round's reasons (the Legion reviewer's point 10). That the daemon opens no round
// of its own over the kept pod while the project's controller can still ask for one
// (requestPodUpdate), which keeps the pod again where its read still finds work (podKeptForWork),
// and what the role does are its prompt's.
func podKeptRecord(issue, pod, reasons string, work runtime.WorkspaceWork, again bool) texts.PodKeptRecord {
	return texts.PodKeptRecord{RoleHead: texts.RoleHead{Kind: texts.PodKept, Issue: issue}, Keep: keepOf(again), Pod: pod, Drift: reasons,
		WorkFound: workFoundOf(work, nil)}
}

// roundKeptNotice is the issue's architect's workspace-kept notice (record.WorkspaceKeptNotice,
// in keptRecord's shape) for a pod a round kept (recordPodKept): the read of its workspace before
// the round's replacement found work that no branch or tag on origin holds (failed nil), or could
// not be made (failed). It names the pod, what the read found or why it failed, the state of each
// claim of the issue and what the round was opened for. That the project's controller can still
// ask for a round over the kept pod (requestPodUpdate), which keeps the pod again where its read
// still finds work or fails (podKeptForWork), and how the work is pushed are the architect's
// prompt's.
func roundKeptNotice(issue, pod, reasons string, claims store.ClaimStates, work runtime.WorkspaceWork, failed error, again bool) texts.WorkspaceKeptRecord {
	return keptRecord(issue, keepOf(again), pod, reasons, claims, work, failed)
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
// replacement of an issue pod (runtime.TakenPod): the role whose launch made it and why (the
// launch could not start the role in the pod where the launch says no more), the pod and its disk,
// or, for an act that takes the volume (runtime.TakesVolume), the issue's Sandbox, named by its
// uid, and the kept volume it owned, with whether the live pod of that Sandbox went with them
// (runtime.TakenPod.WithPod) and the last pod known to have used the volume where there is one,
// and what the read of its workspace through the pod's launcher found before the replacement, or
// why no read could be made. Repo is the replaced pod's repository, which the notice directs roles
// to rather than to the origin of a later workspace, absent where the daemon cannot name it.
func launchTakenNotice(taken runtime.TakenPod) texts.WorkspaceTakenRecord {
	role, ok := taken.Claim.Role()
	if !ok {
		role = claim.Role(taken.Claim)
	}
	notice := texts.WorkspaceTakenRecord{NoticeHead: texts.NoticeHead{Kind: texts.WorkspaceTaken, Issue: taken.Issue}, TakenBy: texts.TakenByLaunch,
		Pod: taken.PodUID, Role: role, Why: cmp.Or(taken.Why, "the launch could not start the role in that pod"), WorkFound: workFoundOf(taken.Work, taken.Err)}
	if taken.Act.Takes == runtime.TakesVolume {
		notice.Sandbox, notice.WithPod = taken.Act.Target, taken.WithPod
	}
	if repo, err := ghrepo.Parse("pod repository", taken.Repository); err == nil {
		notice.Repo = repo.String()
	}
	return notice
}
