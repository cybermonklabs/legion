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
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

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
// can go. The walk also opens a round for a start or a claim that waits on the pod
// (waitingStartDrift, rolesDrift), which the keep holds back while it stands, where a wait on the
// pod began before the read (podKeepStands, waitBegan): once a claim of the issue starts or runs a
// turn after the read, the pod moves, or, where the read failed, an hour after it
// (pods.DeclineUnreadRetry), the walk opens that round again, and its read replaces the pod or
// keeps it again; a wait that begins only after the read, with no wait on the pod before it, opens
// the round at once. While the keep holds the round back, the controller is told of each start and
// each claim that waits (tellWaitHeld). The idle release reads the same row as its own decline. A
// failed record write leaves the round open for another sweep. group holds its claims.
// A read that found no path of the pod that can read it is kept with the record of that read and
// its two notices (recordPodKept), and its line says so.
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

// podWaitHeld is what the walk last told the controller of an issue whose pod's round, which the
// starts or claims waiting on the pod would open, something holds back (tellWaitOnce): what holds
// it, by the pod, a word for the holder (a decline's reason, the pause's hold, or the project's
// round limits) and the moment that holder began (the decline's read, the hold's start) or, for
// the limits, which have no moment of their own, the moment of the telling (tellLimitHeldWait),
// and the waits it named, each by its role, slot and task branch (podWaitKey). since is set for the
// limits alone: the moment the oldest wait they hold back began (waitBegan), a wait of a slot, a
// role or a task branch the pod lacks (startPodLack), each of which a notice names (waitingRoles).
// It decides whether their mark stands (marks). Only the walk reads and writes it, under its turn
// (podUpdateWalkTurn).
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

// tellWaitHeld tells the controller, once for each decline, of each role that waits on pod while
// declined holds back the round that would end the wait (podKeepStands): each start of waiting,
// judged by plans, the sweep's one reading of the issue's plan (podDrift.plans), and each claim of
// group that waits on the pod (waitingRoles). It is one pod-wait-held notice that names the waits
// not told of this decline yet, by their roles and by what the pod was made without
// (podMadeList), the pod, what the decline found and what ends the wait
// (podWaitDeclinedRoundWords). A claim records the pod, so the walk owns it (walkOwnsPod) and
// the fence of a start tells nothing of the wait (the outbox's podlessWaitNotice): the notice
// says what the walk decided. The mark of this telling is the supervision's
// (podWaitHeldTold), so a restart tells again; a claim's wait also begins again at a restart
// (supervise.Claim.AwaitsPodSince), while a start's wait keeps its row's date
// (record.Store.StartsWaitingForPodSince).
func (s *supervision) tellWaitHeld(ctx context.Context, issue, pod string, group []supervise.Claim, waiting []record.WaitingStart, plans podPlanRoles, declined pods.IdleDecline) {
	notice := texts.PodWaitHeldRecord{Holds: texts.PodHeldUnpushedWork, RoundOpens: new(true)}
	switch declinedHold(declined) {
	case workflow.IdleHoldUnownedWorkspaceUnread:
		notice.Holds, notice.RetryAfter = texts.PodHeldWorkspaceUnread, pods.DeclineUnreadRetry.String()
	case workflow.IdleHoldUnownedWorkspaceNoReader:
		notice.Holds, notice.RoundOpens = texts.PodHeldWorkspaceNoReader, new(false)
	}
	s.tellWaitOnce(ctx, issue, pod, podWaitHeld{pod: declined.PodUID, holder: declined.Reason, at: declined.At},
		s.waitingRoles(issue, pod, group, waiting, plans), notice,
		"supervise: a decline of this issue's pod holds back the round that a start or a claim that waits on the pod would open; the controller is told")
}

