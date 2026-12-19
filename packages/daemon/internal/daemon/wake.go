package daemon

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	// wakeTickInterval is how often the daemon fires the backstops that came due and warns about
	// the resumes that are stuck. Both are measured in minutes, so a minute is often enough to
	// act within a tick of a due time and rare enough to cost two small queries a minute, and a
	// third, by primary key, in a minute that has a due backstop (fireDueBackstops).
	wakeTickInterval = time.Minute
	// listenerReadyWindow is how fresh the Envoy listener's own `listener_ready` report must be
	// for the daemon to release anything. The listener publishes one at its start and every five
	// minutes after it, so fifteen minutes is three reports' worth of grace and still short
	// enough that a listener that stopped reporting holds release off within one idle period.
	//
	// The gate is R7's and it is one-sided on purpose: a released pod comes back for a role
	// message or an agent message only because the listener reports them, and without a positive
	// signal "the listener sends no reports" and "the listener has nothing to report" are the
	// same silence. A pod released into that silence could sit released with a message waiting
	// for it, so the daemon releases nothing until it has heard the listener.
	listenerReadyWindow = 15 * time.Minute
	// parkedWakeBound is the longest a delivery row waits for a launch the wake pacing parked
	// before it reads the claim again (parkedWait). The turn the pacing gave that launch lives in
	// the machine's memory alone, and the park can end before it: an operator's resume, retry,
	// spawn or task drops the wake and launches at once (supervise's dropWakeFor), a daemon
	// restart loses the wake, and a suspension takes it. The row hears none of these, so a park
	// that ends early costs it up to this long before it publishes, and for as long its queued
	// row holds the pod from idle release (pods.IdleView): five minutes is half the default idle
	// period. Against that, a park that lasts the hour a wave can take costs the row about twelve
	// attempts, each logged at debug, where its backoff's 64 s would make about 57 of them.
	parkedWakeBound = 5 * time.Minute
	// deliveryWakeInRelease is how long a delivery row waits before it reads its role again while
	// a release of its issue's pod still stands or a start of its role is queued (wakeForDelivery).
	// An unconditional merger-start row uses it while a marked start is queued or its first launch
	// is still owed, including one restored at boot (outbox.waitForMarkedMergerStart). A listener's
	// wake report uses the same delay to read a release again (workflow's wakeRetryInRelease).
	// The teardown and starts run on the issue's lanes.
	deliveryWakeInRelease = 30 * time.Second
	// A wake that has not reached the woken role's first turn within workflow.StrandedReleaseWake
	// is the same fact two passes read: this one warns about it and marks it (R5), and the
	// stranded report names its claim (workflow.Stranded), so the bound is that rule's and is
	// not restated here.
)

// clockNow is the daemon's one clock as this runtime reads it (workflowRuntime.now), and the
// wall clock in a runtime a test builds by hand with none.
func (w *workflowRuntime) clockNow() time.Time {
	if w.now == nil {
		return time.Now()
	}
	return w.now()
}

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

// roleMessageWake is the notice core's start of a released role for a message to its topic
// (record.RoleMessage): the wake Envoy's listener reports for a role whose session is gone
// (intake.ListenerWake, ListenerWakeRole), applied through the workflow as its wake consumer applies
// that report (workflow.Engine.Apply). That wake marks the claim for the message, takes the role's
// one open resume, and queues the start row whose task names the wake and what stopped the session,
// a project's pause among them (workflow.WakeTask, decision 16 of dispatch://INFRA-3759). Envoy's
// own report of the kept copy then finds the resume open and wakes nothing a second time, and a
// report that came first leaves this wake nothing to take. The report is not marked Kept: that is
// Envoy's word that it kept a message for a token, which the start of a role that has no claim at
// all (firstMessageWake) rests on, and the core starts no such role. The outbox's own delivery wake
// (wakeForDelivery) resumes a claim with no task: right for a notice the daemon holds itself, wrong
// for a role message, whose woken session would never read that a pause stopped it. An outbox with
// no workflow engine takes no such wake.
func (r *outbox) roleMessageWake(ctx context.Context, token claim.Token, what string) error {
	if r.engine == nil {
		return fmt.Errorf("%s: the outbox holds no workflow engine, so it takes no role message's wake", what)
	}
	report := intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token), At: r.now().UTC(),
		Report: "the outbox's start for " + what}
	return store.Transact(ctx, r.trees.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		result, err := r.engine.Apply(ctx, tx, report)
		if err != nil {
			return fmt.Errorf("%s: the role message's wake of %s: %w", what, token, err)
		}
		if result.Refusal != nil {
			return fmt.Errorf("%s: the workflow refused the role message's wake of %s: %v", what, token, result.Refusal)
		}
		return nil
	})
}

