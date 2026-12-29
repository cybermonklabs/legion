package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type projectTaskProcessReader interface {
	ProjectTaskProcessAlive(context.Context, runtime.ProjectSandbox, runtime.Locator) (bool, error)
}

func abortableProjectTasks(closed closedProjectTasks, scope *projectReleaseScope, notSent map[claim.Token]bool) []store.ProjectTaskReleaseIntent {
	var abortable []store.ProjectTaskReleaseIntent
	for _, task := range closed.tasks {
		intent := task.intent
		if !task.first || intent.Pod != scope.pod.sandbox || intent.Pod.UID == "" || intent.Pod.PodUID == "" || len(intent.Launches) == 0 {
			continue
		}
		allRefused := true
		for _, launch := range intent.Launches {
			target, found := scope.targets[launch.Claim]
			if !found || !notSent[launch.Claim] || !matchesProjectAbortLaunch(intent, launch) ||
				target.Issue != intent.Issue || target.Tree != launch.Tree || target.Session != launch.Session ||
				target.Generation != launch.Generation || !supervise.SameProjectReleaseLocator(target.Locator, launch.Locator) {
				allRefused = false
				break
			}
		}
		if allRefused {
			abortable = append(abortable, intent)
		}
	}
	return abortable
}

func matchesProjectAbortLaunch(intent store.ProjectTaskReleaseIntent, launch store.ProjectTaskReleaseLaunch) bool {
	loc := launch.Locator
	return launch.Attempt == intent.Attempt && launch.Number != 0 && launch.BindingID != "" && launch.Session != "" &&
		launch.Tree == intent.Pod.Tree && launch.Generation != 0 && loc != nil && loc.Sandbox != nil &&
		loc.Runtime == runtime.RuntimeSandbox && loc.Claim == launch.Claim && loc.Incarnation != "" &&
		loc.Sandbox.Name == intent.Pod.Name && loc.Sandbox.PodUID == intent.Pod.PodUID && loc.Sandbox.Generation == launch.Generation
}

func (r *projectReleaser) restoreRefusedProjectTasks(ctx context.Context, operation int64, client dispatch.TaskWorkflowClient,
	tasks []store.ProjectTaskReleaseIntent,
) error {
	w := r.taskWorkflow
	var failures error
	for _, intent := range tasks {
		err := w.bootStore.RecordProjectTaskAbort(ctx, w.projectID, operation, intent, store.ProjectTaskAbortPending)
		if err == nil {
			intent.Abort = store.ProjectTaskAbortPending
			err = w.replayProjectTaskAbort(ctx, client, operation, intent, true)
		}
		if err != nil {
			failures = errors.Join(failures, fmt.Errorf("restore project release %s of task %s: %w", intent.ReleaseID, intent.Task, err))
		}
	}
	return failures
}

func (w *workflowRuntime) replayProjectTaskAbort(ctx context.Context, client dispatch.TaskWorkflowClient, operation int64,
	intent store.ProjectTaskReleaseIntent, closed bool,
) error {
	abort, ok := client.(dispatch.ProjectTaskAbortClient)
	if !ok {
		return errors.New("Dispatch does not provide exact project task Abort")
	}
	id := report.ProjectTaskReleaseIdentity{Operation: operation, TeamRun: intent.TeamRun, Attempt: intent.Attempt}
	if intent.Abort != store.ProjectTaskAbortPending || operation <= 0 || id.ReleaseID(intent.Issue, intent.Task) != intent.ReleaseID || len(intent.Launches) == 0 {
		return store.ErrTaskCustodyChanged
	}
	input := report.ProjectTaskAbortInput{ProjectTaskReleaseIdentity: id, ReleaseID: intent.ReleaseID,
		Launches: make([]report.ProjectTaskReleaseLaunch, 0, len(intent.Launches))}
	for _, launch := range intent.Launches {
		if !matchesProjectAbortLaunch(intent, launch) {
			return store.ErrTaskCustodyChanged
		}
		if closed {
			if err := w.requireProjectTaskProcessAlive(ctx, intent, launch); err != nil {
				return err
			}
		}
		input.Launches = append(input.Launches, report.ProjectTaskReleaseLaunch{
			Attempt: launch.Attempt, Number: int64(launch.Number), BindingID: launch.BindingID, Session: launch.Session,
		})
	}
	receipt, err := abort.AbortProjectTaskRelease(ctx, intent.Issue, intent.Task, input)
	if err != nil {
		return err
	}
	if receipt.Task != intent.Task || receipt.ReleaseID != intent.ReleaseID || receipt.RestoredAttempt != intent.Attempt {
		return store.ErrTaskCustodyChanged
	}
	return w.bootStore.RecordProjectTaskAbort(ctx, w.projectID, operation, intent, store.ProjectTaskAbortConfirmed)
}

func (w *workflowRuntime) requireProjectTaskProcessAlive(ctx context.Context, intent store.ProjectTaskReleaseIntent, launch store.ProjectTaskReleaseLaunch) error {
	saved, err := w.readExactProjectLaunch(ctx, intent, launch)
	if err != nil {
		return err
	}
	if saved.EndedAt != nil || saved.ExecutionEndedAt != nil || saved.ScopeEnd != nil {
		return store.ErrTaskCustodyChanged
	}
	held, found, err := w.bootStore.ReadClaim(ctx, launch.Claim)
	if err != nil {
		return err
	}
	target := supervise.ProjectReleaseTarget{Claim: launch.Claim, Issue: intent.Issue, Tree: launch.Tree,
		Generation: launch.Generation, Session: launch.Session, Locator: launch.Locator}
	if !found || held.Project != w.projectID || !target.Matches(held) {
		return store.ErrTaskCustodyChanged
	}
	reader, ok := w.outbox.supervisor.deps.Runtime.(projectTaskProcessReader)
	if !ok {
		return errors.New("the runtime cannot verify the original project task process")
	}
	alive, err := reader.ProjectTaskProcessAlive(ctx, intent.Pod, *launch.Locator)
	if err != nil {
		return err
	}
	if !alive {
		return store.ErrTaskCustodyChanged
	}
	return nil
}
