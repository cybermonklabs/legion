package daemon

import (
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const (
	// parkedWakeBound is the longest a delivery row waits for a launch the wake pacing parked
	// before it reads the claim again (parkedWait). The turn the pacing gave that launch lives in
	// the machine's memory alone, and the park can end before it: an operator's retry, spawn or
	// task drops the wake and launches at once (supervise's dropWakeFor), a daemon
	// restart loses the wake, and a suspension takes it. The row hears none of these, so a park
	// that ends early costs it up to this long before it publishes. Against that, a park that
	// lasts the hour a wave can take costs the row about twelve attempts, each logged at debug,
	// where its backoff's 64 s would make about 57 of them.
	parkedWakeBound = 5 * time.Minute
	// markedMergerStartWait bounds a wait for a marked merger start to launch.
	markedMergerStartWait = 30 * time.Second
)

// clockNow is the daemon's one clock as this runtime reads it (workflowRuntime.now), and the
// wall clock in a runtime a test builds by hand with none.
func (w *workflowRuntime) clockNow() time.Time {
	if w.now == nil {
		return time.Now()
	}
	return w.now()
}

<<<<<<< ours
// listenerLive is whether the Envoy listener has said it is alive and reporting within
// listenerReadyWindow (store.Store.ListenerLive): the one gate the idle rule reads before it
// releases anything. A daemon that has read no report at all, and one whose newest report is
// older than the window, releases nothing and says which of the two it is.
func (w *workflowRuntime) listenerLive(ctx context.Context) bool {
	if w.idleStore == nil {
		return false
	}
	now := w.clockNow()
	live, at, found, err := w.idleStore.ListenerLive(ctx, w.projectID, now, listenerReadyWindow)
	switch {
	case err != nil:
		w.log.Warn("idle release: could not read the listener's liveness report; releasing nothing", "error", err)
	case !found:
		w.log.Info("idle release: the Envoy listener has not once reported itself ready to this daemon; releasing nothing")
	case !live:
		w.log.Warn("idle release: the Envoy listener's newest report is too old to release a pod on; a released pod would not be woken by a role or agent message",
			"reported", at.Format(time.RFC3339), "age", now.Sub(at).Truncate(time.Second).String(), "window", listenerReadyWindow.String())
	}
	return live
}

// tickWakes fires the backstops that came due and warns about the resumes that are stuck, on the
// daemon's own period (wakeTick). It runs only where release runs: with no idle period and no
// store there is no released pod to wake and no resume to measure. Its first tick after the boot
// also arms the backstop of each owner that a release before released at its acceptance with none
// (armMissedOwnerBackstops). The repair of the owners' acceptances runs at the boot, where release
// runs and where it does not (runBooted).
func (w *workflowRuntime) tickWakes(ctx context.Context) {
	if w.idlePeriod <= 0 || w.idleStore == nil {
		return
	}
	interval := w.idleTick
	if interval <= 0 {
		interval = wakeTickInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	first := true
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.wakeTick(ctx, w.clockNow().UTC(), first)
			first = false
		}
	}
}

// wakeTick is one tick of tickWakes at now: on the first tick after the boot, the arm of the
// backstops a release before left out (armMissedOwnerBackstops), then the backstops that came due
// and the resumes that are stuck.
func (w *workflowRuntime) wakeTick(ctx context.Context, now time.Time, first bool) {
	if first {
		w.armMissedOwnerBackstops(ctx, now)
	}
	w.fireDueBackstops(ctx, now)
	w.warnStuckResumes(ctx, now)
}

// armMissedOwnerBackstops arms, due at now, the backstop of each owner of an acceptance whose
// claim a release released with none (store.Store.ReleasedOwnersWithNoBackstop): the release
// before this one armed no backstop for an architect, so such an owner has nothing that wakes it,
// and an operator need not act for it. The same tick fires each one, and its fire tells the owner
// its acceptance and wakes it where the owner is silent, or arms it again where the owner is not
// silent yet (workflow's ownerBackstopFired). A failed read or arm is logged, and the owner's
// catch-up at its next launch still tells it.
func (w *workflowRuntime) armMissedOwnerBackstops(ctx context.Context, now time.Time) {
	owners, err := w.idleStore.ReleasedOwnersWithNoBackstop(ctx, w.projectID)
	if err != nil {
		w.log.Warn("wake: could not read the released owners of an acceptance with no backstop; none is armed now", "error", err)
		return
	}
	for _, owner := range owners {
		issue := owner.Issue
		if err := w.idleStore.ArmPodBackstop(ctx, store.PodWakeBackstop{Project: w.projectID, Issue: issue, Claim: owner.Token, Role: claim.RoleArchitect,
			ArmedAt: now, DueAt: now}); err != nil {
			w.log.Warn("wake: could not arm the backstop of a released owner of an acceptance", "issue", issue, "error", err)
			continue
		}
		w.log.Info("wake: the boot arms the backstop of a released owner of an acceptance that a release before armed none for",
			"issue", issue, "role", claim.RoleArchitect, "due", now.Format(time.RFC3339))
	}
}

// fireDueBackstops applies one PodBackstopDue fact per backstop of the project due at or before
// now. The row is the durable half and the fact the acting half: a backstop that came due while
// the daemon was down is read by the first pass after it starts, and the row's conditional fire
// (store.PodRecords.FirePodBackstop) is what makes two passes that read the same row wake its
// pod once. The start row the fact's wake queues wakes its lane once the fact commits, through the
// project's records (projectRecords.wakeOnCommit), so the pass wakes no lane of its own.
//
// A row of an issue the daemon records as waiting on another issue is passed over while it was
// armed less than workflow.WaitSilenceBound ago, so such a pod is woken a day after its release
// rather than backstop_minutes after it, and costs no fact transaction a tick meanwhile. The mark
// is read once a pass, for the distinct issues of the due rows, and not at all for a pass with no
// due row (store.Store.IssuesReleasedForWait). The backstop's handler reads the mark again inside
// its own transaction and is the rule (workflow's podBackstopDue), so a failed read here is
// logged and every due row is applied.
func (w *workflowRuntime) fireDueBackstops(ctx context.Context, now time.Time) {
	due, err := w.idleStore.DuePodBackstops(ctx, w.projectID, now)
	if err != nil {
		w.log.Warn("wake: could not read the backstops that came due", "error", err)
		return
	}
	if len(due) == 0 {
		return
	}
	issues := make([]string, 0, len(due))
	for i := range due {
		issues = append(issues, due[i].Issue)
	}
	slices.Sort(issues)
	waiting, err := w.idleStore.IssuesReleasedForWait(ctx, slices.Compact(issues))
	if err != nil {
		w.log.Warn("wake: could not read the issues waiting on another issue; every due backstop is applied", "error", err)
	}
	for _, backstop := range due {
		if ctx.Err() != nil {
			return
		}
		if waiting[backstop.Issue] && !workflow.PastBound(backstop.ArmedAt, workflow.WaitSilenceBound, now) {
			continue
		}
		fact := intake.PodBackstopDue{ID: backstop.ID, Issue: backstop.Issue, Claim: backstop.Claim, Role: backstop.Role}
		id := fmt.Sprintf("pod-backstop:%d", backstop.ID)
		if _, err := intake.ApplyFact(ctx, w.pool, "wake", id, fact, w.handlers...); err != nil {
			w.log.Warn("wake: could not fire a released pod's backstop", "issue", backstop.Issue, "role", backstop.Role, "error", err)
		}
	}
}