func declinedHold(declined pods.IdleDecline) workflow.IdleHold {
	if declined.Reason == pods.DeclineWorkspaceNoReader && !declined.Work {
		return workflow.IdleHoldUnownedWorkspaceNoReader
	}
	if declined.Reason == pods.DeclineWorkspaceUnread {
		return workflow.IdleHoldUnownedWorkspaceUnread
	}
	return workflow.IdleHoldUnownedUnpushedWork
}

// podWaitKey is one wait on an issue's pod as the walk marks it told (podWaitHeld): the role of
// the step that waits, the slot its claim runs in and the task branch a start runs on, "" for the
// issue's own. Two agents of one role (`implementer-2`, `implementer-3`) are two waits, and so are
// two starts of one role on two task branches; a start and a claim of one role in its own slot,
// on the issue's own branch, are one.
type podWaitKey struct {
	role   claim.Role
	slot   claim.Agent
	branch string
}

// podWaiter is one wait on an issue's pod for its update round (waitingRoles): the role of its
// step, the slot its claim runs in, the task branch a start runs on, and what the pod lacks of
// them (startPodLack), which the notice of the wait names (podMadeList). unasked is whether the
// wait runs in a slot of another name than its role (runtime.OtherSlot) and was judged by the zero
// podPlanRoles, which asks the plan nothing and reads that role as no role of the plan
// (podPlanRoles.judged): a claim (awaitingPodClaims) or a start the idle release names
// (unownedPodWaiters). Such a role can be one the issue's plan defines rather than the deployment,
// so the notice does not say the deployment defined it.
type podWaiter struct {
	role    claim.Role
	slot    claim.Agent
	branch  string
	lack    startLack
	unasked bool
}

// key is how the walk marks w told (podWaitHeld).
func (w podWaiter) key() podWaitKey { return podWaitKey{role: w.role, slot: w.slot, branch: w.branch} }

// waitingRoles is each wait on pod, issue's pod, for its update round because the pod lacks its
// claim's slot, its role or the task branch it runs on (startPodLack): each start of waiting, as
// plans judges it, then each claim of group whose launch waits on the pod for that cause
// (awaitingPodClaims), each role, slot and branch once (podWaitKey), with what the pod lacks of
// it. It reads through the rule waitBegan reads through waitReasons (startPodLack), with the
// reading of the plan the caller hands both (podDrift.plans). A claim is named with the slot and
// the lack awaitingPodClaims read of it, and the pod is not read of it again: a pod replaced
// between two reads would leave a claim the first took with no lack to name. A claim in a slot of
// another name than its role is named as judged without asking the plan of its role
// (podWaiter.unasked), as awaitingPodClaims judges it by the zero reading. A launch that waits
// on the pod for another cause, a pod with no exchange identity, is no wait here: every notice the
// walk words from these waits says what the pod was made without or before (podMadeList).
func (s *supervision) waitingRoles(issue, pod string, group []supervise.Claim, waiting []record.WaitingStart, plans podPlanRoles) []podWaiter {
	var waiters []podWaiter
	named := func(key podWaitKey) bool {
		return slices.ContainsFunc(waiters, func(w podWaiter) bool { return w.key() == key })
	}
	for _, start := range waiting {
		if named(podWaitKey{role: start.Role, slot: start.Slot, branch: start.Branch}) {
			continue
		}
		if lack := startPodLack(s.runtime, issue, pod, start.Slot, start.Role, start.Branch, plans); lack.Any() {
			waiters = append(waiters, podWaiter{role: start.Role, slot: start.Slot, branch: start.Branch, lack: lack})
		}
	}
	for _, a := range awaitingPodClaims(s.runtime, issue, pod, group) {
		if !named(podWaitKey{role: a.claim.Role, slot: a.slot}) {
			waiters = append(waiters, podWaiter{role: a.claim.Role, slot: a.slot, lack: a.lack, unasked: runtime.OtherSlot(a.slot, a.claim.Role)})
		}
	}
	return waiters
}

