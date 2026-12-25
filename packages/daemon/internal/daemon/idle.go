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
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const idleTickInterval = time.Minute

type issuePods interface {
	IssuePodImage(issue string) runtime.PodImage
	IssueSandbox(issue string) (name string, present bool)
	runtime.IssuePodReader
	runtime.IssueVolumeReader
}

var _ issuePods = (*sandbox.Runtime)(nil)
var _ runtime.IssuePodRoles = (*sandbox.Runtime)(nil)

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

func issuePodRepository(ctx context.Context, sup *supervisor, issue string) (string, error) {
	if sup == nil || sup.deps.Runtime == nil {
		return "", nil
	}
	return podRepository(ctx, sup.deps.Runtime, func(yield func(supervise.Claim) bool) {
		for _, m := range sup.supervised() {
			if c := m.View().Claim; c.Issue == issue && !yield(c) {
				return
			}
		}
	})
}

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

func (s *supervision) podRepositoryDrifted(ctx context.Context, issue string) bool {
	pod, err := issuePodRepository(ctx, s.supervisor, issue)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("idle release: read the repository this issue's pod was built from", "issue", issue, "error", err)
		}
		return false
	}
	_, reason, _ := s.repositoryDrift(ctx, issue, pod)
	return reason != ""
}

type stopViews struct {
	owed     pods.PauseStopPods
	deciding decidingClaim
}

func (s *supervision) issueStopViews(issue string) stopViews {
	if issue == "" {
		return stopViews{}
	}
	return s.claimStopViews(issue, "").of(issue)
}

type owedClaimStops struct {
	issue string
	role  claim.Role
	stops []supervise.PauseStop
}

type decidingClaim struct {
	token claim.Token
	role  claim.Role
}

type claimStops struct {
	covers   map[string]pods.PauseStopPods
	deciding map[string]decidingClaim
	owed     map[claim.Token]owedClaimStops
}

func (r claimStops) of(issue string) stopViews {
	return stopViews{owed: r.covers[issue], deciding: r.deciding[issue]}
}

func (s *supervision) claimStopViews(issue string, except claim.Token) claimStops {
	var read claimStops
	for _, m := range s.supervisor.supervised() {
		c := m.Published()
		if c.Issue == "" || (issue != "" && c.Issue != issue) {
			continue
		}
		deciding := m.Deciding()
		owed := m.OwedPauseStops()
		if c.Token != except && deciding != nil {
			if _, found := read.deciding[c.Issue]; !found {
				if read.deciding == nil {
					read.deciding = map[string]decidingClaim{}
				}
				read.deciding[c.Issue] = decidingClaim{token: c.Token, role: c.Role}
			}
		}
		if len(owed) == 0 {
			continue
		}
		if read.owed == nil {
			read.owed, read.covers = map[claim.Token]owedClaimStops{}, map[string]pods.PauseStopPods{}
		}
		read.owed[c.Token] = owedClaimStops{issue: c.Issue, role: c.Role, stops: owed}
		covers := read.covers[c.Issue]
		for _, stop := range owed {
			covers = covers.With(stop.PodUID)
		}
		read.covers[c.Issue] = covers
	}
	return read
}

func (w *workflowRuntime) owedPauseStops(issue, pod string) pods.PauseStopPods {
	if pod == "" || w.outbox == nil {
		return pods.PauseStopPods{}
	}
	return w.outbox.stopViewsOf(issue).owed
}

func (w *workflowRuntime) tickIdle(ctx context.Context) {
	if w.idlePeriod <= 0 || w.idleStore == nil || w.idleRuntime == nil {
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
			w.idlePass(ctx)
		}
	}
}

func (w *workflowRuntime) idlePass(ctx context.Context) {
	if w.releaseMark.held() {
		return
	}
	w.releaseUnownedPods(ctx)
	w.releaseIdlePods(ctx)
}