// warnStuckResumes warns about each resume whose stuck clock ran out of
// workflow.StrandedReleaseWake with the woken role still having taken no turn, and marks it, so
// each is warned about once. The warning names the issue, the role and the step the resume is
// waiting on, which is what an operator needs to tell "the pod never came back" from "the pod
// came back and the agent never took its task".
//
// The clock is the resume's stuck clock (store.PodResume.ClockAt), which starts at the wake and
// moves to the moment the wake pacing let the launch out, or a project's resume ended the pause
// that held it; the read passes over a paused project's resumes (decision 14 of
// dispatch://INFRA-3759).
func (w *workflowRuntime) warnStuckResumes(ctx context.Context, now time.Time) {
	stuck, err := w.idleStore.StuckPodResumes(ctx, w.projectID, now.Add(-workflow.StrandedReleaseWake))
	if err != nil {
		w.log.Warn("wake: could not read the resumes with no first turn", "error", err)
		return
	}
	for _, resume := range stuck {
		if ctx.Err() != nil {
			return
		}
		w.log.Warn("wake: a released pod's resume has had no first turn since its wake",
			"issue", resume.Issue, "role", resume.Role, "kind", resume.Kind,
			"waiting", w.stuckResumeStep(ctx, resume), "wake", resume.At.UTC().Format(time.RFC3339),
			"clock", resume.ClockAt.UTC().Format(time.RFC3339), "after", now.Sub(resume.ClockAt).Truncate(time.Second).String())
		if err := w.idleStore.MarkPodResumeStuck(ctx, resume.ID); err != nil {
			w.log.Warn("wake: could not mark a resume stuck", "issue", resume.Issue, "role", resume.Role, "error", err)
		}
	}
}

// stuckResumeStep is the step a stuck resume is waiting on, which is what its warning names: the
// replacement pod, when nothing has observed it ready, or the woken role's first turn, when the
// pod is up and the agent has taken nothing. The pod-ready stamp is read here rather than
// carried on the resume, because the read that lists the stuck resumes does not carry it.
func (w *workflowRuntime) stuckResumeStep(ctx context.Context, resume store.PodResume) string {
	ready, err := w.idleStore.PodResumeReadyAt(ctx, resume.ID)
	if err != nil {
		w.log.Warn("wake: could not read a stuck resume's pod-ready stamp", "issue", resume.Issue, "error", err)
	}
	if ready.IsZero() {
		return "the replacement pod to be ready"
	}
	return "the woken role's first turn"
}

// podResume stamps what a supervisor's durable transition says about a woken role's open resume: a
// ready claim is the replacement pod up, the first observation the daemon has of it, and a working
// claim is the woken role's first turn, which ends the resume R5 measures. A wake for a delivery
// the daemon publishes to the role (wakeForDelivery) gives the role no delivery to confirm, so the
// turn itself — not a confirmation — is what says the pod came back and took its work.
//
// A ready claim also ends a pause's hold of its pod (decision 13 of dispatch://INFRA-3759): a role
// of the pod runs again, so the pod is in the state a released pod's wake leaves it in
// (endPodHoldAtReady).
//
// It is a supervisor terminal callback, so it runs on the machine's own goroutine and must not
// block it; a failed stamp is logged and the resume keeps its zero time.
func (w *workflowRuntime) podResume(c supervise.Claim, state supervise.ClaimState) {
	if w.idleStore == nil || c.Issue == "" || c.Role == claim.RoleController {
		return
	}
	mark, what := w.idleStore.MarkPodResumeReady, "ready"
	switch state {
	case supervise.StateReady:
	case supervise.StateWorking:
		mark, what = w.idleStore.MarkPodResumeFirstTurn, "first turn"
	default:
		return
	}
	go func() {
		// This goroutine runs beside the machine that started it and every other, so it takes a
		// hold mark of its own (pg.Worker).
		ctx, cancel := context.WithTimeout(pg.Worker(context.Background(), pg.ClassSupervise), readyReleaseTimeout)
		defer cancel()
		w.stampPodResume(ctx, c.Issue, c.Role, c.Token, mark, what)
		if state == supervise.StateReady {
			w.endPodHoldAtReady(ctx, c)
		}
	}()
}

// endPodHoldAtReady ends the pause's hold of c's pod at c's ready (store.EndLivePausePodHold,
// PausePodHoldReady): the first ready of a role of the pod ends it, and every later ready finds
// none. It is ended under the issue's lock where a role of the pod is live, so a stop transaction
// of the same pod that commits first, and opens a hold because no role runs any more, keeps its
// hold. A failed end is logged, and the next ready of a role of the pod ends it.
func (w *workflowRuntime) endPodHoldAtReady(ctx context.Context, c supervise.Claim) {
	ended, err := w.idleStore.EndLivePausePodHold(ctx, w.projectID, c.Issue, store.PausePodHoldReady, w.clockNow().UTC())
	switch {
	case err != nil:
		w.log.Warn("pause: could not end a pod's hold at a role's ready; the next ready of a role of the pod ends it",
			"claim", c.Token, "issue", c.Issue, "error", err)
	case ended:
		w.log.Info("pause: a pod's hold ended; a role of the pod is ready", "claim", c.Token, "issue", c.Issue)
	}
}

// stampPodResume writes one observation onto the newest resume of issue's role that has not
// reached its first turn, when there is one. A claim that was never released has no open resume
// and nothing is written, which is the ordinary case: every ready and every turn of every claim
// passes here.
func (w *workflowRuntime) stampPodResume(ctx context.Context, issue string, role claim.Role, token claim.Token,
	mark func(context.Context, int64, time.Time) error, what string) {
	id, _, found, err := w.idleStore.OpenPodResume(ctx, w.projectID, issue, token)
	if err != nil {
		w.log.Warn("wake: could not read the open resume of a role", "issue", issue, "role", role, "error", err)
		return
	}
	if !found {
		return
	}
	if err := mark(ctx, id, w.clockNow().UTC()); err != nil {
		w.log.Warn("wake: could not stamp a resume", "issue", issue, "role", role, "observation", what, "error", err)
	}
}

