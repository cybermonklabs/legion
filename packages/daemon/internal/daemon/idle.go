package daemon

import (
	"context"
	"fmt"
	"iter"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// idleTickInterval is how often the daemon decides every pod of its project: the release of a pod
// no claim owns and the close of a pod whose issue left the workflow. One read per issue is three
// small queries, so a minute is often enough to act within a tick of the quiet period passing and
// rare enough to cost nothing.
const idleTickInterval = time.Minute

// podQuietPeriod is how long a pod no claim owns, or the pod of a child that left the workflow,
// must have recorded nothing before the pod pass releases or closes it
// (workflow.UnownedPodRelease, workflow.LeftPodClose): long enough that a claim stopped a moment
// ago is not taken with its pod before what stopped it has settled.
const podQuietPeriod = 10 * time.Minute

// issuePods is what the daemon asks a runtime that runs a pod per issue about an issue's pod,
// which is everything about it the daemon's own Postgres does not hold: whether the runtime
// still holds the issue's Sandbox and under what name (sandbox.Runtime.IssueSandbox), which pod
// that Sandbox holds, or that the runtime cannot say (runtime.IssuePodReader), and whether the
// runtime keeps the issue's volume for its next pod (runtime.IssueVolumeReader). It is the one
// test of whether a runtime runs a pod per issue, so every rule that asks it gives one answer: the
// pod pass and its release (attachPodPass, outbox.issueSandboxName), whether an issue holds
// its workspace (workspaceHeldBy) and the rename pass's live-pod rules (bootKeep, podEndKeep).
// The Kubernetes runtime implements it; a runtime that runs no pods implements none of it, and the
// daemon then releases nothing, which is also what `runtime: tmux` wants.
type issuePods interface {
	IssueSandbox(issue string) (name string, present bool)
	runtime.IssuePodReader
	runtime.IssueVolumeReader
}

// Without it, a sandbox.Runtime missing a method fails the rt.(issuePods) checks with no error.
var _ issuePods = (*sandbox.Runtime)(nil)
var _ runtime.IssuePodRoles = (*sandbox.Runtime)(nil)

// podLacksAllRoles is whether rt reads one live pod of issue as built without every role in roles
// (runtime.IssuePodRoles.PodLacks, asked of each role in its own slot and read as its role lack).
// It answers false for no roles, for a runtime that does not read a pod's roles, or where two
// calls name different pods.
func podLacksAllRoles(rt any, issue string, roles []claim.Role) bool {
	podRoles, ok := rt.(runtime.IssuePodRoles)
	if !ok || len(roles) == 0 {
		return false
	}
	var first string
	for i, role := range roles {
		pod, lack := podRoles.PodLacks(issue, claim.Agent(role), role)
		if !lack.Role {
			return false
		}
		if i == 0 {
			first = pod
		} else if pod != first {
			return false
		}
	}
	return true
}

// podRepository is the repository the pod claims run in was built from, as that pod itself
// names it (runtime.Runtime.PodRepository), asked through the claim of claims that records a
// process and has the lowest token. One claim answers for the whole issue: every role of an
// issue runs in that one pod and works the one workspace its fetch cloned. The claim is chosen
// by its token and not by the order claims arrive in, so the update-round sweep asks the pod
// through the same claim whichever list of the issue's claims it holds (supervision.groupDrift).
// It answers "" with no error where no claim records a process.
func podRepository(ctx context.Context, rt runtime.Runtime, claims iter.Seq[supervise.Claim]) (string, error) {
	var pod supervise.Claim
	found := false
	for c := range claims {
		if c.Locator != nil && (!found || c.Token < pod.Token) {
			pod, found = c, true
		}
	}
	if !found {
		return "", nil
	}
	repository, err := rt.PodRepository(ctx, runtime.Known{Claim: pod.Token, Locator: pod.Locator})
	if err != nil {
		return "", fmt.Errorf("ask the pod through the claim %s: %w", pod.Token, err)
	}
	return repository, nil
}

// tickIdle decides every pod of the project on the daemon's own period (idleTickInterval): the
// release of a pod no claim owns, whose every claim is failed, retired or suspended
// (releaseUnownedPods), and the close of the pod of a child that left the workflow while its tree
// runs on (closeLeftPods). It returns at once — running no ticker at all — on a runtime that runs
// no pod per issue (attachPodPass), which has no pod to release.
func (w *workflowRuntime) tickIdle(ctx context.Context) {
	if w.idleStore == nil || w.idleRuntime == nil {
		return
	}
	interval := w.idleTick
	if interval <= 0 {
		interval = idleTickInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.releaseUnownedPods(ctx)
		}
	}
}

