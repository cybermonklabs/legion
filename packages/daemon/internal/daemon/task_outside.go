package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type outsideTaskCapabilityCheck func(context.Context, string, dispatch.WorkflowTask, ghrepo.Repository) error

func (q *taskIssueQueue) authorizeOutsideTeam(ctx context.Context, teamIssue, teamRun string) (store.TaskTeam, error) {
	local, err := store.ReadTaskTeam(ctx, q.work.pool, q.work.dispatchProject, teamIssue, teamRun)
	if err != nil {
		return store.TaskTeam{}, err
	}
	if !local.Admitted {
		return store.TaskTeam{}, store.ErrTaskCustodyChanged
	}
	team, err := q.client.WorkflowSnapshot(ctx, teamIssue)
	if err != nil {
		return store.TaskTeam{}, err
	}
	if team.PlanTask != nil && team.PlanTask.Ready && team.PlanTask.Attempt == "" {
		saved, err := q.work.bootStore.ReserveTaskTake(ctx, teamIssue, team.PlanTask.Key, team.PlanTask.ReadinessRevision)
		if err != nil {
			return store.TaskTeam{}, err
		}
		grant, err := q.client.TakeTask(ctx, teamIssue, saved.Task, dispatch.TaskTake{
			TeamRun: saved.TeamRun, RequestID: saved.RequestID, ReadinessRevision: saved.ReadinessRevision,
		})
		if taskCustodyRefusal(err) {
			return store.TaskTeam{}, errors.Join(store.ErrTaskCustodyChanged, q.work.bootStore.RefuseTaskTake(ctx, saved))
		}
		if err != nil {
			return store.TaskTeam{}, err
		}
		if err := q.work.bootStore.RecordTaskTake(ctx, saved, grant.Attempt); err != nil {
			return store.TaskTeam{}, err
		}
		team, err = q.client.WorkflowSnapshot(ctx, teamIssue)
		if err != nil {
			return store.TaskTeam{}, err
		}
	}
	if !holdsOwnPlan(team, q.work.dispatchProject, teamRun) {
		return store.TaskTeam{}, store.ErrTaskCustodyChanged
	}
	return local, nil
}

func outsideTaskSlot(source dispatch.WorkflowSnapshot, key string) (dispatch.WorkflowTaskSlot, dispatch.WorkflowTask, bool) {
	if key == "@plan" && source.PlanTask != nil {
		return *source.PlanTask, dispatch.WorkflowTask{ID: "@plan", Role: string(claim.RolePlanner)}, true
	}
	if source.Plan != nil {
		for _, slot := range source.Tasks {
			if slot.Key != key {
				continue
			}
			for _, definition := range source.Plan.Tasks {
				if definition.ID == slot.ID {
					return slot, definition, true
				}
			}
			break
		}
	}
	return dispatch.WorkflowTaskSlot{}, dispatch.WorkflowTask{}, false
}

func outsideTaskRepository(source dispatch.WorkflowSnapshot, task dispatch.WorkflowTask) (ghrepo.Repository, error) {
	name := task.Repository
	if name == "" && source.Repository != nil {
		name = *source.Repository
	}
	return ghrepo.Parse("the repository of the original task on "+source.Issue, name)
}