// claimWake is the one read of a claim a delivery row's attempt makes, and what it decides about a
// wake of that claim, for both the rows that wake a released claim (deliveryWake) and the kept role
// messages that wait past their hour only while a wake is coming (keptRoleMessageEnded,
// wakeComing). machine is nil where no claim is supervised, and then nothing else is set.
type claimWake struct {
	machine *supervise.Machine
	view    supervise.ClaimView
	// resume is a released claim, or a tree root's architect its own exit suspended
	// (supervise.Claim.ExitSuspended), of an issue a wake can still reach (wakeableIssue), whose
	// record issue is: a delivery row resumes it (deliveryWake; exitWake for the exit's).
	resume bool
	issue  record.Issue
	// parked is a launch the wake pacing parked over no process (parkedLaunch), due at turn.
	parked bool
	turn   time.Time
}

// claimWakeOf reads the claim of token from its machine's View and decides whether a wake of it
// is to be made or is under way: a released claim of a wakeable issue, a claim its own exit
// suspended of a wakeable issue, or a launch the wake pacing parked. A claim of an issue that has
// left the workflow, or whose tree lingers, is not woken but for wakeableIssue's exceptions: that
// pod is a close's to stop. An outbox with no supervisor — a test's, which supervises nothing —
// reads no claim: there is no machine to read a claim's state from.
func (r *outbox) claimWakeOf(ctx context.Context, token claim.Token) (claimWake, error) {
	if r.supervisor == nil {
		return claimWake{}, nil
	}
	machine, found := r.supervisor.Machine(token)
	if !found {
		return claimWake{}, nil
	}
	wake := claimWake{machine: machine, view: machine.View()}
	if !wake.view.Released() && !wake.view.ExitSuspended() {
		wake.turn, wake.parked = parkedLaunch(wake.view)
		return wake, nil
	}
	issue, wakeable, err := r.wakeableIssue(ctx, wake.view.Issue, token)
	if err != nil {
		return claimWake{}, err
	}
	wake.resume, wake.issue = wakeable, issue
	return wake, nil
}

// wakeComing is whether a wake of the claim wake read is coming or under way, which holds a kept
// role message's row past its hour (keptRoleMessageEnded): a released claim of an issue a wake can
// still reach, which the row's own attempt wakes (deliveryWake), and a claim its own exit
// suspended of such an issue, which that attempt resumes, or a start already queued for the role
// does (exitWake); a launch the wake pacing parked over no process; or a launch under a resume of
// the role that has had no first turn yet (store.Store.OpenPodResume), which a wake opened. The
// first two are claimWakeOf's, the decision deliveryWake acts on, so the two cannot disagree. A
// released claim of an issue that has left the workflow, or whose tree lingers, gets no wake but
// for wakeableIssue's exceptions, and a launch no wake opened is the role starting as any role
// starts, so the hour holds for both: without it, a row of an issue moved out of the workflow would
// be tried about once a minute for as long as the issue stayed out, and its end would never come.
func (r *outbox) wakeComing(ctx context.Context, issue string, wake claimWake) (bool, error) {
	if wake.resume || wake.parked {
		return true, nil
	}
	if wake.view.State != supervise.StateLaunching {
		return false, nil
	}
	_, _, open, err := r.trees.OpenPodResume(ctx, r.project, issue, wake.view.Token)
	return open, err
}