// releaseUnownedPods decides each pod of the project that no claim of its issue can use: an
// issue whose every claim is failed, retired or suspended holds a pod no role can take a turn
// in, and the pod's reservation with it (2 CPU and 8 GiB at the defaults), and this is the pass
// that releases it. One issue's failure is logged and the rest are decided: a release is a saving
// and never a correctness step. A start whose pod was built before its role waits on this
// release, and the next pass decides that pod again.
//
// It writes one line saying what the whole pass did — how many issues it decided, how many it
// released and how many it held under each reason — whenever it decided at least one. That line
// is what tells a reader of the daemon's log that this rule ran on a day it released nothing,
// which a release line alone cannot say, and it is what a production check of this rule reads.
// Nothing takes a released issue back out of the candidate answer, since this release changes
// no claim: an issue whose pod it took stands there until a start makes a claim of it live, or the
// issue closes with no open production check or retro after the close using its pod, and every
// later pass reads it again and holds it as unowned_sandbox_gone.
// So a deployment holding released issues pays one line a minute, reading released=0 and those
// holds, and that is what is wanted: the line is the one per-pass record that this rule ran on
// a day it released nothing, which is what its production check reads. Only a pass with no
// candidate at all writes nothing.
func (w *workflowRuntime) releaseUnownedPods(ctx context.Context) {
	// The pods of children that left the workflow under a running tree are pods no claim owns
	// too. The candidate answer below holds an issue out of the workflow, or of a lingering tree,
	// only where an open production check or a retro after the close still uses its pod, and the
	// close pass's answer leaves exactly those out (store.LeftPods): closeLeftPods decides the
	// rest, before this rule's own.
	w.closeLeftPods(ctx)
	// The project is spelled two ways here, and the two are not the same string. The issue
	// records the candidate answer reads carry the Dispatch project key (w.dispatchProject,
	// "LEGION"), while the claims it reads beside them, the release's transaction, the hold
	// records and pod_holds are all keyed on the claim token's spelling (w.projectID,
	// "legion"), which is what ReleaseIdleIssue reads. Store.UnownedPods takes both
	// and says in its own doc comment which is which: the two arguments are not interchangeable
	// and either one in the other's place answers no issue at all.
	issues, err := w.idleStore.UnownedPods(ctx, w.dispatchProject, w.projectID, record.OutOfWorkflowStatuses)
	if err != nil {
		w.log.Warn("unowned release: could not list the project's pods no claim owns", "error", err)
		return
	}
	decided, released := 0, 0
	held := map[string]int{}
	for _, issue := range issues {
		if ctx.Err() != nil {
			return
		}
		decided++
		hold, marked := w.releaseUnownedPod(ctx, issue)
		switch {
		case marked:
			released++
		case hold != workflow.IdleHoldNone:
			// A pod whose decision could not be read at all answers IdleHoldNone and no mark,
			// and is counted under neither: its own warning has already named it.
			held[hold.String()]++
		}
	}
	if decided == 0 {
		return
	}
	holds := make([]string, 0, len(held))
	for reason, count := range held {
		holds = append(holds, fmt.Sprintf("%s=%d", reason, count))
	}
	slices.Sort(holds)
	w.log.Info("unowned release: decided every pod of the project no claim owns",
		"decided", decided, "released", released, "held", strings.Join(holds, ","))
}