// wakeForDelivery brings a released pod back for a delivery the daemon already has for one of its
// roles and cannot hand over any other way: a notice whose owning architect is released, a
// phase-ended message whose role is (phaseEnded), a hook prompt whose role is (hookPrompt), a kept
// prompt to an agent of a task whose claim is (capPrompt), the message that tells a released
// merger its pull request left the merge queue (mergeQueueRemoval), and a message of a merge
// forward whose role is released (mergeForwardMessage). Every other delivery is an outbox `start`
// or a task, for which the supervise machine already resumes a suspended agent (deliverResuming);
// these publish to a live session instead, so the row's own retry is what waits for the pod, and
// this is what makes the pod come back for it to find. The kept role messages reach its body,
// deliveryWake, through publishKeptToRole, on the claim's one read of their attempt (claimWakeOf).
//
// It answers whether the row must wait for a launch of the claim, and when that launch runs where
// the wake pacing holds it. The row waits for a released claim, which it resumes here, and for a
// claim whose launch the wake pacing has parked over no process, which is what that resume leaves
// while it waits for its turn. The pacing does not exempt the resume (supervise's exemptWake lets
// only an operator's requests through), so over a wave it can wait more than an hour, the machine
// holding the claim launching with no process and its view naming the waiting wake (supervise's
// waitOnMachine, ClaimView.WakeWaiting). The row waits through that park because a kept role
// message published then would be kept for the listener's one hour from that publish, which can
// end before the pod starts. So a waiting wake that starts a process (supervise.StartsProcess) over
// a claim that records no process holds the row until the launch runs, whichever launch it is. A
// relaunch parked over a process the claim still records holds nothing: the machine keeps that
// claim's state, and its live session can take the publish now.
//
// For such a park it answers the wake's turn as well (supervise.WakeWaiting.At), and each caller
// returns the wait parkedWait builds from it: the row runs again at the turn, or parkedWakeBound
// on when that comes first, and reads the claim again then. The turn lives only in the machine's
// memory, and the park can end before it — an operator's request, a restart or a suspension
// (parkedWakeBound says how) — so a row that slept to the turn could publish long after the pod
// came back and would hold that pod from idle release the whole time; the bound caps what such an
// early end costs. A row that climbed its backoff instead would try again every 64 s and log a
// Warn at every attempt from the seventh (settle), about once a minute for as long as the turn is
// away; this wait is routine (routineWaiting), so its attempts stay at debug. A turn already past
// when the row settles — the row ran a moment before the machine's own timer — is the backoff's
// (retry). A released claim this call resumes answers no turn, even where the resume parks: the
// row waits on its backoff, and its next attempt reads the park.
//
// A released claim is not woken while any release of its issue still stands, whether or not that
// release has recorded this role (store.Store.TakeDeliveryWake). The resume here runs in process,
// so it does not wait for the release's teardown as a workflow wake's `start` does (record's
// outboxInOrder), and it would launch the role in the pod the teardown is about to take. The
// role's record on the mark comes too late to tell: the release's stop suspends the claim as
// `released` first and records the role after it, in a transaction of its own (store's
// ReleaseSuspendedClaim). A wake in that gap would resume the role, and the record would then make
// the release pass over that wake (store's releaseOvertaken) and tear the pod down under it. The
// store reads the mark under the take's own lock, in the take's own transaction, so nothing comes
// between the read and the take. While a mark stands, the call takes nothing and answers, as its
// error, a routine wait of deliveryWakeInRelease (routineWaiting, wait.Until), whose text names
// the release it waits for: the attempts stay at debug, and the text is not the wake pacing's.
// Once the teardown has cleared the mark, the row's next attempt takes the wake against the
// newest release recorded (store.LatestPodRelease): the release the teardown recorded, or the
// release before it where the teardown gave up on its record (recordGivenUp,
// store.Store.SettleUnrecordedRelease). It resumes the role in the new pod. A cancel clears the
// mark too, but it resumes no claim itself. It queues a start for each claim it resumes
// (store.Store.CancelIssueRelease), and the claim reads released until that start runs, though its
// pod never went away. While such a start is queued and the role has no open resume, the call
// takes nothing and answers the same routine wait, whose text names the start: a wake taken then
// would record a resume of a pod that no release took, and the records would count that pod's
// return. The start resumes the role in the same pod, and the row's next attempt finds the claim
// live and publishes. A queued marked merger start holds the delivery even with an open resume:
// it must mark the claim before its first launch (store.SignOffStartQueued). Once that start runs,
// or finishes without acting because the issue left its entry, the delivery retries. Otherwise a
// role with an open resume refuses the take, and the call resumes it below. A claim the cancel did
// not resume is still released with no start queued, and the attempt wakes it in the same pod.
//
// The role's one open resume is what makes the wake one wake however often the row retries, so a
// notice that backs off for ten minutes resumes the claim once. A claim of an issue that has left
// the workflow, or whose tree lingers, is not woken: that pod is a close's to stop. Two exceptions
// are read for the claim itself, not for its pod (wakeableIssue). One is the worker of an open
// production check that waits between looks (workflow.CheckWakeOf). The other is a claim a retro
// after a close holds the pod for (retroHoldsClaim): that retro's agent, and its tree root's
// architect, which the workflow's own wake brings back too. An open check keeps the pod eligible
// for release (pods.InWorkflowNotLingering), and that makes no other claim of the issue wakeable.
// An outbox with no supervisor — a test's, which supervises nothing — wakes nothing: there is no
// machine to read a claim's state from.
//
// mark is the pause that held the row the wake is for (record.OutboxRow.HeldByPause), 0 for a row
// no pause held: the resume writes it on every row its pause holds, whatever the row's kind or due
// time. The store reads which pause holds the wake with it (store.PodRecords.PauseOfWake, decision
// 15 of dispatch://INFRA-3759). So a row the pause held, which runs only after the resume, wakes
// its role with a held wake of that pause, and so does a row written after the resume for a role
// that pause stopped, as the workflow's wake of that role is.
//
// The claim is read from the machine's View, which never waits on the decision in flight: a
// machine holds its lock through the runtime call its decision makes, so a read that waited
// would hold the notice and the hook prompt behind a Sandbox relaunch waiting on the
// cluster, which is the defect LEGION-650 fixed in the routing beside this read.
func (r *outbox) wakeForDelivery(ctx context.Context, token claim.Token, detail string, mark int64) (waits bool, turn time.Time, err error) {
	wake, err := r.claimWakeOf(ctx, token)
	if err != nil {
		return false, time.Time{}, err
	}
	return r.deliveryWake(ctx, token, wake, detail, mark)
}