func (w *workflowRuntime) releaseIdlePods(ctx context.Context) {
	if !w.listenerLive(ctx) {
		return
	}
	issues, err := w.idleStore.IdlePods(ctx, w.projectID)
	if err != nil {
		w.log.Warn("idle release: could not list the project's pods", "error", err)
		return
	}
	for _, issue := range issues {
		if ctx.Err() != nil {
			return
		}
		w.releaseIdlePod(ctx, issue)
	}
}

func (w *workflowRuntime) releaseIdlePod(ctx context.Context, issue string) {
	now := w.clockNow().UTC()
	image := w.idleRuntime.IssuePodImage(issue)
	repositoryDrifted := image != runtime.PodImageUnread && w.idleRepositoryDrifted != nil && w.idleRepositoryDrifted(ctx, issue)
	var decision workflow.IdleDecision
	var quiet, holding bool
	podUID := livePod(w.idleRuntime, issue)
	owed := w.owedPauseStops(issue, podUID)
	marked, err := w.idleStore.ReleaseIdleIssue(ctx, w.projectID, issue, func(view pods.IdleView) (store.IdleReleaseMark, error) {
		view.PodUID, view.PauseStops = podUID, view.PauseStops.Merge(owed)
		decision = workflow.IdleRelease(view, now, w.idlePeriod, image, repositoryDrifted)
		since, found := view.QuietSince()
		quiet = found && now.Sub(since) >= w.idlePeriod
		holding = view.Holding
		switch {
		case decision.Close:
			return leftPodCloseRows(view, decision, now)
		case !decision.Release:
			return store.IdleReleaseMark{}, nil
		}
		return idleReleaseRows(view, decision, now)
	}, func(ctx context.Context) error {
		if decision.Close {
			return w.closedLeftPod(ctx, issue, decision, holding)
		}
		claims := len(decision.Claims)
		pg.OnCommit(ctx, func() {
			w.log.Info("idle release: releasing an issue's pod, which has had no turn in progress and no turn due for the idle period",
				"issue", issue, "idle", w.idlePeriod.String(), "roles", claims)
			w.wakeOutbox(issue, record.OutboxKindSupervise)
		})
		return nil
	})
	if err != nil {
		w.log.Warn("idle release: could not decide an issue's pod", "issue", issue, "error", err)
		return
	}
	if !marked {
		detail := strings.Join(decision.HoldKinds, ",")
		w.log.Debug("idle release: the pod is kept", "issue", issue, "hold", decision.Hold.String(), "detail", detail)
		w.recordKeptPod(ctx, issue, decision.Hold, detail, quiet, holding, now)
	}
}

