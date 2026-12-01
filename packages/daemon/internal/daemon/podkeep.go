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
	"github.com/sjawhar/legion/daemon/internal/phase"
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
// drift that breaks it (dispatch://INFRA-4754), which no keep holds back, and for a start or a
// claim that waits on it (waitingStartDrift, rolesDrift), which the keep holds back while it
// stands, where a wait on the pod began before the read (podKeepStands, waitBegan): once a claim of
// the issue starts or runs a turn after the read, the pod moves, or, where the read failed, an
// hour after it (pods.DeclineUnreadRetry), the walk opens that round again, and its read replaces
// the pod or keeps it again; a wait that begins only after the read, with no wait on the pod
// before it, opens the round at once. While the keep holds the round back, the controller is told
// of each start and each claim that waits (tellWaitHeld). The idle release reads the same row as
// its own decline. The project's
// controller's request (requestPodUpdate) can still open a round, and that round's own read before
// its replacement keeps the pod again where it still finds such work or fails. A write that fails
// ends nothing: the round stays open, and the next sweep reads the workspace again. group is the
// issue's claims, the round's members among them.
func (s *supervision) keepPodForRound(ctx context.Context, issue, round, pod, reasons string, read workspaceRead, group []supervise.Claim) {
	keep, err := s.supervisor.store.PodKeepOf(ctx, s.plan.project, issue)
	if err == nil {
		var told bool
		if told, err = s.recordPodKept(ctx, issue, round, pod, reasons, read, group, keep.Phase, keep.StepRole); err == nil {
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
		view.Claims = append(view.Claims, pods.IdleClaim{Token: c.Token, Role: c.Role, State: c.State, LastStartRow: c.LastStartRow, LastTurnStart: c.LastTurnStart})
	}
	return view
}

// podWaitHeld is what the walk last told the controller of an issue whose pod's round, which the
// starts or claims waiting on the pod would open, something holds back (tellWaitOnce): what holds
// it, by the pod, a word for the holder (a decline's reason, the pause's hold, or the project's
// round limits) and the moment that holder began (the decline's read, the hold's start) or, for
// the limits, which have no moment of their own, the moment of the telling (tellLimitHeldWait),
// and waits, the waits it named, by their keys (podWaiter.key). since is set for the limits alone:
// the moment the oldest wait they hold back began (waitBegan), which decides whether their mark
// stands (marks). Only the walk reads and writes it, under its turn (podUpdateWalkTurn).
type podWaitHeld struct {
	pod, holder string
	at, since   time.Time
	waits       []string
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

// podWaiter is one wait on an issue's pod that the controller is told of while something holds
// back the pod's round (tellWaitOnce): key, the claim the wait reaches, by its token, or the
// role's name for a start whose row reaches no claim; role, the role of the step it is for; and
// made, how the pod was made: before the deployment defined the role of the step, or without the
// slot of the claim's agent, as runtime.PodLacks found it lacks them (podMade), or before its
// launchers waited for a new role's credential (launchersWaitedForCredential). Two claims of one
// role, two keys' agents, are two waits.
type podWaiter struct {
	key  string
	role claim.Role
	made string
}

// tellWaitHeld tells the controller, once for each decline, of each wait on pod while declined
// holds back the round that would end the wait (podKeepStands): each start of waiting and each
// claim of group that waits on the pod (waitingWaiters), by the claim it reaches. It is one
// pod-wait-held notice that names the waits not told of this decline yet by their roles, how the
// pod was made of what it lacks of each, the pod, what the decline found and what ends the wait
// (podWaitDeclinedWords). A claim records the pod, so the walk owns it (walkOwnsPod) and the fence
// of a start tells nothing of the wait (the outbox's podlessWaitNotice): the notice says what the
// walk decided. The mark of this telling is the supervision's (podWaitHeldTold), so a restart
// tells again; a restart also begins each wait again (supervise.Claim.AwaitsPodSince,
// startWaitDates), so the round opens first over a decline read before it.
func (s *supervision) tellWaitHeld(ctx context.Context, issue, pod string, group []supervise.Claim, waiting []record.WaitingStart, declined pods.IdleDecline) {
	s.tellWaitOnce(ctx, issue, pod, podWaitHeld{pod: declined.PodUID, holder: declined.Reason, at: declined.At}, s.waitingWaiters(issue, pod, group, waiting),
		func(roles []claim.Role, made string) string {
			return podWaitDeclinedWords(issue, pod, roles, made, declined, true)
		},
		"supervise: a decline of this issue's pod holds back the round that a start or a claim that waits on the pod would open; the controller is told")
}

// waitingWaiters is each wait on pod, issue's pod, for its update round: each start of waiting
// that waits on the pod (startWait: a slot or role the pod was built without, or a slot whose
// launcher was built before the credential wait), by the claim it reaches, or by its role where it
// reaches none, then each claim of group whose launch waits on the pod (awaitingWaiters), each
// with how the pod was made of what it lacks (podWaiter.made). The walk tells the controller of
// these, by their keys, while something holds the round back (tellWaitHeld, tellPauseHeldWait,
// tellLimitHeldWait).
func (s *supervision) waitingWaiters(issue, pod string, group []supervise.Claim, waiting []record.WaitingStart) []podWaiter {
	var waiters []podWaiter
	for _, w := range waiting {
		lack, credential := startWait(s.runtime, s.supervisor, issue, pod, w)
		key := string(w.Claim)
		if key == "" {
			key = string(w.Role)
		}
		switch {
		case lack.Lacks():
			waiters = append(waiters, podWaiter{key: key, role: w.Role, made: podMade(lack)})
		case credential:
			waiters = append(waiters, podWaiter{key: key, role: w.Role, made: "before " + launchersWaitedForCredential})
		}
	}
	return append(waiters, awaitingWaiters(s.runtime, issue, pod, group)...)
}

// awaitingWaiters is each claim of group that records no process and whose launch waits on pod
// (awaitsPod), by its token, in the group's order, with how pod, issue's pod, was made (podMade)
// of what it lacks of the claim's slot and its step's role, as the runtime's refusal of its launch
// named it (podLacking); of the claim's role where the runtime answers nothing it lacks.
func awaitingWaiters(rt runtime.Runtime, issue, pod string, group []supervise.Claim) []podWaiter {
	var waiters []podWaiter
	for _, c := range group {
		if !awaitsPod(c, pod) {
			continue
		}
		waiters = append(waiters, podWaiter{key: string(c.Token), role: c.Role, made: podMade(podLacking(rt, issue, pod, waitSlot(c.Token, c.Role), c.Role))})
	}
	return waiters
}

// waitersNamed is the role of each of waiters, each once, and how their pod was made, each phrase
// once, joined: what a pod-wait-held notice names them by.
func waitersNamed(waiters []podWaiter) ([]claim.Role, string) {
	var roles []claim.Role
	var made []string
	for _, w := range waiters {
		if !slices.Contains(roles, w.role) {
			roles = append(roles, w.role)
		}
		if !slices.Contains(made, w.made) {
			made = append(made, w.made)
		}
	}
	return roles, strings.Join(made, " and ")
}

// tellWaitOnce queues one pod-wait-held notice of issue, in words, of each wait of waiting the walk
// has not told the controller of under holder yet (podWaitHeldTold), by its key, and marks those
// waits told once the store has written the notice; a mark that is not holder's (marks) begins the
// mark again. words is given the roles of those waits and how their pod was made (waitersNamed). A
// notice the store does not write — it fails, or the issue is of another project, which the
// workflow's enqueue writes nothing for — marks nothing, and is told again at the next sweep. line
// is the line that says the notice was queued.
func (s *supervision) tellWaitOnce(ctx context.Context, issue, pod string, holder podWaitHeld, waiting []podWaiter,
	words func(roles []claim.Role, made string) string, line string) {
	if s.plan.enqueue == nil {
		return
	}
	told := s.podWaitHeldTold[issue]
	if !told.marks(holder) {
		told = holder
	}
	var fresh []podWaiter
	var keys []string
	for _, w := range waiting {
		if !slices.Contains(told.waits, w.key) && !slices.Contains(keys, w.key) {
			fresh, keys = append(fresh, w), append(keys, w.key)
		}
	}
	if len(fresh) == 0 {
		return
	}
	roles, made := waitersNamed(fresh)
	notice := record.ControllerNotice{Kind: record.PodWaitHeldNotice, Role: fresh[0].role, Reason: words(roles, made)}
	wrote, err := s.plan.enqueue(ctx, issue, notice)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: tell the controller of a role whose pod's round is held back; telling again at the next sweep",
				"issue", issue, "pod", pod, "roles", roles, "waits", keys, "holder", holder.holder, "error", err)
		}
		return
	}
	if !wrote {
		return
	}
	s.log.Info(line, "issue", issue, "pod", pod, "roles", roles, "waits", keys, "holder", holder.holder)
	told.waits = append(slices.Clone(told.waits), keys...)
	if s.podWaitHeldTold == nil {
		s.podWaitHeldTold = map[string]podWaitHeld{}
	}
	s.podWaitHeldTold[issue] = told
}