// claimWake is the one read of a claim a delivery row's attempt makes, and what it decides about a
// wake of that claim, for both the rows that wake a released claim (deliveryWake) and the kept role
// messages that wait past their hour only while a wake is coming (keptRoleMessageEnded,
// wakeComing). machine is nil where no claim is supervised, and then nothing else is set.
type claimWake struct {
||||||| base
// listenerLive is whether the Envoy listener has said it is alive and reporting within
// listenerReadyWindow (store.Store.ListenerLive): the one gate the idle rule reads before it
// releases anything. A daemon that has read no report at all, and one whose newest report is
// older than the window, releases nothing and says which of the two it is.
func (w *workflowRuntime) listenerLive(ctx context.Context) bool {
	if w.idleStore == nil {
		return false
	}
	now := w.clockNow()
	live, at, found, err := w.idleStore.ListenerLive(ctx, w.projectID, now, listenerReadyWindow)
	switch {
	case err != nil:
		w.log.Warn("idle release: could not read the listener's liveness report; releasing nothing", "error", err)
	case !found:
		w.log.Info("idle release: the Envoy listener has not once reported itself ready to this daemon; releasing nothing")
	case !live:
		w.log.Warn("idle release: the Envoy listener's newest report is too old to release a pod on; a released pod would not be woken by a role or agent message",
			"reported", at.Format(time.RFC3339), "age", now.Sub(at).Truncate(time.Second).String(), "window", listenerReadyWindow.String())
	}
	return live
}

// tickWakes fires the backstops that came due and warns about the resumes that are stuck, on the
// daemon's own period (wakeTick). It runs only where release runs: with no idle period and no
// store there is no released pod to wake and no resume to measure. Its first tick after the boot
// also arms the backstop of each owner that a release before released at its acceptance with none
// (armMissedOwnerBackstops). The repair of the owners' acceptances runs at the boot, where release
// runs and where it does not (runBooted).
func (w *workflowRuntime) tickWakes(ctx context.Context) {
	if w.idlePeriod <= 0 || w.idleStore == nil {
		return
	}
	interval := w.idleTick
	if interval <= 0 {
		interval = wakeTickInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	first := true
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.wakeTick(ctx, w.clockNow().UTC(), first)
			first = false
		}
	}
}

// wakeTick is one tick of tickWakes at now: on the first tick after the boot, the arm of the
// backstops a release before left out (armMissedOwnerBackstops), then the backstops that came due
// and the resumes that are stuck.
func (w *workflowRuntime) wakeTick(ctx context.Context, now time.Time, first bool) {
	if first {
		w.armMissedOwnerBackstops(ctx, now)
	}
	w.fireDueBackstops(ctx, now)
	w.warnStuckResumes(ctx, now)
}

// armMissedOwnerBackstops arms, due at now, the backstop of each owner of an acceptance whose
// claim a release released with none (store.Store.ReleasedOwnersWithNoBackstop): the release
// before this one armed no backstop for an architect, so such an owner has nothing that wakes it,
// and an operator need not act for it. The same tick fires each one, and its fire tells the owner
// its acceptance and wakes it where the owner is silent, or arms it again where the owner is not
// silent yet (workflow's ownerBackstopFired). A failed read or arm is logged, and the owner's
// catch-up at its next launch still tells it.
func (w *workflowRuntime) armMissedOwnerBackstops(ctx context.Context, now time.Time) {
	owners, err := w.idleStore.ReleasedOwnersWithNoBackstop(ctx, w.projectID)
	if err != nil {
		w.log.Warn("wake: could not read the released owners of an acceptance with no backstop; none is armed now", "error", err)
		return
	}
	for _, owner := range owners {
		issue := owner.Issue
		if err := w.idleStore.ArmPodBackstop(ctx, store.PodWakeBackstop{Project: w.projectID, Issue: issue, Claim: owner.Token, Role: claim.RoleArchitect,
			ArmedAt: now, DueAt: now}); err != nil {
			w.log.Warn("wake: could not arm the backstop of a released owner of an acceptance", "issue", issue, "error", err)
			continue
		}
		w.log.Info("wake: the boot arms the backstop of a released owner of an acceptance that a release before armed none for",
			"issue", issue, "role", claim.RoleArchitect, "due", now.Format(time.RFC3339))
	}
}

// fireDueBackstops applies one PodBackstopDue fact per backstop of the project due at or before
// now. The row is the durable half and the fact the acting half: a backstop that came due while
// the daemon was down is read by the first pass after it starts, and the row's conditional fire
// (store.PodRecords.FirePodBackstop) is what makes two passes that read the same row wake its
// pod once. The start row the fact's wake queues wakes its lane once the fact commits, through the
// project's records (projectRecords.wakeOnCommit), so the pass wakes no lane of its own.
//
// A row of an issue the daemon records as waiting on another issue is passed over while it was
// armed less than workflow.WaitSilenceBound ago, so such a pod is woken a day after its release
// rather than backstop_minutes after it, and costs no fact transaction a tick meanwhile. The mark
// is read once a pass, for the distinct issues of the due rows, and not at all for a pass with no
// due row (store.Store.IssuesReleasedForWait). The backstop's handler reads the mark again inside
// its own transaction and is the rule (workflow's podBackstopDue), so a failed read here is
// logged and every due row is applied.
func (w *workflowRuntime) fireDueBackstops(ctx context.Context, now time.Time) {
	due, err := w.idleStore.DuePodBackstops(ctx, w.projectID, now)
	if err != nil {
		w.log.Warn("wake: could not read the backstops that came due", "error", err)
		return
	}
	if len(due) == 0 {
		return
	}
	issues := make([]string, 0, len(due))
	for i := range due {
		issues = append(issues, due[i].Issue)
	}
	slices.Sort(issues)
	waiting, err := w.idleStore.IssuesReleasedForWait(ctx, slices.Compact(issues))
	if err != nil {
		w.log.Warn("wake: could not read the issues waiting on another issue; every due backstop is applied", "error", err)
	}
	for _, backstop := range due {
		if ctx.Err() != nil {
			return
		}
		if waiting[backstop.Issue] && !workflow.PastBound(backstop.ArmedAt, workflow.WaitSilenceBound, now) {
			continue
		}
		fact := intake.PodBackstopDue{ID: backstop.ID, Issue: backstop.Issue, Claim: backstop.Claim, Role: backstop.Role}
		id := fmt.Sprintf("pod-backstop:%d", backstop.ID)
		if _, err := intake.ApplyFact(ctx, w.pool, "wake", id, fact, w.handlers...); err != nil {
			w.log.Warn("wake: could not fire a released pod's backstop", "issue", backstop.Issue, "role", backstop.Role, "error", err)
		}
	}
}