// awaitingPodClaim is a claim awaitingPodClaims takes, with the slot its process runs in
// (claimSlot) and what the pod lacks of it (startPodLack), as the one read that took it answered.
type awaitingPodClaim struct {
	claim supervise.Claim
	slot  claim.Agent
	lack  startLack
}

// awaitingPodClaims is each claim of group that records no process and whose launch waits on pod
// (supervise.Claim.AwaitsPod) because the pod was built without its role or the slot its token
// names (startPodLack, claimSlot, with no branch: a claim's launch waits for no task branch), in
// the group's order, with that slot and that lack, each read once of the claim (awaitingPodClaim).
// A claim is judged by the role of its step (the zero podPlanRoles): the walk reads the plan for
// the waiting starts alone (readPodPlanRoles). waitingRoles and waitBegan both read through it
// (startPodLack). waitingRoles names each claim with the lack that took it.
func awaitingPodClaims(rt runtime.Runtime, issue, pod string, group []supervise.Claim) []awaitingPodClaim {
	var claims []awaitingPodClaim
	for _, c := range group {
		if c.Locator != nil || podOf(c.AwaitsPod) != pod {
			continue
		}
		slot := claimSlot(c)
		if lack := startPodLack(rt, issue, pod, slot, c.Role, "", podPlanRoles{}); lack.Any() {
			claims = append(claims, awaitingPodClaim{claim: c, slot: slot, lack: lack})
		}
	}
	return claims
}

// claimSlot is the slot of its pod that c's process runs in (claim.Token.Slot), and its role's own
// name where the token names no slot, as a start of an issue's role runs in its role's slot.
func claimSlot(c supervise.Claim) claim.Agent {
	if slot, ok := c.Token.Slot(); ok {
		return slot
	}
	return claim.Agent(c.Role)
}

