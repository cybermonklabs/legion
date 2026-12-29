package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type outsideTaskCapabilityCheck func(context.Context, string, dispatch.WorkflowTask, ghrepo.Repository) error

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

func (q *taskIssueQueue) takeOutsideTask(ctx context.Context, teamIssue, teamRun, architectSession string, source dispatch.WorkflowSnapshot, key string, check outsideTaskCapabilityCheck, authorize func() error) (dispatch.TaskGrant, error) {
	slot, task, found := outsideTaskSlot(source, key)
	if source.Issue == teamIssue || !source.Open || !found || slot.Cancelled || slot.ClosedAt != nil || slot.Child != nil || task.ChildIssue != "" {
		return dispatch.TaskGrant{}, store.ErrTaskCustodyChanged
	}

	local, err := store.ReadTaskTeam(ctx, q.work.pool, q.work.dispatchProject, teamIssue, teamRun)
	if err != nil {
		return dispatch.TaskGrant{}, err
	}
	if !local.Admitted || architectSession == "" {
		return dispatch.TaskGrant{}, store.ErrTaskCustodyChanged
	}
	if slot.Attempt != "" {
		attempt, held := currentOutsideTask(source, slot)
		if !held || attempt.TeamIssue != teamIssue || attempt.TeamRun != teamRun ||
			!outsideAttemptMatches(q.work.dispatchProject, source.Issue, slot, attempt) {
			return dispatch.TaskGrant{}, store.ErrTaskCustodyChanged
		}
		if err := q.work.bootStore.RememberOutsideTaskGrants(ctx, []store.OutsideTaskGrant{outsideTaskGrantOf(source.Issue, attempt)}); err != nil {
			return dispatch.TaskGrant{}, err
		}
		if !slot.Ready {
			if err := authorize(); err != nil {
				return dispatch.TaskGrant{}, err
			}
			grant, err := q.client.TakeTask(ctx, source.Issue, key, dispatch.TaskTake{
				TeamIssue: teamIssue, TeamRun: teamRun, ArchitectSession: architectSession, HeldAttempt: attempt.ID,
				RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision,
			})
			if err != nil {
				return dispatch.TaskGrant{}, err
			}
			q.trackOutsideIssue(source.Issue, teamIssue)
			q.wakeOutsideIssue(source.Issue)
			return grant, nil
		}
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
	// The actor is authenticated on each call. A retry keeps the original request's inputs.
	take.ArchitectSession = architectSession
	take.TeamRun, take.RequestID, take.ReadinessRevision = saved.TeamRun, saved.RequestID, saved.ReadinessRevision
	local, err = store.ReadTaskTeam(ctx, q.work.pool, q.work.dispatchProject, teamIssue, teamRun)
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

func (w *workflowRuntime) releaseUnstartedOutsideTasks(ctx context.Context, client dispatch.TaskWorkflowClient, issue string, launches []store.SavedTaskLaunch) error {
	for _, launch := range launches {
		source := launch.Issue
		snapshot, err := readOutsideTaskSnapshot(ctx, client.WorkflowSnapshot, source)
		if dispatch.Missing(err) && !dispatch.NoRoute(err) {
			continue
		}
		if err != nil {
			return err
		}
		slots := taskSlots(snapshot)
		index := slices.IndexFunc(slots, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Key == launch.Task && !slot.Cancelled })
		if index < 0 {
			continue
		}
		slot := slots[index]
		id := outsideTeamTaskReleaseID(issue, source, dispatch.WorkflowTaskSlot{
			Key: launch.Task, Attempt: launch.Attempt, TeamRun: launch.TeamRun,
		})
		if slot.ClosedAt == nil && slot.ReleaseID == id {
			grant := store.OutsideTaskGrant{Issue: source, Task: launch.Task, Attempt: launch.Attempt, TeamRun: launch.TeamRun, Team: issue}
			if err := w.bootStore.RecordOutsideTaskRelease(ctx, grant, id); err != nil {
				return err
			}
			continue
		}
		if slot.Attempt != launch.Attempt || !onlyUnregisteredOutsideLaunch(snapshot, launch) {
			continue
		}
		attempt, found := currentOutsideTask(snapshot, slot)
		if !found || attempt.TeamIssue != issue || attempt.TeamRun != launch.TeamRun ||
			!outsideAttemptMatches(w.dispatchProject, source, slot, attempt) {
			continue
		}
		receipt, owned, err := closeOwnedOutsideTaskGrant(ctx, client, source, slot, id)
		if taskCustodyRefusal(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !owned || len(receipt.RetiredWithoutEnd) != 0 || len(receipt.Launches) != 1 || receipt.Launches[0].Attempt != launch.Attempt ||
			receipt.Launches[0].Number != launch.Launch ||
			receipt.Launches[0].BindingID != "" && receipt.Launches[0].BindingID != launch.BindingID {
			continue
		}
		if err := w.openEndedTaskGrant(ctx, client, source, attempt.TeamRun, receipt); err != nil {
			return err
		}
		if err := w.bootStore.RecordOutsideTaskRelease(ctx, outsideTaskGrantOf(source, attempt), receipt.ReleaseID); err != nil {
			return err
		}
	}
	return nil
}

func onlyUnregisteredOutsideLaunch(snapshot dispatch.WorkflowSnapshot, stopped store.SavedTaskLaunch) bool {
	count := 0
	for _, attempt := range snapshot.Attempts {
		if attempt.TaskKey != stopped.Task {
			continue
		}
		for _, launch := range attempt.Launches {
			if launch.Retired {
				continue
			}
			if attempt.ID != stopped.Attempt || launch.Number != stopped.Launch || launch.Session != "" {
				return false
			}
			count++
		}
	}
	return count == 1
}

func (w *workflowRuntime) releaseExecutingTeamTasks(ctx context.Context, row record.OutboxRow, mayClose bool) error {
	issue := row.Issue
	if w.taskIssues == nil {
		return nil
	}
	client := w.taskIssues.client
	sources, err := w.bootStore.OutsideTaskSources(ctx, issue)
	if err != nil {
		return err
	}
	for _, source := range w.taskIssues.outsideOfTeam(issue) {
		if !slices.Contains(sources, source) {
			sources = append(sources, source)
		}
	}
	if len(sources) == 0 {
		return nil
	}
	teamRun, err := w.bootStore.TaskTeamRun(ctx, issue)
	if err != nil || teamRun == "" {
		return err
	}
	for _, source := range sources {
		snapshot, err := readOutsideTaskSnapshot(ctx, client.WorkflowSnapshot, source)
		if dispatch.Missing(err) && !dispatch.NoRoute(err) {
			continue
		}
		if err != nil {
			return err
		}
		if err := w.bootStore.RememberOutsideTaskGrants(ctx, outsideTaskGrantsIn(w.dispatchProject, snapshot)); err != nil {
			return err
		}
		if err := w.rememberCompletedOutsideReleases(ctx, snapshot, issue, teamRun); err != nil {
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
			id := outsideTeamTaskReleaseID(issue, source, slot)
			receipt, owned, err := closeOwnedOutsideTaskGrant(ctx, client, source, slot, id)
			if taskCustodyRefusal(err) {
				continue
			}
			if err != nil {
				return err
			}
			if !owned {
				continue
			}
			if err := w.openTaskGrant(ctx, client, source, attempt.TeamRun, receipt); err != nil {
				return err
			}
			if err := w.bootStore.RecordOutsideTaskRelease(ctx, outsideTaskGrantOf(source, attempt), receipt.ReleaseID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *workflowRuntime) rememberCompletedOutsideReleases(ctx context.Context, snapshot dispatch.WorkflowSnapshot, issue, teamRun string) error {
	opened := make(map[string]dispatch.WorkflowTaskSlot)
	for _, slot := range taskSlots(snapshot) {
		if slot.Key != "" && !slot.Cancelled && slot.ClosedAt == nil && slot.ReleaseID != "" {
			opened[slot.Key] = slot
		}
	}
	if len(opened) == 0 {
		return nil
	}
	for _, attempt := range snapshot.Attempts {
		slot, found := opened[attempt.TaskKey]
		if !found || attempt.ID == "" || attempt.ID == slot.Attempt ||
			attempt.TeamProject != w.dispatchProject || attempt.TeamIssue != issue || attempt.TeamRun != teamRun {
			continue
		}
		// Only Open clears the close time while retaining the operation ID.
		prior := dispatch.WorkflowTaskSlot{Key: slot.Key, Attempt: attempt.ID, TeamRun: teamRun}
		if outsideTeamTaskReleaseID(issue, snapshot.Issue, prior) != slot.ReleaseID {
			continue
		}
		if err := w.bootStore.RecordOutsideTaskRelease(ctx, outsideTaskGrantOf(snapshot.Issue, attempt), slot.ReleaseID); err != nil {
			return err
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

func (w *workflowRuntime) endClosedOutsideTaskGrant(ctx context.Context, issue string, attempt dispatch.WorkflowAttempt) error {
	launches, err := w.endTaskGrant(ctx, issue, attempt.TaskKey, attempt.TeamRun)
	if err != nil {
		return err
	}
	for _, launch := range launches {
		if launch.Attempt != attempt.ID || launch.BindingID == "" || !outsideTaskNeverStarted(launch) ||
			!slices.ContainsFunc(attempt.Launches, func(confirmed dispatch.WorkflowLaunch) bool {
				return confirmed.Number == launch.Launch && confirmed.BindingID == launch.BindingID &&
					confirmed.Session == "" && confirmed.ScopeEndedAt == nil
			}) {
			continue
		}
		saved, err := w.bootStore.ReadTaskLaunch(ctx, launch.TaskLaunch, launch.TeamRun)
		if err != nil {
			return err
		}
		if saved.BindingID != launch.BindingID || saved.ScopeEnd == nil || saved.ScopeEnd.Kind != report.TaskScopeNotStarted {
			return fmt.Errorf("closed outside task %s/%s lacks exact never-started evidence for launch %s/%d",
				issue, attempt.TaskKey, launch.Attempt, launch.Launch)
		}
		client, ok := w.dispatch.(dispatch.TaskLaunchExecutionClient)
		if !ok {
			return errors.New("Dispatch client cannot write task launch execution")
		}
		if err := client.PutTaskLaunchExecution(ctx, issue, launch.Attempt, launch.Launch, report.LaunchExecution{
			TeamRun: launch.TeamRun, BindingID: launch.BindingID, ScopeEnd: saved.ScopeEnd,
		}); err != nil {
			return err
		}
	}
	return nil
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
		return w.endClosedOutsideTaskGrant(ctx, source.Issue, attempt)
	}
	local, err := store.ReadTaskTeam(ctx, w.pool, w.dispatchProject, attempt.TeamIssue, attempt.TeamRun)
	if err != nil || local.Tree == "" {
		return err
	}
	team, err := snapshots.WorkflowSnapshot(ctx, attempt.TeamIssue)
	if err != nil {
		return err
	}
	definition := attempt.Definition
	unselectedPlan := slot.Key == "@plan" && source.Plan == nil &&
		definition.Role != "implementer" && definition.Type != "implementation"
	facts := taskgraph.Issue{
		Runnable: source.Open,
		Stopped:  local.StoppedBy != "" || dispatch.Parked(local.Status) || dispatch.Parked(team.Status) || !team.Open || !team.Labeled,
		Admitted: local.Admitted && holdsOwnPlan(team, w.dispatchProject, attempt.TeamRun),
		Selected: true,
		TeamRun:  attempt.TeamRun,
		Slots:    []taskgraph.Slot{taskSchedulingSlot(slot, definition, false)},
	}
	facts.Slots[0].LaunchOnly = true
	facts.Slots[0].LaunchReady = attempt.Report == nil && (slot.LaunchReady || unselectedPlan)
	setSchedulingAttempts(&facts, source)
	setReturnFacts(&facts, source)
	for _, action := range taskgraph.Decide(facts) {
		switch action.Kind {
		case taskgraph.Release:
			id := outsideTeamTaskReleaseID(attempt.TeamIssue, source.Issue, slot)
			return w.releaseTaskGrant(ctx, client, source, slot, attempt.TeamRun, id)
		case taskgraph.Retry:
			return w.applyTaskRetry(ctx, source, slot, action)
		case taskgraph.NotifyCI:
			if err := w.notifyTaskCI(ctx, source, action.Attempt); err != nil {
				return err
			}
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