// tellPauseHeldWait tells the controller, once for each hold, of each wait on pod while a project's
// pause that has ended still holds it (roundClock.held): each start of waiting and each claim of
// group that waits on the pod (waitingWaiters: a slot or role the pod was built without, or a slot
// whose launcher was built before the credential wait), by the claim it reaches. The resume ends
// the hold of a pod where a role of it is live, or where the pod can run no claim the pause still
// owes a launch in it (store.Store.EndLivePausePodHold, the daemon's projectPause.endLiveHolds); a
// hold it leaves standing waits for a role the pod has to become ready, and a stop that commits
// after the resume can open one. While such a hold stands no round opens, so the controller is
// told of the waits that wait for one. While the pause is open nothing is told: the pause holds
// every pod of the project, and its resume is what ends the holds. A pause that cannot be read
// tells nothing this sweep.
func (s *supervision) tellPauseHeldWait(ctx context.Context, issue, pod string, group []supervise.Claim, waiting []record.WaitingStart, holds podHolds) {
	waiters := s.waitingWaiters(issue, pod, group, waiting)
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
		func(roles []claim.Role, made string) string { return podWaitPauseHeldWords(issue, pod, roles, made) },
		"supervise: the hold of an ended pause keeps this issue's pod, and a role that waits on the pod's round is told to the controller")
}