// releaseUnownedPod decides one issue's pod under the rule for a pod no claim owns
// (workflow.UnownedPodRelease) and, when the rule releases it, writes the release's one row and
// its mark in one transaction with the view they rest on (store.ReleaseIdleIssue). It answers
// the hold that kept the pod and whether a release was marked, which is what the pass counts.
//
// The issue's Sandbox is read before that transaction, from the runtime's own store of pods, and a
// Sandbox the runtime no longer holds ends the pass here. That order is this rule's own economy,
// not a nicety: this
// release changes no claim, so an issue it has released keeps every claim stopped and stands in
// the candidate answer for ever. Deciding it inside a transaction would cost one
// store.ReleaseIdleIssue a minute for ever. On one deployment, 33 of the project's issues stood in
// that state.
//
// Such a pass still ends an open hold streak of the pod, and reads whether there is one first
// (store.OpenPodHold): a pod with no streak is left alone, since an update that matches no row
// costs a write transaction all the same.
//
// The Sandbox is read again under the transaction's lock, beside the kept volume, and only of a
// pod the rule would release or hold for a read that failed. A release of this pod that was still
// running at the first read can have finished before the transaction read the view: its teardown
// has deleted the Sandbox and cleared its mark, so the view no longer reads the pod as releasing
// (pods.IdleView.Releasing), and this release changes no claim, so nothing in the view says the
// pod is gone. The runtime answers a Sandbox it deleted absent at once
// (sandbox.Runtime.IssueSandbox), so the read under the lock sees that teardown's delete, and the
// rule holds the pod as unowned_sandbox_gone rather than marking a second release of it.
//
// A pod the rule kept that was quiet for the whole quiet period is recorded as a hold
// (recordIdleHold): that is a pod release would have taken and something else stopped. Five of
// this rule's eleven holds are such a hold, and recordableHold is what says which. The release
// itself is recorded where it completes (outbox.releaseIssue).
func (w *workflowRuntime) releaseUnownedPod(ctx context.Context, issue string) (workflow.IdleHold, bool) {
	now := w.clockNow().UTC()
	if _, present := w.idleRuntime.IssueSandbox(issue); !present {
		w.log.Debug("unowned release: the pod is kept", "issue", issue,
			"hold", workflow.IdleHoldUnownedSandboxGone.String())
		holding, err := w.idleStore.OpenPodHold(ctx, w.projectID, issue)
		if err != nil {
			w.log.Warn("unowned release: could not read whether a hold streak of the pod is running",
				"issue", issue, "error", err)
		}
		// There is no view here and so no quiet period to read, and none is needed:
		// IdleHoldUnownedSandboxGone is no hold a deployment reads, so this pass ends the pod's
		// streak whatever the pod was doing.
		w.recordKeptPod(ctx, issue, workflow.IdleHoldUnownedSandboxGone, "", false, holding, now)
		return workflow.IdleHoldUnownedSandboxGone, false
	}
	var decision workflow.IdleDecision
	var quiet, holding bool
	var waiting []pods.PodWaitingStart
	var heldFor string
	var byOperator, byController []string
	podUID := w.runningPod(issue)
	// The mark's line and the wake of its lane are hooks of its commit. The
	// pass counts the release from what ReleaseIdleIssue answers, never from a hook, so a hook the
	// watcher runs later changes no count of a pass. decide can run twice, on the snapshot and
	// again under the lock (store.ReleaseIdleIssue): it sets every value it reports on each call.
	marked, err := w.idleStore.ReleaseIdleIssue(ctx, w.projectID, issue, func(view pods.IdleView) (store.IdleReleaseMark, error) {
		// The read above, before the release, found the Sandbox, and the rule is asked first on
		// that answer, as it is on the pod a decline on record is read against.
		view.PodUID = podUID
		decision = workflow.UnownedPodRelease(view, now, podQuietPeriod, true)
		if decision.TurnsOnKeptVolume() {
			// Two reads of the runtime are made in the decision, and only of a pod the rule would
			// otherwise release with a read or hold for a read that failed, which is rare; the
			// decision that counts makes them under the fact lock. The first asks for the Sandbox
			// again, since a release of this pod can have finished since the read above, and only
			// the runtime can say so (the doc comment above). The rule holds a Sandbox gone now as
			// unowned_sandbox_gone before it reads the volume, so the second read is made only of a
			// Sandbox still there: whether it keeps a volume the issue's next pod mounts, which the
			// release keeps and so needs no read of and holds for no failed one
			// (pods.IdleView.KeptVolume). That answer is a read of the runtime's informer's Sandbox
			// that decodes the claim templates (internal/runtime/sandbox's IssueKeepsVolume), which
			// no pass's tick pays.
			_, present := w.idleRuntime.IssueSandbox(issue)
			view.KeptVolume = present && w.idleRuntime.IssueKeepsVolume(issue, now)
			decision = workflow.UnownedPodRelease(view, now, podQuietPeriod, present)
		}
		since, found := view.QuietSince()
		quiet = found && now.Sub(since) >= podQuietPeriod
		holding = view.Holding
		waiting, heldFor = view.WaitingStarts, view.HeldFor
		byOperator, byController = heldSuspensions(view)
		if !decision.Release {
			return store.IdleReleaseMark{}, nil
		}
		return unownedReleaseRows(view, decision, now)
	}, func(ctx context.Context) error {
		store.OnCommit(ctx, func() {
			// The line that ends this release is the teardown's, and it is the release's one Info
			// line, whoever waits on it; the mark is a Debug line here for that reason.
			w.log.Debug("unowned release: releasing an issue's pod, which no claim of it can use",
				"issue", issue, "idle", podQuietPeriod.String())
			w.wakeOutbox(issue, record.OutboxKindSupervise)
		})
		return nil
	})
	if err != nil {
		w.log.Warn("unowned release: could not decide an issue's pod", "issue", issue, "error", err)
		return workflow.IdleHoldNone, false
	}
	if !marked {
		w.log.Debug("unowned release: the pod is kept", "issue", issue, "hold", decision.Hold.String())
		// A suspension the operator or the controller holds keeps a pod a role's start waits for,
		// a wait nothing ends until the one who suspended the claim acts: the controller is told
		// once for each streak of the hold, at the pass that opens it (HeldFor names no streak of
		// it yet), in the transaction that records that pass's hold (recordHoldAndTell), so the
		// notice and the streak it is told once for are written together or not at all. The hold
		// is one a deployment reads and the pod is quiet, so that record is the one recordKeptPod
		// would write.
		if decision.Hold == workflow.IdleHoldUnownedSuspensionHolds && quiet && len(waiting) > 0 &&
			heldFor != workflow.IdleHoldUnownedSuspensionHolds.String() {
			waiters := unownedPodWaiters(w.idleRuntime, issue, podUID, waiting)
			notice := record.ControllerNotice{Kind: record.PodWaitHeldNotice, Role: waiters[0].role,
				Reason: podWaitHeldWords(issue, waiters, byOperator, byController, podQuietPeriod)}
			if err := w.recordHoldAndTell(ctx, issue, decision.Hold, notice, now); err != nil {
				w.log.Warn("unowned release: could not record a pod a held suspension keeps and tell the controller of it; the next pass tries both again",
					"issue", issue, "hold", decision.Hold.String(), "error", err)
			}
			return decision.Hold, false
		}
		// This rule names one reason per pass and no kinds beside it, so its holds carry no
		// detail, as the teardown's do not.
		w.recordKeptPod(ctx, issue, decision.Hold, "", quiet, holding, now)
		return decision.Hold, false
	}
	return workflow.IdleHoldNone, true
}

// recordHoldAndTell records hold, the hold a pass of the release of a pod no claim owns read on
// issue's pod past the idle period, as recordIdleHold records it with no detail
// (store.RecordPodHoldTx), and queues notice, which tells the controller of the streak that record
// opens, in one transaction on the idle store's pool: both are written or neither. A notice queued
// apart from its streak is told again at the next pass where the record failed, and never where
// the notice failed and the record did not, since that pass reads the streak as told
// (pods.IdleView.HeldFor). A notice of another project's issue is queued by no daemon of this one
// (claim.KeyOfProject, as enqueueOutbox has it), and its hold is still recorded. Each row's lane is
// woken once the transaction commits (projectRecords, store.OnCommit).
func (w *workflowRuntime) recordHoldAndTell(ctx context.Context, issue string, hold workflow.IdleHold, notice record.ControllerNotice, now time.Time) error {
	row, err := record.NewOutboxRow(issue, notice, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("queue the %s notice of %s: %w", notice.Kind, issue, err)
	}
	return store.Transact(ctx, w.idleStore.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if claim.KeyOfProject(w.dispatchProject, issue) {
			if err := w.records.Enqueue(ctx, tx, row); err != nil {
				return fmt.Errorf("queue the %s notice of %s: %w", notice.Kind, issue, err)
			}
		}
		return store.RecordPodHoldTx(ctx, tx, store.PodHold{Project: w.projectID, Issue: issue, Reason: hold.String(), At: now})
	})
}

