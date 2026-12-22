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
// and the resumes that are stuck (wakePass), which wait while the project release holds every
// start. The arm writes rows and starts nothing, so it runs under that hold too.
func (w *workflowRuntime) wakeTick(ctx context.Context, now time.Time, first bool) {
	if first {
		w.armMissedOwnerBackstops(ctx, now)
	}
	w.wakePass(ctx, now)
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

// wakePass is the part of a tick of the wakes (wakeTick) that the project release holds: the
// backstops due at now fired, and the stuck resumes warned about. While the project release holds
// every start it does nothing: a backstop that comes due waits in its table, unfired, until the
// first pass after the mark is cleared — the first pass of the daemon's next boot, which reads
// every row due by then (fireDueBackstops), or the next pass of this process when the release's
// record did not commit and unmark cleared the mark — and a resume the release's hold keeps from
// its first turn is no stuck pod to warn about.
func (w *workflowRuntime) wakePass(ctx context.Context, now time.Time) {
	if w.releaseMark.held() {
		return
	}
	w.fireDueBackstops(ctx, now)
	w.warnStuckResumes(ctx, now)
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
		if err := r.armOwnerBackstop(ctx, issue); err != nil {
			return err
		}
	}
	ordinary := issue.Phase != phase.Accepting && slices.ContainsFunc(issue.Running, issue.TakesWork)
	released, err := r.trees.ReleasedClaimsIn(ctx, r.project, issue.Key)
	if err != nil {
		return err
	}
	for _, c := range released {
		if err := r.armBackstop(ctx, issue, c, ordinary); err != nil {
			return err
		}
	}
	return nil
}

// armBackstop arms c's own backstop while c works an open step and owes work.
func (r *outbox) armBackstop(ctx context.Context, issue record.Issue, c supervise.Claim, ordinary bool) error {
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
	if !ordinary && !facts.WorkAuxiliary {
		return nil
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
// in code, which docs/kubernetes/idle-release.md's restatements name, and those two functions are the one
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
	run, at, works, err := openStepRun(ctx, records, tx, issue.Key, generation, c.Token)
	if err != nil || !works {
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

// openStepRun is the run token's claim works at an open step of issue's run generation, and that
// step's phase: the run the claim runs or last ran there (record.Store.RunOfClaim) is open and of
// that run, its kind and role name a phase, and its step still stands at that phase
// (record.Store.StepStands). works is false for a claim that works no such step: one whose step
// has ended, one whose run is of an earlier run of the issue, and one that ran no step of it. It is
// the statement of that rule for a released or pause-stopped claim's backstop (getsBackstop), which
// asks whether a claim works its issue now.
func openStepRun(ctx context.Context, records record.Store, tx pgx.Tx, issue string, generation uint64,
	token claim.Token) (run record.Run, at phase.Phase, works bool, err error) {
	run, found, err := records.RunOfClaim(ctx, tx, issue, generation, token)
	if err != nil || !found || run.Mark != record.RunOpen || run.Ref.Generation() != generation {
		return record.Run{}, "", false, err
	}
	at, known := run.Phase()
	if !known {
		return record.Run{}, "", false, nil
	}
	stands, err := records.StepStands(ctx, tx, issue, generation, token, at)
	if err != nil || !stands {
		return record.Run{}, "", false, err
	}
	return run, at, true, nil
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
