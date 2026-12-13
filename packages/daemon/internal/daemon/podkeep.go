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
// keeps the pod. read.allHeads is whether that read had to be the launcher's read of every head of
// the pod's disk (roundClock.needsAllHeads, which the caller hands readPodWorkspace): a pause's
// hold stands over the pod while it is unused, or a project's pause stopped a role in the pod. Such
// a pod, whose read is the read of every head, is kept unless that read found nothing that origin
// lacks, whatever drift opened the round, a drift that breaks the pod included: the ordinary read
// counts only what a working copy or a bookmark reaches, and a stopped role's commit may be on a
// head neither reaches. A pod in which a pause stopped a role is kept so however many roles of it
// have run since the stop, since a role that ran need not have pushed, and the round asks no
// stopped role to push. The cost is a pod that stays on its old image under a drift that breaks it
// until its work is pushed or carried out and the read is clean.
//
// With no such need, the read keeps the pod where it found work that no branch or tag on origin
// holds, or could not be made, and the round is over a drift the pod's roles can keep working
// under. The roles can keep working under the drift of a round the project's controller asked
// for, and of a round the walk opened only for a start or a claim of a role the pod was built
// without, or for a start on a task's own branch where the pod lacks task-branch adoption
// (runtime.DriftRoles, a kind that drains and that a start waits on): every role the pod was built
// with keeps working in it, and only the start or the claim that waits cannot start until the pod
// is replaced.
// A kept volume that the next pod mounts is no exception: R7 keeps the pod since a replacement
// would stop the turn that runs at the bound and its subagents although the volume keeps the files.
// A round over breaking drift replaces whatever the ordinary read found, since no role can keep
// working in that pod; the architect is told what it took. The round uses the reasons it recorded
// at its open, not drift that arrived later.
func roundKeeps(reasons string, read workspaceRead) bool {
	return !read.clean() && (read.allHeads || !runtime.Breaks(reasons))
}

// The lines of a round's keep of its pod (keepPodForRound), one for each read that kept it.
const (
	// roundKeptLine is a keep over the ordinary read, of a pod whose roles keep working in it.
	roundKeptLine = "supervise: the read of this update round's pod found work that no branch or tag on origin holds, or could not be made; the round ends with no replacement, and the pod and its roles keep working on the old image and settings"
	// unusedPodKeptLine is a keep over the read of every head of an unused pod a pause's hold stands
	// over (podHolds.unused).
	unusedPodKeptLine = "supervise: kept an unused pod after its project's pause; its complete disk read found unpushed work or failed, and the round ended without starting a role"
	// stoppedPodKeptLine is a keep over the read of every head of a pod in which a project's pause
	// stopped a role (roundClock.stopCovers), whether or not a role of it runs again.
	stoppedPodKeptLine = "supervise: kept a pod in which a project's pause stopped a role; the read of every head of its disk found work that origin lacks, or could not be made, and the round ended with no replacement and started no stopped role"
	// noReaderKeptLine is a keep over a read that found no path of the pod that can read its
	// workspace, of a pod no stop of a project's pause covers: no confirmation of the pod held, or
	// the round would have replaced it (roundConfirmed).
	noReaderKeptLine = "supervise: no path of this update round's pod can read its workspace, and no person's confirmation of the pod holds; the round ends with no replacement, and the pod stays on the old image and settings with no timer to read it again"
	// noReaderStoppedKeptLine is a keep over a read that found no path of the pod that can read its
	// workspace, of a pod in which a project's pause stopped a role (roundClock.stopCovers): only a
	// clean read of every head lets such a pod go, so the keep holds whatever confirmation holds.
	noReaderStoppedKeptLine = "supervise: no path of this update round's pod can read its workspace, and a project's pause stopped a role in the pod, so only a clean read of every head of its disk lets it go and no person's confirmation does; the round ends with no replacement, and the pod stays with no timer to read it again"
)