// deliveryWake is wakeForDelivery on the claim's one read of this attempt (claimWakeOf).
func (r *outbox) deliveryWake(ctx context.Context, token claim.Token, wake claimWake, detail string, mark int64) (waits bool, turn time.Time, err error) {
	if wake.parked {
		return true, wake.turn, nil
	}
	if !wake.resume {
		return false, time.Time{}, nil
	}
	if wake.view.ExitSuspended() {
		return r.exitWake(ctx, token, wake, detail)
	}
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
		return false, time.Time{}, r.startQueuedWait(detail, issue.Key, held.Role)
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

// exitWake is deliveryWake for a tree root's architect its own exit suspended, of an issue a wake
// can still reach (claimWake.resume with supervise.Claim.ExitSuspended): the delivery resumes it by
// rule (supervise's RequestRuleResume), which an exit's suspension allows
// (supervise.Claim.RuleMayResume), and the row waits on its backoff until the woken session holds
// its role, as it waits for a released claim coming back. It takes no delivery wake
// (store.Store.TakeDeliveryWake): that pairs a resume with a release, and an exit is none. A resume
// is idempotent, so each attempt of a row that waits for the role makes it again, and a claim
// already running is left alone.
//
// The claim is read again after the resume, since the rule may resume nothing: an operator's or
// the controller's suspension took the claim over after this attempt read it, or the claim records
// a session it does not hold (supervise's resumeByRule). A claim still suspended then gets no line
// and no wait, and the delivery holds as a notice to a suspended root architect holds, so no
// attempt says a role is starting again when it is not.
//
// While a start that brings the role back is queued (store.StartQueuedTx), the call
// resumes nothing and answers, as its error, the routine wait a released claim's delivery answers
// for such a start (startQueuedWait). That start resumes the claim when it runs, and the start a
// wake of the role queued carries a task that tells the role its own exit stopped its session and
// this wake starts it again (workflow's listenerWakeExited, workflow.WakeTask). A resume made here
// first would race that start, which would then find the claim running and finish without acting,
// so the session would start again with no word of why. A start that finishes without acting is
// deleted, and the row's next attempt then resumes the claim. A start a wake queues after this read
// finds the claim running and finishes without acting (the outbox's start executor,
// record.SuperviseRequest.ExitWake), so no stale task reaches the session.
//
// The pause is read before the start. While a project's pause stands (Deps.Paused), nothing is
// resumed and the delivery holds as a notice to a suspended root architect holds: the pause's
// resume is what starts roles again.
func (r *outbox) exitWake(ctx context.Context, token claim.Token, wake claimWake, detail string) (waits bool, turn time.Time, err error) {
	if _, held := supervise.PauseHolding(r.supervisor.deps.Paused, false); held {
		return false, time.Time{}, nil
	}
	var queued bool
	err = store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		queued, err = store.StartQueuedTx(ctx, tx, wake.issue.Key, token, wake.issue.GenerationOf("start", wake.view.Role))
		return err
	})
	if err != nil {
		return false, time.Time{}, fmt.Errorf("wake claim %s for %s: %w", token, detail, err)
	}
	if queued {
		return false, time.Time{}, r.startQueuedWait(detail, wake.issue.Key, wake.view.Role)
	}
	reason := "a wake for " + detail + ", of a role its own exit stopped"
	if err := wake.machine.Handle(ctx, supervise.RequestRuleResume{Claim: token, Reason: reason}); err != nil {
		return false, time.Time{}, fmt.Errorf("wake claim %s for %s: %w", token, detail, err)
	}
	if wake.machine.View().State == supervise.StateSuspended {
		return false, time.Time{}, nil
	}
	r.log.Info("wake: a role its own exit stopped is starting again for a delivery the daemon holds for it",
		"issue", wake.issue.Key, "role", wake.view.Role, "detail", detail)
	return true, time.Time{}, nil
}

// startQueuedWait is the wait of a delivery row whose role waits for a queued start, with detail
// as what the row's wake is for: the row reads its role again deliveryWakeInRelease on. The wait is
// routine (routineWaiting), so its attempts stay at debug: the start's run ends it, and a start
// that fails or waits long logs that itself.
func (r *outbox) startQueuedWait(detail, issue string, role claim.Role) error {
	return routineWaiting{err: wait.Until(r.now().UTC().Add(deliveryWakeInRelease),
		fmt.Sprintf("a wake for %s waits for the start queued for %s's %s to run", detail, issue, role))}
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
}

// parkedLaunch is whether view's launch is parked by the wake pacing over no process, and that
// launch's turn: the claim is launching, records no process, and its view names a waiting wake
// that starts one (supervise.StartsProcess). wakeForDelivery says why a delivery row waits through
// such a park and not through a relaunch parked over a process the claim still records.
func parkedLaunch(view supervise.ClaimView) (turn time.Time, parked bool) {
	if view.State == supervise.StateLaunching && view.Locator == nil &&
		view.WakeWaiting != nil && supervise.StartsProcess(view.WakeWaiting.Kind) {
		return view.WakeWaiting.At, true
	}
	return time.Time{}, false
}

// parkedWait is the wait of a delivery row whose role's launch the wake pacing has parked over no
// process (wakeForDelivery's turn), with text as its message: the row runs again at turn, or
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

