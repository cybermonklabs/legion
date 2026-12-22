package daemon

// podkeep.go is R7 of #5285: an update round replaces a pod only over a clean read
// of its workspace, and a replacement that still takes a disk says what it took. The read itself
// is readPodWorkspace (podupdate.go), made before every replacement a round makes; this file is
// what the read decides, the record of a pod a round kept, the read that may end that record, and
// the architect's notice of what a replacement took.

import (
	"cmp"
	"context"
	"crypto/sha256"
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
// of a round the walk opened only for a start or a claim of a role or a slot the pod was built
// without (runtime.DriftRoles, a kind that drains and that a start waits on): every role the pod
// was built with keeps working in it, and only the start or the claim that waits cannot start
// until the pod is replaced.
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

// A failed record write leaves the round open for another sweep. An idle release uses the same
// decline, so it cannot remove the pod while the protected read still holds.
func (s *supervision) keepPodForRound(ctx context.Context, issue, round, pod, reasons string, read workspaceRead, group []supervise.Claim, holds podHolds) {
	keep, err := s.supervisor.store.PodKeepOf(ctx, s.plan.project, issue)
	if err == nil {
		var told bool
		if told, err = s.recordPodKept(ctx, issue, round, pod, reasons, read, group, keep, holds); err == nil {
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

// podKeepStands is whether the issue's decline row still holds pod at now against a wait that
// began at since, and that row: the record of an earlier round's keep of it (recordPodKept), of
// the idle release's own decline of it, or of the close of a left pod, which all write the one row
// of the issue. It reads the row (store.Store.IdleDeclineOf) by the one rule that ends a decline
// (pods.IdleDecline.Stands): a start of a claim of the issue after the last read, a turn that a
// live claim of it started after that read, another pod than the one read, or, for a read that
// failed, pods.DeclineUnreadRetry since it. And it holds the round back only where its last read
// began at since or after it, the moment the oldest start or claim that waits on the pod began to
// wait (waitBegan): a read made before every such wait began was made for nothing that waits now,
// and no round has asked the roles to push for them, so the walk opens the round, whose own read
// keeps the pod again or replaces it (pods.IdleDecline.CheckedSince). group is the issue's claims as the
// sweep read them (podUpdateGroups, which leaves the retired out: they run nothing that could
// change the workspace). The walk asks it only where nothing but a start or a claim that waits on
// the pod would open a round over it (reconcileIssuePodUpdate); no row is no keep.
func (s *supervision) podKeepStands(ctx context.Context, issue, pod string, group []supervise.Claim, since, now time.Time) (pods.IdleDecline, bool, error) {
	declined, err := s.supervisor.store.IdleDeclineOf(ctx, s.plan.project, issue)
	if err != nil {
		return pods.IdleDecline{}, false, err
	}
	return declined, declined.Stands(declineView(issue, pod, group), now) && declined.CheckedSince(since), nil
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

// The mark belongs to the pod and the holder's episode, not to individual sweeps. A limit
// has no opening time, so its mark uses the oldest waiting start to identify the episode.
type podWaitHeld struct {
	pod, holder string
	at, since   time.Time
	waits       []podWaitKey
}

// marks is whether told, the mark of the walk's last telling of the issue, is a mark of holder,
// the holder the walk reads now: the same pod and the same holder, begun at the same moment. A
// holder with no moment of its own (since is set) is dated by its telling, so its mark stands by
// the rule a decline holds a wait's round back by (pods.IdleDecline.CheckedSince, podKeepStands):
// where the oldest wait on the pod began at or before the mark. A later wait held back by the same
// holder on the same pod, one that began after every wait the mark was told of had ended, finds
// the mark older than its own beginning, and is told again.
func (told podWaitHeld) marks(holder podWaitHeld) bool {
	if told.pod != holder.pod || told.holder != holder.holder {
		return false
	}
	if holder.since.IsZero() {
		return told.at.Equal(holder.at)
	}
	return !told.at.Before(holder.since)
}

// When a claim records the pod, the sweep, not the start fence, records its blocked waits.
func (s *supervision) tellWaitHeld(ctx context.Context, issue, pod string, group []supervise.Claim, waiting []record.WaitingStart, plans podPlanRoles, holds reviewHolds, declined pods.IdleDecline) {
	s.tellWaitOnce(ctx, issue, pod, podWaitHeld{pod: declined.PodUID, holder: declined.Reason, at: declined.At}, s.waitingRoles(issue, pod, group, waiting, plans, holds),
		"supervise: operator evidence recorded for waits behind a workspace decline",
		func(waiter podWaiter, now time.Time) podFault {
			return declinedRoundFault(issue, pod, waiter, declined, now)
		})
}

// podWaitKey is one wait on an issue's pod as the walk marks it told (podWaitHeld): the role of
// the step that waits and the slot its claim runs in. Two agents of one role (`implementer-2`,
// `implementer-3`) are two waits; a start and a claim of one role in its own slot are one.
type podWaitKey struct {
	role  claim.Role
	slot  claim.Agent
	since time.Time
}

// podWaiter is one wait on an issue's pod for its update round (waitingRoles): the role of its
// step, the slot its claim runs in, and what the pod lacks of them (startPodLack), which the
// notice of the wait names (podMadeList). reviewCommits is whether
// the pod lacks the recorded review commits of its role, a review role (reviewCommitsLack), a wait
// the walk names of a claim alone. held is whether that claim's process runs in the pod and what
// waits is a task or a message held for it (reviewRolePods.held), not its start (podWaitLead).
// unasked is whether the
// wait runs in a slot of another name than its role (runtime.OtherSlot) and was judged by the zero
// podPlanRoles, which asks the plan nothing and reads that role as no role of the plan
// (podPlanRoles.judged): a claim (awaitingPodClaims) or a start the idle release names
// (unownedPodWaiters). Such a role can be one the issue's plan defines rather than the deployment,
// so the notice does not say the deployment defined it.
type podWaiter struct {
	role          claim.Role
	slot          claim.Agent
	lack          runtime.PodLack
	reviewCommits bool
	held          bool
	unasked       bool
	since         time.Time
}

// key is how the walk marks w told (podWaitHeld).
func (w podWaiter) key() podWaitKey { return podWaitKey{role: w.role, slot: w.slot} }

// waitingRoles is each wait on pod, issue's pod, for its update round because the pod lacks its
// claim's slot or its role (startPodLack): each start of waiting, as plans judges it, then each
// claim of group whose launch waits on the pod for that cause (awaitingPodClaims), each role and
// slot once (podWaitKey), with what the pod lacks of
// it. It reads through the rule waitBegan reads through waitReasons (startPodLack), with the
// reading of the plan the caller hands both (podDrift.plans). A claim is named with the slot and
// the lack awaitingPodClaims read of it, and the pod is not read of it again: a pod replaced
// between two reads would leave a claim the first took with no lack to name. A claim in a slot of
// another name than its role is named as judged without asking the plan of its role
// (podWaiter.unasked), as awaitingPodClaims judges it by the zero reading. Then each claim on the
// pod not named yet whose role is a review role the pod lacks the recorded review commits of, by
// plans (reviewCommitsLack), where something of it waits, as waitBegan dates it: its launch waits
// on the pod, or its process runs there and a delivery to it is held on the pod (holds,
// reviewRolePods.held, podWaiter.held). A launch that waits
// on the pod for another cause, a pod with no exchange identity, is no wait here: every notice the
// walk words from these waits says what the pod was made without or before (podMadeList).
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
			waiters = append(waiters, podWaiter{role: start.Role, slot: start.Slot, lack: lack, since: start.Since})
		}
	}
	for _, a := range awaitingPodClaims(s.runtime, issue, pod, group) {
		if !named(podWaitKey{role: a.claim.Role, slot: a.slot}) {
			waiters = append(waiters, podWaiter{role: a.claim.Role, slot: a.slot, lack: a.lack,
				unasked: runtime.OtherSlot(a.slot, a.claim.Role), since: a.claim.AwaitsPodSince})
		}
	}
	for _, c := range group {
		slot := c.Slot()
		if named(podWaitKey{role: c.Role, slot: slot}) || podOf(podLocator(c)) != pod {
			continue
		}
		since, held := holds[c.Token]
		if c.Locator != nil && !held {
			continue
		}
		if !held {
			since = c.AwaitsPodSince
		}
		if _, waits := reviewCommitsLack(s.runtime, issue, pod, c.Role, plans); waits {
			waiters = append(waiters, podWaiter{role: c.Role, slot: slot, reviewCommits: true, held: c.Locator != nil, since: since})
		}
	}
	return waiters
}

// awaitingPodClaim is a claim awaitingPodClaims takes, with the slot its process runs in
// (supervise.Claim.Slot) and what the pod lacks of it (startPodLack), as the one read that took it answered.
type awaitingPodClaim struct {
	claim supervise.Claim
	slot  claim.Agent
	lack  runtime.PodLack
}

// awaitingPodClaims is each claim of group that records no process and whose launch waits on pod
// (supervise.Claim.AwaitsPod) because the pod was built without its role or the slot its token
// names (startPodLack, supervise.Claim.Slot), in the group's order, with that slot and that lack,
// each read once of the claim (awaitingPodClaim).
// A claim is judged by the role of its step (the zero podPlanRoles): the walk's reading of the
// plan judges a role by its slot for the waiting starts alone (podPlanRoles.judged). waitingRoles
// names each claim with the lack that took it. waitBegan reads the same rule of a claim itself.
// A claim that waits only for its review role's recorded review commits is no claim of this
// selector: waitingRoles names it apart, and waitBegan dates it.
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

// Mark a blocked wait only after its fault commits. A pause or project limit has no fault.
func (s *supervision) tellWaitOnce(ctx context.Context, issue, pod string, holder podWaitHeld, waiting []podWaiter, line string,
	fault func(podWaiter, time.Time) podFault) {
	told := s.podWaitHeldTold[issue]
	if !told.marks(holder) {
		told = holder
	}
	var pending []podWaiter
	var keys []podWaitKey
	for _, w := range waiting {
		key := w.key()
		if fault != nil {
			key.since = w.since.UTC().Truncate(time.Microsecond)
		}
		if !slices.Contains(told.waits, key) {
			pending = append(pending, w)
			keys = append(keys, key)
		}
	}
	if len(pending) == 0 {
		return
	}
	roles := waiterRoles(pending)
	if fault != nil {
		if s.plan.recordPodFaults == nil {
			return
		}
		now := s.plan.clock.Now().UTC()
		faults := make([]podFault, len(pending))
		for i, waiter := range pending {
			faults[i] = fault(waiter, now)
		}
		recorded, err := s.plan.recordPodFaults(ctx, issue, faults)
		if err != nil && ctx.Err() == nil {
			s.log.Error("supervise: record waits behind a workspace decline; the next sweep retries",
				"issue", issue, "pod", pod, "roles", roles, "holder", holder.holder, "error", err)
		}
		if err != nil || !recorded {
			return
		}
	}
	s.log.Info(line, "issue", issue, "pod", pod, "roles", roles, "holder", holder.holder)
	for _, key := range keys {
		at := slices.IndexFunc(told.waits, func(previous podWaitKey) bool {
			return previous.role == key.role && previous.slot == key.slot
		})
		if at >= 0 {
			told.waits[at] = key
		} else {
			told.waits = append(told.waits, key)
		}
	}
	if !holder.since.IsZero() {
		told.at = holder.at
	}
	if s.podWaitHeldTold == nil {
		s.podWaitHeldTold = map[string]podWaitHeld{}
	}
	s.podWaitHeldTold[issue] = told
}

// waiterRoles is the role of each of waiters, each once, in their order: the roles a pod-wait-held
// notice names (tellWaitOnce).
func waiterRoles(waiters []podWaiter) []claim.Role {
	var roles []claim.Role
	for _, w := range waiters {
		if !slices.Contains(roles, w.role) {
			roles = append(roles, w.role)
		}
	}
	return roles
}

// An ended pause can still hold a pod until one of its roles is ready. An open pause already
// holds every pod, so it needs no per-pod wait mark.
func (s *supervision) tellPauseHeldWait(ctx context.Context, issue, pod string, group []supervise.Claim, waiting []record.WaitingStart, plans podPlanRoles, reviewHolds reviewHolds, holds podHolds) {
	waiters := s.waitingRoles(issue, pod, group, waiting, plans, reviewHolds)
	standing := slices.IndexFunc(holds, func(h store.PausePodHold) bool { return h.EndedAt.IsZero() })
	if len(waiters) == 0 || standing < 0 {
		return
	}
	if _, open, err := s.supervisor.store.OpenPause(ctx, s.cfg.Project); err != nil || open {
		if err != nil && ctx.Err() == nil {
			s.log.Error("supervise: read whether this project's pause is open",
				"issue", issue, "error", err)
		}
		return
	}
	hold := holds[standing]
	s.recordPodUpdateWait(issue, pod, supervise.PodRound(pod),
		fmt.Sprintf("Pause hold %d still keeps the pod after the pause ended. %s", hold.ID, podWaitLead(issue, pod, waiters)))
	s.tellWaitOnce(ctx, issue, pod, podWaitHeld{pod: pod, holder: fmt.Sprintf("pause hold %d", hold.ID), at: hold.HeldAt}, waiters,
		"supervise: an ended pause holds the pod of a waiting role", nil)
}

// A podless claim has no locator. Its Sandbox can still report the pod the pause holds.
func (s *supervision) tellPodlessPauseHeldWait(ctx context.Context, issue string, group []supervise.Claim, waiting []record.WaitingStart, holds podHolds) {
	reader, ok := s.runtime.(runtime.IssuePodReader)
	if !ok {
		return
	}
	if pod, read := reader.IssuePod(issue); read && pod != "" {
		s.tellPauseHeldWait(ctx, issue, pod, group, waiting, s.readPodPlanRoles(ctx, issue, waiting, nil), nil, holds)
	}
}

func (s *supervision) tellLimitHeldWait(ctx context.Context, issue, pod string, group []supervise.Claim, waiting []record.WaitingStart, plans podPlanRoles, holds reviewHolds, limit podUpdateLimit, number int, now time.Time) {
	waiters := s.waitingRoles(issue, pod, group, waiting, plans, holds)
	if len(waiters) == 0 {
		return
	}
	s.recordPodUpdateWait(issue, pod, supervise.PodRound(pod),
		fmt.Sprintf("The project's %s (%d) holds back this round. %s", limit, number, podWaitLead(issue, pod, waiters)))
	holder := podWaitHeld{pod: pod, holder: "the project's update round limits", at: now,
		since: waitBegan(s.runtime, issue, pod, group, waiting, plans, holds)}
	s.tellWaitOnce(ctx, issue, pod, holder, waiters,
		"supervise: a project limit holds back the round of a waiting role", nil)
}

// A concurrent turn can write after the read. Date the decline before that turn so the idle
// release knows it owes another read once the turn ends.
//
// An unused post-pause disk stays quiet. A launch blocked on its round needs a durable fault
// before that keep holds off another automatic round. Never send a worker a push request based
// on an unreadable disk.
func (s *supervision) recordPodKept(ctx context.Context, issue, round, pod, reasons string, read workspaceRead, group []supervise.Claim, keep pods.StepStanding, holds podHolds) (bool, error) {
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
		facts := roundNoReaderFacts(round, reasons, read, group)
		facts = append(facts, fmt.Sprintf("The update round was %s.", round))
		if read.allHeads {
			facts = append(facts, pauseDiskEvidence(holds)...)
		}
		decline, err := noReaderDecline(issue, cmp.Or(read.role, claim.RoleArchitect), store.PodReleaseUpdateRound, at, noReader, kept, facts...)
		if err != nil {
			return false, err
		}
		return s.supervisor.store.DeclinePodReplacement(ctx, s.plan.project, issue, decline)
	}
	if read.allHeads {
		decline := silentKeptDecline(pod, at, read.work, read.err)
		if waiting := roundPodWaiters(group, round); len(waiting) > 0 {
			facts, operatorSteps := waitingLaunchKept(issue, pod, waiting, read.work, read.err)
			evidence := record.ControllerNotice{Kind: record.UpdateStalledNotice,
				Reason: strings.Join(append(pauseDiskEvidence(holds), facts, operatorSteps), " "),
				Update: &record.UpdateStalled{Round: round, Pod: pod, Reasons: reasons, Waiting: waitingOf(round, waiting)}}
			// A repeat refreshes the receipt but does not open another fault. The claim tokens
			// distinguish numbered slots of a single role.
			var identity strings.Builder
			identity.WriteString(evidence.Reason)
			identity.WriteByte(0)
			identity.WriteString(reasons)
			for _, c := range waiting {
				identity.WriteByte(0)
				identity.WriteString(string(c.Token))
			}
			fingerprint := sha256.Sum256([]byte(identity.String()))
			decline.Operator = recordPodFaultOnDecline(record.OperatorFault{
				Kind: "update-kept-after-pause", Issue: issue,
				Dedupe:   fmt.Sprintf("update-kept-after-pause/%s/%s/%s/%x", issue, round, decline.Reason, fingerprint),
				Evidence: evidence, OpenedAt: read.at,
			})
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
	decline, err := keptNoticeDecline(issue, pod, at, read.work, read.err, roundKeptMessage(issue, pod, round, reasons, claims, read.work, read.err))
	if err != nil {
		return false, err
	}
	return s.supervisor.store.DeclinePodReplacement(ctx, s.plan.project, issue, decline)
}

func waitingLaunchKept(issue, pod string, waiting []supervise.Claim, work runtime.WorkspaceWork, failed error) (facts, operatorSteps string) {
	var found string
	if failed != nil {
		found = fmt.Sprintf("The read could not be made. The error of the read, in quotes, is: %s. The daemon can open another round after %.0f minutes to read the disk again.",
			readError(failed), pods.DeclineUnreadRetry.Minutes())
		operatorSteps = "Preserve the disk. Restore the workspace reader before you request another round. " + noReaderCarryWork
	} else {
		found = "The read found work that no branch or tag on origin holds. " +
			strings.Join(workSentences(work, "held", "that no branch or tag on origin holds"), " ")
		operatorSteps = "Preserve the disk. Recover and push the unpushed work before you request another round. " + noReaderCarryWork
	}
	return fmt.Sprintf("A project's pause held pod %s of %s. The launch of %s waits for this pod's update round. The round tried to read every head of the pod's disk. %s The round kept the pod and its disk, and ended. The daemon pushes and saves nothing.",
		pod, issue, strings.Join(namesOf(waiting), ", "), found), operatorSteps
}

func pauseDiskEvidence(holds podHolds) []string {
	var evidence []string
	for _, hold := range holds {
		if !hold.UnusedSince.IsZero() {
			evidence = append(evidence, fmt.Sprintf("Pause %d held the pod under hold %d, unused since %s.",
				hold.Pause, hold.ID, hold.UnusedSince.UTC().Format(time.RFC3339Nano)))
		}
	}
	return evidence
}

// Include the pause and waiting launches because no later read is scheduled for an unreadable disk.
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
// the daemon opens a round of its own over the pod for a drift that breaks it, and, for a role that
// must start and that the pod lacks and that waited before this read, again only after a role of the
// issue starts or runs a turn, an hour after a read that failed, or once the pod moves, while a role
// that begins to wait after it with none waiting before opens the round at once (podKeepStands),
// that the project's controller can still ask for a round over the kept pod (requestPodUpdate),
// that each such round keeps the pod while its read finds work or fails, said once, what the
// idle release reads before it releases the pod, and how the work is pushed. The architect reads it
// in its session and people read it in its history, so it follows ASD-STE100. The read's error is
// the far side's text as the daemon keeps it (readError).
func roundKeptMessage(issue, pod, round, reasons string, claims store.ClaimStates, work runtime.WorkspaceWork, failed error) string {
	opening := fmt.Sprintf("The daemon did not replace the pod of %s (pod %s) for an update round. The round read the workspace before the replacement. The update round was %s.", issue, pod, round)
	return keptNotice(issue, claims, work, failed, opening, "The read failed",
		keptEnded("The pod and its disk stay, and the roles keep working in the pod on its old image and settings.", reasons),
		"The daemon does not push this work and does not save it. "+
			"The daemon opens an update round of its own over the pod for a change that stops each role from working in it. "+
			"It also opens one for a role that must start in the pod but that the pod does not have. "+
			"If such a role waited before this read, the daemon opens that round again only after a role of the issue starts or runs a turn, "+
			"one hour after the read if the read failed, or when the pod moves. "+
			"If no role waited before this read, a role that starts to wait after it opens that round at once. "+
			"The project's controller can also ask for a round. "+
			"Each round, the daemon's or the controller's, keeps the pod again while its read finds work that origin does not hold, or while the read fails. "+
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
// the roles of named with their states, what the read found, and whether the work is gone or on a
// kept volume (kept, read once the replacement is made; a kept volume the replacement found failed
// and marked for a reset is not kept). A round over a drift its roles can keep working under
// replaces the pod only over its own clean read (roundKeeps), whatever the disk, so where such a
// round's notice tells of work or of a failed read, that read is another act's on the same pod,
// which the round's finish took with its own (tellingRecord), and the notice says so.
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
		parts = append(parts, "These roles had not answered the round, and no process of these roles ran in the pod: "+roleStates(named)+".")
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