// tellPodlessPauseHeldWait is tellPauseHeldWait for an issue whose claims record no pod
// (groupPod), where the walk reads no pod of its own: the pod is the one the issue's Sandbox holds
// now, read by the issue alone (runtime.IssuePodReader), as podlessRound reads it. A runtime that
// cannot say, and an issue with no pod, tell nothing. The hold makes the pod the walk's
// (walkOwnsPod), so the fence of a start that waits on it tells nothing of the wait.
func (s *supervision) tellPodlessPauseHeldWait(ctx context.Context, issue string, group []supervise.Claim, waiting []record.WaitingStart, holds podHolds) {
	reader, ok := s.runtime.(runtime.IssuePodReader)
	if !ok {
		return
	}
	if pod, read := reader.IssuePod(issue); read && pod != "" {
		s.tellPauseHeldWait(ctx, issue, pod, group, waiting, holds)
	}
}

// tellLimitHeldWait tells the controller, once, of each wait on pod (waitingWaiters) while
// limit, a limit of the project on its update rounds that legion.yaml sets to number
// (podUpdateAllowance.set), holds back the round that would end the wait (podUpdateSweep.holds):
// one pod-wait-held notice naming the roles, how the pod was made of what it lacks of each, the
// pod, the limit as legion.yaml sets it and what ends the wait (podWaitLimitHeldWords). A round
// held back over drift no start or claim waits on tells nobody: no role waits for it.
//
// A limit has no moment of its own, as a decline has the moment of its read, so the mark of its
// telling (podWaitHeldTold) is dated by the telling, now, the walk's clock at the sweep, and it
// stands for the waits on the pod that began at or before it (since, the oldest wait's beginning
// by waitBegan; podWaitHeld.marks).
func (s *supervision) tellLimitHeldWait(ctx context.Context, issue, pod string, group []supervise.Claim, waiting []record.WaitingStart, limit podUpdateLimit, number int, now time.Time) {
	holder := podWaitHeld{pod: pod, holder: "the project's update round limits", at: now,
		since: waitBegan(s.runtime, s.supervisor, issue, pod, group, s.startWaitDates[issue])}
	s.tellWaitOnce(ctx, issue, pod, holder, s.waitingWaiters(issue, pod, group, waiting),
		func(roles []claim.Role, made string) string {
			return podWaitLimitHeldWords(issue, pod, roles, made, limit, number)
		},
		"supervise: a limit of the project holds back the round that a start or a claim that waits on this issue's pod would open; the controller is told")
}

