package daemon

import (
	"context"
	"fmt"
	"iter"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const idleTickInterval = time.Minute

type issuePods interface {
	IssueSandbox(issue string) (name string, present bool)
	runtime.IssuePodReader
	runtime.IssueVolumeReader
	AgentAdmission(ctx context.Context, token claim.Token, podUID string, generation uint64) (shimwire.LauncherAdmissionStatus, error)
}

var _ issuePods = (*sandbox.Runtime)(nil)
var _ runtime.IssuePodRoles = (*sandbox.Runtime)(nil)

func podRepository(ctx context.Context, rt runtime.Runtime, claims iter.Seq[supervise.Claim]) (string, error) {
	var current, awaited supervise.Claim
	for c := range claims {
		switch {
		case c.Locator != nil && (current.Locator == nil || c.Token < current.Token):
			current = c
		case c.Locator == nil && c.AwaitsPod != nil && (awaited.AwaitsPod == nil || c.Token < awaited.Token):
			awaited = c
		}
	}
	if current.Locator == nil {
		if readIssuePod(rt, awaited.Issue, podOf(podLocator(awaited))) != podRead {
			return "", nil
		}
		current = awaited
	}
	repository, err := rt.PodRepository(ctx, runtime.Known{Claim: current.Token, Locator: podLocator(current)})
	if err != nil {
		return "", fmt.Errorf("ask the pod through the claim %s: %w", current.Token, err)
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
	w.closeLeftPods(ctx)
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
	var holding bool
	var gone bool
	said, asks := map[launcherAgent]claim.SessionWork{}, true
	work := func(c pods.IdleClaim) claim.SessionWork {
		run, launched := w.agentRuns.livingRun(c.Token)
		if !launched {
			return claim.ReadSessionWork(c.ActivityAt, c.LastTurnAt, c.ActivityBackground)
		}
		agent := launcherAgent{token: c.Token, run: run}
		if asks {
			said[agent] = w.launcherSaysWork(ctx, agent)
		}
		return said[agent]
	}
	workerStands := sync.OnceValues(func() (bool, error) { return w.workerOfClosedIssueStands(ctx, issue) })
	closed, err := w.idleStore.ReleaseIdleIssue(ctx, w.projectID, issue, now, func(view pods.IdleView) (store.IdleReleaseMark, error) {
		decision = workflow.LeftPodClose(view, work)
		asks = false
		if decision.Close {
			stands, err := workerStands()
			if err != nil {
				return store.IdleReleaseMark{}, fmt.Errorf("read whether a worker its close kept still holds the pod of %s: %w", issue, err)
			}
			view.RetroHolds = view.RetroHolds || stands
			decision = workflow.LeftPodClose(view, work)
		}
		holding = view.Holding
		gone = false
		if !decision.Close {
			return store.IdleReleaseMark{}, nil
		}
		if _, present := w.idleRuntime.IssueSandbox(issue); !present {
			gone = true
			return store.IdleReleaseMark{}, nil
		}
		pod, known := w.idleRuntime.IssuePod(issue)
		if !known {
			return store.IdleReleaseMark{}, fmt.Errorf("identify the pod of %s: runtime metadata is unavailable", issue)
		}
		return leftPodStopRows(view, decision, now, view.NewestTurnStart(), pod)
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
		w.recordKeptPod(ctx, issue, decision.Hold, strings.Join(decision.HoldKinds, ","), holding, now)
	}
}

type launcherAgent struct {
	token claim.Token
	run   taskway.Run
}

func (w *workflowRuntime) launcherSaysWork(ctx context.Context, agent launcherAgent) claim.SessionWork {
	if !w.agentRuns.stateTold(agent.token, agent.run.Generation) || w.agentRuns.owesTurnEnd(agent.token, agent.run.Generation) {
		return claim.WorkUnreported
	}
	status, err := w.idleRuntime.AgentAdmission(ctx, agent.token, agent.run.PodUID, agent.run.Generation)
	switch {
	case err != nil:
		w.log.Warn("left pod close: the launcher did not say whether its agent still works, so the pod is kept",
			"claim", agent.token, "generation", agent.run.Generation, "error", err)
		return claim.WorkUnreported
	case status.TurnOpen || status.JobsRunning || status.WorkOwed:
		return claim.WorkRunning
	}
	return claim.WorkSettled
}

func (w *workflowRuntime) workerOfClosedIssueStands(ctx context.Context, issue string) (bool, error) {
	if w.taskIssues == nil {
		return false, nil
	}
	team, err := w.idleStore.TaskTeamRun(ctx, issue)
	if err != nil || team == "" {
		return false, err
	}
	snapshot, err := w.taskIssues.client.WorkflowSnapshot(ctx, issue)
	if err != nil || snapshot.Open || snapshot.Status != record.DoneStatus {
		return false, err
	}
	local, err := w.readLocalTaskIssueFacts(ctx, issue)
	if err != nil {
		return false, err
	}
	workers, err := w.heldTaskCloseWorkers(ctx, snapshot, local.verifiedClose)
	return slices.ContainsFunc(workers, func(worker intake.TaskCloseWorker) bool {
		attempt, _ := taskAttemptOf(snapshot, worker.Attempt)
		return !strings.HasPrefix(worker.Task, claim.RetroTaskPrefix) || teamHoldsPlan(snapshot, attempt, w.dispatchProject)
	}), err
}

func (w *workflowRuntime) closedLeftPod(ctx context.Context, issue string, decision workflow.IdleDecision, holding bool) error {
	if holding {
		if err := w.idleStore.EndPodHoldStreaks(ctx, w.projectID, issue); err != nil {
			return err
		}
	}
	claims := len(decision.Claims)
	pg.OnCommit(ctx, func() {
		w.log.Info("left pod close: queued cleanup for the pod of an issue that left the workflow",
			"issue", issue, "roles", claims)
		w.wakeOutbox(issue, record.OutboxKindIssueSuspend)
	})
	return nil
}

func recordableHold(hold workflow.IdleHold) bool {
	switch hold {
	case workflow.IdleHoldNone, workflow.IdleHoldNotIdle, workflow.IdleHoldNoPod, workflow.IdleHoldReleasing:
		return false
	}
	return true
}

func (w *workflowRuntime) recordKeptPod(ctx context.Context, issue string, hold workflow.IdleHold,
	detail string, holding bool, now time.Time) {
	if !recordableHold(hold) {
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

type markRows struct {
	issue, act string
	now        time.Time
	rows       []store.IdleReleaseRow
}

func (m *markRows) add(payload record.OutboxPayload) error {
	row, err := record.NewOutboxRow(m.issue, payload, m.now)
	if err != nil {
		return fmt.Errorf("encode the %s of %s's %s: %w", payload.OutboxKind(), m.issue, m.act, err)
	}
	m.rows = append(m.rows, store.IdleReleaseRow{Kind: string(row.Kind), Payload: row.Payload})
	return nil
}

func leftPodStopRows(view pods.IdleView, decision workflow.IdleDecision, now, turnStart time.Time, pod string) (store.IdleReleaseMark, error) {
	rows := markRows{issue: view.Issue, act: "close", now: now}
	fence := &turnStart
	reason := fmt.Sprintf("%s left the workflow", view.Issue)
	for _, c := range decision.Claims {
		named, err := record.SuperviseClaimNamed(view.Project, view.Issue, c.Role, c.Token)
		if err != nil {
			return store.IdleReleaseMark{}, fmt.Errorf("name the claim whose session %s's close ends for its %s: %w", view.Issue, c.Role, err)
		}
		if err := rows.add(record.SuperviseRequest{Op: "end_session", Tree: view.Tree, Role: c.Role, Claim: named,
			Generation: view.Generation, Reason: reason, TurnStart: fence, PodUID: pod}); err != nil {
			return store.IdleReleaseMark{}, err
		}
	}
	if err := rows.add(record.IssueSuspend{Tree: view.Tree, Generation: view.Generation,
		TreeGeneration: view.Root.Generation, TurnStart: fence, PodUID: pod}); err != nil {
		return store.IdleReleaseMark{}, err
	}
	return store.IdleReleaseMark{Rows: rows.rows}, nil
}
