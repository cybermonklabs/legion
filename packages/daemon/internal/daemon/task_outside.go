package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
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
	if !slot.Ready || legacyProductionTask(key) {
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
	if saved.ReturnBasis != "" {
		return dispatch.TaskGrant{}, store.ErrTaskCustodyChanged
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

// releaseUnstartedOutsideTasks gives back each outside task whose one launch the team's stop ended
// before it started. Dispatch takes the task back open in one write, so the source never sees a
// stop. When Dispatch refuses because the state it holds differs, or does not run the hand back,
// the daemon closes the task instead: a real stop, which the source's architect is told. The open
// then follows once every launch of the release has its recorded end.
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
		registered, unstarted := unstartedOutsideLaunch(snapshot, launch)
		if slot.ClosedAt != nil || slot.Attempt != launch.Attempt || !unstarted {
			continue
		}
		attempt, found := currentOutsideTask(snapshot, slot)
		if !found || attempt.TeamIssue != issue || attempt.TeamRun != launch.TeamRun ||
			!outsideAttemptMatches(w.dispatchProject, source, slot, attempt) {
			continue
		}
		given, err := w.handBackUnstartedTask(ctx, client, slot, launch, registered, id)
		if taskCustodyRefusal(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !given {
			continue
		}
		if err := w.bootStore.RecordOutsideTaskRelease(ctx, outsideTaskGrantOf(source, attempt), id); err != nil {
			return err
		}
	}
	return nil
}

// unstartedOutsideLaunch reports whether Dispatch shows no active launch of the stopped task but
// the stopped one, with no session, and whether it shows that one at all.
func unstartedOutsideLaunch(snapshot dispatch.WorkflowSnapshot, stopped store.SavedTaskLaunch) (registered, unstarted bool) {
	for _, attempt := range snapshot.Attempts {
		if attempt.TaskKey != stopped.Task {
			continue
		}
		for _, launch := range attempt.Launches {
			if launch.Retired {
				continue
			}
			if registered || attempt.ID != stopped.Attempt || launch.Number != stopped.Launch || launch.Session != "" {
				return false, false
			}
			registered = true
		}
	}
	return registered, true
}

// handBackUnstartedTask gives the source's task back open when the team's stop ended the one launch
// it reserved before that launch started. Where Dispatch holds the launch, the daemon first records
// its not-started end there. It reports whether Dispatch took the task back. After
// TASK_HANDBACK_MISMATCH, from a Dispatch without the hand back, or for a launch with no local
// not-started end, it closes the task instead and reports false. A Dispatch that predates the act
// ignores the open's hand_back member and refuses the plain open it reads with RUN_REPORT_CONFLICT,
// since the task is not closed under the daemon's release; one that runs the act never answers so
// while the team holds the task. So that answer, too, closes the task, and one line in the log
// names the case. A task its plan cancelled is no longer a task of the plan, and Dispatch answers
// RUN_REPORT_NOT_FOUND. That error returns, and the caller skips it as a custody refusal: the
// cancellation is the task's end, which the source's notice tells, and the next pass skips a
// cancelled task, so the daemon neither closes it nor asks again.
func (w *workflowRuntime) handBackUnstartedTask(ctx context.Context, client dispatch.TaskWorkflowClient, slot dispatch.WorkflowTaskSlot,
	stopped store.SavedTaskLaunch, registered bool, id string) (bool, error) {
	source := stopped.Issue
	handback, ok := client.(dispatch.TaskHandbackClient)
	execution, records := client.(dispatch.TaskLaunchExecutionClient)
	if !ok || registered && !records || stopped.ScopeEnd == nil || stopped.ScopeEnd.Kind != report.TaskScopeNotStarted {
		_, _, err := closeOwnedOutsideTaskGrant(ctx, client, source, slot, id)
		return false, err
	}
	if registered {
		if err := execution.PutTaskLaunchExecution(ctx, source, stopped.Attempt, stopped.Launch, report.LaunchExecution{
			TeamRun: stopped.TeamRun, BindingID: stopped.BindingID, ScopeEnd: stopped.ScopeEnd,
		}); err != nil && !taskCustodyRefusal(err) {
			return false, fmt.Errorf("record the not-started end of %s task %s launch %d: %w", source, stopped.Task, stopped.Launch, err)
		}
	}
	given, err := handback.HandBackTaskRelease(ctx, source, slot.Key, dispatch.TaskReleaseHandback{
		TeamRun: stopped.TeamRun, Attempt: stopped.Attempt, Launch: stopped.Launch, BindingID: stopped.BindingID, ReleaseID: id,
	})
	switch {
	case err == nil && (given.ClosedAt != nil || given.ReleaseID != id):
		return false, fmt.Errorf("Dispatch did not give back %s task %s under release %s", source, slot.Key, id)
	case err == nil:
		return true, nil
	case dispatch.HandbackUnread(err):
		if w.log != nil {
			w.log.Warn("task hand back: Dispatch did not run the hand back and probably predates it; closing the task instead",
				"issue", source, "task", slot.Key, "release", id)
		}
	case !dispatch.HandbackMismatch(err) && !dispatch.NoRoute(err):
		return false, err
	}
	// The close is a real stop, and the source's architect is told it.
	_, _, err = closeOwnedOutsideTaskGrant(ctx, client, source, slot, id)
	return false, err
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
			released, err := w.outsideTaskGivenBack(ctx, outsideTaskGrantOf(source.Issue, attempt), slot.ReleaseID)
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
	if err != nil {
		return err
	}
	var team dispatch.WorkflowSnapshot
	if local.Tree == "" {
		if !source.Open || attempt.Report != nil || len(attempt.Launches) != 0 {
			return nil
		}
		if team, err = snapshots.WorkflowSnapshot(ctx, attempt.TeamIssue); err != nil {
			return err
		}
		if local, err = w.adoptOutsideTeamRun(ctx, team, attempt); err != nil {
			return err
		}
		if local.Tree == "" {
			return w.giveBackOutsideTask(ctx, client, source, slot, attempt, outsideTeamTaskReleaseID(attempt.TeamIssue, source.Issue, slot))
		}
	} else if team, err = snapshots.WorkflowSnapshot(ctx, attempt.TeamIssue); err != nil {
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
	if facts.Runnable && attempt.Report == nil && len(attempt.Launches) == 0 {
		if kept, err := w.receiveOutsideTask(ctx, client, source, slot, attempt, local.Admitted, facts.Stopped); err != nil || !kept {
			return err
		}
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

func (w *workflowRuntime) receiveOutsideTask(ctx context.Context, client dispatch.TaskWorkflowClient, source dispatch.WorkflowSnapshot,
	slot dispatch.WorkflowTaskSlot, attempt dispatch.WorkflowAttempt, admitted, stopped bool,
) (bool, error) {
	grant := outsideTaskGrantOf(source.Issue, attempt)
	received, err := w.bootStore.OutsideTaskReceived(ctx, grant)
	if err != nil || received {
		return received, err
	}
	id := outsideTeamTaskReleaseID(attempt.TeamIssue, source.Issue, slot)
	returning, err := w.bootStore.OutsideTaskReleased(ctx, grant, id)
	if err != nil {
		return false, err
	}
	switch {
	case returning:
	case stopped:
		if err := w.bootStore.RecordOutsideTaskRelease(ctx, grant, id); err != nil {
			return false, err
		}
	default:
		lack, err := w.outsideTaskLack(ctx, source, slot, attempt, admitted)
		if err != nil {
			return false, err
		}
		if lack == "" {
			if err := w.tellOutsideTaskWaits(ctx, grant, func(ctx context.Context, tx pgx.Tx) error {
				return store.ReceiveOutsideTaskIn(ctx, tx, grant, slot.ReadinessRevision)
			}); err != nil {
				return false, err
			}
			return true, w.bootStore.ReceiveOutsideTask(ctx, grant, slot.ReadinessRevision)
		}
		if err := w.tellArchitectOnce(ctx, grant.Team, "outside-task-given-back", grant.Attempt, fmt.Sprintf(
			"Your team took task %s of %s, but the Legion daemon cannot start it: %s. The daemon gave the task back, so it is open again. "+
				"Take it again when that is put right.", grant.Task, grant.Issue, lack), func(ctx context.Context, tx pgx.Tx) error {
			return store.RecordOutsideTaskReleaseIn(ctx, tx, grant, id)
		}); err != nil {
			return false, err
		}
	}
	return false, w.giveBackOutsideTask(ctx, client, source, slot, attempt, id)
}

func (w *workflowRuntime) adoptOutsideTeamRun(ctx context.Context, team dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt) (store.TaskTeam, error) {
	if false && !ownPlanStands(team, w.dispatchProject, attempt.TeamRun) {
		return store.TaskTeam{}, nil
	}
	adopted, err := w.bootStore.AdoptTaskTeamRun(ctx, w.dispatchProject, attempt.TeamIssue, attempt.TeamRun)
	if err != nil || !adopted {
		return store.TaskTeam{}, err
	}
	return store.ReadTaskTeam(ctx, w.pool, w.dispatchProject, attempt.TeamIssue, attempt.TeamRun)
}

func (w *workflowRuntime) outsideTaskGivenBack(ctx context.Context, grant store.OutsideTaskGrant, id string) (bool, error) {
	released, err := w.bootStore.OutsideTaskReleased(ctx, grant, id)
	if err != nil || released {
		return released, err
	}
	local, err := store.ReadTaskTeam(ctx, w.pool, w.dispatchProject, grant.Team, grant.TeamRun)
	return err == nil && local.Tree == "", err
}

func (w *workflowRuntime) outsideTaskLack(ctx context.Context, source dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot,
	attempt dispatch.WorkflowAttempt, admitted bool,
) (string, error) {
	if !admitted {
		return attempt.TeamIssue + " holds no slot of the project", nil
	}
	if legacyProductionTask(slot.Key) {
		return "the daemon no longer starts a generated production task", nil
	}
	if w.outsideTaskFits == nil {
		return "", nil
	}
	repo, err := outsideTaskRepository(source, attempt.Definition)
	if err != nil {
		return err.Error(), nil
	}
	err = w.outsideTaskFits(ctx, attempt.TeamIssue, attempt.Definition, repo)
	if errors.Is(err, api.ErrTaskTakeRefused) {
		return strings.TrimPrefix(err.Error(), api.ErrTaskTakeRefused.Error()+": "), nil
	}
	return "", err
}

func (w *workflowRuntime) tellOutsideTaskWaits(ctx context.Context, grant store.OutsideTaskGrant, with func(context.Context, pgx.Tx) error) error {
	hold, err := w.taskWorkHold(ctx, grant.Team)
	if err != nil || hold != taskWorkPaused {
		return err
	}
	return w.tellArchitectOnce(ctx, grant.Team, "outside-task-waits", grant.Attempt, fmt.Sprintf(
		"Your team holds task %s of %s, and %s. The task starts when the pause ends.", grant.Task, grant.Issue, hold), with)
}

func (w *workflowRuntime) openReleasedOutsideTask(ctx context.Context, client dispatch.TaskWorkflowClient, source dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot, attempt dispatch.WorkflowAttempt) error {
	return w.giveBackOutsideTask(ctx, client, source, slot, attempt, slot.ReleaseID)
}

func (w *workflowRuntime) giveBackOutsideTask(ctx context.Context, client dispatch.TaskWorkflowClient, source dispatch.WorkflowSnapshot,
	slot dispatch.WorkflowTaskSlot, attempt dispatch.WorkflowAttempt, id string,
) error {
	receipt, owned, err := closeOwnedOutsideTaskGrant(ctx, client, source.Issue, slot, id)
	if taskCustodyRefusal(err) || err == nil && !owned {
		return nil
	}
	if err != nil {
		return err
	}
	return w.openTaskGrant(ctx, client, source.Issue, attempt.TeamRun, receipt, source.Open)
}