// logRefusedByOpenResume says why a delivery wake whose take the role's open resume refused
// resumes a claim that is still released (wakeForDelivery), by whose that open resume is
// (store.DeliveryWake.OpenResumePause) and by whether a wake's own start of the role is queued
// (WakeStartQueued), both read by the take in its own transaction, after the refusal and under
// the lock it holds on the claim's row, so a resume another wake took while that take waited for
// the lock is in them; this does not read either again. One a pause held (its pause, the held
// wake of decision 15
// of dispatch://INFRA-3759) is one of three wakes. The pause's owed launch, and the workflow's
// wake of a role the pause stopped, which store.PodRecords.PauseOfWake gives the pause (the
// listener's report of a role message the pause held, or of a message another session sent the
// role, a CI settlement or a backstop), each queue a start row, and the claim reads released until
// that start runs. An unmarked queued start holds no delivery of a role with an open resume
// (store.Store.TakeDeliveryWake), and the resume wakes every lane at once (projectPause.Resumed),
// so a held delivery of the same role can run first and find it released under the held wake.
// A marked merger start instead holds the delivery until it can mark the claim. The third is the wake
// an earlier delivery row of the role, which the pause held, took after the resume. That row
// resumes the claim in process at once, and the claim reads launching, with no process, while its
// launch waits for its turn in the wake pacing (supervise's parkWake). A later row finds that
// launch and waits for it (parkedLaunch), so it comes here only between the earlier row's take
// and its resume. Nothing is wrong in any of these, and the line says so at Info.
//
// An open resume that no pause holds, whose wake's start is queued, is the workflow's wake taken
// while a release stood, after the release recorded the role (store.PodRecords.TakePodWake). Its
// start waits until the release's teardown row leaves the outbox (record's outboxInOrder), and
// then for its turn on the issue's lane. The delivery takes no wake while the release's mark
// stands, and the teardown clears that mark before its row leaves, so a delivery can meet the open
// resume before that start runs. This is a normal order of the release too, and the line says so
// at Debug.
//
// Any other open resume over a released claim is one whose process never came — a resume the
// store refused after its take committed, or a daemon that stopped between the two — and the line
// says so at Warn: the resume goes ahead either way.
func (r *outbox) logRefusedByOpenResume(issue string, role claim.Role, detail string, wake store.DeliveryWake) {
	if wake.OpenResumePause != 0 {
		r.log.Info("wake: a released role's open resume is its pause's held wake; this wake resumes the role through the wake pacing",
			"issue", issue, "role", role, "detail", detail, "pause", wake.OpenResumePause)
		return
	}
	if wake.WakeStartQueued {
		r.log.Debug("wake: a released role's open resume is a wake whose start is still queued; this wake resumes the role",
			"issue", issue, "role", role, "detail", detail)
		return
	}
	r.log.Warn("wake: a released pod's resume stands open with no process behind it; this wake resumes it",
		"issue", issue, "role", role, "detail", detail)
}

// armBackstops arms the backstops of a release that completed: backstop_minutes from now, for each
// released claim that works an open stored run and gets a backstop (armBackstop, getsBackstop's
// RunOfClaim and StepStands reads), and for the owner of an acceptance, the issue's own architect,
// while the issue stands in accepting (armOwnerBackstop). Any other
// architect gets none — nothing of its own is due, and a sub-architect woken for nothing would
// hold a pod open for the backstop period — and
// neither does a held step or an issue with no step that takes work. Each row records now as its
// arm time, the instant its due time is computed from: the backstop of an issue the daemon records
// as waiting on another issue is measured from it (workflow.WaitSilenceBound, fireDueBackstops).
//
// A worker that owes its phase nothing gets none either (dispatch://INFRA-2746 R1), but for the
// two kinds of claim getsBackstop keeps, which it states. Such a worker is one whose completion of
// the entry is recorded while the issue stays in the phase, as OSSV-732's reviewer's approval
// stood while GitHub held the merge; one a merge forward holds; a merger whose merged pull
// request finished merging; and one behind that entry, or still serving an earlier run of the
// issue. A backstop would wake such a worker every backstop_minutes to do nothing, and each
// release after that wake would arm the next. Any work such a worker gets later comes as a task
// or a message of the daemon's, which wakes the pod once it is sent — the task of the entry it is
// behind, which admission's owed-entry repair sends a claim behind its entry that holds no task of
// the issue's run and phase that no turn has confirmed, the message of a landed merge forward, a
// new phase's start. The two kinds are the claims whose task of the issue's run and phase no turn
// has confirmed, and nothing else sends again: a task of the phase that admission's repair passes
// over, and a task of news alone whose send failed before any turn. The run and the entry a
// worker serves are the ones the owed answer reads (supervise.Claim.ServingAt), so a fresh claim
// whose first task of the run is not yet delivered serves that task's run and entry and owes its
// phase. The release reads no run of the open phase's worker before it asks getsBackstop, which
// reads the whole claim. The release logs the facts it read in place of the row.
//
// It also cancels the backstops the release before this one armed, owed or not: that pod is gone,
// and its backstop has nothing left to bring back. A backstop of an issue that waits for its
// admission slot is armed all the same and wakes no one when it fires (the workflow's
// podBackstopDue): the issue can give its slot back after the release, so the fire is where that
// is read.
//
// A role with an open resume gets none either: a wake of it was taken while this release still
// ran, after the release recorded its claim (store's releaseOvertaken), and that wake's start is
// already bringing it back in the new pod. A backstop for it could never act: it fires on a claim
// that is running by then, or on one whose open resume refuses a second wake. The release's mark
// closed every resume left open before it (store.CloseOpenResumes), so an open resume here is
// such a wake.
func (r *outbox) armBackstops(ctx context.Context, issue record.Issue) error {
	if err := r.trees.CancelPodBackstopsOf(ctx, r.project, issue.Key, ""); err != nil {
		return err
	}
	if r.backstop <= 0 {
		return nil
	}
	if issue.Phase == phase.Accepting {
		return r.armOwnerBackstop(ctx, issue)
	}
	if !slices.ContainsFunc(issue.Running, issue.TakesWork) {
		return nil
	}
	released, err := r.trees.ReleasedClaimsIn(ctx, r.project, issue.Key)
	if err != nil {
		return err
	}
	for _, c := range released {
		if err := r.armBackstop(ctx, issue, c); err != nil {
			return err
		}
	}
	return nil
}