func (w *workflowRuntime) releaseUnownedPods(ctx context.Context) {
	w.closeLeftPods(ctx)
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
		w.recordKeptPod(ctx, issue, workflow.IdleHoldUnownedSandboxGone, "", false, holding, now)
		return workflow.IdleHoldUnownedSandboxGone, false
	}
	var decision workflow.IdleDecision
	var quiet, holding bool
	var waiting []pods.PodWaitingStart
	var heldFor string
	var byOperator, byController []string
	podUID := livePod(w.idleRuntime, issue)
	owed := w.owedPauseStops(issue, podUID)
	marked, err := w.idleStore.ReleaseIdleIssue(ctx, w.projectID, issue, func(view pods.IdleView) (store.IdleReleaseMark, error) {
		view.PodUID, view.PauseStops = podUID, view.PauseStops.Merge(owed)
		if !view.PauseUnused && podLacksAllRoles(w.idleRuntime, issue, view.PauseRolesOnly) {
			view.PauseUnused = true
		}
		decision = workflow.UnownedPodRelease(view, now, w.idlePeriod, true)
		if decision.TurnsOnKeptVolume() {
			_, present := w.idleRuntime.IssueSandbox(issue)
			view.KeptVolume = present && w.idleRuntime.IssueKeepsVolume(issue, now)
			decision = workflow.UnownedPodRelease(view, now, w.idlePeriod, present)
		}
		since, found := view.QuietSince()
		quiet = found && now.Sub(since) >= w.idlePeriod
		holding = view.Holding
		waiting, heldFor = view.WaitingStarts, view.HeldFor
		byOperator, byController = heldSuspensions(view)
		if !decision.Release {
			return store.IdleReleaseMark{}, nil
		}
		return unownedReleaseRows(view, decision, now)
	}, func(ctx context.Context) error {
		pg.OnCommit(ctx, func() {
			w.log.Debug("unowned release: releasing an issue's pod, which no claim of it can use",
				"issue", issue, "idle", w.idlePeriod.String())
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
		if decision.Hold == workflow.IdleHoldUnownedSuspensionHolds && quiet && len(waiting) > 0 &&
			heldFor != workflow.IdleHoldUnownedSuspensionHolds.String() {
			waiters := unownedPodWaiters(w.idleRuntime, issue, podUID, waiting)
			notice := record.ControllerNotice{Kind: record.PodWaitHeldNotice, Role: waiters[0].role,
				Reason: podWaitHeldWords(issue, waiters, byOperator, byController, w.idlePeriod)}
			if err := w.recordHoldAndTell(ctx, issue, decision.Hold, notice, now); err != nil {
				w.log.Warn("unowned release: could not record a pod a held suspension keeps and tell the controller of it; the next pass tries both again",
					"issue", issue, "hold", decision.Hold.String(), "error", err)
			}
			return decision.Hold, false
		}
		w.recordKeptPod(ctx, issue, decision.Hold, "", quiet, holding, now)
		return decision.Hold, false
	}
	return workflow.IdleHoldNone, true
}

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

func heldSuspensions(view pods.IdleView) (byOperator, byController []string) {
	for _, c := range view.Claims {
		if !c.SuspensionHolds() {
			continue
		}
		held := roundClaimName(c.Role, c.Token) + " (" + string(c.State) + ")"
		if c.SuspendedBy == supervise.SuspendedByController {
			byController = append(byController, held)
		} else {
			byOperator = append(byOperator, held)
		}
	}
	return byOperator, byController
}

func unownedPodWaiters(rt any, issue, pod string, waiting []pods.PodWaitingStart) []podWaiter {
	waiters := make([]podWaiter, 0, len(waiting))
	for _, start := range waiting {
		lack := startPodLack(rt, issue, pod, start.Slot, start.Role, podPlanRoles{})
		waiters = append(waiters, podWaiter{role: start.Role, slot: start.Slot, lack: lack, unasked: runtime.OtherSlot(start.Slot, start.Role)})
	}
	return waiters
}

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

func (w *workflowRuntime) closeLeftPod(ctx context.Context, issue string) {
	now := w.clockNow().UTC()
	var decision workflow.IdleDecision
	var quiet, holding bool
	podUID := livePod(w.idleRuntime, issue)
	var gone bool
	closed, err := w.idleStore.ReleaseIdleIssue(ctx, w.projectID, issue, func(view pods.IdleView) (store.IdleReleaseMark, error) {
		view.PodUID = podUID
		decision = workflow.LeftPodClose(view, now, w.idlePeriod)
		since, found := view.QuietSince()
		quiet = found && now.Sub(since) >= w.idlePeriod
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

func (w *workflowRuntime) closedLeftPod(ctx context.Context, issue string, decision workflow.IdleDecision, holding bool) error {
	if holding {
		if err := w.idleStore.EndPodHoldStreaks(ctx, w.projectID, issue); err != nil {
			return err
		}
	}
	claims := len(decision.Claims)
	pg.OnCommit(ctx, func() {
		if claims > 0 {
			w.log.Info("left pod close: reading the workspace of the pod of an issue that left the workflow while its tree runs on, before its close stops a live role",
				"issue", issue, "idle", w.idlePeriod.String(), "roles", claims)
		} else {
			w.log.Info("left pod close: reading the workspace of the pod of an issue that left the workflow while its tree runs on through the pod's launcher, before its close deletes the disk; no role process runs there",
				"issue", issue, "idle", w.idlePeriod.String(), "roles", claims)
		}
		w.wakeOutbox(issue, record.OutboxKindIssueSuspend)
	})
	return nil
}

func livePod(rt any, issue string) string {
	podRuntime, ok := rt.(issuePods)
	if !ok {
		return ""
	}
	pod, read := podRuntime.IssuePod(issue)
	if !read {
		return ""
	}
	return pod
}

func recordableHold(hold workflow.IdleHold) bool {
	switch hold {
	case workflow.IdleHoldNone, workflow.IdleHoldNotIdle, workflow.IdleHoldNoPod,
		workflow.IdleHoldNoLiveClaim, workflow.IdleHoldReleasing,
		workflow.IdleHoldUnownedClaimLive, workflow.IdleHoldUnownedNoClaim,
		workflow.IdleHoldUnownedSandboxGone, workflow.IdleHoldUnownedTreeNotLive,
		workflow.IdleHoldUnownedReleasing, workflow.IdleHoldUnownedNotIdle:
		return false
	}
	return true
}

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

func recordIdleHold(ctx context.Context, st *store.Store, project, issue string, hold workflow.IdleHold, detail string, at time.Time, log *slog.Logger) {
	if err := st.RecordPodHold(ctx, store.PodHold{Project: project, Issue: issue, Reason: hold.String(), Detail: detail, At: at}); err != nil {
		log.Warn("idle release: could not record a pod's hold", "issue", issue, "hold", hold.String(), "error", err)
	}
}

func endIdleHolds(ctx context.Context, st *store.Store, project, issue string, log *slog.Logger) {
	if err := st.EndPodHoldStreaks(ctx, project, issue); err != nil {
		log.Warn("idle release: could not end a pod's hold streaks", "issue", issue, "error", err)
	}
}

func (r *outbox) podRelease(issue, pod string, release int64, generation uint64, suspended []store.ReleasedClaim) store.PodRelease {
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
	return store.PodRelease{Project: r.project, Issue: issue, PodUID: pod, Generation: generation, Roles: roles, Claims: claims,
		Release: release, WakeTask: workflow.ReleasedWakeTask}
}

func (r *outbox) recordPodRelease(ctx context.Context, rel store.PodRelease) (bool, error) {
	if r.supervisor == nil || r.supervisor.store == nil {
		return true, nil
	}
	rel.At = time.Now().UTC()
	_, wrote, err := r.supervisor.store.RecordPodRelease(ctx, rel)
	return wrote, err
}

func (r *outbox) recordGivenUp(decision store.ReleaseDecision) bool {
	return !r.now().UTC().Before(decision.MarkedAt.Add(workflow.WakeHeldForRelease))
}

func (r *outbox) clearOrSettleRelease(ctx context.Context, issue string, rel store.PodRelease, unrecorded error) error {
	if unrecorded != nil {
		return r.settleGivenUp(ctx, rel, unrecorded)
	}
	return r.trees.ClearIssueRelease(ctx, r.project, issue)
}

func (r *outbox) settleGivenUp(ctx context.Context, rel store.PodRelease, failed error) error {
	rel.At = r.now().UTC()
	recorded, unqueued, err := r.supervisor.store.SettleUnrecordedRelease(ctx, rel)
	if err != nil {
		return err
	}
	if recorded {
		return failed
	}
	r.log.Error("outbox: the record of a release could not be written within 15 minutes of its mark; the teardown finishes without it and clears the mark, the release records hold no row of this release, and each wake taken during it starts once",
		"issue", rel.Issue, "release", rel.Release, "error", failed)
	if unqueued != nil {
		r.log.Error("outbox: the worker lane's release events of a release whose record could not be written could not be queued either; the lane holds no release of its sessions",
			"issue", rel.Issue, "release", rel.Release, "pod", rel.PodUID, "error", unqueued)
	}
	return nil
}

func releaseHold(cause store.ReleaseCause) (workflow.IdleHold, string) {
	switch cause {
	case store.ReleaseCauseOvertaken:
		return workflow.IdleHoldOvertaken, "the pod was given work after its release was marked"
	case store.ReleaseCausePaused:
		return workflow.IdleHoldPaused, "the project was paused before the release checked its workspace"
	case store.ReleaseCausePauseStopped:
		return workflow.IdleHoldPauseStoppedAfterCheck, pauseStoppedAfterCheck
	}
	return workflow.IdleHoldUnauthorized, "the store no longer authorizes it"
}

func idleReleaseRows(view pods.IdleView, decision workflow.IdleDecision, now time.Time) (store.IdleReleaseMark, error) {
	check, err := checkOf(view, decision.Claims)
	if err != nil {
		return store.IdleReleaseMark{}, err
	}
	mark := store.IdleReleaseMark{Generation: view.Generation, Role: check.Role}
	rows := markRows{issue: view.Issue, act: "release", now: now, rows: make([]store.IdleReleaseRow, 0, len(decision.Claims)+2)}
	if view.PauseStopCovers() {
		check = launcherCheck(view)
		check.AllHeads = true
	}
	if err := rows.add(check, false); err != nil {
		return store.IdleReleaseMark{}, err
	}
	for i, c := range decision.Claims {
		named, err := record.SuperviseClaimNamed(view.Project, view.Issue, c.Role, c.Token)
		if err != nil {
			return store.IdleReleaseMark{}, fmt.Errorf("name the claim %s's release suspends for its %s: %w", view.Issue, c.Role, err)
		}
		if err := rows.add(record.SuperviseRequest{Op: "release", Tree: view.Tree, Role: c.Role, Claim: named,
			Generation: view.Generation, Reason: "the issue's pod has been idle for the release period"}, i == 0); err != nil {
			return store.IdleReleaseMark{}, err
		}
	}
	if err := rows.add(record.IssueRelease{Tree: view.Tree, Generation: view.Generation,
		TreeGeneration: view.Root.Generation, PodUID: check.PodUID, ReadScope: shimwire.ReadScope(check.AllHeads)}, false); err != nil {
		return store.IdleReleaseMark{}, err
	}
	mark.Rows = rows.rows
	return mark, nil
}

func checkClaim(view pods.IdleView, live []store.ReleasedClaim) store.ReleasedClaim {
	for _, step := range workflow.IdleOpenSteps(view) {
		for _, c := range view.Claims {
			if c.WorkTask != step.Task || c.WorkRole != step.Role || c.WorkPhase != step.Phase {
				continue
			}
			if i := slices.IndexFunc(live, func(held store.ReleasedClaim) bool { return held.Token == c.Token }); i >= 0 {
				return live[i]
			}
		}
	}
	return live[0]
}

func checkOf(view pods.IdleView, live []store.ReleasedClaim) (record.IssueWorkspaceCheck, error) {
	told := checkClaim(view, live)
	named, err := record.SuperviseClaimNamed(view.Project, view.Issue, told.Role, told.Token)
	if err != nil {
		return record.IssueWorkspaceCheck{}, fmt.Errorf("name the claim %s's workspace check reads through: %w", view.Issue, err)
	}
	return record.IssueWorkspaceCheck{Tree: view.Tree, Generation: view.Generation,
		TreeGeneration: view.Root.Generation, Role: told.Role, Claim: named, PodUID: view.PodUID}, nil
}

type markRows struct {
	issue, act string
	now        time.Time
	rows       []store.IdleReleaseRow
}

func (m *markRows) add(payload record.OutboxPayload, boundary bool) error {
	row, err := record.NewOutboxRow(m.issue, payload, m.now)
	if err != nil {
		return fmt.Errorf("encode the %s of %s's %s: %w", payload.OutboxKind(), m.issue, m.act, err)
	}
	m.rows = append(m.rows, store.IdleReleaseRow{Kind: string(row.Kind), Payload: row.Payload, Boundary: boundary})
	return nil
}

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

func launcherCheck(view pods.IdleView) record.IssueWorkspaceCheck {
	return record.IssueWorkspaceCheck{Tree: view.Tree, Generation: view.Generation,
		TreeGeneration: view.Root.Generation, Launcher: true, PodUID: view.PodUID}
}

func leftPodStopsAfterCheck(now, turnStart time.Time, pod string) func(pods.IdleView) (store.IdleReleaseMark, error) {
	return func(view pods.IdleView) (store.IdleReleaseMark, error) {
		decision := workflow.LeftPodCloseAfterCheck(view, turnStart)
		if !decision.Close {
			return store.IdleReleaseMark{}, nil
		}
		return leftPodStopRows(view, decision, now, turnStart, pod)
	}
}

func leftPodStopRows(view pods.IdleView, decision workflow.IdleDecision, now, turnStart time.Time, pod string) (store.IdleReleaseMark, error) {
	rows := markRows{issue: view.Issue, act: "close", now: now}
	fence := &turnStart
	reason := fmt.Sprintf("%s left the workflow, and its pod has been idle for the release period", view.Issue)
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

func unownedReleaseRows(view pods.IdleView, decision workflow.IdleDecision, now time.Time) (store.IdleReleaseMark, error) {
	rows := markRows{issue: view.Issue, act: "release", now: now}
	pod, scope := "", ""
	if decision.Read {
		check := launcherCheck(view)
		check.AllHeads = view.PauseHeld || view.PauseStopCovers()
		pod, scope = check.PodUID, shimwire.ReadScope(check.AllHeads)
		if err := rows.add(check, false); err != nil {
			return store.IdleReleaseMark{}, err
		}
	}
	if err := rows.add(record.IssueRelease{Tree: view.Tree, Generation: view.Generation,
		TreeGeneration: view.Root.Generation, PodUID: pod, ReadScope: scope}, true); err != nil {
		return store.IdleReleaseMark{}, err
	}
	return store.IdleReleaseMark{Generation: view.Generation, SuspendsNoRole: true, Rows: rows.rows}, nil
}

func (r *outbox) replacePodForCheck(ctx context.Context, row record.OutboxRow, issue record.Issue, check *record.ProductionCheck, slot claim.Agent, pod string) (bool, error) {
	if check == nil || pod == "" || slot == "" || slot != check.FreshWorkerSlot() || r.trees == nil {
		return false, nil
	}
	rt := r.supervisor.deps.Runtime
	if _, ok := rt.(runtime.IssueReleaser); !ok {
		return false, nil
	}
	roles, ok := rt.(runtime.IssuePodRoles)
	if !ok {
		return false, nil
	}
	missing := func() bool {
		current, lack := roles.PodLacks(issue.Key, slot, claim.Role(slot))
		return current == pod && lack.Any() && livePod(rt, issue.Key) == pod
	}
	if !missing() || row.AwaitsPodSince == nil {
		return true, nil
	}
	now := r.now().UTC()
	err := store.TransactScoped(ctx, r.trees.Pool(), "mark the pod replacement for a production check", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if !missing() {
			return nil
		}
		look := supervise.CheckLook{Look: check.Looks, OpenedAt: check.OpenedAt}
		holds, err := r.readReleaseCheckLook(ctx, tx, issue.Key, check.Role, look, check.CurrentLookID())
		if err != nil || !holds {
			return err
		}
		_, err = r.trees.ReleaseIdleIssueTx(ctx, tx, r.project, issue.Key, func(view pods.IdleView) (store.IdleReleaseMark, error) {
			view.PodUID = pod
			if !view.Found || view.Releasing || view.Paused || view.PauseHeld ||
				view.Tree != issue.Tree || view.Generation != issue.Generation ||
				view.Declined.HoldsUnpushedWork(view) || view.Declined.Stands(view, now) ||
				slices.ContainsFunc(view.Claims, func(c pods.IdleClaim) bool { return c.Live() || c.HasProcess || c.SuspensionHolds() }) {
				return store.IdleReleaseMark{}, nil
			}
			mark, err := unownedReleaseRows(view, workflow.IdleDecision{Read: true}, now)
			mark.CheckStartRow = row.ID
			return mark, err
		})
		return err
	})
	return true, err
}

func (r *outbox) readReleaseCheckLook(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, look supervise.CheckLook, lookID string) (bool, error) {
	return record.ReadLookHolds(ctx, r.records, tx, issue, role, look, lookID)
}