// warnStuckResumes warns about each resume whose stuck clock ran out of
// workflow.StrandedReleaseWake with the woken role still having taken no turn, and marks it, so
// each is warned about once. The warning names the issue, the role and the step the resume is
// waiting on, which is what an operator needs to tell "the pod never came back" from "the pod
// came back and the agent never took its task".
//
// The clock is the resume's stuck clock (store.PodResume.ClockAt), which starts at the wake and
// moves to the moment the wake pacing let the launch out, or a project's resume ended the pause
// that held it; the read passes over a paused project's resumes (decision 14 of
// dispatch://INFRA-3759).
func (w *workflowRuntime) warnStuckResumes(ctx context.Context, now time.Time) {
	stuck, err := w.idleStore.StuckPodResumes(ctx, w.projectID, now.Add(-workflow.StrandedReleaseWake))
	if err != nil {
		w.log.Warn("wake: could not read the resumes with no first turn", "error", err)
		return
	}
	for _, resume := range stuck {
		if ctx.Err() != nil {
			return
		}
		w.log.Warn("wake: a released pod's resume has had no first turn since its wake",
			"issue", resume.Issue, "role", resume.Role, "kind", resume.Kind,
			"waiting", w.stuckResumeStep(ctx, resume), "wake", resume.At.UTC().Format(time.RFC3339),
			"clock", resume.ClockAt.UTC().Format(time.RFC3339), "after", now.Sub(resume.ClockAt).Truncate(time.Second).String())
		if err := w.idleStore.MarkPodResumeStuck(ctx, resume.ID); err != nil {
			w.log.Warn("wake: could not mark a resume stuck", "issue", resume.Issue, "role", resume.Role, "error", err)
		}
	}
}

// stuckResumeStep is the step a stuck resume is waiting on, which is what its warning names: the
// replacement pod, when nothing has observed it ready, or the woken role's first turn, when the
// pod is up and the agent has taken nothing. The pod-ready stamp is read here rather than
// carried on the resume, because the read that lists the stuck resumes does not carry it.
func (w *workflowRuntime) stuckResumeStep(ctx context.Context, resume store.PodResume) string {
	ready, err := w.idleStore.PodResumeReadyAt(ctx, resume.ID)
	if err != nil {
		w.log.Warn("wake: could not read a stuck resume's pod-ready stamp", "issue", resume.Issue, "error", err)
	}
	if ready.IsZero() {
		return "the replacement pod to be ready"
	}
	return "the woken role's first turn"
}

// podResume stamps what a supervisor's durable transition says about a woken role's open resume: a
// ready claim is the replacement pod up, the first observation the daemon has of it, and a working
// claim is the woken role's first turn, which ends the resume R5 measures. A wake for a delivery
// the daemon publishes to the role (wakeForDelivery) gives the role no delivery to confirm, so the
// turn itself — not a confirmation — is what says the pod came back and took its work.
//
// A ready claim also ends a pause's hold of its pod (decision 13 of dispatch://INFRA-3759): a role
// of the pod runs again, so the pod is in the state a released pod's wake leaves it in
// (endPodHoldAtReady).
//
// It is a supervisor terminal callback, so it runs on the machine's own goroutine and must not
// block it; a failed stamp is logged and the resume keeps its zero time.
func (w *workflowRuntime) podResume(c supervise.Claim, state supervise.ClaimState) {
	if w.idleStore == nil || c.Issue == "" || c.Role == claim.RoleController {
		return
	}
	mark, what := w.idleStore.MarkPodResumeReady, "ready"
	switch state {
	case supervise.StateReady:
	case supervise.StateWorking:
		mark, what = w.idleStore.MarkPodResumeFirstTurn, "first turn"
	default:
		return
	}
	go func() {
		// This goroutine runs beside the machine that started it and every other, so it takes a
		// hold mark of its own (store.ForConcurrentWorker).
		ctx, cancel := context.WithTimeout(store.ForConcurrentWorker(context.Background()), readyReleaseTimeout)
		defer cancel()
		w.stampPodResume(ctx, c.Issue, c.Role, c.Token, mark, what)
		if state == supervise.StateReady {
			w.endPodHoldAtReady(ctx, c)
		}
	}()
}

// endPodHoldAtReady ends the pause's hold of c's pod at c's ready (store.EndLivePausePodHold,
// PausePodHoldReady): the first ready of a role of the pod ends it, and every later ready finds
// none. It is ended under the issue's lock where a role of the pod is live, so a stop transaction
// of the same pod that commits first, and opens a hold because no role runs any more, keeps its
// hold. A failed end is logged, and the next ready of a role of the pod ends it.
func (w *workflowRuntime) endPodHoldAtReady(ctx context.Context, c supervise.Claim) {
	ended, err := w.idleStore.EndLivePausePodHold(ctx, w.projectID, c.Issue, store.PausePodHoldReady, w.clockNow().UTC())
	switch {
	case err != nil:
		w.log.Warn("pause: could not end a pod's hold at a role's ready; the next ready of a role of the pod ends it",
			"claim", c.Token, "issue", c.Issue, "error", err)
	case ended:
		w.log.Info("pause: a pod's hold ended; a role of the pod is ready", "claim", c.Token, "issue", c.Issue)
	}
}

// stampPodResume writes one observation onto the newest resume of issue's role that has not
// reached its first turn, when there is one. A claim that was never released has no open resume
// and nothing is written, which is the ordinary case: every ready and every turn of every claim
// passes here.
func (w *workflowRuntime) stampPodResume(ctx context.Context, issue string, role claim.Role, token claim.Token,
	mark func(context.Context, int64, time.Time) error, what string) {
	id, _, found, err := w.idleStore.OpenPodResume(ctx, w.projectID, issue, token)
	if err != nil {
		w.log.Warn("wake: could not read the open resume of a role", "issue", issue, "role", role, "error", err)
		return
	}
	if !found {
		return
	}
	if err := mark(ctx, id, w.clockNow().UTC()); err != nil {
		w.log.Warn("wake: could not stamp a resume", "issue", issue, "role", role, "observation", what, "error", err)
	}
}