// armBackstop arms c's own backstop while c works an open step and owes work.
func (r *outbox) armBackstop(ctx context.Context, issue record.Issue, c supervise.Claim) error {
	// The released-claim read carries no pending delivery, served entry or update round, which
	// the run and the entry the claim serves are read from (getsBackstop,
	// supervise.Claim.ServingAt), so the claim is read whole in the transaction that reads its
	// step's record.
	var facts pods.IdleClaim
	var verdict backstopVerdict
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		whole, err := store.ClaimTx(ctx, tx, c.Token)
		if err != nil {
			return err
		}
		facts, verdict, err = getsBackstop(ctx, r.records, tx, issue, whole)
		return err
	}); err != nil {
		return fmt.Errorf("read whether %s's %s gets a backstop before arming one: %w", issue.Key, c.Role, err)
	}
	switch verdict {
	case backstopNotStepsWorker:
		r.log.Info("wake: the release of an issue's pod arms no backstop: the claim does not work the step", "issue", issue.Key, "role", c.Role, "claim", c.Token)
		return nil
	case backstopNotOwed:
		r.log.Info("wake: the release of an issue's pod arms no backstop for an open step's role, which owes that step nothing and holds no task of its run and phase, of its row's entry, of an earlier one or of no entry, that no turn has confirmed",
			"issue", issue.Key, "role", c.Role, "claim", c.Token, "serving", facts.ServingGeneration, "generation", issue.Generation,
			"completed", facts.RowCompleted, "merge_forward_held", facts.MergeForwardHeld,
			"merged", facts.MergedInMerging, "entry", facts.ServingEntry, "row_entry", facts.RowEntry)
		return nil
	}
	return r.armReleasedBackstop(ctx, issue.Key, c.Token, c.Role,
		"wake: the release of an issue's pod arms no backstop: a wake is already bringing its open step's role back",
		"wake: the release of an issue's pod arms the backstop of an open step's worker")
}

// armOwnerBackstop arms the backstop of the owner of issue's acceptance, the issue's own
// architect (record.OwnerClaim), where the release left its claim released: the owner's
// acceptance waits on it, and nothing else wakes a released owner whose acceptance's notices
// reached no turn. Its fire tells the owner the acceptance and wakes it only where the owner is
// silent by the rule the periodic pass reads, and arms it again where that silence's bound ends
// otherwise (workflow's ownerBackstopFired). A claim with an open resume gets none, as a worker's
// does not.
func (r *outbox) armOwnerBackstop(ctx context.Context, issue record.Issue) error {
	owner, err := record.OwnerClaim(issue)
	if err != nil {
		return nil
	}
	released, err := r.trees.ReleasedClaimsIn(ctx, r.project, issue.Key)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(released, func(c supervise.Claim) bool { return c.Token == owner }) {
		return nil
	}
	return r.armReleasedBackstop(ctx, issue.Key, owner, claim.RoleArchitect,
		"wake: the release of an issue's pod arms no backstop: a wake is already bringing the owner of its acceptance back",
		"wake: the release of an issue's pod arms the backstop of the owner of its acceptance")
}

// armReleasedBackstop arms the backstop of token on issue, due backstop_minutes after the outbox's
// now, and logs armedLine; where a wake is already bringing that role back (an open resume, which
// refuses a second wake), it arms none and logs resumedLine. It is the one arm of a released
// claim's backstop, a phase worker's (armBackstops) and an owner's (armOwnerBackstop).
func (r *outbox) armReleasedBackstop(ctx context.Context, issue string, token claim.Token, role claim.Role, resumedLine, armedLine string) error {
	if _, _, open, err := r.trees.OpenPodResume(ctx, r.project, issue, token); err != nil || open {
		if open {
			r.log.Info(resumedLine, "issue", issue, "role", role)
		}
		return err
	}
	armed := r.now().UTC()
	due := armed.Add(r.backstop)
	r.log.Info(armedLine, "issue", issue, "role", role, "due", due.Format(time.RFC3339))
	return r.trees.ArmPodBackstop(ctx, store.PodWakeBackstop{Project: r.project, Issue: issue, Claim: token, Role: role, ArmedAt: armed, DueAt: due})
}