// heldSuspensions is each claim of view whose suspension holds (pods.IdleClaim.SuspensionHolds), as
// `<role> (<state>)`: those the operator suspended, and those the project's controller suspended.
func heldSuspensions(view pods.IdleView) (byOperator, byController []string) {
	for _, c := range view.Claims {
		if !c.SuspensionHolds() {
			continue
		}
		held := fmt.Sprintf("%s (%s)", c.Role, c.State)
		if c.SuspendedBy == supervise.SuspendedByController {
			byController = append(byController, held)
		} else {
			byOperator = append(byOperator, held)
		}
	}
	return byOperator, byController
}

// unownedPodWaiters is each start of waiting, the starts that wait for issue's pod
// (pods.IdleView.WaitingStarts), with what the pod lacks of it, for the words of a notice
// (podMadeList). The lack is the walk's one rule (startPodLack), read of pod, the pod the runtime
// says the issue's Sandbox holds: its slot, its role or the task branch it runs on, as the runtime
// reads them, each start judged by the role of its step (the zero podPlanRoles: the release reads
// no plan), so a start in a slot of another name than its role is marked as judged without asking
// the plan of its role (podWaiter.unasked), and the notice does not say the deployment defined that
// role. Where the runtime reads nothing of a start, since it cannot say which pod the Sandbox
// holds (pod is "") or reads no lack of the start, the start's lack stays zero, and the notice
// names no cause the runtime did not read (podMadeList).
func unownedPodWaiters(rt any, issue, pod string, waiting []pods.PodWaitingStart) []podWaiter {
	waiters := make([]podWaiter, 0, len(waiting))
	for _, start := range waiting {
		lack := startPodLack(rt, issue, pod, start.Slot, start.Role, start.Branch, podPlanRoles{})
		waiters = append(waiters, podWaiter{role: start.Role, slot: start.Slot, branch: start.Branch, lack: lack, unasked: runtime.OtherSlot(start.Slot, start.Role)})
	}
	return waiters
}

// podWaitHeldWords is what the controller is told of waiters, the waits whose start waits for
// the pod of issue that a held suspension of its claims keeps, for the controller agent in plain
// words: their roles, each once (waiterRoles), and what the pod was made without or before
// (podMadeList). It names each claim by who suspended it: the operator (byOperator) or the
// controller (byController).
func podWaitHeldWords(issue string, waiters []podWaiter, byOperator, byController []string, idle time.Duration) string {
	roles := runtime.JoinRoles(waiterRoles(waiters))
	held := ""
	if len(byOperator) > 0 {
		held += fmt.Sprintf("The operator suspended %s. ", strings.Join(byOperator, ", "))
	}
	if len(byController) > 0 {
		held += fmt.Sprintf("The controller suspended %s. ", strings.Join(byController, ", "))
	}
	return fmt.Sprintf("%s of %s cannot start. The pod of %s was made %s, and no role runs in it. "+
		"The daemon removes such a pod when it has had no activity for %d minutes, but not while the operator or the controller holds a claim of it. "+
		"%sResume or stop that claim. Then the daemon replaces or removes the pod, and %s start in a new pod.",
		roles, issue, issue, podMadeList(waiters), int(idle.Minutes()), held, roles)
}

// closeLeftPods finishes the close of each pod whose issue left the workflow while its tree runs
// on (store.LeftPods, workflow.LeftPodClose). Such a pod stands where something built it again
// after the issue's own close — an operator's resume, task or retry, or the controller's fresh
// session — or where that close never took it. Nothing else takes it: the release of a pod no
// claim owns decides only issues still in the workflow and those whose pod an open production
// check or a retro after the close still uses (store.UnownedPods), which store.LeftPods leaves out.
//
// Each candidate is read against the runtime before anything else, as releaseUnownedPod reads
// it, and one whose Sandbox the runtime does not hold is passed over with no line and no write:
// that is what the issue's close left of nearly every such issue, so it is no hold of anything,
// and the read is the informer's store rather than an API call (sandbox.Runtime.IssueSandbox).
func (w *workflowRuntime) closeLeftPods(ctx context.Context) {
	issues, err := w.idleStore.LeftPods(ctx, w.dispatchProject, w.projectID, record.OutOfWorkflowStatuses)
	if err != nil {
		w.log.Warn("left pod close: could not list the pods of issues that left the workflow", "error", err)
		return
	}
	for _, issue := range issues {
		if ctx.Err() != nil {
			return
		}
		if _, present := w.idleRuntime.IssueSandbox(issue); !present {
			continue
		}
		w.closeLeftPod(ctx, issue)
	}
}