// tellWaitOnce queues one pod-wait-held notice of issue of each wait of waiting, a role, the slot
// its claim runs in and the task branch a start runs on (podWaitKey), that the walk has not told
// the controller of under holder yet (podWaitHeldTold), and marks those waits told once the store
// has written the notice; a mark that is not holder's (marks) begins the mark again. words is the
// notice's text, from the roles of those waits, each once (waiterRoles), and from what the pod was
// made without or before (podMadeList). Where holder is dated by its telling (since is set), adding
// waits dates the mark again at that telling so a wait added after an earlier wait is not told
// again once the earlier wait ends.
// A notice the store does not write — it fails, or the issue is of another project, which the
// workflow's enqueue writes nothing for — marks nothing, and is told again at the next sweep. line
// is the line that says the notice was queued.
func (s *supervision) tellWaitOnce(ctx context.Context, issue, pod string, holder podWaitHeld, waiting []podWaiter, facts texts.PodWaitHeldRecord, line string) {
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
	facts.NoticeHead, facts.Pod = texts.NoticeHead{Kind: texts.PodWaitHeld, Issue: issue}, pod
	facts.WaitingRoles, facts.Waiting = roles, podWaiterFacts(pending)
	notice, err := record.ControllerNoticeOf(facts)
	var wrote bool
	if err == nil {
		wrote, err = s.plan.enqueue(ctx, issue, notice)
	}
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

func podWaiterFacts(waiters []podWaiter) []texts.PodWaiterFacts {
	facts := make([]texts.PodWaiterFacts, len(waiters))
	for i, waiter := range waiters {
		facts[i] = texts.PodWaiterFacts{Role: waiter.role, Slot: waiter.slot, Branch: waiter.branch,
			LacksSlot: waiter.lack.Slot, LacksRole: waiter.lack.Role, LacksBranch: waiter.lack.Branch, PlanRole: waiter.unasked}
	}
	return facts
}

// tellPauseHeldWait tells the controller, once for each hold, of each role that waits on pod while
// a project's pause that has ended still holds it (roundClock.held): each start of waiting, judged
// by plans (readPodPlanRoles), and each claim of group that waits on the pod (waitingRoles). The
// resume ends the hold of a pod only where a role of it is live (store.Store.EndLivePausePodHold,
// the daemon's projectPause.endLiveHolds); a hold it leaves standing holds the pod until a role
// the pod has becomes ready, and a stop that commits after the resume can open one. While such a
// hold holds the pod no round opens, so the controller is told of the roles that wait for one. The
// walk asks only where the hold holds the pod: a standing hold read as unused (podHolds.held), one
// nothing needs any more or only roles the pod was built without (podHolds.lacked), holds nothing,
// and the round and the idle release each read every head of the disk before they take the pod.
// While the pause is open nothing is told: the pause holds every pod of the project, and its
// resume is what ends the holds. A pause that cannot be read tells nothing this sweep.
func (s *supervision) tellPauseHeldWait(ctx context.Context, issue, pod string, group []supervise.Claim, waiting []record.WaitingStart, plans podPlanRoles, holds podHolds) {
	waiters := s.waitingRoles(issue, pod, group, waiting, plans)
	standing := slices.IndexFunc(holds, func(h store.PausePodHold) bool { return h.EndedAt.IsZero() })
	if len(waiters) == 0 || standing < 0 {
		return
	}
	if _, open, err := s.supervisor.store.OpenPause(ctx, s.cfg.Project); err != nil || open {
		if err != nil && ctx.Err() == nil {
			s.log.Error("supervise: read whether this project's pause is open; nothing is told this sweep of a role that waits on a pod a pause holds",
				"issue", issue, "error", err)
		}
		return
	}
	hold := holds[standing]
	s.tellWaitOnce(ctx, issue, pod, podWaitHeld{pod: pod, holder: fmt.Sprintf("pause hold %d", hold.ID), at: hold.HeldAt}, waiters,
		texts.PodWaitHeldRecord{Holds: texts.PodHeldPause, Pause: hold.ID, RoundOpens: new(true)},
		"supervise: the hold of an ended pause keeps this issue's pod, and a role that waits on the pod's round is told to the controller")
}

// tellPodlessPauseHeldWait is tellPauseHeldWait for an issue whose claims record no pod
// (groupPod), where the walk reads no pod of its own: the pod is the one the issue's Sandbox holds
// now, read by the issue alone (runtime.IssuePodReader), as podlessRound reads it. A runtime that
// cannot say, and an issue with no pod, tell nothing. The hold makes the pod the walk's
// (walkOwnsPod), so the fence of a start that waits on it tells nothing of the wait. No drift is
// read here, so the plan of the waiting starts is read here (readPodPlanRoles): a start in a slot
// of another name whose role cannot be read is not named this sweep.
func (s *supervision) tellPodlessPauseHeldWait(ctx context.Context, issue string, group []supervise.Claim, waiting []record.WaitingStart, holds podHolds) {
	reader, ok := s.runtime.(runtime.IssuePodReader)
	if !ok {
		return
	}
	if pod, read := reader.IssuePod(issue); read && pod != "" {
		s.tellPauseHeldWait(ctx, issue, pod, group, waiting, readPodPlanRoles(ctx, s.planRole, issue, waiting), holds)
	}
}

// tellLimitHeldWait tells the controller, once for each wait, of each role that waits on pod
// (waitingRoles, each start judged by plans, readPodPlanRoles) while limit, a limit of the project
// on its update rounds that legion.yaml sets to number (podUpdateAllowance.set), holds back the
// round that would end the wait (podUpdateSweep.holds): one pod-wait-held notice naming the roles,
// the pod, the limit as legion.yaml sets it and what ends the wait (podWaitLimitHeldWords). A round
// held back over drift no start or claim waits on tells nobody: no role waits for it.
//
// A limit has no moment of its own, as a decline has the moment of its read, so the mark of its
// telling (podWaitHeldTold) is dated by the telling, now, the walk's clock at the sweep, and it
// stands for the waits on the pod that began at or before it (since, the oldest wait's beginning
// by waitBegan; podWaitHeld.marks).
func (s *supervision) tellLimitHeldWait(ctx context.Context, issue, pod string, group []supervise.Claim, waiting []record.WaitingStart, plans podPlanRoles, limit podUpdateLimit, number int, now time.Time) {
	holder := podWaitHeld{pod: pod, holder: "the project's update round limits", at: now,
		since: waitBegan(s.runtime, issue, pod, group, waiting, plans)}
	s.tellWaitOnce(ctx, issue, pod, holder, s.waitingRoles(issue, pod, group, waiting, plans),
		texts.PodWaitHeldRecord{Holds: texts.PodHeldLimits, Limit: string(limit), LimitValue: new(number), RoundOpens: new(true)},
		"supervise: a limit of the project holds back the round that a start or a claim that waits on this issue's pod would open; the controller is told")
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
// live worker of an open step (openPhaseWorker: the claim the record gives the role of one of the
// issue's steps that take work, workflow.OpenWorkers of where keep stands, where that claim has a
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
	worker, live, err := s.openPhaseWorker(ctx, issue, group, round, keep)
	if err != nil {
		return false, err
	}
	if live && read.err == nil {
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

func roundNoReaderFacts(round, reasons string, read workspaceRead, group []supervise.Claim) []noReaderRound {
	facts := noReaderRound{id: round, drift: reasons, postPause: read.allHeads}
	for _, waiting := range roundPodWaiters(group, round) {
		facts.waiting = append(facts.waiting, waiting.Role)
	}
	return []noReaderRound{facts}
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
// standing where keep says (workflow.OpenWorkers of the issue the keep reads,
// record.IssueStanding), the first in task id order whose claim records a process in round's pod
// and is not gone: the one claim a round's keep tells by a message of its own (recordPodKept). The
// worker of a step is a claim, not a role: two claims of one issue can hold the role
// (record.WorkerClaim: a numbered agent `<role>-<n>` of it beside the role's own claim) — and only
// the claim the record gives the role's step works it (record.WorkerClaim over the issue's phases
// rows, read in a transaction of its own).
func (s *supervision) openPhaseWorker(ctx context.Context, issue string, group []supervise.Claim, round string,
	keep pods.StepStanding) (supervise.Claim, bool, error) {
	workers := workflow.OpenWorkers(record.IssueStanding(issue, keep))
	if len(workers) == 0 {
		return supervise.Claim{}, false, nil
	}
	var rows []record.PhaseRow
	if err := store.TransactWith(ctx, s.supervisor.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		rows, err = record.NewStore().Phases(ctx, tx, issue)
		return err
	}); err != nil {
		return supervise.Claim{}, false, fmt.Errorf("read the workers of %s's open steps: %w", issue, err)
	}
	for _, role := range workers {
		worker, err := record.WorkerClaim(s.plan.project, issue, role, rows)
		if err != nil {
			return supervise.Claim{}, false, fmt.Errorf("the %s of %s: %w", role, issue, err)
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
// record's repository, so the record names both repositories and the old workspace on a kept disk.
func workspaceTakenNotice(issue, round, pod, reasons string, named []supervise.Claim, told recordedRead, kept bool,
	moved repositoryMove) texts.WorkspaceTakenRecord {
	taken := texts.WorkspaceTakenRecord{NoticeHead: texts.NoticeHead{Kind: texts.WorkspaceTaken, Issue: issue}, TakenBy: texts.TakenByRound,
		Pod: pod, Round: round, Drift: reasons, BreaksPod: runtime.Breaks(reasons), VolumeKept: kept, WorkFound: workFoundOf(told.work, told.err)}
	if confirmed := told.confirmed; confirmed != nil {
		taken.Confirmed = &texts.PodReleaseConfirmation{ID: confirmed.ID, ConfirmedBy: confirmed.ConfirmedBy,
			At: confirmed.ConfirmedAt.UTC(), Source: confirmed.Source}
	}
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