// backstopVerdict is getsBackstop's answer: whether a released or pause-stopped claim of an open
// phase's role gets a backstop, or which of the two rules refused it.
type backstopVerdict uint8

const (
	// backstopArmed: the claim works the step and owes its phase or holds an unconfirmed task.
	backstopArmed backstopVerdict = iota
	// backstopNotStepsWorker: another claim works the role's step, so no step facts were read.
	backstopNotStepsWorker
	// backstopNotOwed: the claim works the step, owes it nothing and holds no unconfirmed task.
	backstopNotOwed
)

// getsBackstop reads the claim's open stored run. A sibling claim of the same role cannot
// borrow its task, entry or phase. A claim gets a backstop when it owes that run's completion
// (record.PhaseOwed), or it is of one of the two kinds of claim that owe nothing and
// still get one: a claim that holds a task of the issue's run and phase that no turn has
// confirmed, of its row's entry, of an earlier one or of no entry, while it is behind its entry
// or still serves an earlier run of the issue (holdsUndeliveredEntryTask), and a claim that holds
// a task of news alone of the issue's run and phase that no turn has confirmed, whatever it owes
// and whatever entry it serves (holdsUndeliveredNewsTask). It is the one statement of that rule
// in code, which docs/kubernetes.md's restatements name, and those two functions are the one
// statement of the terms of each kind. It reads the run and the entry c serves as the owed answer
// and the reminder hold read them (supervise.Claim.ServingAt, through pods.IdleClaim.ReadServing),
// so a fresh claim whose first task of the issue's run is not yet delivered serves that task's run
// and entry and owes its phase, and a claim kept across a new run of its issue whose first task of
// that run is not yet delivered still serves the earlier run. It reads, through tx as the idle
// view reads them (record.FillIdleClaimsAt), the worker's run entry or the architect's own
// phases-row entry, whether the role's row records its completion, whether a merge forward holds
// its role (at step, read of issue's running steps, the worker the hold reaches:
// record.MergeForwardHolds), and whether that pull request is merged while the issue stands in
// merging. It answers those facts beside the verdict, for the line of a caller that arms nothing.
// c is the whole claim (store.ClaimTx), since the run and the entry it serves are read from its
// pending delivery, the run and the entry it last served and its update round, and the task it
// holds, of either kind, is that pending delivery.
//
// Each writer of an open phase's backstop asks it before it arms one, and none of them reads the
// run c serves before it asks, so all four hold the worker to one rule, its run included: a
// release (armBackstops), a pause's stop (projectPause.stopTx), a cancel of a release while the
// project is paused (outbox.cancelRelease) and a workspace check's decline of a release while the
// project is paused (outbox.declineRelease), the last two through store.ReleaseCancelPause's
// GetsBackstop, which outbox.pausedCancel sets for both. Each hands it the claim with the pending
// delivery the store holds: the release, the cancel and the decline read the claim whole
// (store.ClaimTx), and the stop hands it the claim it writes, with that delivery, in the same
// transaction.
func getsBackstop(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue,
	c supervise.Claim) (pods.IdleClaim, backstopVerdict, error) {
	generation := issue.Generation
	run, found, err := records.RunOfClaim(ctx, tx, issue.Key, generation, c.Token)
	if err != nil || !found || run.Mark != record.RunOpen || run.Ref.Generation() != generation {
		return pods.IdleClaim{}, backstopNotStepsWorker, err
	}
	at, known := run.Phase()
	if !known {
		return pods.IdleClaim{}, backstopNotStepsWorker, nil
	}
	stands, err := records.StepStands(ctx, tx, issue.Key, generation, c.Token, at)
	if err != nil || !stands {
		return pods.IdleClaim{}, backstopNotStepsWorker, err
	}
	facts := []pods.IdleClaim{{Token: c.Token, Role: run.Role,
		WorkTask: run.Ref.Task().String(), WorkRole: run.Role, WorkPhase: at}}
	facts[0].ReadServing(c, generation, at)
	if err := record.FillIdleClaimsAt(ctx, records, tx, issue, at, facts); err != nil {
		return pods.IdleClaim{}, backstopNotOwed, err
	}
	f := facts[0]
	owes := record.PhaseOwed(f.ServingGeneration, generation, f.ServingEntry, f.RowEntry, f.RowCompleted,
		f.MergeForwardHeld, f.MergedInMerging)
	if !f.WaitStanding && (owes || holdsUndeliveredEntryTask(c, f, at, generation) || holdsUndeliveredNewsTask(c, at, generation)) {
		return f, backstopArmed, nil
	}
	return f, backstopNotOwed, nil
}