// keepPodForRound records why the disk stays and then ends the round with no
// replacement (roundKeeps). Live roles keep working with their held tasks. An
// unused post-pause pod stays stopped, with its durable disk hold and no notice
// that would wake its architect. A pod in which a project's pause stopped a role
// (stopped, roundClock.stopCovers) is kept as silently, whatever role of it runs:
// no notice wakes a role for it, and no stopped role is started to push its work;
// its line names a cause of its own. A controller request can open another round, and
// so can later breaking drift, except over a held pod a waiting launch needs whose
// keep the controller was told of, while that keep stands
// (podHolds.keptForWaitingLaunch), and over a pod a stop of a project's pause covers,
// while the issue's decline of that pod stands (podDeclineStands) and told the controller or
// no launch waits for the round (reconcileIssuePodUpdate); that round's own
// read decides whether the pod can go. The walk also opens a round for a start or a claim that
// waits on the pod (waitingStartDrift, rolesDrift), which the keep holds back while it stands,
// where a wait on the pod began before the read (podKeepStands, waitBegan): once a claim of the
// issue starts or runs a turn after the read, the pod moves, or, where the read failed, an hour
// after it (pods.DeclineUnreadRetry), the walk opens that round again, and its read replaces the
// pod or keeps it again; a wait that begins only after the read, with no wait on the pod before it,
// opens the round at once. While the keep holds the round back, the controller is told of each
// start and each claim that waits (tellWaitHeld). The idle release reads the same row as its own
// decline. A failed record write leaves the round open for another sweep. group holds its claims.
// Each line names the read: its scope, the pod it read and what it found
// (workspaceRead.attrs). A read that found no path of the pod that can read it is kept with the
// record of that read and its two notices (recordPodKept), and its line says so.
func (s *supervision) keepPodForRound(ctx context.Context, issue, round, pod, reasons string, read workspaceRead, group []supervise.Claim, stopped bool) {
	keep, err := s.supervisor.store.PodKeepOf(ctx, s.plan.project, issue)
	if err == nil {
		var told bool
		if told, err = s.recordPodKept(ctx, issue, round, pod, reasons, read, group, keep, stopped); err == nil {
			line, why := roundKeptLine, []any{"told", told}
			switch {
			case noReaderOf(read.err) != nil && stopped:
				line, why = noReaderStoppedKeptLine, append(why, "cause", "pause_stopped_round_keep")
			case noReaderOf(read.err) != nil:
				line = noReaderKeptLine
				if read.allHeads {
					why = append(why, "cause", "post_pause_round_keep")
				}
			case stopped:
				line, why = stoppedPodKeptLine, []any{"cause", "pause_stopped_round_keep"}
			case read.allHeads:
				line, why = unusedPodKeptLine, []any{"cause", "post_pause_round_keep"}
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

// podKeepStands is whether the issue's decline row still holds pod at clock.now against a wait
// that began at since, and that row: the record of an earlier round's keep of it (recordPodKept),
// of a launch's keep of a pod a stop of a project's pause covers (recordPauseStopKept), of the idle
// release's own decline of it, or of the close of a left pod, which all write the one row of the
// issue. It reads the row through podDeclineStands, with the stops of a project's pause the
// sweep's clock read (roundClock.stops), by the one rule that ends a decline
// (pods.IdleDecline.Stands): a start of a claim of the issue after the last read, a turn that a
// live claim of it started after that read, another pod than the one read, or, for a read that
// failed, pods.DeclineUnreadRetry since it. And it holds the round back only where its last read
// began at since or after it, the moment the oldest start or claim that waits on the pod began to
// wait (waitBegan): a read made before every such wait began was made for nothing that waits now,
// and no round has asked the roles to push for them, so the walk opens the round, whose own read
// keeps the pod again or replaces it (pods.IdleDecline.CheckedSince). group is the issue's claims
// as the sweep read them (podUpdateGroups, which leaves the retired out: they run nothing that
// could change the workspace). The walk asks it only where nothing but a start or a claim that
// waits on the pod would open a round over it (reconcileIssuePodUpdate); no row is no keep. A
// round over drift that breaks the pod is held back by a decline only where a stop of a project's
// pause covers the pod, and there only while the decline stands and either told the controller or
// has no launch waiting for the round (reconcileIssuePodUpdate), which never asks this; nor does a
// round the project's controller asks for (requestPodUpdate).
func (s *supervision) podKeepStands(ctx context.Context, issue, pod string, group []supervise.Claim, since time.Time, clock roundClock) (pods.IdleDecline, bool, error) {
	view := declineView(issue, pod, group)
	view.PauseStops = clock.stops
	declined, stands, err := s.podDeclineStands(ctx, view, clock.now)
	if err != nil {
		return pods.IdleDecline{}, false, err
	}
	return declined, stands && declined.CheckedSince(since), nil
}

// podDeclineStands is the one reader of the issue's decline on record (store.Store.IdleDeclineOf)
// for view's pod, the issue's pod: the decline, and whether it stands for that pod at now
// (pods.IdleDecline.Stands over view, which says what ends a decline). The decline is the issue's
// one row, whoever wrote it: an earlier round's keep of the pod (recordPodKept), a launch's keep of
// a pod a stop of a project's pause covers (recordPauseStopKept), the idle release's own decline of
// it, or the close of a left pod. No row is no keep. view is the issue's pod and its claims as the
// caller reads them (declineView, launchDeclineView).
// A stop-covered pod still needs a clean read of every head, so a confirmation cannot end its
// decline. These readers decide replacements, never the close of a pod outside the workflow.
func (s *supervision) podDeclineStands(ctx context.Context, view pods.IdleView, now time.Time) (pods.IdleDecline, bool, error) {
	declined, err := s.supervisor.store.IdleDeclineOf(ctx, s.plan.project, view.Issue)
	if err != nil {
		return pods.IdleDecline{}, false, err
	}
	if view.PauseStopCovers() {
		declined.Confirmation = pods.ReleaseConfirmation{}
	}
	return declined, declined.Stands(view, now), nil
}

// recordPauseStopKept is the daemon's runtime.PauseStopKept: the record of a launch's keep of
// kept.PodUID, a pod of kept.Issue a stop of a project's pause covers, over the launcher's read of
// every head of its disk that found work origin lacks or could not be made
// (internal/runtime/sandbox's pauseStopRead). It is the issue's decline of the pod, silent as a
// round's keep over the same read records it (silentKeptDecline, store.Store.DeclinePodReplacement):
// the pod, the work the read found or that it failed, and the moment, which is the read's start
// moved before the start of every turn that ran during the read, as the claims show it as their
// machines publish them at the record (machinesGroup): one still running, or one that ended after
// the read's start, whose start was no later than it (keptMoment), since such a turn can change the
// workspace after the read. No role is told: the work may be a stopped role's, and the daemon
// starts no role to push it. A read that found no path of the pod that can read it is the decline
// of a pod no path can read instead (noReaderDecline), as a round's keep records one
// (recordPodKept): reason pods.DeclineWorkspaceNoReader, so no timer reads the pod again
// (pods.IdleDecline.RetryDue), with the record of the read and its two notices, queued once for
// the pod, which say that the stop covers it. The store keeps three acts and none of a launch's
// own, so the record names the act of a replacement (store.PodReleaseUpdateRound), whose words name
// a replacement by an update round or by a launch (podReleaseActWords), and a fact of the notices
// names the launch that made the read and says that no update round made it. The launch's next
// reading of the stops reads that decline
// (podDeclineStands, pauseStopCovers) and keeps the pod with no read while it stands, as a launch
// reads it (launchDeclineView), so a launch that waits for the pod's update round reads the disk
// again only once the decline no longer stands. A silent decline tells the controller nothing,
// so while a launch waits for the pod's round the sweep opens that round over a drift that breaks
// the pod all the same (reconcileIssuePodUpdate), and the round's keep tells the controller
// (recordPodKept); over the controller's row of the same pod and the same work it moves only that
// row's moment, and the row still holds the sweep back (store's recordDecline). A record that
// fails is logged, and the launch keeps the pod all the same; its next try reads the disk again.
func (s *supervision) recordPauseStopKept(ctx context.Context, kept runtime.KeptPod) {
	at := keptMoment(kept.At, s.machinesGroup(kept.Issue))
	decline, err := s.pauseStopKeptDecline(ctx, kept, at)
	if err == nil {
		_, err = s.supervisor.store.DeclinePodReplacement(ctx, s.plan.project, kept.Issue, decline)
	}
	if err != nil && ctx.Err() == nil {
		s.log.Error("supervise: record a launch's keep of a pod a project's pause stopped a role in; the launch keeps the pod, and its next try reads every head of the pod's disk again",
			"issue", kept.Issue, "pod", kept.PodUID, "claim", kept.Claim, "error", err)
	}
}

// pauseStopKeptDecline is the decline recordPauseStopKept records at at for kept: the decline of a
// pod no path can read where the read found no reader (noReaderDecline), the work the decline on
// record keeps for that pod named in its notices, and otherwise the silent decline of a read of
// every head (silentKeptDecline).
func (s *supervision) pauseStopKeptDecline(ctx context.Context, kept runtime.KeptPod, at time.Time) (store.IdleReleaseDecline, error) {
	noReader := noReaderOf(kept.Err)
	if noReader == nil {
		return silentKeptDecline(kept.PodUID, at, kept.Work, kept.Err), nil
	}
	work, err := s.supervisor.store.DeclinedWorkOf(ctx, s.plan.project, kept.Issue, noReader.PodUID)
	if err != nil {
		return store.IdleReleaseDecline{}, err
	}
	return noReaderDecline(kept.Issue, claim.RoleArchitect, store.PodReleaseUpdateRound, at, noReader, work, true,
		fmt.Sprintf("The launch of %s made this read of every head of the disk before it would replace the pod, and no update round made it. The launch kept the pod and its disk.", kept.Claim))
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

// launchDeclineView is declineView as a launch reads the issue's decline of a pod a stop of a
// project's pause covers (pauseStopCovers): a claim in a turn now (supervise.StateWorking) ends no
// decline by that turn, which the view shows as no turn. A launch's keep puts the decline's moment
// before the start of every turn that ran during its read, one still running at the record or one
// that ended before it (keptMoment), since such a turn can change the workspace after the read;
// read as the sweep reads it, the start of a turn still running would end the decline at once, and
// every minute's try would read every head of the disk again, and warn again, for as long as the
// turn runs. Once the turn has ended, its start, after the decline's moment, ends the decline, and
// the next try reads every head again: a read made then sees all that the turn did.
func launchDeclineView(issue, pod string, group []supervise.Claim) pods.IdleView {
	view := declineView(issue, pod, group)
	for i, c := range view.Claims {
		if c.State == supervise.StateWorking {
			view.Claims[i].LastTurnStart = time.Time{}
		}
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
	s.tellWaitOnce(ctx, issue, pod, podWaitHeld{pod: declined.PodUID, holder: declined.Reason, at: declined.At}, s.waitingRoles(issue, pod, group, waiting, plans),
		func(roles []claim.Role, made string) string {
			return podWaitDeclinedRoundWords(issue, pod, roles, made, declinedHold(declined))
		},
		"supervise: a decline of this issue's pod holds back the round that a start or a claim that waits on the pod would open; the controller is told")
}

// podWaitDeclinedRoundWords is what the controller is told of roles of issue that wait on pod, the
// issue's pod made as made says (podMadeList), while the decline on record holds back the
// update round the walk opens once the decline ends (tellWaitHeld): a claim of the issue records a
// process in the pod or waits on it, so the walk owns the pod, and the project's controller can ask
// for that round now (requestPodUpdate). It says what the read of the workspace found, or that the
// last read failed (workflow.IdleHoldUnownedWorkspaceUnread), and what ends the wait. The words of
// a start's own wait where no claim records the pod are the outbox's (podWaitDeclinedWords). The
// controller agent reads it in its session and people read it in its history, so it follows
// ASD-STE100.
func podWaitDeclinedRoundWords(issue, pod string, roles []claim.Role, made string, hold workflow.IdleHold) string {
	who := runtime.JoinRoles(roles)
	if hold == workflow.IdleHoldUnownedWorkspaceNoReader {
		return fmt.Sprintf("%s of %s cannot start. The pod %s of %s was made %s. "+
			"No path in the pod can read its workspace, so the daemon cannot show that the workspace holds nothing that no branch or tag on origin holds. "+
			"The daemon keeps the pod and opens no update round for %s while that read stands. "+
			"The workspace-no-reader notice of this pod says what the read found. Follow the steps of that notice. %s",
			who, issue, pod, issue, made, who, noReaderRules)
	}
	found := "The last read of its workspace that did not fail found work that no branch or tag on origin holds."
	ends := fmt.Sprintf("The wait ends when a role of %s starts or runs a turn, or when the pod goes. Have a role push that work first.", issue)
	if hold == workflow.IdleHoldUnownedWorkspaceUnread {
		found = "The last read of its workspace failed."
		ends = fmt.Sprintf("The wait ends one hour after that read, when a role of %s starts or runs a turn, or when the pod goes.", issue)
	}
	return fmt.Sprintf("%s of %s cannot start. The pod %s of %s was made %s. %s "+
		"The daemon keeps the pod and opens no update round for %s while that read stands. %s "+
		"Then the daemon opens the update round of the pod. The round asks each role to push, and replaces the pod only if its read finds no such work. "+
		"You can also ask for an update round of the pod now. You are told this once.",
		who, issue, pod, issue, made, found, who, ends)
}

// declinedHold is the hold podWaitDeclinedWords and podWaitDeclinedRoundWords word a wait by, for declined, the decline of the
// pod on record that holds the wait's round back: a read that failed
// (pods.DeclineWorkspaceUnread) is workflow.IdleHoldUnownedWorkspaceUnread, and a read that found
// work that origin does not hold is workflow.IdleHoldUnownedUnpushedWork. A pod no path can read
// with no known work uses workflow.IdleHoldUnownedWorkspaceNoReader and its recovery procedure.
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
func (s *supervision) tellWaitOnce(ctx context.Context, issue, pod string, holder podWaitHeld, waiting []podWaiter, words func([]claim.Role, string) string, line string) {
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
	notice := record.ControllerNotice{Kind: record.PodWaitHeldNotice, Role: roles[0], Reason: words(roles, podMadeList(pending))}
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

// podMadeList is how a pod-wait-held notice says the pod was made, from what the pod lacks of each
// of waiters, as podMade says it of the wait of one start: "without " the names of each wait whose
// claim's slot the pod lacks (runtime.PodLack.Names); "before the deployment defined " the role of
// each wait whose role alone of those two names the pod lacks, where the wait runs in its role's
// own slot or a reading that asked the plan judged its role (podWaiter.unasked is false); "before
// it could run the task branch " each task branch the pod cannot adopt, as
// runtime.ErrAwaitsPodUpdate says it for the outbox's wait of a start on a task's branch
// (taskBranchWaitsForItsPod); and, where the runtime read no lack of a wait (unownedPodWaiters), or
// read the role alone of a wait the zero reading judged in a slot of another name
// (podWaiter.unasked), whose role can be the plan's rather than the deployment's, "without a slot,
// a role or a task branch this start needs", which names no cause the runtime or the reading
// did not read. Each is named once, the slots first, then the roles, then the branches, then that,
// joined by ", and ", so the words name something of every wait and are never empty. Two names of
// slots are joined by "; ", since each holds commas of its own. Where the pod lacks the roles of
// the waits alone, the words name those roles, as podMade names one.
func podMadeList(waiters []podWaiter) string {
	var slotMissing, branches []string
	var roleOnly []claim.Role
	unnamed := false
	for _, w := range waiters {
		switch {
		case w.lack.Slot:
			if names := w.lack.Names(w.slot, w.role); !slices.Contains(slotMissing, names) {
				slotMissing = append(slotMissing, names)
			}
		case w.lack.Role && w.unasked:
			unnamed = true
		case w.lack.Role:
			if !slices.Contains(roleOnly, w.role) {
				roleOnly = append(roleOnly, w.role)
			}
		}
		if w.lack.Branch && !slices.Contains(branches, w.branch) {
			branches = append(branches, w.branch)
		}
		unnamed = unnamed || !w.lack.Any()
	}
	var made []string
	if len(slotMissing) > 0 {
		made = append(made, "without "+strings.Join(slotMissing, "; "))
	}
	if len(roleOnly) > 0 {
		made = append(made, "before the deployment defined "+runtime.JoinRoles(roleOnly))
	}
	if len(branches) == 1 {
		made = append(made, "before it could run the task branch "+branches[0])
	} else if len(branches) > 1 {
		made = append(made, "before it could run the task branches "+strings.Join(branches, ", "))
	}
	if unnamed {
		made = append(made, "without a slot, a role or a task branch this start needs")
	}
	return strings.Join(made, ", and ")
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
		func(roles []claim.Role, made string) string { return podWaitPauseHeldWords(issue, pod, roles, made) },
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
		func(roles []claim.Role, made string) string {
			return podWaitLimitHeldWords(issue, pod, roles, made, limit, number)
		},
		"supervise: a limit of the project holds back the round that a start or a claim that waits on this issue's pod would open; the controller is told")
}

// podWaitPauseHeldWords is what the controller is told of roles of issue that wait on pod, the
// issue's pod made as made says (podMadeList), while the hold of a pause that has ended
// keeps the pod (tellPauseHeldWait): what holds the round back, and what ends the hold. The
// controller agent reads it in its session and people read it in its history, so it follows
// ASD-STE100.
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
// issue's pod made as made says (podMadeList), while limit, set to number, holds back
// the update round of the pod (tellLimitHeldWait): what holds the round back, and what ends the
// wait. The controller agent reads it in its session and people read it in its history, so it
// follows ASD-STE100.
func podWaitLimitHeldWords(issue, pod string, roles []claim.Role, made string, limit podUpdateLimit, number int) string {
	who := runtime.JoinRoles(roles)
	return fmt.Sprintf("%s of %s cannot start. The pod %s of %s was made %s, so only the update round of the pod lets %s start. "+
		"The project's %s (%d) holds back that round now. The daemon opens the round at a later sweep, when the limit lets it. "+
		"The round asks each role to push, and replaces the pod only if its read finds no work that origin does not hold. "+
		"You are told this once.",
		who, issue, pod, issue, made, who, limit, number)
}

// recordPodKept writes the record of a round's keep of pod, the issue's pod of round, for read
// (store.Store.DeclinePodReplacement), and answers whether it queued the message that tells of the
// keep. The record is the issue's decline row (store's idle_release_declines), as #4869 records a
// release's decline: the pod, the work the read found or that it failed, the moment (keptMoment),
// and the role told. The idle rule reads the same row, so the idle release of the kept pod waits
// as for its own decline (pods.IdleDecline).
//
// The moment is read.at, taken before the claims the keep was decided on were read (group), moved
// before the start of every turn that ran during the read, as group or the claims read again once
// the read is made show it: one running, or one that ended after read.at, whose start was no later
// than read.at (keptMoment). Such a turn may have changed the workspace after the read, and the idle
// release's read owes it once it has ended (pods.IdleDecline.TurnedSince). A turn that started
// after read.at owes that read anyway (the Legion reviewer's point 1).
//
// A read of every head, the read of an unused post-pause disk or of a pod in which a
// project's pause stopped a role (roundClock.needsAllHeads), records a silent keep: no
// role is woken only to end the hold or to push a stopped role's work. Where a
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
// unused disk, which launches wait on the round (roundNoReaderFacts), the work the decline on
// record keeps for the pod (store.Store.DeclinedWorkOf), and, where a stop of a project's pause
// covers the pod (stopped, roundClock.stopCovers), that no confirmation lets it go. No role is
// told: it can push nothing on the word of a read that could not be made. The idle release and the
// sweep read the same row: no timer reads the pod again (pods.IdleDecline.RetryDue), and a
// person's confirmation of the pod ends the keep where the row keeps no work
// (pods.IdleDecline.Confirmed) and no stop of a project's pause covers the pod (podDeclineStands,
// workflow.IdleRelease).
func (s *supervision) recordPodKept(ctx context.Context, issue, round, pod, reasons string, read workspaceRead, group []supervise.Claim,
	keep pods.StepStanding, stopped bool) (bool, error) {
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
		decline, err := noReaderDecline(issue, cmp.Or(read.role, claim.RoleArchitect), store.PodReleaseUpdateRound, at, noReader, kept, stopped,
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

// keptMoment is the moment a keep records (recordPodKept, recordPauseStopKept): the read's own,
// readAt, or, where a claim of the issue had a turn that ran during the read, a microsecond before
// the start of the earliest such turn. Such a turn started no later than readAt, and the claim
// still runs it (supervise.StateWorking) or ended it after readAt. Either can have changed the
// workspace after the read, so it is a turn after the record. The idle release's read that may end
// the record is made once it has ended (pods.IdleDecline.TurnedSince), and so is a launch's
// (launchDeclineView).
func keptMoment(readAt time.Time, group []supervise.Claim) time.Time {
	at := readAt
	for _, c := range group {
		if !c.LastTurnStart.IsZero() && !c.LastTurnStart.After(at) && (c.State == supervise.StateWorking || c.LastTurnEnd.After(readAt)) {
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
func roundKeptMessage(issue, pod, reasons string, claims store.ClaimStates, work runtime.WorkspaceWork, failed error) string {
	opening := fmt.Sprintf("The daemon did not replace the pod of %s (pod %s) for an update round. The round read the workspace before the replacement.", issue, pod)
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
