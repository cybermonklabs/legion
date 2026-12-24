package daemon

import (
	"context"
	"fmt"
	"iter"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const idleTickInterval = time.Minute

const podQuietPeriod = 10 * time.Minute

type issuePods interface {
	IssueSandbox(issue string) (name string, present bool)
	runtime.IssuePodReader
	runtime.IssueVolumeReader
}

var _ issuePods = (*sandbox.Runtime)(nil)
var _ runtime.IssuePodRoles = (*sandbox.Runtime)(nil)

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
			w.idlePass(ctx)
		}
	}
}

func (w *workflowRuntime) idlePass(ctx context.Context) {
	if w.releaseMark.held() {
		return
	}
	w.releaseUnownedPods(ctx)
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
	podUID := w.runningPod(issue)
	marked, err := w.idleStore.ReleaseIdleIssue(ctx, w.projectID, issue, func(view pods.IdleView) (store.IdleReleaseMark, error) {
		view.PodUID = podUID
		decision = workflow.UnownedPodRelease(view, now, podQuietPeriod, true)
		if decision.TurnsOnKeptVolume() {
			_, present := w.idleRuntime.IssueSandbox(issue)
			view.KeptVolume = present && w.idleRuntime.IssueKeepsVolume(issue, now)
			decision = workflow.UnownedPodRelease(view, now, podQuietPeriod, present)
		}
		since, found := view.QuietSince()
		quiet = found && now.Sub(since) >= podQuietPeriod
		holding = view.Holding
		if !decision.Release {
			return store.IdleReleaseMark{}, nil
		}
		return unownedReleaseRows(view, decision, now)
	}, func(ctx context.Context) error {
		pg.OnCommit(ctx, func() {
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
		w.recordKeptPod(ctx, issue, decision.Hold, "", quiet, holding, now)
		return decision.Hold, false
	}
	return workflow.IdleHoldNone, true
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
	podUID := w.runningPod(issue)
	var gone bool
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
				"issue", issue, "idle", podQuietPeriod.String(), "roles", claims)
		} else {
			w.log.Info("left pod close: reading the workspace of the pod of an issue that left the workflow while its tree runs on through the pod's launcher, before its close deletes the disk; no role process runs there",
				"issue", issue, "idle", podQuietPeriod.String(), "roles", claims)
		}
		w.wakeOutbox(issue, record.OutboxKindIssueSuspend)
	})
	return nil
}

func (w *workflowRuntime) runningPod(issue string) string {
	pod, read := w.idleRuntime.IssuePod(issue)
	if !read {
		return ""
	}
	return pod
}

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
		log.Warn("pod pass: could not record a pod's hold", "issue", issue, "hold", hold.String(), "error", err)
	}
}

func endIdleHolds(ctx context.Context, st *store.Store, project, issue string, log *slog.Logger) {
	if err := st.EndPodHoldStreaks(ctx, project, issue); err != nil {
		log.Warn("pod pass: could not end a pod's hold streaks", "issue", issue, "error", err)
	}
}

func (r *outbox) recordPodRelease(ctx context.Context, issue string, release int64, generation uint64) (bool, error) {
	if r.supervisor == nil || r.supervisor.store == nil {
		return true, nil
	}
	_, wrote, err := r.supervisor.store.RecordPodRelease(ctx, store.PodRelease{
		Project: r.project, Issue: issue, Generation: generation, At: time.Now().UTC(), Release: release,
	})
	return wrote, err
}

func releaseHold(cause store.ReleaseCause) (workflow.IdleHold, string) {
	switch cause {
	case store.ReleaseCauseOvertaken:
		return workflow.IdleHoldOvertaken, "the pod was given work after its release was marked"
	case store.ReleaseCausePaused:
		return workflow.IdleHoldPaused, "the project was paused before the release checked its workspace"
	}
	return workflow.IdleHoldUnauthorized, "the store no longer authorizes it"
}

func checkOf(view pods.IdleView, live []store.ReleasedClaim) (record.IssueWorkspaceCheck, error) {
	told := live[0]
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
	reason := fmt.Sprintf("%s left the workflow, and its pod has had no activity for the quiet period", view.Issue)
	for _, c := range decision.Claims {
		named, err := record.SuperviseClaimNamed(view.Project, view.Issue, c.Role, c.Token)
		if err != nil {
			return store.IdleReleaseMark{}, fmt.Errorf("name the claim whose session %s's close ends for its %s: %w", view.Issue, c.Role, err)
		}
		if err := rows.add(record.SuperviseRequest{Op: "end_session", Tree: view.Tree, Role: c.Role, Claim: named,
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
	return store.IdleReleaseMark{Generation: view.Generation, Rows: rows.rows}, nil
}