// holdsUndeliveredEntryTask is whether c is of the first of the two kinds of claim that owe their
// phase nothing and still get the backstop (dispatch://INFRA-2746 R1), whose second kind is
// holdsUndeliveredNewsTask's: "a claim that holds a task of the issue's run and phase that no
// turn has confirmed, of that entry, of an earlier one or of no entry, while the claim is
// behind its entry or still serves an earlier run of the issue, unless its completion is
// recorded, a merge forward holds its role or its merged pull request is finishing its merge." A
// send can fail before any turn and then waits for the claim to come back (supervise's
// delivery). A relaunch of a failed or retired worker keeps the task of an earlier entry that it
// still holds, unless the new entry starts another plan task in the same run (keepsStartTask,
// supervise.Delivery.SupersededByPlanTask). A task of no entry is a resume task
// (workflow.Engine.ResumeTask) or a task of news alone (supervise.Delivery.NewsOnly),
// which names the issue's run and phase too. This kind does not count a task of news alone, which
// is no task of the phase (supervise.Delivery.StillWorked excludes it); the second kind does
// (holdsUndeliveredNewsTask). The daemon sends the resume task with no entry, to a ready worker
// that holds its issue's phase with no work pending (supervise.HoldsWork, workflow's
// readyWorkerTask), to a silent phase worker (workflow's repairSilence) and to a suspended owner
// that the boot resumes (workflow's startSuspendedOwner). Each of these three functions sends the
// resume task only to a claim level with the entry its phases row names. A claim behind that
// entry gets that entry's task instead (workflow's sendOwedEntry). A claim that still serves an
// earlier run is a live claim kept across a new generation of its issue whose first task of the
// new run is not yet delivered: the run it serves (supervise.Claim.ServingAt, which reads the run
// it was left serving for a claim that has retired one) is that earlier run, so the owed answer
// says it owes nothing. A fresh claim whose first task is not yet delivered is no such claim: it
// serves that task's run and entry (supervise.Claim.ServingAt) and owes its phase. Admission's
// owed-entry repair passes over every claim that holds a task of the issue's run and phase that
// it still works, of whatever entry and whatever run the claim was left serving (admit's owedOf,
// which reads supervise.Delivery.StillWorked), so the backstop is then the one wake that brings
// the pod back for that delivery. at is the phase the issue stands at,
// generation its run, and f what getsBackstop read of c's role. The reminder hold takes no such
// exception (workflow's IdleRelease): a claim behind its entry, or still serving an earlier run,
// is reminded of nothing.
//
// c holds such a task while its pending delivery is one it still works as the task of the
// issue's run in that phase, read as admission's repair reads it (supervise.Delivery.StillWorked),
// while the entry c serves (f.ServingEntry) is behind the one c's role's phases row stands on
// (f.RowEntry), or c still serves an earlier run of the issue (a run f.ServingGeneration names
// below generation), whatever entry it serves: a kept claim that has served no entry (0, which
// compares with none: record.EntriesDiffer) is behind none, and takes this kind for its run alone.
// Any such task counts, whatever entry it is of: the row's entry, an earlier one or none. The rule
// names no bound on that entry, since no task stands above its row's entry: entries only rise
// (record.PhaseRow.Entry). Every other term of the owed answer's rule still holds such a claim to
// it, read at the issue's run and the row's entry (record.PhaseOwed): the row records no
// completion, no merge forward holds its role and no merged pull request is finishing its merge.
// So a claim whose completion of the row's entry is recorded, or that a merge forward holds, gets
// no backstop for the task it holds either, whatever entry that task is of and whatever run the
// claim serves. A turn that takes a task of the row's entry levels the claim with its row, and
// with the issue's run, and from then on it owes its phase by that rule; once a turn has taken a
// task of an earlier entry or of no entry, the claim is behind its row and holds no such task, and
// admission's repair sends it the row's entry's task.
func holdsUndeliveredEntryTask(c supervise.Claim, f pods.IdleClaim, at phase.Phase, generation uint64) bool {
	p := c.Pending
	behind := record.EntriesDiffer(f.ServingEntry, f.RowEntry) && f.ServingEntry < f.RowEntry
	earlierRun := f.ServingGeneration != 0 && f.ServingGeneration < generation
	return p != nil && p.StillWorked(generation, at, c.State) && (behind || earlierRun) &&
		record.PhaseOwed(generation, generation, f.RowEntry, f.RowEntry, f.RowCompleted, f.MergeForwardHeld,
			f.MergedInMerging)
}

