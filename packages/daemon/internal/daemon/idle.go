package daemon

import (
	"context"
	"fmt"
	"iter"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// lifecycleTickInterval is how often the daemon's lifecycle pass decides the pods of children that
// left the workflow under a running tree (tickLifecycle). A minute closes such a pod within a pass
// of its grace passing and costs one candidate read a minute when nothing is left to close.
const lifecycleTickInterval = time.Minute

// leftPodQuietGrace is how long every claim of a left child's pod must have been quiet before the
// lifecycle pass reads its workspace and closes it (workflow.LeftPodClose). It is the ten minutes
// the close waited before, so a resumed child keeps the same time to push its work.
const leftPodQuietGrace = 10 * time.Minute

// issuePods is the one test of whether a runtime runs a pod per issue, so lifecycle cleanup,
// historical teardown, workspace holds and rename rules agree. A runtime with no issue pods has no
// lifecycle cleanup or Sandbox teardown to perform.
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

// podRepository asks through the lowest-token claim with a process, so every reader of an issue's
// claims asks the same pod regardless of claim order. It answers "" with no error where no claim
// records a process.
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

// tickLifecycle runs the lifecycle pass (closeLeftPods) every lifecycleTickInterval until ctx
// ends, on the runtime's lifecycle clock where one is set (workflowRuntime.lifecycleClock) and on
// the wall clock otherwise, so a test crosses the interval without sleeping. A runtime with no
// issue pods or no store has nothing to close.
func (w *workflowRuntime) tickLifecycle(ctx context.Context) {
	if w.idleStore == nil || w.idleRuntime == nil {
		return
	}
	clock := w.lifecycleClock
	if clock == nil {
		clock = supervise.RealClock{}
	}
	ticks := make(chan struct{}, 1)
	for {
		timer := clock.AfterFunc(lifecycleTickInterval, func() { ticks <- struct{}{} })
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-ticks:
			w.closeLeftPods(ctx)
		}
	}
}