// wakeForDelivery brings a released pod back for a delivery the daemon already has for one of its
// roles and cannot hand over any other way: a notice whose owning architect is released, a
// phase-ended message whose role is (phaseEnded), a hook prompt whose role is (hookPrompt), a kept
// prompt to an agent of a task whose claim is (capPrompt), the message that tells a released
// merger its pull request left the merge queue (mergeQueueRemoval), and a message of a merge
// forward whose role is released (mergeForwardMessage). Every other delivery is an outbox `start`
// or a task, for which the supervise machine already resumes a suspended agent (deliverResuming);
// these publish to a live session instead, so the row's own retry is what waits for the pod, and
// this is what makes the pod come back for it to find. The kept role messages reach its body,
// deliveryWake, through publishKeptToRole, on the claim's one read of their attempt (claimWakeOf).
//
// It answers whether the row must wait for a launch of the claim, and when that launch runs where
// the wake pacing holds it. The row waits for a released claim, which it resumes here, and for a
// claim whose launch the wake pacing has parked over no process, which is what that resume leaves
// while it waits for its turn. The pacing does not exempt the resume (supervise's exemptWake lets
// only an operator's requests through), so over a wave it can wait more than an hour, the machine
// holding the claim launching with no process and its view naming the waiting wake (supervise's
// waitOnMachine, ClaimView.WakeWaiting). The row waits through that park because a kept role
// message published then would be kept for the listener's one hour from that publish, which can
// end before the pod starts. So a waiting wake that starts a process (supervise.StartsProcess) over
// a claim that records no process holds the row until the launch runs, whichever launch it is. A
// relaunch parked over a process the claim still records holds nothing: the machine keeps that
// claim's state, and its live session can take the publish now.
//
// For such a park it answers the wake's turn as well (supervise.WakeWaiting.At), and each caller
// returns the wait parkedWait builds from it: the row runs again at the turn, or parkedWakeBound
// on when that comes first, and reads the claim again then. The turn lives only in the machine's
// memory, and the park can end before it — an operator's request, a restart or a suspension
// (parkedWakeBound says how) — so a row that slept to the turn could publish long after the pod
// came back and would hold that pod from idle release the whole time; the bound caps what such an
// early end costs. A row that climbed its backoff instead would try again every 64 s and log a
// Warn at every attempt from the seventh (settle), about once a minute for as long as the turn is
// away; this wait is routine (routineWaiting), so its attempts stay at debug. A turn already past
// when the row settles — the row ran a moment before the machine's own timer — is the backoff's
// (retry). A released claim this call resumes answers no turn, even where the resume parks: the
// row waits on its backoff, and its next attempt reads the park.
//
// A released claim is not woken while any release of its issue still stands, whether or not that
// release has recorded this role (store.Store.TakeDeliveryWake). The resume here runs in process,
// so it does not wait for the release's teardown as a workflow wake's `start` does (record's
// outboxInOrder), and it would launch the role in the pod the teardown is about to take. The
// role's record on the mark comes too late to tell: the release's stop suspends the claim as
// `released` first and records the role after it, in a transaction of its own (store's
// ReleaseSuspendedClaim). A wake in that gap would resume the role, and the record would then make
// the release pass over that wake (store's releaseOvertaken) and tear the pod down under it. The
// store reads the mark under the take's own lock, in the take's own transaction, so nothing comes
// between the read and the take. While a mark stands, the call takes nothing and answers, as its
// error, a routine wait of deliveryWakeInRelease (routineWaiting, wait.Until), whose text names
// the release it waits for: the attempts stay at debug, and the text is not the wake pacing's.
// Once the teardown has cleared the mark, the row's next attempt takes the wake against the
// newest release recorded (store.LatestPodRelease): the release the teardown recorded, or the
// release before it where the teardown gave up on its record (recordGivenUp,
// store.Store.SettleUnrecordedRelease). It resumes the role in the new pod. A cancel clears the
// mark too, but it resumes no claim itself. It queues a start for each claim it resumes
// (store.Store.CancelIssueRelease), and the claim reads released until that start runs, though its
// pod never went away. While such a start is queued and the role has no open resume, the call
// takes nothing and answers the same routine wait, whose text names the start: a wake taken then
// would record a resume of a pod that no release took, and the records would count that pod's
// return. The start resumes the role in the same pod, and the row's next attempt finds the claim
// live and publishes. A queued marked merger start holds the delivery even with an open resume:
// it must mark the claim before its first launch (store.SignOffStartQueued). Once that start runs,
// or finishes without acting because the issue left its entry, the delivery retries. Otherwise a
// role with an open resume refuses the take, and the call resumes it below. A claim the cancel did
// not resume is still released with no start queued, and the attempt wakes it in the same pod.
//
// The role's one open resume is what makes the wake one wake however often the row retries, so a
// notice that backs off for ten minutes resumes the claim once. A claim of an issue that has left
// the workflow, or whose tree lingers, is not woken: that pod is a close's to stop. Two exceptions
// are read for the claim itself, not for its pod (wakeableIssue). One is the worker of an open
// production check that waits between looks (workflow.CheckWakeOf). The other is a claim a retro
// after a close holds the pod for (retroHoldsClaim): that retro's agent, and its tree root's
// architect, which the workflow's own wake brings back too. An open check keeps the pod eligible
// for release (pods.InWorkflowNotLingering), and that makes no other claim of the issue wakeable.
// An outbox with no supervisor — a test's, which supervises nothing — wakes nothing: there is no
// machine to read a claim's state from.
//
// mark is the pause that held the row the wake is for (record.OutboxRow.HeldByPause), 0 for a row
// no pause held: the resume writes it on every row its pause holds, whatever the row's kind or due
// time. The store reads which pause holds the wake with it (store.PodRecords.PauseOfWake, decision
// 15 of dispatch://INFRA-3759). So a row the pause held, which runs only after the resume, wakes
// its role with a held wake of that pause, and so does a row written after the resume for a role
// that pause stopped, as the workflow's wake of that role is.
//
// The claim is read from the machine's View, which never waits on the decision in flight: a
// machine holds its lock through the runtime call its decision makes, so a read that waited
// would hold the notice and the hook prompt behind a Sandbox relaunch waiting on the
// cluster, which is the defect LEGION-650 fixed in the routing beside this read.
func (r *outbox) wakeForDelivery(ctx context.Context, token claim.Token, detail string, mark int64) (waits bool, turn time.Time, err error) {
	wake, err := r.claimWakeOf(ctx, token)
	if err != nil {
		return false, time.Time{}, err
	}
	return r.deliveryWake(ctx, token, wake, detail, mark)
}