func (q *taskIssueQueue) takeOutsideTask(ctx context.Context, teamIssue, teamRun string, source dispatch.WorkflowSnapshot, key string, check outsideTaskCapabilityCheck, authorize func() error) (dispatch.TaskGrant, error) {
	slot, task, found := outsideTaskSlot(source, key)
	if source.Issue == teamIssue || !source.Open || !found || slot.Cancelled || slot.ClosedAt != nil || slot.Child != nil || task.ChildIssue != "" {
		return dispatch.TaskGrant{}, store.ErrTaskCustodyChanged
	}
	if slot.Attempt != "" {
		attempt, held := currentOutsideTask(source, slot)
		if !held || attempt.TeamIssue != teamIssue || attempt.TeamRun != teamRun ||
			!outsideAttemptMatches(q.work.dispatchProject, source.Issue, slot, attempt) {
			return dispatch.TaskGrant{}, store.ErrTaskCustodyChanged
		}
		if _, err := q.authorizeOutsideTeam(ctx, teamIssue, teamRun); err != nil {
			return dispatch.TaskGrant{}, err
		}
		if err := authorize(); err != nil {
			return dispatch.TaskGrant{}, err
		}
		q.trackOutsideIssue(source.Issue, teamIssue)
		q.wakeOutsideIssue(source.Issue)
		return dispatch.TaskGrant{Task: key, Attempt: attempt.ID, TeamRun: teamRun}, nil
	}
	if !slot.Ready {
		return dispatch.TaskGrant{}, store.ErrTaskCustodyChanged
	}
	repo, err := outsideTaskRepository(source, task)
	if err != nil {
		return dispatch.TaskGrant{}, err
	}
	if err := check(ctx, teamIssue, task, repo); err != nil {
		return dispatch.TaskGrant{}, err
	}
	request := dispatch.TaskTake{TeamIssue: teamIssue, Capability: &dispatch.TaskCapability{Repository: repo.String(), Role: task.Role},
		DependencyInputs: slot.DependencyInputs}
	basis, err := json.Marshal(request)
	if err != nil {
		return dispatch.TaskGrant{}, err
	}
	if _, err := q.authorizeOutsideTeam(ctx, teamIssue, teamRun); err != nil {
		return dispatch.TaskGrant{}, err
	}
	if err := authorize(); err != nil {
		return dispatch.TaskGrant{}, err
	}
	saved, err := q.work.bootStore.ReserveOutsideTaskTake(ctx, teamIssue, teamRun, source.Issue, key, slot.ReadinessRevision, string(basis))
	if err != nil {
		return dispatch.TaskGrant{}, err
	}
	var take dispatch.TaskTake
	if err := json.Unmarshal([]byte(saved.TakeBasis), &take); err != nil {
		return dispatch.TaskGrant{}, err
	}
	if take.TeamIssue != request.TeamIssue || take.Capability == nil || *take.Capability != *request.Capability {
		return dispatch.TaskGrant{}, store.ErrTaskCustodyChanged
	}
	take.TeamRun, take.RequestID, take.ReadinessRevision = saved.TeamRun, saved.RequestID, saved.ReadinessRevision
	local, err := store.ReadTaskTeam(ctx, q.work.pool, q.work.dispatchProject, teamIssue, teamRun)
	if err != nil {
		return dispatch.TaskGrant{}, err
	}
	if !local.Admitted {
		return dispatch.TaskGrant{}, store.ErrTaskCustodyChanged
	}
	q.trackOutsideIssue(source.Issue, teamIssue)
	if err := authorize(); err != nil {
		return dispatch.TaskGrant{}, err
	}
	grant, err := q.client.TakeTask(ctx, source.Issue, key, take)
	if err != nil {
		var refusal *dispatch.Error
		if saved.Attempt == "" && errors.As(err, &refusal) && refusal.Status == http.StatusConflict {
			return dispatch.TaskGrant{}, errors.Join(err, q.work.bootStore.RefuseTaskTake(ctx, saved))
		}
		q.requestRoster()
		return dispatch.TaskGrant{}, err
	}
	if err := q.work.bootStore.RecordTaskTake(ctx, saved, grant.Attempt); err != nil {
		q.requestRoster()
		return dispatch.TaskGrant{}, err
	}
	q.wakeOutsideIssue(source.Issue)
	return grant, nil
}

func currentOutsideTask(source dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot) (dispatch.WorkflowAttempt, bool) {
	for _, attempt := range source.Attempts {
		if attempt.ID == slot.Attempt {
			return attempt, true
		}
	}
	return dispatch.WorkflowAttempt{}, false
}

