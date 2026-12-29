package daemon

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func roundKeeps(reasons string, read workspaceRead) bool {
	return !read.clean() && !runtime.Breaks(reasons)
}

func (s *supervision) keepPodForRound(ctx context.Context, issue, round, pod, reasons string, read workspaceRead, group []supervise.Claim) {
	keep, err := s.supervisor.store.PodKeepOf(ctx, s.plan.project, issue)
	if err == nil {
		var told bool
		if told, err = s.recordPodKept(ctx, issue, round, pod, reasons, read, group, keep); err == nil {
			line, why := "supervise: the read of this update round's pod found work that no branch or tag on origin holds, or could not be made; the round ends with no replacement, and the pod and its roles keep working on the old image and settings",
				[]any{"told", told}
			if noReaderOf(read.err) != nil {
				line = "supervise: no path of this update round's pod can read its workspace, and no person's confirmation of the pod holds; the round ends with no replacement, and the pod stays on the old image and settings with no timer to read it again"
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

func (s *supervision) podKeepStands(ctx context.Context, issue, pod string, group []supervise.Claim, since, now time.Time) (pods.IdleDecline, bool, error) {
	declined, err := s.supervisor.store.IdleDeclineOf(ctx, s.plan.project, issue)
	if err != nil {
		return pods.IdleDecline{}, false, err
	}
	return declined, declined.Stands(declineView(issue, pod, group), now) && declined.CheckedSince(since), nil
}

func declineView(issue, pod string, group []supervise.Claim) pods.IdleView {
	view := pods.IdleView{Issue: issue, PodUID: pod, Claims: make([]pods.IdleClaim, 0, len(group))}
	for _, c := range group {
		view.Claims = append(view.Claims, pods.IdleClaim{Role: c.Role, State: c.State, LastStartRow: c.LastStartRow, LastTurnStart: c.LastTurnStart})
	}
	return view
}

type podWaitHeld struct {
	pod, holder string
	at, since   time.Time
	waits       []podWaitKey
}

func (told podWaitHeld) marks(holder podWaitHeld) bool {
	if told.pod != holder.pod || told.holder != holder.holder {
		return false
	}
	if holder.since.IsZero() {
		return told.at.Equal(holder.at)
	}
	return !told.at.Before(holder.since)
}

func (s *supervision) tellWaitHeld(ctx context.Context, issue, pod string, group []supervise.Claim, waiting []record.WaitingStart, plans podPlanRoles, holds reviewHolds, declined pods.IdleDecline) {
	s.tellWaitOnce(ctx, issue, pod, podWaitHeld{pod: declined.PodUID, holder: declined.Reason, at: declined.At}, s.waitingRoles(issue, pod, group, waiting, plans, holds),
		func(waiters []podWaiter) string {
			return podWaitDeclinedRoundWords(issue, pod, waiters, declinedHold(declined))
		},
		"supervise: a decline of this issue's pod holds back the round that a start or a claim that waits on the pod would open; the controller is told")
}

type podWaitKey struct {
	role claim.Role
	slot claim.Agent
}

type podWaiter struct {
	role          claim.Role
	slot          claim.Agent
	lack          runtime.PodLack
	reviewCommits bool
	held          bool
	unasked       bool
}

func (w podWaiter) key() podWaitKey { return podWaitKey{role: w.role, slot: w.slot} }

func (s *supervision) waitingRoles(issue, pod string, group []supervise.Claim, waiting []record.WaitingStart, plans podPlanRoles, holds reviewHolds) []podWaiter {
	var waiters []podWaiter
	named := func(key podWaitKey) bool {
		return slices.ContainsFunc(waiters, func(w podWaiter) bool { return w.key() == key })
	}
	for _, start := range waiting {
		if named(podWaitKey{role: start.Role, slot: start.Slot}) {
			continue
		}
		if lack := startPodLack(s.runtime, issue, pod, start.Slot, start.Role, plans); lack.Any() {
			waiters = append(waiters, podWaiter{role: start.Role, slot: start.Slot, lack: lack})
		}
	}
	for _, a := range awaitingPodClaims(s.runtime, issue, pod, group) {
		if !named(podWaitKey{role: a.claim.Role, slot: a.slot}) {
			waiters = append(waiters, podWaiter{role: a.claim.Role, slot: a.slot, lack: a.lack, unasked: runtime.OtherSlot(a.slot, a.claim.Role)})
		}
	}
	for _, c := range group {
		slot := c.Slot()
		if named(podWaitKey{role: c.Role, slot: slot}) || podOf(podLocator(c)) != pod {
			continue
		}
		if _, held := holds[c.Token]; c.Locator != nil && !held {
			continue
		}
		_, reviewCommits := reviewCommitsLack(s.runtime, issue, pod, c.Role, plans)
		if !reviewCommits {
			_, reviewCommits = sha256ReviewHeadLack(s.runtime, issue, pod, c)
		}
		if reviewCommits {
			waiters = append(waiters, podWaiter{role: c.Role, slot: slot, reviewCommits: true, held: c.Locator != nil})
		}
	}
	return waiters
}

type awaitingPodClaim struct {
	claim supervise.Claim
	slot  claim.Agent
	lack  runtime.PodLack
}

func awaitingPodClaims(rt runtime.Runtime, issue, pod string, group []supervise.Claim) []awaitingPodClaim {
	var claims []awaitingPodClaim
	for _, c := range group {
		if c.Locator != nil || podOf(c.AwaitsPod) != pod {
			continue
		}
		slot := c.Slot()
		if lack := startPodLack(rt, issue, pod, slot, c.Role, podPlanRoles{}); lack.Any() {
			claims = append(claims, awaitingPodClaim{claim: c, slot: slot, lack: lack})
		}
	}
	return claims
}

func (s *supervision) tellWaitOnce(ctx context.Context, issue, pod string, holder podWaitHeld, waiting []podWaiter, words func([]podWaiter) string, line string) {
	if s.plan.enqueue == nil {
		return
	}
	told := s.podWaitHeldTold[issue]
	if !told.marks(holder) {
		told = holder
	}
	var pending []podWaiter
	var keys []podWaitKey
	for _, w := range waiting {
		if key := w.key(); !slices.Contains(told.waits, key) {
			pending = append(pending, w)
			keys = append(keys, key)
		}
	}
	if len(pending) == 0 {
		return
	}
	roles := waiterRoles(pending)
	notice := record.ControllerNotice{Kind: record.PodWaitHeldNotice, Role: roles[0], Reason: words(pending)}
	wrote, err := s.plan.enqueue(ctx, issue, notice)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: tell the controller of a role whose pod's round is held back; telling again at the next sweep",
				"issue", issue, "pod", pod, "roles", roles, "holder", holder.holder, "error", err)
		}
		return
	}
	if !wrote {
		return
	}
	s.log.Info(line, "issue", issue, "pod", pod, "roles", roles, "holder", holder.holder)
	told.waits = append(slices.Clone(told.waits), keys...)
	if !holder.since.IsZero() {
		told.at = holder.at
	}
	if s.podWaitHeldTold == nil {
		s.podWaitHeldTold = map[string]podWaitHeld{}
	}
	s.podWaitHeldTold[issue] = told
}

func waiterRoles(waiters []podWaiter) []claim.Role {
	var roles []claim.Role
	for _, w := range waiters {
		if !slices.Contains(roles, w.role) {
			roles = append(roles, w.role)
		}
	}
	return roles
}

func (s *supervision) tellLimitHeldWait(ctx context.Context, issue, pod string, group []supervise.Claim, waiting []record.WaitingStart, plans podPlanRoles, holds reviewHolds, limit podUpdateLimit, number int, now time.Time) {
	holder := podWaitHeld{pod: pod, holder: "the project's update round limits", at: now,
		since: waitBegan(s.runtime, issue, pod, group, waiting, plans, holds)}
	s.tellWaitOnce(ctx, issue, pod, holder, s.waitingRoles(issue, pod, group, waiting, plans, holds),
		func(waiters []podWaiter) string {
			return podWaitLimitHeldWords(issue, pod, waiters, limit, number)
		},
		"supervise: a limit of the project holds back the round that a start or a claim that waits on this issue's pod would open; the controller is told")
}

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
			roundNoReaderFacts(round, reasons, group)...)
		if err != nil {
			return false, err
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

func roundNoReaderFacts(round, reasons string, group []supervise.Claim) []string {
	stays := "The pod and its disk stay, and the roles keep working in the pod on its old image and settings."
	facts := []string{keptEnded(stays, reasons)}
	if waiting := roundPodWaiters(group, round); len(waiting) > 0 {
		facts = append(facts, fmt.Sprintf("The launch of %s waits for this pod's update round, and it cannot start until a round replaces the pod.",
			strings.Join(namesOf(waiting), ", ")))
	}
	return facts
}

func roundPodWaiters(group []supervise.Claim, round string) []supervise.Claim {
	var waiting []supervise.Claim
	for _, c := range group {
		if awaitsRoundPod(c, round) {
			waiting = append(waiting, c)
		}
	}
	return waiting
}

func keptMoment(readAt time.Time, group []supervise.Claim) time.Time {
	at := readAt
	for _, c := range group {
		if c.State == supervise.StateWorking && !c.LastTurnStart.IsZero() && !c.LastTurnStart.After(at) {
			at = c.LastTurnStart.Add(-time.Microsecond)
		}
	}
	return at
}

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

func turnsSince(group []supervise.Claim, at time.Time) []string {
	var turned []string
	for _, c := range group {
		if c.LastTurnStart.After(at) {
			turned = append(turned, string(c.Role))
		}
	}
	return turned
}

func podKeptMessage(issue, pod, reasons string, work runtime.WorkspaceWork) string {
	opening := fmt.Sprintf("The daemon did not replace this issue's pod (pod %s) for an update round. "+
		"The read of the workspace before the replacement found work that no branch or tag on origin holds.", pod)
	found := append([]string{opening}, workFound(work)...)
	found = append(found, keptEnded("The pod and its disk stay, and you keep working in this pod on its old image and settings.", reasons),
		fmt.Sprintf("The daemon does not push for you. Push the work that you keep to legion/%s, and abandon the work that you do not keep. "+
			"If a role starts or runs a turn, the daemon reads the workspace again before it releases a pod that no claim can use. "+
			"You are told this once.", issue))
	return strings.Join(found, " ")
}

func roundKeptMessage(issue, pod, reasons string, claims store.ClaimStates, work runtime.WorkspaceWork, failed error) string {
	opening := fmt.Sprintf("The daemon did not replace the pod of %s (pod %s) for an update round. The round read the workspace before the replacement.", issue, pod)
	return keptNotice(issue, claims, work, failed, opening, "The read failed",
		keptEnded("The pod and its disk stay, and the roles keep working in the pod on its old image and settings.", reasons),
		"The daemon does not push this work and does not save it. "+
			"The daemon opens an update round of its own over the pod when the issue's repository is corrected. "+
			"It also opens one for a role that waits for a new pod: a role that the pod does not have, or one whose start or review task the pod cannot take. "+
			"If such a role waited before this read, the daemon opens that round again only after a role of the issue starts or runs a turn, "+
			"one hour after the read if the read failed, or when the pod moves. "+
			"If the pod also differs from the settings in a way that breaks it, that round opens at once. "+
			"If no role waited before this read, a role that starts to wait after it opens that round at once. "+
			"The project's controller can also ask for a round. "+
			"The round that the controller asks for keeps the pod again while its read finds work that origin does not hold, or while the read fails. "+
			"So does the round for a waiting role, but not if the pod also differs from the settings in a way that breaks it, such as another ServiceAccount. "+
			"That round, and the round for a corrected repository, ask the roles to push and then replace the pod, whatever the read finds. "+
			"Work that origin does not hold is then lost with the pod's disk, unless the disk is a kept volume. "+
			"If a role of the issue starts or runs a turn, the daemon reads the workspace again before it releases a pod that no claim can use.",
		fmt.Sprintf("To keep the work, have a role of %s push it to legion/%s. If no role of %s runs in this pod, ask the project's controller with the `legion` tool's `escalate` to start one in this pod. "+
			"You are told this once for this pod.", issue, issue, issue))
}

func keptEnded(stays, reasons string) string {
	return "The round ended with no replacement. " + stays + " " + roundOpenedFor(reasons)
}

func workspaceTakenMessage(issue, round, pod, reasons string, named []supervise.Claim, told recordedRead, recovery *runtime.IssueVolumeRecovery, moved repositoryMove) string {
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
	pushed := pushedWorkMessage(moved)
	switch {
	case recovery == nil:
		gone = "The pod is gone."
		lost = "The daemon cannot determine whether its disk survived because neither the replacement record nor the claims give the opening time for the round."
	case recovery.Kept || recovery.BlockedBy != "":
		gone = "The pod is gone. Its disk is a kept volume, and the volume is still there."
		if recovery.BlockedBy != "" {
			lost = keptDiskLocation(issue, unpushed, moved) + " " + blockedVolumeRestart(recovery.BlockedBy)
			if !moved.from.IsZero() {
				pushed = pushedWorkLocation(moved)
			}
		} else {
			lost = keptDiskMessage(issue, unpushed, moved)
		}
	}
	parts := []string{fmt.Sprintf("The daemon replaced the pod of %s (pod %s) for the update round %s. %s %s %s", issue, pod, round, roundOpenedFor(reasons), why, gone)}
	if len(named) > 0 {
		parts = append(parts, "These roles had not answered the round, and no process of these roles ran in the pod: "+roleStates(named)+".")
	}
	parts = append(parts, readFound(told.work, told.err, podOrigin(moved)))
	if told.confirmed != nil {
		parts = append(parts, confirmedWords(*told.confirmed))
	}
	parts = append(parts, lost, pushed+" You are told this once for this replacement.")
	return strings.Join(parts, " ")
}

func confirmedWords(confirmed heldConfirmation) string {
	words := fmt.Sprintf("The replacement went on because a person confirmed that the workspace can go, not because a read showed it clean. "+
		"The person, in quotes, is %s. The daemon recorded the confirmation (number %d) at %s.",
		strconv.Quote(confirmed.ConfirmedBy), confirmed.ID, confirmed.ConfirmedAt.UTC().Format(time.RFC3339))
	if confirmed.Source != "" {
		words += " The reference to the word of that person, in quotes, is " + strconv.Quote(confirmed.Source) + "."
	}
	return words
}

func launchTakenMessage(taken runtime.TakenPod) string {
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

func readFound(work runtime.WorkspaceWork, failed error, origin string) string {
	held := "that no branch or tag " + origin + " holds"
	if failed != nil {
		return fmt.Sprintf("No read of the workspace could be made before the replacement. The error of the read, in quotes, is: %s. The daemon does not know if the workspace held work %s.",
			readError(failed), held)
	}
	found := append([]string{"Before the replacement, the daemon read the issue workspace. The read found work " + held + "."},
		workSentences(work, "held", held)...)
	return strings.Join(found, " ")
}
