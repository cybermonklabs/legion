package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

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
			if slot.TakeRepository != "" {
				return slot, dispatch.WorkflowTask{ID: slot.ID, BlockID: slot.Key, Role: slot.Role, Repository: slot.TakeRepository}, true
			}
			break
		}
	}
	return dispatch.WorkflowTaskSlot{}, dispatch.WorkflowTask{}, false
}

func outsideTaskRepository(source dispatch.WorkflowSnapshot, task dispatch.WorkflowTask, resolved string) (ghrepo.Repository, error) {
	name := cmp.Or(resolved, task.Repository)
	if name == "" && source.Repository != nil {
		name = *source.Repository
	}
	return ghrepo.Parse("the repository of the original task on "+source.Issue, name)
}

func savedOutsideTake(saved store.SavedTaskTake, team string) (dispatch.TaskTake, error) {
	var take dispatch.TaskTake
	if saved.ReturnBasis != "" {
		return take, store.ErrTaskCustodyChanged
	}
	if err := json.Unmarshal([]byte(saved.TakeBasis), &take); err != nil {
		return take, err
	}
	if take.TeamIssue != team || take.Capability == nil {
		return take, store.ErrTaskCustodyChanged
	}
	take.TeamRun, take.RequestID, take.ReadinessRevision = saved.TeamRun, saved.RequestID, saved.ReadinessRevision
	return take, nil
}