// closeLeftPod decides one such pod (workflow.LeftPodClose) and, when the rule closes it, writes
// the close's rows in one transaction with the view they rest on (store.ReleaseIdleIssue), and
// what follows the close in that transaction too (closedLeftPod), as the release passes write
// theirs. A pod the rule kept that was quiet for the whole quiet period is recorded as a hold, as
// the release pass records its own (recordKeptPod).
//
// A pod the rule would close is read against the runtime again under the transaction's lock, as
// releaseUnownedPod reads again a pod it would release: a close of this pod that was still running
// at closeLeftPods' read can have finished before the transaction read the view. A close of a pod
// with no live claim stops no role and changes no claim, and once its Sandbox suspension has run
// no row of it is left, so nothing in the view says the pod is gone, and the rule would close it
// again: a launcher read of a pod that is gone, which fails and declines a close already done. The
// runtime answers a Sandbox it deleted absent at once (sandbox.Runtime.IssueSandbox), and a
// Sandbox gone at this second read is passed over as closeLeftPods passes over one gone at its
// first, with no line and no write.
func (w *workflowRuntime) closeLeftPod(ctx context.Context, issue string) {
	now := w.clockNow().UTC()
	var decision workflow.IdleDecision
	var quiet, holding bool
	podUID := w.runningPod(issue)
	var gone bool
	// decide can run twice, on the snapshot and again under the lock (store.ReleaseIdleIssue): it
	// sets every value it reports on each call, gone included, so a Sandbox gone at the second
	// read is what the pass reports.
	closed, err := w.idleStore.ReleaseIdleIssue(ctx, w.projectID, issue, func(view pods.IdleView) (store.IdleReleaseMark, error) {
		view.PodUID = podUID
		decision = workflow.LeftPodClose(view, now, podQuietPeriod)
		since, found := view.QuietSince()
		quiet = found && now.Sub(since) >= podQuietPeriod
		holding = view.Holding
		gone = false
		if !decision.Close {
			return store.IdleReleaseMark{}, nil
		}
		if _, present := w.idleRuntime.IssueSandbox(issue); !present {
			gone = true
			return store.IdleReleaseMark{}, nil
		}
		return leftPodCloseRows(view, decision, now)
	}, func(ctx context.Context) error {
		return w.closedLeftPod(ctx, issue, decision, holding)
	})
	if err != nil {
		w.log.Warn("left pod close: could not decide an issue's pod", "issue", issue, "error", err)
		return
	}
	if !closed && !gone {
		w.log.Debug("left pod close: the pod is kept", "issue", issue, "hold", decision.Hold.String(),
			"detail", strings.Join(decision.HoldKinds, ","))
		w.recordKeptPod(ctx, issue, decision.Hold, strings.Join(decision.HoldKinds, ","), quiet, holding, now)
	}
}

// closedLeftPod is what follows the close of a pod whose issue left the workflow, whichever pass
// wrote it, inside the close's own transaction (ctx carries it): the end of the pod's hold streak,
// since whatever kept the pod is over, and, as hooks of the close's commit, one line and the wake
// of the issue's lane, which runs the close's rows. So a close whose reply is lost and that the
// store says committed still says so and still wakes its lane, and a streak that cannot be ended
// fails the close, which the next pass decides again. The row the pass wrote is the workspace check
// alone (leftPodCloseRows), read through a live role where one stands and through the pod's
// launcher where none does, and the line says which: the close follows only where that read finds
// nothing that origin does not hold.
func (w *workflowRuntime) closedLeftPod(ctx context.Context, issue string, decision workflow.IdleDecision, holding bool) error {
	if holding {
		if err := w.idleStore.EndPodHoldStreaks(ctx, w.projectID, issue); err != nil {
			return err
		}
	}
	claims := len(decision.Claims)
	store.OnCommit(ctx, func() {
		if claims > 0 {
			w.log.Info("left pod close: reading the workspace of the pod of an issue that left the workflow while its tree runs on, before its close stops a live role",
				"issue", issue, "idle", podQuietPeriod.String(), "roles", claims)
		} else {
			w.log.Info("left pod close: reading the workspace of the pod of an issue that left the workflow while its tree runs on through the pod's launcher, before its close deletes the disk; no role process runs there",
				"issue", issue, "idle", podQuietPeriod.String(), "roles", claims)
		}
		w.wakeOutbox(issue, record.OutboxKindIssueSuspend)
	})
	return nil
}

// runningPod is the uid of the pod the runtime holds for issue now, read before a pass's
// transaction, and "" where the runtime cannot say
// (runtime.IssuePodReader). The rules read it against a decline's own (pods.IdleView.PodUID): a
// decline taken in another pod ends, since that pod's disk went with it.
func (w *workflowRuntime) runningPod(issue string) string {
	pod, read := w.idleRuntime.IssuePod(issue)
	if !read {
		return ""
	}
	return pod
}