// claimWake is the one read of a claim a delivery row's attempt makes, and what it decides about a
// wake of that claim, for both the rows that wake a released claim (deliveryWake) and the kept role
// messages that wait past their hour only while a wake is coming (keptRoleMessageEnded,
// wakeComing). machine is nil where no claim is supervised, and then nothing else is set.
type claimWake struct {
=======
// claimLaunch is the non-blocking published view of a claim and its parked launch.
type claimLaunch struct {
>>>>>>> theirs
	machine *supervise.Machine
	view    supervise.ClaimView
	// parked is a launch the wake pacing parked over no process (parkedLaunch), due at turn.
	parked bool
	turn   time.Time
}

// claimLaunchOf reads the claim of token (claimLaunch).
func (r *outbox) claimLaunchOf(token claim.Token) claimLaunch {
	if r.supervisor == nil {
		return claimLaunch{}
	}
	machine, found := r.supervisor.Machine(token)
	if !found {
		return claimLaunch{}
	}
<<<<<<< ours
	machine, issue, held := wake.machine, wake.issue, wake.view
	// The take's line is a hook of its commit. The resume below is not: it is order-sensitive and
	// runs after the commit, so a take whose outcome is unknown fails the row, and the row's retry
	// meets the open resume the take recorded and resumes the claim (the refused branch below).
	// A start of the role is looked for at the generation it serves (record.Issue.GenerationOf), the
	// one every writer of a start puts on its row: the tree's run for a root's architect.
	var took store.DeliveryWake
	if err := store.Transact(ctx, r.trees.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if took, err = r.trees.TakeDeliveryWake(ctx, r.project, issue.Key, token, held.Role, issue.GenerationOf("start", held.Role), r.now().UTC(), mark); err != nil || !took.Taken {
			return err
		}
		pg.OnCommit(ctx, func() {
			r.log.Info("wake: a released pod is coming back for a delivery the daemon holds for one of its roles",
				"issue", issue.Key, "role", held.Role, "detail", detail)
		})
		return nil
	}); err != nil {
		return false, time.Time{}, err
	}
	if took.InRelease {
		return false, time.Time{}, routineWaiting{err: wait.Until(r.now().UTC().Add(deliveryWakeInRelease),
			fmt.Sprintf("a wake for %s waits for the release of %s's pod to finish", detail, issue.Key))}
	}
	if took.StartQueued {
		return false, time.Time{}, routineWaiting{err: wait.Until(r.now().UTC().Add(deliveryWakeInRelease),
			fmt.Sprintf("a wake for %s waits for the start queued for %s's %s to run", detail, issue.Key, held.Role))}
	}
	// The record no longer holds the claim released: a start resumed it, or a path took it over,
	// after the machine's view above. The row waits on its backoff and reads the claim again.
	if took.NotReleased {
		return true, time.Time{}, nil
	}
	taken := took.Taken
	// A wake the role's open resume refused is a pod already on its way back — unless no resume
	// of that claim ever ran. This take commits before the resume it leads to, and that resume is
	// in process rather than a row of the take's own transaction (the workflow's wakes queue a
	// `start`, this one calls the machine), so a resume refused by the store, or a daemon that
	// restarted between the two, would leave the claim released with the role's resume open —
	// and that open resume would then refuse every later wake of the role for as long as the
	// issue lives, since only a release closes one and a pod fully released is never released
	// again. So the claim is read again here, and one that is still not running is resumed
	// whatever took the wake: resuming is idempotent — the machine serializes on its own lock and
	// a claim already running is left alone (supervise's RequestRuleResume) — so the wake that
	// meets a stuck resume heals it rather than reading it as a pod coming back.
	reason := "a wake for " + detail
	if !taken {
		if !machine.View().Released() {
			return true, time.Time{}, nil
		}
		reason = "a wake for " + detail + ", whose resume the record already held open"
		r.logRefusedByOpenResume(issue.Key, held.Role, detail, took)
	}
	if err := machine.Handle(ctx, supervise.RequestRuleResume{Claim: token, Reason: reason}); err != nil {
		return false, time.Time{}, fmt.Errorf("wake claim %s for %s: %w", token, detail, err)
	}
	return true, time.Time{}, nil
}

// wakeableIssue reads issue key and whether its released claim token can be woken. A live
// workflow qualifies normally. After a close, only the worker of an open check's inter-look
// wait or a claim an eligible retro uses qualifies. No other role is revived.
func (r *outbox) wakeableIssue(ctx context.Context, key string, token claim.Token) (record.Issue, bool, error) {
	issue, err := r.issue(ctx, key)
	if err != nil {
		return record.Issue{}, false, err
	}
	root, err := r.root(ctx, issue)
	if err != nil {
		return record.Issue{}, false, err
	}
	if root == nil {
		return issue, false, nil
	}
	live := pods.InWorkflowNotLingering(issue.Standing(), root.Standing(), record.OutOfWorkflow)
	if !live {
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			check, err := workflow.CheckWakeOf(ctx, r.records, tx, issue, token, time.Time{})
			live = check != nil
			return err
		}); err != nil {
			return record.Issue{}, false, err
		}
	}
	if !live {
		if live, err = r.retroHoldsClaim(ctx, issue, token); err != nil {
			return record.Issue{}, false, err
		}
	}
	return issue, live, nil
}

// retroHoldsClaim is whether a retro after a close holds issue's pod for its released claim token
// (pods.Standing.RetroHolds): token is the agent of the issue's open retro after its close, which
// an idle release took once its turn ended, or the architect of a tree root while its tree takes the
// wake of a retro's finding (a retro after the close of an issue of the tree open, or the last one
// ended within the hour Envoy keeps the finding's message), for the finding that retro sends it. It
// is the rule the workflow's wake of a released claim reads (workflow.RetroWakeOf), read here in a
// transaction of its own at the outbox's clock, so the wake of a delivery the daemon holds and a
// listener's wake bring the same claims back. Any other released claim of a closed issue, or of a
// lingering tree, is not held.
func (r *outbox) retroHoldsClaim(ctx context.Context, issue record.Issue, token claim.Token) (bool, error) {
	var holds bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		run, architect, err := workflow.RetroWakeOf(ctx, r.records, tx, issue, token, r.now())
		holds = run != 0 || architect
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether a retro after a close holds the pod of %s for %s: %w", issue.Key, token, err)
	}
	return holds, nil