// podWaitPauseHeldWords is what the controller is told of roles of issue that wait on pod, the
// issue's pod made as made says (podWaiter.made: before the deployment defined a role it lacks,
// without a slot it lacks, or before its launchers waited for a new role's credential), while the
// hold of a pause that has ended keeps the pod (tellPauseHeldWait): what holds the round back, and
// what ends the hold. The controller agent reads it in its session and people read it in its
// history, so it follows ASD-STE100.
func podWaitPauseHeldWords(issue, pod string, roles []claim.Role, made string) string {
	who := runtime.JoinRoles(roles)
	return fmt.Sprintf("%s of %s cannot start. The pod %s of %s was made %s, so only the update round of the pod lets %s start. "+
		"The pause of the project ended, but its hold of the pod stands, because no role runs in the pod now. "+
		"While the hold stands, the daemon does not open or continue the update round of the pod. "+
		"The hold ends when a role that the pod has becomes ready in the pod, for example after `legion claims resume`, or when the pod is deleted. "+
		"Then the daemon opens or continues the update round. The round asks each role to push, and replaces the pod only if its read finds no work that origin does not hold. "+
		"You are told this once.",
		who, issue, pod, issue, made, who)
}

// podWaitLimitHeldWords is what the controller is told of roles of issue that wait on pod, the
// issue's pod made as made says (podWaiter.made), while limit, set to number, holds back the update
// round of the pod (tellLimitHeldWait): what holds the round back, and what ends the wait. The
// controller agent reads it in its session and people read it in its history, so it follows
// ASD-STE100.
func podWaitLimitHeldWords(issue, pod string, roles []claim.Role, made string, limit podUpdateLimit, number int) string {
	who := runtime.JoinRoles(roles)
	return fmt.Sprintf("%s of %s cannot start. The pod %s of %s was made %s, so only the update round of the pod lets %s start. "+
		"The project's %s (%d) holds back that round now. The daemon opens the round at a later sweep, when the limit lets it. "+
		"The round asks each role to push, and replaces the pod only if its read finds no work that origin does not hold. "+
		"You are told this once.",
		who, issue, pod, issue, made, who, limit, number)
}