func (q *taskIssueQueue) settleOutsideTake(ctx context.Context, saved store.SavedTaskTake, take dispatch.TaskTake, architect string) (report.TaskTakeSettlement, error) {
	var answer report.TaskTakeSettlement
	client, ok := q.client.(dispatch.TaskTakeSettlementClient)
	if !ok {
		return answer, errors.New("the daemon cannot settle an outside Take in Dispatch")
	}
	answer, err := client.SettleOutsideTake(ctx, saved.Issue, saved.Task,
		report.TaskTakeSettlementRequest{TaskTake: take, CurrentArchitectSession: architect})
	switch {
	case dispatch.NoRoute(err):
		return answer, fmt.Errorf("retry the outside Take after Dispatch supports settling its saved request: %w", err)
	case err != nil:
		return answer, err
	case answer.Grant != nil:
		return answer, q.work.bootStore.RecordTaskTake(ctx, saved, answer.Grant.Attempt)
	case answer.Refusal != "":
		return answer, q.work.bootStore.RefuseSupersededOutsideTake(ctx, saved)
	default:
		return answer, nil
	}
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
			if saved, pending, err := q.work.bootStore.PendingOutsideTaskTake(ctx, teamIssue, teamRun, source.Issue, key); err != nil {
				return dispatch.TaskGrant{}, err
			} else if pending && saved.ReturnBasis == "" {
				take, err := savedOutsideTake(saved, teamIssue)
				if err != nil {
					return dispatch.TaskGrant{}, err
				}
				if err := authorize(); err != nil {
					return dispatch.TaskGrant{}, err
				}
				if _, err := q.settleOutsideTake(ctx, saved, take, architectSession); err != nil && !dispatch.NoRoute(err) {
					return dispatch.TaskGrant{}, err
				}
			}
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
	if !slot.Ready || legacyProductionTask(key) {
		return dispatch.TaskGrant{}, store.ErrTaskCustodyChanged
	}
	repo, err := outsideTaskRepository(source, task, slot.TakeRepository)
	if err != nil {
		return dispatch.TaskGrant{}, err
	}
	if err := check(ctx, teamIssue, task, repo); err != nil {
		return dispatch.TaskGrant{}, err
	}
	request := dispatch.TaskTake{TeamIssue: teamIssue, ArchitectSession: architectSession, DependencyInputs: slot.DependencyInputs,
		Capability: &dispatch.TaskCapability{Repository: repo.String(), Role: task.Role}}
	basis, err := json.Marshal(request)
	if err != nil {
		return dispatch.TaskGrant{}, err
	}
	if err := authorize(); err != nil {
		return dispatch.TaskGrant{}, err
	}
	var saved store.SavedTaskTake
	var take dispatch.TaskTake
	for refreshed := false; ; refreshed = true {
		saved, err = q.work.bootStore.ReserveOutsideTaskTake(ctx, teamIssue, teamRun, source.Issue, key, slot.ReadinessRevision, string(basis))
		if err != nil {
			return dispatch.TaskGrant{}, err
		}
		take, err = savedOutsideTake(saved, teamIssue)
		if err != nil {
			return dispatch.TaskGrant{}, err
		}
		if take.Capability.Role != task.Role {
			return dispatch.TaskGrant{}, store.ErrTaskCustodyChanged
		}
		if strings.EqualFold(take.Capability.Repository, request.Capability.Repository) &&
			(take.ArchitectSession == "" || take.ArchitectSession == architectSession) {
			break
		}
		if refreshed || saved.Attempt != "" {
			return dispatch.TaskGrant{}, store.ErrTaskCustodyChanged
		}
		// Read after loading the row: an older snapshot can race with a newer reservation.
		current, err := q.client.WorkflowSnapshot(ctx, source.Issue)
		if err != nil {
			return dispatch.TaskGrant{}, err
		}
		fresh, definition, found := outsideTaskSlot(current, key)
		if !current.Open || current.Revision < source.Revision || !found || !fresh.Ready || fresh.Cancelled ||
			fresh.ClosedAt != nil || fresh.Child != nil || definition.ChildIssue != "" || definition.Role != task.Role ||
			fresh.Attempt != slot.Attempt || fresh.TeamRun != slot.TeamRun || fresh.ReadinessRevision != slot.ReadinessRevision ||
			!slices.Equal(fresh.DependencyInputs, slot.DependencyInputs) {
			return dispatch.TaskGrant{}, store.ErrTaskCustodyChanged
		}
		currentRepo, err := outsideTaskRepository(current, definition, fresh.TakeRepository)
		if err != nil {
			return dispatch.TaskGrant{}, err
		}
		if !strings.EqualFold(currentRepo.String(), request.Capability.Repository) {
			return dispatch.TaskGrant{}, store.ErrTaskCustodyChanged
		}
		if err := authorize(); err != nil {
			return dispatch.TaskGrant{}, err
		}
		q.trackOutsideIssue(source.Issue, teamIssue)
		answer, err := q.settleOutsideTake(ctx, saved, take, architectSession)
		if err != nil {
			return dispatch.TaskGrant{}, err
		}
		if answer.Grant != nil {
			q.wakeOutsideIssue(source.Issue)
		}
		if answer.Refusal == "" {
			return dispatch.TaskGrant{}, store.ErrTaskCustodyChanged
		}
	}
	take.ArchitectSession = cmp.Or(take.ArchitectSession, architectSession)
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
			if refusal.Code == "TASK_TAKE_SUPERSEDED" {
				return dispatch.TaskGrant{}, errors.Join(err, q.work.bootStore.RefuseSupersededOutsideTake(ctx, saved))
			}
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
		if err := w.openEndedTaskGrant(ctx, client, source, attempt.TeamRun, receipt, snapshot.Open); err != nil {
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
			if err := w.openTaskGrant(ctx, client, source, attempt.TeamRun, receipt, snapshot.Open); err != nil {
				return err
			}
			if err := w.bootStore.RecordOutsideTaskRelease(ctx, outsideTaskGrantOf(source, attempt), receipt.ReleaseID); err != nil {
				return err
			}
			w.taskIssues.wakeOutsideIssue(source)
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

func (w *workflowRuntime) applyOutsideTasks(ctx context.Context, source dispatch.WorkflowSnapshot, snapshots dispatch.TaskPlanClient, starts *pausedTaskStarts) error {
	var failures []error
	for _, slot := range taskSlots(source) {
		attempt, held := currentOutsideTask(source, slot)
		if !held || !outsideAttemptMatches(w.dispatchProject, source.Issue, slot, attempt) {
			continue
		}
		if err := w.applyOutsideTask(ctx, source, slot, attempt, snapshots, starts); err != nil {
			starts.fail(slot.Key)
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (w *workflowRuntime) applyOutsideTask(ctx context.Context, source dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot, attempt dispatch.WorkflowAttempt, snapshots dispatch.TaskPlanClient, starts *pausedTaskStarts) error {
	client, ok := w.dispatch.(dispatch.TaskWorkflowClient)
	if !ok {
		return errors.New("the daemon cannot confirm outside task custody in Dispatch")
	}
	if slot.Cancelled {
		return nil
	}
	if slot.ClosedAt != nil {
		if source.Open && slot.ReleaseID == outsideTeamTaskReleaseID(attempt.TeamIssue, source.Issue, slot) {
			released, err := w.bootStore.OutsideTaskReleased(ctx, outsideTaskGrantOf(source.Issue, attempt), slot.ReleaseID)
			if err != nil {
				return err
			}
			if released {
				return w.openReleasedOutsideTask(ctx, client, source, slot, attempt)
			}
		}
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
	definition := attempt.Definition
	_, waitingAttempts := taskWaitStanding(source, attempt.TeamRun)
	unselectedPlan := slot.Key == "@plan" && source.Plan == nil &&
		definition.Role != "implementer" && definition.Type != "implementation"
	facts := taskgraph.Issue{
		Runnable: source.Open,
		Stopped:  local.StoppedBy != "" || dispatch.Parked(local.Status) || dispatch.Parked(team.Status) || !team.Open || !team.Labeled,
		Admitted: local.Admitted && holdsOwnPlan(team, w.dispatchProject, attempt.TeamRun),
		Selected: true,
		TeamRun:  attempt.TeamRun,
		Slots: []taskgraph.Slot{{
			Key: slot.Key, Attempt: slot.Attempt, TeamRun: slot.TeamRun, Role: definition.Role,
			LaunchReady: attempt.Report == nil && !waitingAttempts[slot.Attempt] && (slot.LaunchReady || unselectedPlan),
		}},
	}
	fillTaskReturnFacts(source, &facts)
	for _, action := range taskgraph.Decide(facts) {
		switch action.Kind {
		case taskgraph.Release:
			id := outsideTeamTaskReleaseID(attempt.TeamIssue, source.Issue, slot)
			return w.releaseTaskGrant(ctx, client, source, slot, attempt.TeamRun, id)
		case taskgraph.Return:
			starts.observeReturn(slot)
			return w.returnSelectedTask(ctx, source, slot, action)
		case taskgraph.Launch:
			if err := starts.observe(ctx, w, source, slot, attempt); err != nil {
				return err
			}
			allowed, err := w.taskLaunchAllowed(ctx, attempt.TeamIssue)
			if err != nil || !allowed {
				return err
			}
			return w.runSelectedTask(ctx, client, source, slot, attempt)
		}
	}
	return nil
}

func (w *workflowRuntime) openReleasedOutsideTask(ctx context.Context, client dispatch.TaskWorkflowClient, source dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot, attempt dispatch.WorkflowAttempt) error {
	receipt, owned, err := closeOwnedOutsideTaskGrant(ctx, client, source.Issue, slot, slot.ReleaseID)
	if taskCustodyRefusal(err) || err == nil && !owned {
		return nil
	}
	if err != nil {
		return err
	}
	return w.openTaskGrant(ctx, client, source.Issue, attempt.TeamRun, receipt, source.Open)
}