// recordableHold is whether a hold is one a deployment reads as "a release or a close would have
// taken this pod and something stopped it". Ten of workflow's values are not. Four are the close's
// of a left pod:
//   - IdleHoldNone is a release, not a hold;
//   - IdleHoldNotIdle is a pod that is simply not quiet yet, which is every working pod on nearly
//     every tick;
//   - IdleHoldNoPod is an issue the record does not hold under this project, so there is no pod
//     of the workflow's to have kept;
//   - IdleHoldReleasing is this daemon's own act already running on the lane, so recording it
//     would count every act again, once per tick of it.
//
// Six belong to the release of a pod no claim owns: IdleHoldUnownedClaimLive,
// IdleHoldUnownedNoClaim, IdleHoldUnownedSandboxGone, IdleHoldUnownedTreeNotLive,
// IdleHoldUnownedReleasing and IdleHoldUnownedNotIdle. In five of them no pod stands quiet with
// nobody in it: the first names a pod a live claim still holds; the second and the third name an
// issue with no pod at all, one with no claim that ever ran and one whose Sandbox is already gone;
// and the last two name this rule's own release already running and a quiet period that has not
// passed. A row for any of those five would say a pod was kept where nothing was kept.
//
// IdleHoldUnownedTreeNotLive, the fourth, is the one of the six whose pod can stand with nobody
// in it: the issue or its tree root has left the workflow, or one of them lingers, and the close
// that stops that pod has not finished. The candidate answer holds such an issue only where an
// open production check or a retro after the close still uses its pod (UnownedPods), which the
// pod gate reads as the workflow's (pods.InWorkflowNotLingering), so the rule meets this hold only
// where its candidate left the workflow, or its check closed or its retro ended, between that
// answer and the pass's own transaction. The pods of other issues already out of the workflow are
// the close pass's (closeLeftPods, store.LeftPods), which records its own holds. It needs no row:
// the pass's own line counts the hold under unowned_tree_not_live.
//
// The pass that reads one of them ends the pod's streaks instead of recording, which is the one
// place a streak ends outside a hold of another reason.
//
// Every other value is a reason worth a row, the ones that are working as designed
// (background_work, in_turn, delivery_waiting) as much as the ones that are not (unreported,
// unpushed_work, workspace_unread, overtaken, unauthorized): a deployment reads the pass's health
// from which of them it sees, so leaving the healthy ones out would leave it unable to tell a pod
// kept for good reason from one never decided at all. IdleHoldTreeNotLive is recorded too: it
// holds a pod of an issue the workflow has taken out only while a close of that pod is still to
// come or still running (workflow.LeftPodClose) — a tree that lingers, a root out of the workflow,
// an open look of the issue's production check, a role stop or a Sandbox suspension of the issue
// still queued — so a deployment that sees it every tick past a linger's end or a look's bound is
// seeing a close that is stuck.
//
// The second rule's other three — IdleHoldUnownedClaimProcess, IdleHoldUnownedSuspensionHolds
// and IdleHoldUnownedDelivery — are recorded for the same reason: a pod with no live claim can
// hold its reservation (2 CPU and 8 GiB at the defaults) for as long as it stands. A deployment
// that sees one of these every tick is reading
// capacity held by something that is not work. IdleHoldUnownedUnpushedWork is recorded too: its
// pod stands with no live claim because its disk holds work origin does not hold, and the record
// is where an operator finds the pod whose roles must come back to push it.
//
// A project's pause's hold is recorded too (IdleHoldPaused, decision 12 of dispatch://INFRA-3759):
// it is a pod a release or a close would have taken that the pause kept on purpose, and a
// deployment that reads it can tell the capacity a pause holds from capacity nothing holds.
func recordableHold(hold workflow.IdleHold) bool {
	switch hold {
	case workflow.IdleHoldNone, workflow.IdleHoldNotIdle, workflow.IdleHoldNoPod, workflow.IdleHoldReleasing,
		workflow.IdleHoldUnownedClaimLive, workflow.IdleHoldUnownedNoClaim,
		workflow.IdleHoldUnownedSandboxGone, workflow.IdleHoldUnownedTreeNotLive,
		workflow.IdleHoldUnownedReleasing, workflow.IdleHoldUnownedNotIdle:
		return false
	}
	return true
}

// recordKeptPod is the bookkeeping of a pod a pass kept, which is one policy and three passes:
// the close of a left pod (closeLeftPod), the release of a pod no claim owns (releaseUnownedPod),
// and that rule's pass over an issue whose Sandbox the runtime no longer holds, which reads no
// view at all. A pod
// quiet for the whole period under a reason a deployment reads as a hold gets a row of its own
// (recordIdleHold); anything else — a pod that did something inside the period, or a reason no
// deployment reads — ends whatever streak the pod had, so a later pass that does hold it opens
// a new one. A pod with no streak is left alone, since nearly every pass over a working pod is
// that one and an update that matches no row costs a write transaction all the same.
//
// The caller logs its own line first and hands over what it read: the hold and the detail its
// rule names ("" where it names none), whether the pod was quiet for the whole period, and
// whether a streak of it is running.
func (w *workflowRuntime) recordKeptPod(ctx context.Context, issue string, hold workflow.IdleHold,
	detail string, quiet, holding bool, now time.Time) {
	if !quiet || !recordableHold(hold) {
		if holding {
			endIdleHolds(ctx, w.idleStore, w.projectID, issue, w.log)
		}
		return
	}
	recordIdleHold(ctx, w.idleStore, w.projectID, issue, hold, detail, now, w.log)
}

// recordIdleHold records one pass of a pod rule that kept a pod past the quiet period, under
// the rule's own word for the reason and the detail that word leaves out ("" where there is
// none), and ends every streak of that pod under another reason (store.RecordPodHold). It writes
// every hold it is given: the passes read recordableHold before they call (recordKeptPod). Ending
// a streak is recordKeptPod's, which knows whether the pod has one. A record that cannot be
// written is logged and nothing else: the records are a deployment's measurement, and a release
// is a saving, so nothing waits on either.
func recordIdleHold(ctx context.Context, st *store.Store, project, issue string, hold workflow.IdleHold, detail string, at time.Time, log *slog.Logger) {
	if err := st.RecordPodHold(ctx, store.PodHold{Project: project, Issue: issue, Reason: hold.String(), Detail: detail, At: at}); err != nil {
		log.Warn("pod pass: could not record a pod's hold", "issue", issue, "hold", hold.String(), "error", err)
	}
}

// endIdleHolds ends every hold streak of a pod, which is what a pass that reads no hold worth a
// row leaves behind.
func endIdleHolds(ctx context.Context, st *store.Store, project, issue string, log *slog.Logger) {
	if err := st.EndPodHoldStreaks(ctx, project, issue); err != nil {
		log.Warn("pod pass: could not end a pod's hold streaks", "issue", issue, "error", err)
	}
}

// recordPodRelease writes the record of one completed release: the run it released and the moment
// it completed. It is called from the teardown (releaseIssue), the one place the fact that the
// release finished is known.
//
// The record is the release's one-way step too: it names the release's mark (release,
// issue_releases.id; store.Store.RecordPodRelease), and the teardown records the release once the
// runtime has answered, before its own steps that can fail. So a teardown that runs again after
// such a step failed finishes the release, asks the runtime nothing and cannot cancel it
// (store.ReleaseDecision.PodTaken), and its record writes no second row. A step of the runtime
// that fails comes before the record, and the commit of the runtime's read keeps that release
// from being cancelled (store.Store.CommitIssueRelease). A record that cannot be written is
// answered as the teardown's error: the mark stands, and the row runs again on the outbox's
// backoff.
//
// It answers whether this call wrote the record. The release line follows the record's first
// write, so a retry whose record was already written logs no second line.
func (r *outbox) recordPodRelease(ctx context.Context, issue string, release int64, generation uint64) (bool, error) {
	if r.supervisor == nil || r.supervisor.store == nil {
		return true, nil
	}
	_, wrote, err := r.supervisor.store.RecordPodRelease(ctx, store.PodRelease{
		Project: r.project, Issue: issue, Generation: generation, At: time.Now().UTC(), Release: release,
	})
	return wrote, err
}

