package daemon

import (
	"context"
	"fmt"
	"iter"
	"log/slog"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

const idleTickInterval = time.Minute

type issuePods interface {
	IssueSandbox(issue string) (name string, present bool)
	runtime.IssuePodReader
	runtime.IssueVolumeReader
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
	podUID := w.runningPod(issue)
	var gone bool
	closed, err := w.idleStore.ReleaseIdleIssue(ctx, w.projectID, issue, func(view pods.IdleView) (store.IdleReleaseMark, error) {
		view.PodUID = podUID
		decision = workflow.LeftPodClose(view, now)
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
		w.recordKeptPod(ctx, issue, decision.Hold, strings.Join(decision.HoldKinds, ","), holding, now)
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
				"issue", issue, "roles", claims)
		} else {
			w.log.Info("left pod close: reading the workspace of the pod of an issue that left the workflow while its tree runs on through the pod's launcher, before its close deletes the disk; no role process runs there",
				"issue", issue, "roles", claims)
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

func (m *markRows) add(payload record.OutboxPayload) error {
	row, err := record.NewOutboxRow(m.issue, payload, m.now)
	if err != nil {
		return fmt.Errorf("encode the %s of %s's %s: %w", payload.OutboxKind(), m.issue, m.act, err)
	}
	m.rows = append(m.rows, store.IdleReleaseRow{Kind: string(row.Kind), Payload: row.Payload})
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
	if err := rows.add(check); err != nil {
		return store.IdleReleaseMark{}, err
	}
	return store.IdleReleaseMark{Rows: rows.rows}, nil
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
	reason := fmt.Sprintf("%s left the workflow", view.Issue)
	for _, c := range decision.Claims {
		named, err := record.SuperviseClaimNamed(view.Project, view.Issue, c.Role, c.Token)
		if err != nil {
			return store.IdleReleaseMark{}, fmt.Errorf("name the claim whose session %s's close ends for its %s: %w", view.Issue, c.Role, err)
		}
		if err := rows.add(record.SuperviseRequest{Op: "end_session", Tree: view.Tree, Role: c.Role, Claim: named,
			Generation: view.Generation, Reason: reason, TurnStart: fence}); err != nil {
			return store.IdleReleaseMark{}, err
		}
	}
	if err := rows.add(record.IssueSuspend{Tree: view.Tree, Generation: view.Generation,
		TreeGeneration: view.Root.Generation, TurnStart: fence, PodUID: pod}); err != nil {
		return store.IdleReleaseMark{}, err
	}
	return store.IdleReleaseMark{Rows: rows.rows}, nil
}