// podWaitDeclinedWords is what the controller is told of roles of issue that wait on pod, the
// issue's pod made as made says (podWaiter.made: before the deployment defined a role it lacks,
// without a slot it lacks, or before its launchers waited for a new role's credential), while the
// decline on record holds the pod (podKeepStands, the outbox's podlessWaitNotice): what the last
// read of the workspace found or that it failed, and what ends the wait. round is whether a claim
// of the issue records a process in the pod or waits on it, so the walk opens the update round once
// the decline ends, and the project's controller can ask for that round now (requestPodUpdate);
// without one no round can open, the request is refused, and the idle release, which reads the
// same decline, holds the pod. The controller agent reads it in its session and people read it in
// its history, so it follows ASD-STE100.
func podWaitDeclinedWords(issue, pod string, roles []claim.Role, made string, declined pods.IdleDecline, round bool) string {
	who := runtime.JoinRoles(roles)
	found := "The last read of its workspace found work that no branch or tag on origin holds."
	ends := fmt.Sprintf("The wait ends when a role of %s starts or runs a turn, or when the pod goes. Have a role push that work first.", issue)
	if declined.Reason == pods.DeclineWorkspaceUnread {
		found = "The last read of its workspace failed."
		ends = fmt.Sprintf("The wait ends one hour after that read, when a role of %s starts or runs a turn, or when the pod goes.", issue)
	}
	then := "Then the daemon opens the update round of the pod. The round asks each role to push, and replaces the pod only if its read finds no such work. " +
		"You can also ask for an update round of the pod now."
	if !round {
		then = fmt.Sprintf("No role runs in the pod, so the daemon opens no update round for it. Then the idle release reads the workspace again before it releases the pod. "+
			"If no role of %s runs, start one in this pod, for example with `legion claims resume`.", issue)
	}
	return fmt.Sprintf("%s of %s cannot start. The pod %s of %s was made %s. %s "+
		"The daemon keeps the pod and opens no update round for %s while that read stands. %s %s You are told this once.",
		who, issue, pod, issue, made, found, who, ends, then)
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
// The open phase's worker (openPhaseWorker: the claim the record gives the step of the open
// phase's role, workflow.OpenRoleAt of issuePhase and stepRole) is told, where that claim has a
// process in the pod and is not gone, and the read could read: by a role message that the pod
// waits for the push of the work (podKeptMessage). Otherwise the issue's architect is told, by the
// workspace-kept notice (record.WorkspaceKeptNotice, roundKeptMessage) on the decline a launcher's
// read records too (keptNoticeDecline), with each claim's state and what the read found or why it
// failed. Each is told once: the store queues a role's message only where the decline names other
// work than the row on record, and the architect's notice once for each pod (store's
// recordDecline). So a read after a turn that finds the same work moves the row's moment and tells
// nobody.
func (s *supervision) recordPodKept(ctx context.Context, issue, round, pod, reasons string, read workspaceRead, group []supervise.Claim, issuePhase phase.Phase, stepRole claim.Role) (bool, error) {
	after, err := s.supervisor.Claims(ctx)
	if err != nil {
		return false, fmt.Errorf("read the claims of %s once the read of its pod is made: %w", issue, err)
	}
	at := keptMoment(read.at, append(slices.Clone(group), s.noticeGroup(claimsOf(after, issue))...))
	worker, live, err := s.openPhaseWorker(ctx, issue, group, round, issuePhase, stepRole)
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

// openPhaseWorker is the claim of the open phase's worker of an issue in issuePhase whose running
// step's role is stepRole (workflow.OpenRoleAt), where that claim records a process in round's pod
// and is not gone: the one claim a round's keep tells by a message of its own (recordPodKept). The
// worker is a claim, not a role: two claims of one issue can hold the role — the agent of a key on
// its step, beside the role's own claim of an earlier version of the plan — and only the claim the
// record gives the role's step works the phase (record.ReadWorkerClaim, read in a transaction of
// its own).
func (s *supervision) openPhaseWorker(ctx context.Context, issue string, group []supervise.Claim, round string, issuePhase phase.Phase,
	stepRole claim.Role) (supervise.Claim, bool, error) {
	role := workflow.OpenRoleAt(issuePhase, stepRole)
	if role == "" {
		return supervise.Claim{}, false, nil
	}
	var worker claim.Token
	if err := store.TransactWith(ctx, s.supervisor.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		worker, err = record.ReadWorkerClaim(ctx, record.NewStore(), tx, s.plan.project, issue, role)
		return err
	}); err != nil {
		return supervise.Claim{}, false, fmt.Errorf("read the worker of %s's open phase: %w", issue, err)
	}
	for _, c := range group {
		if c.Token == worker && inRoundPod(c, round) && !c.Gone() {
			return c, true, nil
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
// must start and that the pod lacks, or whose slot's launcher was built before the credential wait,
// and that waited before this read, again only after a role of the issue starts or runs a turn, an
// hour after a read that failed, or once the pod moves, while a role that begins to wait after it
// with none waiting before opens the round at once (podKeepStands), that the project's controller
// can still ask for a round over the kept pod (requestPodUpdate), that each such round keeps the
// pod while its read finds work or fails, said once, what the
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