// releaseHold is the hold a cancel the store decided is recorded under, and the sentence the
// log line carries. The cause is the store's answer and not the row's, so a pod taken up again
// is one reason in the records wherever the release read it. The store names a cause on every
// cancel it decides, and those three are all it names: the pod was given work, the store no longer
// authorizes the release, or the project was paused before the release's workspace check ran
// (store.ReleaseCausePaused: #4115's project pause starts no release). A check that declines the
// release names its own hold (declineRelease).
func releaseHold(cause store.ReleaseCause) (workflow.IdleHold, string) {
	switch cause {
	case store.ReleaseCauseOvertaken:
		return workflow.IdleHoldOvertaken, "the pod was given work after its release was marked"
	case store.ReleaseCausePaused:
		return workflow.IdleHoldPaused, "the project was paused before the release checked its workspace"
	}
	return workflow.IdleHoldUnauthorized, "the store no longer authorizes it"
}

// checkOf is the workspace check of a left pod's close that reads through a live claim of the
// pod, the first the view read, addressed explicitly, keyed and numbered workers included, in the
// pod the pass read the runtime holding (view.PodUID). Every claim of the issue shares the one
// workspace, so any of them reads the same answer.
func checkOf(view pods.IdleView, live []store.ReleasedClaim) (record.IssueWorkspaceCheck, error) {
	told := live[0]
	named, err := record.SuperviseClaimNamed(view.Project, view.Issue, told.Role, told.Token)
	if err != nil {
		return record.IssueWorkspaceCheck{}, fmt.Errorf("name the claim %s's workspace check reads through: %w", view.Issue, err)
	}
	return record.IssueWorkspaceCheck{Tree: view.Tree, Generation: view.Generation,
		TreeGeneration: view.Root.Generation, Role: told.Role, Claim: named, PodUID: view.PodUID}, nil
}

// markRows is the outbox rows of one release's or close's mark as the store writes them
// (store.IdleReleaseMark.Rows), each encoded for issue at now; act names the act, "release" or
// "close", in an error. Every builder of a mark's rows below adds its rows through it.
type markRows struct {
	issue, act string
	now        time.Time
	rows       []store.IdleReleaseRow
}

// add encodes payload as the mark's next row. boundary marks the row the store reads as the
// release's boundary (store.IdleReleaseRow.Boundary).
func (m *markRows) add(payload record.OutboxPayload, boundary bool) error {
	row, err := record.NewOutboxRow(m.issue, payload, m.now)
	if err != nil {
		return fmt.Errorf("encode the %s of %s's %s: %w", payload.OutboxKind(), m.issue, m.act, err)
	}
	m.rows = append(m.rows, store.IdleReleaseRow{Kind: string(row.Kind), Payload: row.Payload, Boundary: boundary})
	return nil
}

// leftPodCloseRows is the close of a pod whose issue left the workflow as outbox rows
// (workflow.LeftPodClose): one row, and no other, the workspace check (record.IssueWorkspaceCheck),
// which queues the stops and the suspension only where its read finds nothing that origin does not
// hold (checkLeftPodWorkspace), since those delete the disk. A close that is Read runs no role to
// read through, so its pod's launcher reads the pod (launcherCheck, with Close: R6 of
// #5285). Other closes address the first live claim through checkOf. Either
// check names the pod the pass read the runtime holding (view.PodUID), which binds its read and
// the suspension a clean read or a person's confirmation lets through (readOtherPod, readPod). No
// release is recorded for these close rows.
func leftPodCloseRows(view pods.IdleView, decision workflow.IdleDecision, now time.Time) (store.IdleReleaseMark, error) {
	var check record.IssueWorkspaceCheck
	if decision.Read {
		check = launcherCheck(view)
		check.Close = true
	} else {
		var err error
		if check, err = checkOf(view, decision.Claims); err != nil {
			return store.IdleReleaseMark{}, err
		}
		check.CloseRoles = decision.Roles()
	}
	check.TurnStart = view.NewestTurnStart()
	rows := markRows{issue: view.Issue, act: "close", now: now}
	if err := rows.add(check, false); err != nil {
		return store.IdleReleaseMark{}, err
	}
	return store.IdleReleaseMark{Generation: view.Generation, Close: true, Rows: rows.rows}, nil
}

// launcherCheck is the workspace check the pod's launcher reads where no role process runs in the
// pod (record.IssueWorkspaceCheck.Launcher, R6 of #5285): of the release of a pod no
// claim owns and, with Close, of the close of a left pod with no live claim. It names no role,
// since no role's shim reads it, and names the pod the pass read the runtime holding, which binds
// the read and the teardown or suspension a clean read lets through (PodUID).
func launcherCheck(view pods.IdleView) record.IssueWorkspaceCheck {
	return record.IssueWorkspaceCheck{Tree: view.Tree, Generation: view.Generation,
		TreeGeneration: view.Root.Generation, Launcher: true, PodUID: view.PodUID}
}