||||||| base
	machine, issue, held := wake.machine, wake.issue, wake.view
	// The take's line is a hook of its commit. The resume below is not: it is order-sensitive and
	// runs after the commit, so a take whose outcome is unknown fails the row, and the row's retry
	// meets the open resume the take recorded and resumes the claim (the refused branch below).
	// A start of the role is looked for at the generation it serves (record.Issue.GenerationOf), the
	// one every writer of a start puts on its row: the tree's run for a root's architect.
	var took store.DeliveryWake
	if err := store.Transact(ctx, r.trees.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if took, err = r.trees.TakeDeliveryWake(ctx, r.project, issue.Key, token, held.Role, issue.GenerationOf("start", held.Role), r.now().UTC(), mark); err != nil || !took.Taken {
			return err
		}
		store.OnCommit(ctx, func() {
			r.log.Info("wake: a released pod is coming back for a delivery the daemon holds for one of its roles",
				"issue", issue.Key, "role", held.Role, "detail", detail)
		})
		return nil
	}); err != nil {
		return false, time.Time{}, err
	}
	if took.InRelease {
		return false, time.Time{}, routineWaiting{err: wait.Until(r.now().UTC().Add(deliveryWakeInRelease),
			fmt.Sprintf("a wake for %s waits for the release of %s's pod to finish", detail, issue.Key))}
	}
	if took.StartQueued {
		return false, time.Time{}, routineWaiting{err: wait.Until(r.now().UTC().Add(deliveryWakeInRelease),
			fmt.Sprintf("a wake for %s waits for the start queued for %s's %s to run", detail, issue.Key, held.Role))}
	}
	// The record no longer holds the claim released: a start resumed it, or a path took it over,
	// after the machine's view above. The row waits on its backoff and reads the claim again.
	if took.NotReleased {
		return true, time.Time{}, nil
	}
	taken := took.Taken
	// A wake the role's open resume refused is a pod already on its way back — unless no resume
	// of that claim ever ran. This take commits before the resume it leads to, and that resume is
	// in process rather than a row of the take's own transaction (the workflow's wakes queue a
	// `start`, this one calls the machine), so a resume refused by the store, or a daemon that
	// restarted between the two, would leave the claim released with the role's resume open —
	// and that open resume would then refuse every later wake of the role for as long as the
	// issue lives, since only a release closes one and a pod fully released is never released
	// again. So the claim is read again here, and one that is still not running is resumed
	// whatever took the wake: resuming is idempotent — the machine serializes on its own lock and
	// a claim already running is left alone (supervise's RequestRuleResume) — so the wake that
	// meets a stuck resume heals it rather than reading it as a pod coming back.
	reason := "a wake for " + detail
	if !taken {
		if !machine.View().Released() {
			return true, time.Time{}, nil
		}
		reason = "a wake for " + detail + ", whose resume the record already held open"
		r.logRefusedByOpenResume(issue.Key, held.Role, detail, took)
	}
	if err := machine.Handle(ctx, supervise.RequestRuleResume{Claim: token, Reason: reason}); err != nil {
		return false, time.Time{}, fmt.Errorf("wake claim %s for %s: %w", token, detail, err)
	}
	return true, time.Time{}, nil
}

// wakeableIssue reads issue key and whether its released claim token can be woken. A live
// workflow qualifies normally. After a close, only the worker of an open check's inter-look
// wait or a claim an eligible retro uses qualifies. No other role is revived.
func (r *outbox) wakeableIssue(ctx context.Context, key string, token claim.Token) (record.Issue, bool, error) {
	issue, err := r.issue(ctx, key)
	if err != nil {
		return record.Issue{}, false, err
	}
	root, err := r.root(ctx, issue)
	if err != nil {
		return record.Issue{}, false, err
	}
	if root == nil {
		return issue, false, nil
	}
	live := pods.InWorkflowNotLingering(issue.Standing(), root.Standing(), record.OutOfWorkflow)
	if !live {
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			check, err := workflow.CheckWakeOf(ctx, r.records, tx, issue, token, time.Time{})
			live = check != nil
			return err
		}); err != nil {
			return record.Issue{}, false, err
		}
	}
	if !live {
		if live, err = r.retroHoldsClaim(ctx, issue, token); err != nil {
			return record.Issue{}, false, err
		}
	}
	return issue, live, nil
}

// retroHoldsClaim is whether a retro after a close holds issue's pod for its released claim token
// (pods.Standing.RetroHolds): token is the agent of the issue's open retro after its close, which
// an idle release took once its turn ended, or the architect of a tree root while its tree takes the
// wake of a retro's finding (a retro after the close of an issue of the tree open, or the last one
// ended within the hour Envoy keeps the finding's message), for the finding that retro sends it. It
// is the rule the workflow's wake of a released claim reads (workflow.RetroWakeOf), read here in a
// transaction of its own at the outbox's clock, so the wake of a delivery the daemon holds and a
// listener's wake bring the same claims back. Any other released claim of a closed issue, or of a
// lingering tree, is not held.
func (r *outbox) retroHoldsClaim(ctx context.Context, issue record.Issue, token claim.Token) (bool, error) {
	var holds bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		run, architect, err := workflow.RetroWakeOf(ctx, r.records, tx, issue, token, r.now())
		holds = run != 0 || architect
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether a retro after a close holds the pod of %s for %s: %w", issue.Key, token, err)
	}
	return holds, nil
=======
	launch := claimLaunch{machine: machine, view: machine.View()}
	launch.turn, launch.parked = parkedLaunch(launch.view)
	return launch
>>>>>>> theirs
}

// parkedLaunch is whether view's launch is parked by the wake pacing over no process, and that
// launch's turn: the claim is launching, records no process, and its view names a waiting wake
// that starts one (supervise.StartsProcess). A delivery row that publishes to the role's session
// waits through such a park, because a kept role message published then would be kept for the
// listener's one hour from that publish, which can end before the pod starts. A relaunch parked
// over a process the claim still records holds nothing: the machine keeps that claim's state, and
// its live session can take the publish now.
func parkedLaunch(view supervise.ClaimView) (turn time.Time, parked bool) {
	if view.State == supervise.StateLaunching && view.Locator == nil &&
		view.WakeWaiting != nil && supervise.StartsProcess(view.WakeWaiting.Kind) {
		return view.WakeWaiting.At, true
	}
	return time.Time{}, false
}

// parkedWait is the wait of a delivery row whose role's launch the wake pacing has parked over no
// process (parkedLaunch's turn), with text as its message: the row runs again at turn, or
// parkedWakeBound from now when that comes first, and reads the claim again then. A turn already
// past is the backoff's, as every moment a wait.Until names is once it has passed (retry). The
// wait is routine (routineWaiting): the launch's turn ends it, or an earlier end of the park the
// row's next read finds, so nobody has to act on it, and a park of an hour would otherwise be
// logged as a warning at every attempt from the seventh (waitWarnAttempts).
func (r *outbox) parkedWait(turn time.Time, text string) error {
	at := r.now().UTC().Add(parkedWakeBound)
	if turn.Before(at) {
		at = turn
	}
	return routineWaiting{err: wait.Until(at, text)}
}

// forgetIssuePods forgets what the daemon recorded of a finished issue's pods: the decline of a
// release or a close of the pod (store.ForgetIdleDecline), and the record of the disks of the
// issue's pods (store.DeleteIssuePodDisks), which the issue's update rounds read (workOnRoundPod):
// no round of the issue's pods is left to name a role by it. Both records expire together, at the
// end of the issue's work, which is the one event of every caller. A linger and a park keep both,
// because their issue comes back. A runner with no tree store — a test that builds a runner by
// hand for a path of its own — does nothing.
func (r *outbox) forgetIssuePods(ctx context.Context, issue string) {
	if r.trees == nil {
		return
	}
	if err := r.trees.ForgetIdleDecline(ctx, r.project, issue); err != nil {
		r.log.Warn("outbox: could not forget the declined release of a finished issue's pod", "issue", issue, "error", err)
	}
	if err := r.trees.DeleteIssuePodDisks(ctx, issue); err != nil {
		r.log.Warn("outbox: could not delete the record of the disks of the pods of a finished issue", "issue", issue, "error", err)
	}
}