// holdsUndeliveredNewsTask is whether c is of the second of the two kinds of claim that owe their
// phase nothing and still get the backstop (dispatch://INFRA-2746 R1), beside
// holdsUndeliveredEntryTask's: "a claim that holds a task of news alone (NewsOnly) of the issue's
// run and phase that no turn has confirmed, whatever it owes and whatever entry it serves; a news
// task that is confirmed, or that is of another run or another phase, gets none." The
// daemon sends such news to a claim level with its row's entry whatever that claim completed, such
// as a reviewer whose approval stands while GitHub holds the merge (record.NewsClaimTakes). A send
// that fails before any turn leaves it waiting for the claim to come back, and neither the news
// reconcile, which passes over a claim that holds an untaken task (record.HoldsUntakenTask), nor
// admission's repair, nor the silence sweep sends it again, so for a claim level with its row's
// entry the backstop is the one wake that delivers it. For a claim behind its entry, admission's
// owed-entry repair also sends that entry's task in the news task's place, which wakes the pod
// (supervise's Machine.supersedes), and the backstop costs one wake more there. The reminder hold
// takes no such exception either (workflow's IdleRelease).
//
// c holds such a task while its pending delivery is a task of the issue's run generation and of
// the phase at (supervise.HoldsTaskOf, which passes over the daemon's own delivery of a
// relaunch's record, a delivery that carries no run and no phase), of news alone
// (supervise.Delivery.NewsOnly), that no turn has confirmed. No term of the owed answer's rule is
// read here (record.PhaseOwed): a recorded completion, a merge forward that holds the role, a
// merged pull request that finished its merging and the entry c serves leave such a claim its
// backstop. The first kind does not read this task (supervise.Delivery.StillWorked excludes it).
func holdsUndeliveredNewsTask(c supervise.Claim, at phase.Phase, generation uint64) bool {
	p := c.Pending
	return supervise.HoldsTaskOf(p, generation, at) && p.NewsOnly && p.ConfirmedAt.IsZero()
}

// getsBackstop is the package function of that name as the store asks it of a released role that
// a cancel or a decline of a release stops for a pause (store.ReleaseCancelPause.GetsBackstop, set
// by pausedCancel for outbox.cancelRelease and outbox.declineRelease), through the outbox's
// records. It reads the full issue and then the claim's canonical run in the same transaction.
func (r *outbox) getsBackstop(ctx context.Context, tx pgx.Tx, at phase.Phase, generation uint64, c supervise.Claim) (bool, error) {
	issue, err := r.records.Issue(ctx, tx, c.Issue)
	if err != nil || issue == nil {
		return false, err
	}
	if issue.Generation != generation {
		return false, nil
	}
	_, verdict, err := getsBackstop(ctx, r.records, tx, *issue, c)
	return verdict == backstopArmed, err
}

// takeOverRelease is what every path that suspends, stops or closes a claim does to a pod that
// was released. It drops only the stopped claim's own backstop. Issue and tree closes name no
// claim and drop every backstop because the issue's work is over.
//
// A runner with no tree store does nothing here. Every runner the daemon builds has one
// (newOutbox), so this is the test that builds a runner by hand for a path of its own, as the
// zero clock and the zero design gate are; such a runner has released no pod, so there is
// nothing of a release to take over.
func (r *outbox) takeOverRelease(ctx context.Context, issue string, token claim.Token) {
	if r.trees == nil {
		return
	}
	if err := r.trees.CancelPodBackstopsOf(ctx, r.project, issue, token); err != nil {
		r.log.Warn("wake: could not forget the wakes of a pod another path took over", "issue", issue, "claim", token, "error", err)
	}
}

// forgetIdleRelease takes a released pod's issue over and forgets the decline of an idle release
// of it (store.ForgetIdleDecline): the issue is done, or its tree is closing, so no idle release of
// its pod is coming. It deletes the record of the disks of the issue's pods too
// (store.DeleteIssuePodDisks), which the issue's update rounds read (workOnRoundPod): no round of
// the issue's pods is left to name a role by it. Both records expire together, at the end of the
// issue's work, which is the one event of every caller, so a change to the idle release here must
// keep the delete of the disks' record. A linger and a park keep both, because their issue comes
// back. A runner with no tree store does nothing, as takeOverRelease says.
func (r *outbox) forgetIdleRelease(ctx context.Context, issue string) {
	r.takeOverRelease(ctx, issue, "")
	if r.trees == nil {
		return
	}
	if err := r.trees.ForgetIdleDecline(ctx, r.project, issue); err != nil {
		r.log.Warn("wake: could not forget the declined idle release of a finished issue", "issue", issue, "error", err)
	}
	if err := r.trees.DeleteIssuePodDisks(ctx, issue); err != nil {
		r.log.Warn("wake: could not delete the record of the disks of the pods of a finished issue", "issue", issue, "error", err)
	}
}