func (w *workflowRuntime) releaseExecutingTeamTasks(ctx context.Context, row record.OutboxRow, mayClose bool) error {
	if w.taskIssues == nil {
		return nil
	}
	client := w.taskIssues.client
	issue := row.Issue
	sources, err := w.bootStore.OutsideTaskSources(ctx, issue)
	if err != nil {
		return err
	}
	for _, source := range w.taskIssues.outsideOfTeam(issue) {
		if !slices.Contains(sources, source) {
			sources = append(sources, source)
		}
	}
	for _, source := range sources {
		snapshot, err := client.WorkflowSnapshot(ctx, source)
		if dispatch.Missing(err) && !dispatch.NoRoute(err) {
			continue
		}
		if err != nil {
			return err
		}
		for _, slot := range taskSlots(snapshot) {
			attempt, found := currentOutsideTask(snapshot, slot)
			if !found || attempt.TeamIssue != issue || !outsideAttemptMatches(w.dispatchProject, source, slot, attempt) || slot.Cancelled {
				continue
			}
			if !mayClose && slot.ClosedAt == nil {
				continue
			}
			id := taskReleaseID("lifecycle", row.ID, issue, source, slot)
			receipt, owned, err := closeOwnedTaskGrant(ctx, client, source, slot, id)
			if taskCustodyRefusal(err) {
				continue
			}
			if err != nil {
				return err
			}
			if owned {
				if err := w.openTaskGrant(ctx, client, source, attempt.TeamRun, receipt); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (w *workflowRuntime) applyOutsideTasks(ctx context.Context, source dispatch.WorkflowSnapshot, snapshots dispatch.TaskPlanClient) error {
	var failures []error
	for _, slot := range taskSlots(source) {
		attempt, held := currentOutsideTask(source, slot)
		if !held || !outsideAttemptMatches(w.dispatchProject, source.Issue, slot, attempt) {
			continue
		}
		if err := w.applyOutsideTask(ctx, source, slot, attempt, snapshots); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (w *workflowRuntime) applyOutsideTask(ctx context.Context, source dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot, attempt dispatch.WorkflowAttempt, snapshots dispatch.TaskPlanClient) error {
	client, ok := w.dispatch.(dispatch.TaskWorkflowClient)
	if !ok {
		return errors.New("the daemon cannot confirm outside task custody in Dispatch")
	}
	if slot.Cancelled {
		return nil
	}
	if slot.ClosedAt != nil {
		_, err := w.endTaskGrant(ctx, source.Issue, slot.Key, attempt.TeamRun)
		return err
	}
	local, err := store.ReadTaskTeam(ctx, w.pool, w.dispatchProject, attempt.TeamIssue, attempt.TeamRun)
	if err != nil || local.Tree == "" {
		return err
	}
	team, err := snapshots.WorkflowSnapshot(ctx, attempt.TeamIssue)
	if err != nil {
		return err
	}
	facts := taskgraph.Issue{
		Runnable: source.Open,
		Stopped:  local.StoppedBy != "" || dispatch.Parked(local.Status) || dispatch.Parked(team.Status) || !team.Open || !team.Labeled,
		Admitted: local.Admitted && holdsOwnPlan(team, w.dispatchProject, attempt.TeamRun),
		Approved: slot.LaunchReady,
		Selected: true,
		TeamRun:  attempt.TeamRun,
		Slots: []taskgraph.Slot{{
			Key: slot.Key, Attempt: slot.Attempt, TeamRun: slot.TeamRun, Role: attempt.Definition.Role, Type: attempt.Definition.Type,
			LaunchReady: attempt.Report == nil && (slot.LaunchReady || slot.Key == "@plan" && source.Plan == nil),
		}},
	}
	for _, action := range taskgraph.Decide(facts) {
		switch action.Kind {
		case taskgraph.Release:
			return w.releaseTaskGrant(ctx, client, source, slot, attempt.TeamRun)
		case taskgraph.Launch:
			allowed, err := w.taskLaunchAllowed(ctx, attempt.TeamIssue)
			if err != nil || !allowed {
				return err
			}
			return w.runSelectedTask(ctx, client, source, slot, attempt)
		}
	}
	return nil
}