// leftPodStopsAfterCheck is the decision the close's workspace check makes once its read found
// nothing that origin does not hold (checkLeftPodWorkspace): the close's stops and suspension
// (leftPodStopRows) over a view read again in the store's transaction, where the close still
// stands there and no claim started a turn after turnStart, the newest turn start of the pass that
// queued the check (record.IssueWorkspaceCheck.TurnStart, workflow.LeftPodCloseAfterCheck), and no
// rows where it does not. Each stop and the suspension carry turnStart on, so a turn that starts
// after this decision and before the lane runs the stop holds the stop and finishes the suspension
// (record.SuperviseRequest.TurnStart, record.IssueSuspend.TurnStart).
func leftPodStopsAfterCheck(now, turnStart time.Time, pod string) func(pods.IdleView) (store.IdleReleaseMark, error) {
	return func(view pods.IdleView) (store.IdleReleaseMark, error) {
		decision := workflow.LeftPodCloseAfterCheck(view, turnStart)
		if !decision.Close {
			return store.IdleReleaseMark{}, nil
		}
		return leftPodStopRows(view, decision, now, turnStart, pod)
	}
}

// leftPodStopRows is the close itself, the rows that issue's departure wrote (the workflow's leave):
// one `suspend` supervise row per live claim, at the issue's generation, which suspends the claim
// for the daemon with its session kept, and then the issue's Sandbox suspension
// (record.IssueSuspend), which deletes the Sandbox, the pod and the disk once every role has
// stopped (store.IssueSuspension). Every close reaches it only through its workspace check
// (leftPodCloseRows, checkLeftPodWorkspace), and every row of it is fenced on turnStart, the turn
// start that check read (record.SuperviseRequest.TurnStart, record.IssueSuspend.TurnStart): a
// turn after the read, of a role the close stops or of one that started since in a pod no role
// ran in, voids the read, and the suspension finishes without acting.
//
// pod is the pod the check's read named, else the pod the check was queued over
// (record.IssueWorkspaceCheck.PodUID, checkLeftPodWorkspace's readPod): the pod a clean read found
// clean, or the pod a person's confirmation let go where no path could read it. The suspension
// takes that pod or nothing (record.IssueSuspend.PodUID); "" binds none.
func leftPodStopRows(view pods.IdleView, decision workflow.IdleDecision, now, turnStart time.Time, pod string) (store.IdleReleaseMark, error) {
	rows := markRows{issue: view.Issue, act: "close", now: now}
	fence := &turnStart
	reason := fmt.Sprintf("%s left the workflow, and its pod has had no activity for the quiet period", view.Issue)
	for _, c := range decision.Claims {
		named, err := record.SuperviseClaimNamed(view.Project, view.Issue, c.Role, c.Token)
		if err != nil {
			return store.IdleReleaseMark{}, fmt.Errorf("name the claim %s's close suspends for its %s: %w", view.Issue, c.Role, err)
		}
		if err := rows.add(record.SuperviseRequest{Op: "suspend", Tree: view.Tree, Role: c.Role, Claim: named,
			Generation: view.Generation, Reason: reason, TurnStart: fence}, false); err != nil {
			return store.IdleReleaseMark{}, err
		}
	}
	if err := rows.add(record.IssueSuspend{Tree: view.Tree, Generation: view.Generation,
		TreeGeneration: view.Root.Generation, TurnStart: fence, PodUID: pod}, false); err != nil {
		return store.IdleReleaseMark{}, err
	}
	return store.IdleReleaseMark{Generation: view.Generation, Close: true, Rows: rows.rows}, nil
}

// unownedReleaseRows is the release of a pod no claim owns as outbox rows. Its last act is the
// teardown (record.IssueRelease), which deletes the pod, its disk and its Sandbox, or, for a
// Sandbox that owns the issue's kept volume, the pod and the Secrets alone
// (runtime.IssueReleaser). There are no role stops, because every claim of the issue is already
// failed, retired or suspended. A release that deletes the disk (decision.Read) runs the workspace
// check first (record.IssueWorkspaceCheck, Launcher): no role process runs in the pod, so its
// launcher reads the workspace, and a read that finds work that origin does not hold, or that
// cannot be made, declines the release and keeps the pod (checkIssueWorkspace, R6 of
// #5285, launcherCheck), and that decline tells the issue's architect. The
// teardown waits for the check (store.IssueRelease), and a start or a turn of a claim of the issue
// after the mark cancels it (store's releaseOvertaken), so a read a later turn could make stale
// deletes nothing. A release of a pod whose Sandbox keeps a volume the next pod mounts deletes no
// disk, and queues the teardown alone.
//
// The teardown carries the release's boundary flag. The store requires some row of a release to
// be its boundary (store.ReleaseIdleIssue), and no reader of this release reads it. The flag on
// the teardown is what satisfies the store, and a reader who goes looking for what it means here
// finds this.
//
// The mark says two things about the release beside its rows: SuspendsNoRole, which is what
// writes issue_releases.kind as `unowned` and leaves the role column empty, so the teardown and
// the cancel can read what this release did rather than guess it from a missing role; and the
// generation of the issue the view was read at, as every mark carries.
func unownedReleaseRows(view pods.IdleView, decision workflow.IdleDecision, now time.Time) (store.IdleReleaseMark, error) {
	rows := markRows{issue: view.Issue, act: "release", now: now}
	// pod is the pod the launcher's check reads, which binds the teardown (record.IssueRelease's
	// PodUID): a release that reads nothing binds none.
	pod := ""
	if decision.Read {
		check := launcherCheck(view)
		pod = check.PodUID
		if err := rows.add(check, false); err != nil {
			return store.IdleReleaseMark{}, err
		}
	}
	if err := rows.add(record.IssueRelease{Tree: view.Tree, Generation: view.Generation,
		TreeGeneration: view.Root.Generation, PodUID: pod}, true); err != nil {
		return store.IdleReleaseMark{}, err
	}
	return store.IdleReleaseMark{Generation: view.Generation, SuspendsNoRole: true, Rows: rows.rows}, nil
}
