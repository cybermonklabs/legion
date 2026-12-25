package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type outsideTaskCapabilityCheck func(context.Context, string, dispatch.WorkflowTask, ghrepo.Repository) error

type outsideTaskProcessEnd func(context.Context, store.SavedTaskLaunch) (bool, error)

func (s *supervision) outsideTaskCapability(w *workflowRuntime) outsideTaskCapabilityCheck {
	return func(ctx context.Context, issue string, task dispatch.WorkflowTask, repo ghrepo.Repository) error {
		role := claim.Role(task.Role)
		if !claim.IsRole(role) {
			return fmt.Errorf("role %q is unavailable for outside task %s of %s", role, task.ID, issue)
		}
		if _, err := runtime.LookupBackend(s.cfg.BackendFor(role)); err != nil {
			return err
		}
		if s.cfg.Runtime.Name == "tmux" {
			for _, name := range daemonTools {
				path := s.plan.tools[name]
				if !filepath.IsAbs(path) || !isExecutable(path) {
					return fmt.Errorf("role %s cannot run outside task %s of %s: %s is unavailable", role, task.ID, issue, name)
				}
			}
		}
		if pods, ok := s.runtime.(runtime.IssuePodRoles); ok {
			if _, lack := pods.PodLacks(issue, claim.Agent(role), role); lack.Any() {
				return fmt.Errorf("role %s cannot run outside task %s of %s: its worker pod lacks %s", role, task.ID, issue, lack.Names(claim.Agent(role), role))
			}
		}
		read, err := w.prepareLive(ctx, repo, nil)
		if err != nil {
			return err
		}
		if !claim.IsBuiltin(role) {
			roles, _, err := w.roleFiles.definitions(ctx, read.Name, read.DefaultBranch, []string{string(role)})
			if err != nil {
				return err
			}
			if len(roles) == 0 {
				return fmt.Errorf("role %s is unavailable in repository %s", role, repo)
			}
		}
		return nil
	}
}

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
	if err := check(ctx, source.Issue, task, repo); err != nil {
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
	if err := json.Unmarshal([]byte(saved.OutsideBasis), &take); err != nil {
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

func (q *taskIssueQueue) confirmOutsideTaskLaunch(ctx context.Context, source dispatch.WorkflowSnapshot, launch claim.TaskLaunch, worker supervise.Claim, binding report.Binding) (store.SavedTaskLaunch, error) {
	slot, _, found := outsideTaskSlot(source, launch.Task)
	attempt, held := currentOutsideTask(source, slot)
	if !found || !held || source.Issue != launch.Issue || attempt.ID != launch.Attempt || !source.Open || !attempt.Current ||
		slot.ClosedAt != nil || attempt.Report != nil || worker.Issue != launch.Issue || string(worker.Role) != attempt.Definition.Role ||
		!outsideAttemptMatches(q.work.dispatchProject, source.Issue, slot, attempt) {
		return store.SavedTaskLaunch{}, store.ErrTaskCustodyChanged
	}
	team, err := q.authorizeOutsideTeam(ctx, attempt.TeamIssue, attempt.TeamRun)
	if err != nil {
		return store.SavedTaskLaunch{}, err
	}
	if worker.Tree != team.Tree || worker.Project != q.work.projectID {
		return store.SavedTaskLaunch{}, store.ErrTaskCustodyChanged
	}
	repo, err := outsideTaskRepository(source, attempt.Definition)
	if err != nil {
		return store.SavedTaskLaunch{}, err
	}
	saved, err := q.work.bootStore.ReserveTaskLaunch(ctx, launch, attempt.TeamRun, worker.Token)
	if err != nil {
		return store.SavedTaskLaunch{}, err
	}
	binding.TeamRun, binding.BindingID, binding.Session = saved.TeamRun, saved.BindingID, worker.Session
	binding.Repository, binding.ReadinessRevision = repo.String(), slot.ReadinessRevision
	confirmed, err := q.client.ConfirmTaskLaunch(ctx, launch.Issue, launch.Attempt, launch.Launch, binding)
	if err != nil {
		return store.SavedTaskLaunch{}, err
	}
	if confirmed.Placement == nil || !strings.EqualFold(confirmed.Placement.Repository, repo.String()) {
		return store.SavedTaskLaunch{}, fmt.Errorf("Dispatch confirmed a different repository for %s task %s", launch.Issue, launch.Task)
	}
	if err := q.work.bootStore.RecordTaskConfirmation(ctx, saved, *confirmed.Placement, binding.Session); err != nil {
		return store.SavedTaskLaunch{}, err
	}
	saved.Placement, saved.Session = confirmed.Placement, binding.Session
	return saved, nil
}

func currentOutsideTask(source dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot) (dispatch.WorkflowAttempt, bool) {
	for _, attempt := range source.Attempts {
		if attempt.ID == slot.Attempt {
			return attempt, true
		}
	}
	return dispatch.WorkflowAttempt{}, false
}

func (q *taskIssueQueue) releaseOutsideTask(ctx context.Context, source dispatch.WorkflowSnapshot, key string, end outsideTaskProcessEnd) error {
	slot, _, found := outsideTaskSlot(source, key)
	attempt, held := currentOutsideTask(source, slot)
	if !found || !held || !outsideAttemptMatches(q.work.dispatchProject, source.Issue, slot, attempt) {
		return store.ErrTaskCustodyChanged
	}
	team, err := store.ReadTaskTeam(ctx, q.work.pool, q.work.dispatchProject, attempt.TeamIssue, attempt.TeamRun)
	if err != nil {
		return err
	}
	if team.Tree == "" {
		return store.ErrTaskCustodyChanged
	}
	if slot.ClosedAt == nil && !dispatch.Parked(team.Status) && team.Status != "done" {
		live, err := q.work.dispatch.IssueRow(ctx, attempt.TeamIssue)
		if err != nil {
			return err
		}
		if dispatch.CarriesLegionLabel(live.Labels) {
			return nil
		}
	}
	closing, err := q.client.CloseTaskRelease(ctx, source.Issue, key, dispatch.TaskReleaseClose{TeamRun: attempt.TeamRun, Attempt: attempt.ID})
	if err != nil {
		return err
	}
	if closing.ClosedAt == nil || slot.ClosedAt != nil && closing.ReleaseID != slot.ReleaseID {
		return store.ErrTaskCustodyChanged
	}
	ended := make([]dispatch.TaskLaunchEnd, 0, len(closing.Launches))
	for _, launch := range closing.Launches {
		identity := claim.TaskLaunch{Issue: source.Issue, Task: key, Attempt: launch.Attempt, Launch: launch.Number}
		saved, err := q.work.bootStore.ReadTaskLaunch(ctx, identity, attempt.TeamRun)
		if err != nil {
			return err
		}
		switch {
		case saved.EndedAt != nil:
		case saved.ProcessGeneration == 0:
			if err := q.work.bootStore.EndUnstartedTaskLaunch(ctx, saved); err != nil {
				return err
			}
		default:
			finished, err := end(ctx, saved)
			if err != nil || !finished {
				return err
			}
			if err := q.work.bootStore.RecordTaskProcessExit(ctx, saved); err != nil {
				return err
			}
		}
		ended = append(ended, launch)
	}
	_, err = q.client.OpenTaskRelease(ctx, source.Issue, key, dispatch.TaskReleaseOpen{TeamRun: attempt.TeamRun, ReleaseID: closing.ReleaseID, Ended: ended})
	return err
}