// closeLeftPods finishes the close of each pod whose issue left the workflow while its tree runs
// on and that holds a claim, live or stopped (store.LeftPods, workflow.LeftPodClose). Such a pod
// stands where something built it again after the issue's own close — an operator's resume, task
// or retry, or the controller's fresh session — or where that close never took it, and nothing of
// its running tree closes it again.
//
// Each candidate is read against the runtime before anything else, and one whose Sandbox the
// runtime does not hold is passed over with no line and no write: that is what the issue's close
// left of nearly every such issue, so it is no hold of anything, and the read is the informer's
// store rather than an API call (sandbox.Runtime.IssueSandbox).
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
// what follows the close in that transaction too (closedLeftPod). A pod the rule kept that was
// quiet for the whole grace is recorded as a hold (recordKeptPod).
//
// A pod the rule would close is read against the runtime again under the transaction's lock: a
// close of this pod that was still running at closeLeftPods' read can have finished before the
// transaction read the view. A close of a pod with no live claim stops no role and changes no
// claim, and once its Sandbox suspension has run no row of it is left, so nothing in the view says
// the pod is gone, and the rule would close it again: a launcher read of a pod that is gone, which
// fails and declines a close already done. The runtime answers a Sandbox it deleted absent at once
// (sandbox.Runtime.IssueSandbox), and a Sandbox gone at this second read is passed over as
// closeLeftPods passes over one gone at its first, with no line and no write.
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
		decision = workflow.LeftPodClose(view, now, leftPodQuietGrace)
		since, found := view.QuietSince()
		quiet = found && now.Sub(since) >= leftPodQuietGrace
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
	roles := len(decision.Claims)
	store.OnCommit(ctx, func() {
		if roles > 0 {
			w.log.Info("left pod close: reading the workspace before stopping a live role",
				"issue", issue, "quietGrace", leftPodQuietGrace.String(), "roles", roles)
		} else {
			w.log.Info("left pod close: reading the workspace through the pod's launcher before deleting its disk",
				"issue", issue, "quietGrace", leftPodQuietGrace.String(), "roles", roles)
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

// recordableHold is whether a hold of the left pod's close is one a deployment reads as "the
// close would have taken this pod and something kept it". Four are not:
//   - IdleHoldNone is a close, not a hold;
//   - IdleHoldNotIdle is a pod that is simply not quiet yet, which is every working pod on nearly
//     every pass and says nothing about the close;
//   - IdleHoldNoPod is an issue the record does not hold under this project, so there is no pod
//     of the workflow's to have kept;
//   - IdleHoldReleasing is this daemon's own act already running on the lane, so recording it
//     would count it again, once per pass until it finishes.
//
// Every other value is worth a row, the holds that work as designed (background_work, in_turn,
// delivery_waiting) as much as the ones that do not (unreported, unpushed_work,
// workspace_unread): a deployment reads the close's health from which of them it sees.
// IdleHoldTreeNotLive holds a pod only while another close of it is still to come or still
// running, so a deployment that sees it every pass is seeing a close that is stuck. The stopped
// claim holds (unowned_claim_process, unowned_operator_suspended) each name a pod that stands with
// no live claim in it and holds its reservation, and the pause's holds (paused, pause_held) let a
// deployment tell the capacity a pause holds from capacity nothing holds.
func recordableHold(hold workflow.IdleHold) bool {
	switch hold {
	case workflow.IdleHoldNone, workflow.IdleHoldNotIdle, workflow.IdleHoldNoPod, workflow.IdleHoldReleasing:
		return false
	}
	return true
}

// recordKeptPod is the bookkeeping of a pod the close kept. A pod quiet for the whole grace under a
// reason a deployment reads as a hold gets a row of its own (recordIdleHold); anything else — a pod
// that did something inside the grace, or a reason no deployment reads — ends whatever streak the
// pod had, so a later pass that does hold it opens a new one. A pod with no streak is left alone,
// since nearly every pass over a working pod is that one and an update that matches no row costs a
// write transaction all the same. holding is whether a streak of the pod is running.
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

// recordIdleHold writes a quiet lifecycle hold and ends streaks for other reasons. Hold records are
// measurement, so a write failure is logged without blocking cleanup or teardown.
func recordIdleHold(ctx context.Context, st *store.Store, project, issue string, hold workflow.IdleHold, detail string, at time.Time, log *slog.Logger) {
	if err := st.RecordPodHold(ctx, store.PodHold{Project: project, Issue: issue, Reason: hold.String(), Detail: detail, At: at}); err != nil {
		log.Warn("left pod close: could not record a pod's hold", "issue", issue, "hold", hold.String(), "error", err)
	}
}

// endIdleHolds ends every hold streak of a pod, which is what a pass that reads no hold worth a
// row leaves behind.
func endIdleHolds(ctx context.Context, st *store.Store, project, issue string, log *slog.Logger) {
	if err := st.EndPodHoldStreaks(ctx, project, issue); err != nil {
		log.Warn("left pod close: could not end a pod's hold streaks", "issue", issue, "error", err)
	}
}

// recordPodRelease writes the record of one completed release: the run it released, the roles
// whose claims it suspended as released and the moment it completed. It is called from the
// teardown (releaseIssue), the one place the fact that the release finished is known.
//
// The roles are the ones this release's own stops suspended, as its mark recorded them
// (store.ReleaseSuspendedClaim), and never every released claim of the issue: a claim an earlier
// release left `released` and no wake has brought back is still released now, and counting it
// here would charge this release with a role it never touched and the hours that role's pod was
// gone a second time.
//
// The record also retells the start of each wake taken under the release's mark that a
// project's pause told in its words: that start's task becomes the task of the same wake in the
// release's words (workflow.ReleasedWakeTask, store.PodRelease.WakeTask), since the release takes
// the pod.
//
// The record is the release's one-way step too: it names the release's mark (release,
// issue_releases.id; store.Store.RecordPodRelease), and the teardown records the release once the
// runtime has answered, before its own steps that can fail. So a teardown that runs again after
// such a step failed finishes the release, asks the runtime nothing and cannot cancel it
// (store.ReleaseDecision.PodTaken), and its record writes no second row. A step of the runtime
// that fails comes before the record, and the commit of the runtime's read keeps that release
// from being cancelled (store.Store.CommitIssueRelease). A record that cannot be written is
// answered as the teardown's error, and the row's failure logs it once (settle): the mark stands,
// and the row runs again on the outbox's backoff until workflow.WakeHeldForRelease after the mark.
// The teardown's attempt at or past that bound gives up on the record (recordGivenUp), and its
// last write settles the release in place of the record and clears the mark, in one transaction
// (settleGivenUp). Until a record lands, no record names the mark.
//
// It answers whether this call wrote the record. The release line follows the record's first
// write, so a retry whose record was already written logs no second line.
func (r *outbox) recordPodRelease(ctx context.Context, issue string, release int64, generation uint64, suspended []store.ReleasedClaim) (bool, error) {
	if r.supervisor == nil || r.supervisor.store == nil {
		return true, nil
	}
	roles := make([]string, 0, len(suspended))
	claims := make([]string, 0, len(suspended))
	for _, c := range suspended {
		if c.Role != "" && !slices.Contains(roles, string(c.Role)) {
			roles = append(roles, string(c.Role))
		}
		claims = append(claims, string(c.Token))
	}
	slices.Sort(roles)
	slices.Sort(claims)
	_, wrote, err := r.supervisor.store.RecordPodRelease(ctx, store.PodRelease{
		Project: r.project, Issue: issue, Generation: generation, Roles: roles, Claims: claims,
		At: time.Now().UTC(), Release: release, WakeTask: workflow.ReleasedWakeTask,
	})
	return wrote, err
}

// recordGivenUp answers whether the teardown of a release gives up on its record, whose write
// failed (recordPodRelease). decision is the answer the teardown acts on. The record is what tells
// each wake taken under the mark the release it ends, so a failed record is retried; and a release
// that cannot finish must not run for ever, so the retries are bounded. R3's bound
// (dispatch://INFRA-3589) is workflow.WakeHeldForRelease after the release's mark
// (store.ReleaseDecision.MarkedAt), read on the outbox's clock, as the teardown's other steps
// read it.
//
// It answers whether that bound has passed. Before the bound, the teardown answers the record's
// error: it fails, the mark stands, and the row runs again on its backoff. At or past the bound,
// the teardown gives up on the record: it finishes its later steps, and its last write is the
// settle, in place of the clear of the mark (clearOrSettleRelease, settleGivenUp). It makes no
// store call and logs nothing, so an attempt whose later step fails before the settle writes
// nothing of the give-up and logs no line of it.
//
// Each decision that reaches the record is the mark's own answer (store's releaseMark.decision),
// so it carries the mark's time, a column that is never null (issue_releases.marked_at). A zero
// time would read as a bound long past, so it would end the retries and never keep them for ever.
func (r *outbox) recordGivenUp(decision store.ReleaseDecision) bool {
	return !r.now().UTC().Before(decision.MarkedAt.Add(workflow.WakeHeldForRelease))
}

// clearOrSettleRelease is the last write of a teardown of issue's release, whose mark is release.
// unrecorded is the error of the record's write where the teardown gave up on it (recordGivenUp),
// and nil otherwise. A teardown that gave up settles the release in place of the clear of the mark
// (settleGivenUp); every other teardown clears the mark (store.Store.ClearIssueRelease).
func (r *outbox) clearOrSettleRelease(ctx context.Context, issue string, release int64, unrecorded error) error {
	if unrecorded != nil {
		return r.settleGivenUp(ctx, issue, release, unrecorded)
	}
	return r.trees.ClearIssueRelease(ctx, r.project, issue)
}

// settleGivenUp is the last write of a teardown that gave up on the record of issue's release
// (recordGivenUp), in place of the clear of the mark: release is the release's mark, and failed
// the record's error. The store settles the wakes taken under the mark in place of the record and
// clears the mark, in one transaction that writes nothing to pod_releases
// (store.Store.SettleUnrecordedRelease). So each such wake keeps its one start, the role's next
// wake takes no second one, and no wake is taken between the settle and the clear. Once that
// transaction commits, this logs one ERROR line naming the issue, the release and failed, and
// answers nil, so the row finishes. Only the attempt whose settle commits logs the line: an
// attempt whose step before the settle failed runs the row again, and the next attempt writes the
// record, or, where that write fails again, gives up again.
//
// Where a record names the mark after all, the store writes nothing and leaves the mark, and this
// answers failed: the next attempt reads that record (store.ReleaseDecision.PodTaken). A settle
// that fails answers its own error, and the row runs again.
func (r *outbox) settleGivenUp(ctx context.Context, issue string, release int64, failed error) error {
	recorded, err := r.supervisor.store.SettleUnrecordedRelease(ctx, r.project, issue, release, r.now().UTC(), workflow.ReleasedWakeTask)
	if err != nil {
		return err
	}
	if recorded {
		return failed
	}
	r.log.Error("outbox: the record of a release could not be written within 15 minutes of its mark; the teardown finishes without it and clears the mark, the release records hold no row of this release, and each wake taken during it starts once",
		"issue", issue, "release", release, "error", failed)
	return nil
}

// releaseHold is the hold a cancel the store decided is recorded under, and the sentence the
// log line carries. The cause is the store's answer and not the row's, so a pod taken up again
// is one reason in the records wherever the release read it: at a role stop, where the start or
// the delivery arrives, and at the teardown, where the same read runs again. The store names a
// cause on every cancel it decides, and those three are all it names: the pod was given work, the
// store no longer authorizes the release, or the project was paused before the release's
// workspace check ran (store.ReleaseCausePaused: #4115's project pause starts no release). A check
// that declines the release names its own hold (declineRelease).
func releaseHold(cause store.ReleaseCause) (workflow.IdleHold, string) {
	switch cause {
	case store.ReleaseCauseOvertaken:
		return workflow.IdleHoldOvertaken, "the pod was given work after its release was marked"
	case store.ReleaseCausePaused:
		return workflow.IdleHoldPaused, "the project was paused before the release checked its workspace"
	}
	return workflow.IdleHoldUnauthorized, "the store no longer authorizes it"
}

// checkClaim is the claim a workspace check reads through and tells of unpushed work: the live
// claim that works the first of the steps that take work of view's issue, in task id order
// (workflow.IdleOpenSteps, which at step names the role of the running step, and
// record.WorkerClaim over view.Phases), and otherwise the own claim of the first of live, the roles
// of the live claims, which it answers with no token. Two live claims may hold one role, but only
// the claim the phases row gives the step does its work. Its role is the claim's own
// (pods.IdleClaim.Role).
func checkClaim(view pods.IdleView, live []claim.Role) pods.IdleClaim {
	for _, step := range workflow.IdleOpenSteps(view) {
		row := view.Phases[step.Role]
		worker, err := record.WorkerClaim(view.Project, view.Issue, step.Role,
			[]record.PhaseRow{{Issue: view.Issue, Role: step.Role, Claim: row.Claim, StepTask: row.StepTask}})
		if err != nil {
			continue
		}
		if i := slices.IndexFunc(view.Claims, func(c pods.IdleClaim) bool { return c.Live() && c.Token == worker }); i >= 0 {
			return view.Claims[i]
		}
	}
	return pods.IdleClaim{Role: live[0]}
}

// checkOf is the workspace check a role's shim reads for view (record.IssueWorkspaceCheck): read
// through checkClaim's claim, which it names where that is not its role's own token
// (record.SuperviseClaimNamed), in the pod the pass read the runtime holding (view.PodUID).
func checkOf(view pods.IdleView, live []claim.Role) (record.IssueWorkspaceCheck, error) {
	told := checkClaim(view, live)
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
// #5285); any other close names its live roles, and is read through checkClaim's claim (the open
// step's worker where that claim is live, else the first live role's own claim), which it names
// where that is not its role's own token (checkOf), with those roles as its CloseRoles. Either
// check names the pod the pass read the runtime holding (view.PodUID), which binds its read and
// the suspension a clean read or a person's confirmation lets through (readOtherPod, readPod). The
// rows carry no release and the store writes them with no mark (store.IdleReleaseMark.Close).
func leftPodCloseRows(view pods.IdleView, decision workflow.IdleDecision, now time.Time) (store.IdleReleaseMark, error) {
	var check record.IssueWorkspaceCheck
	if decision.Read {
		check = launcherCheck(view)
		check.Close = true
	} else {
		var err error
		if check, err = checkOf(view, decision.Roles()); err != nil {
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
// one `suspend` supervise row per live role, at the issue's generation, which suspends the claim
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
	reason := fmt.Sprintf("%s left the workflow and its pod passed the cleanup quiet grace", view.Issue)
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
