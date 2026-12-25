package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type taskHintRead struct {
	hint     intake.IssueHint
	complete []func(error)
}

type pendingTaskIssue struct {
	count  int
	reload *taskHintRead
}

type taskIssueQueue struct {
	engine      *engine.Engine
	work        *workflowRuntime
	client      dispatch.TaskWorkflowClient
	apply       func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error
	prepare     func(context.Context, string) error
	ready       <-chan struct{}
	life        context.Context
	retained    func(context.Context, string) ([]string, error)
	mu          sync.Mutex
	issues      map[string]*pendingTaskIssue
	room        chan struct{}
	roster      chan struct{}
	retryRoster bool
	retryReads  map[string]int64
}

func newTaskIssueQueue(w *workflowRuntime, client dispatch.TaskWorkflowClient, apply func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error) (*taskIssueQueue, error) {
	workers, err := engine.New(engine.Config{Pool: w.pool.PG(), Project: w.dispatchProject, Log: w.log, Now: w.clockNow})
	if err != nil {
		return nil, err
	}
	return &taskIssueQueue{engine: workers, work: w, client: client, apply: apply, issues: make(map[string]*pendingTaskIssue),
		room: make(chan struct{}), roster: make(chan struct{}, 1)}, nil
}

func (q *taskIssueQueue) offer(ctx context.Context, hint intake.IssueHint, complete func(error)) bool {
	if q.life != nil {
		ctx = q.life
	}
	q.mu.Lock()
	pending := q.issues[hint.Issue]
	if pending == nil {
		pending = &pendingTaskIssue{}
	}
	if hint.Reload && pending.reload != nil {
		if hint.Revision > pending.reload.hint.Revision {
			pending.reload.hint = hint
		}
		if complete != nil {
			pending.reload.complete = append(pending.reload.complete, complete)
		}
		q.mu.Unlock()
		return true
	}
	if pending.count >= 2 {
		q.mu.Unlock()
		return false
	}
	item := &taskHintRead{hint: hint}
	if complete != nil {
		item.complete = append(item.complete, complete)
	}
	task := engine.Task{
		Name: "reconcile task workflow", Keys: []engine.Key{engine.Issue(hint.Issue)}, Root: engine.NoTree(),
		Open: func(ctx context.Context) error {
			q.mu.Lock()
			if pending.reload == item {
				pending.reload = nil
			}
			current := item.hint
			q.mu.Unlock()
			return q.reconcile(pg.ForConcurrentWorker(ctx), current)
		},
	}
	accepted, err := q.engine.Offer(ctx, task, func(_ engine.Done, err error) {
		q.mu.Lock()
		if pending.reload == item {
			pending.reload = nil
		}
		pending.count--
		if pending.count == 0 {
			delete(q.issues, hint.Issue)
		}
		close(q.room)
		q.room = make(chan struct{})
		q.mu.Unlock()
		for _, complete := range item.complete {
			complete(err)
		}
	})
	if accepted {
		q.issues[hint.Issue] = pending
		pending.count++
		pending.reload = nil
		if hint.Reload {
			pending.reload = item
		}
	}
	q.mu.Unlock()
	if err != nil && !errors.Is(err, context.Canceled) {
		q.work.log.Error("could not schedule an issue notification", "issue", hint.Issue, "error", err)
	}
	return accepted
}

func (q *taskIssueQueue) reconcile(ctx context.Context, hint intake.IssueHint) error {
	if q.ready != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-q.ready:
		}
	}
	if q.prepare != nil {
		if err := q.prepare(ctx, hint.Issue); err != nil {
			return err
		}
	}
	snapshot, err := q.client.WorkflowSnapshot(ctx, hint.Issue)
	if err != nil {
		if dispatch.Missing(err) {
			return nil
		}
		return err
	}
	if snapshot.Issue != hint.Issue || snapshot.Project != q.work.dispatchProject {
		return fmt.Errorf("received workflow %s from project %s for %s", snapshot.Issue, snapshot.Project, hint.Issue)
	}
	if snapshot.Revision < hint.Revision {
		return fmt.Errorf("workflow of %s is at revision %d, need at least %d", hint.Issue, snapshot.Revision, hint.Revision)
	}
	if hint.Lifecycle {
		if err := q.applyLifecycle(ctx, snapshot, hint); err != nil {
			return err
		}
	}
	return q.apply(ctx, snapshot, hint)
}

func (q *taskIssueQueue) applyLifecycle(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
	change, err := intake.ReadTaskIssueLifecycle(ctx, q.work.dispatch.IssueEvent, hint)
	if err != nil {
		return err
	}
	parked := dispatch.Parked(snapshot.Status) || snapshot.Status == "triage"
	stop := change.RemovedLabel && !snapshot.Labeled || change.Parked && parked
	resume := change.Resumed && !parked
	if !snapshot.Open || !stop && !resume {
		return nil
	}
	targets, err := q.lifecycleIssues(ctx, hint.Issue)
	if err != nil {
		return err
	}
	event := intake.DispatchEventID(hint.Event)
	if resume {
		if err := q.requireStopReleases(ctx, snapshot, targets, event); err != nil {
			return err
		}
	}
	records := q.work.records
	var changed []string
	if err := store.Transact(ctx, q.work.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := records.MarkProcessed(ctx, tx, "dispatch", event)
		if err != nil || !fresh {
			return err
		}
		if stop {
			changed, err = records.MarkStopped(ctx, tx, targets, hint.Issue)
		} else {
			changed, err = records.ResumeStopped(ctx, tx, targets, hint.Issue)
		}
		return err
	}); err != nil {
		return err
	}
	for _, key := range changed {
		if key == hint.Issue {
			continue
		}
		q.wakeLifecycleIssue(ctx, key)
	}
	return nil
}

func (q *taskIssueQueue) requireStopReleases(ctx context.Context, source dispatch.WorkflowSnapshot, targets []string, event string) error {
	type stopCustody struct {
		Issue   string
		TeamRun string
	}
	teams, err := store.ReadOnly(ctx, q.work.pool, "read local custody affected by the stop", func(ctx context.Context, tx pgx.Tx) ([]stopCustody, error) {
		rows, err := tx.Query(ctx, `
			select i.key, c.team_run::text from issues i
			join task_issue_custody c on c.issue = i.key
			where i.key = any($1::text[]) and i.stopped_by = $2
			  and not exists (select 1 from processed_events where source = 'dispatch' and event_id = $3)`,
			targets, source.Issue, event)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToStructByPos[stopCustody])
	})
	if err != nil {
		return err
	}
	var releasing []string
	for _, team := range teams {
		current := source
		if team.Issue != source.Issue {
			current, err = q.client.WorkflowSnapshot(ctx, team.Issue)
			if err != nil {
				return err
			}
			if current.Issue != team.Issue || current.Project != source.Project {
				return fmt.Errorf("received workflow %s from project %s while checking releases for %s", current.Issue, current.Project, team.Issue)
			}
		}
		for _, slot := range current.Tasks {
			if !slot.Cancelled && slot.Attempt != "" && slot.TeamRun == team.TeamRun {
				releasing = append(releasing, team.Issue)
				q.wakeLifecycleIssue(ctx, team.Issue)
				break
			}
		}
	}
	if len(releasing) != 0 {
		return fmt.Errorf("resume of %s waits for local task custody to be released in %v", source.Issue, releasing)
	}
	return nil
}

func (q *taskIssueQueue) wakeLifecycleIssue(ctx context.Context, issue string) {
	read := intake.IssueHint{Issue: issue, Reload: true}
	if !q.offer(ctx, read, q.retryAfter(ctx, read)) && ctx.Err() == nil {
		q.deferRead(read)
	}
}

func (q *taskIssueQueue) lifecycleIssues(ctx context.Context, source string) ([]string, error) {
	targets := []string{source}
	seen := map[string]bool{source: true}
	for i := 0; i < len(targets); i++ {
		parent := targets[i]
		children, err := q.work.dispatch.ListChildren(ctx, parent)
		if err != nil {
			return nil, fmt.Errorf("read Dispatch children of %s for the stop or resume of %s: %w", parent, source, err)
		}
		for _, child := range children {
			if seen[child.Key] || !claim.KeyOfProject(q.work.dispatchProject, child.Key) {
				continue
			}
			seen[child.Key] = true
			targets = append(targets, child.Key)
		}
	}
	return targets, nil
}

func (q *taskIssueQueue) requestRoster() {
	select {
	case q.roster <- struct{}{}:
	default:
	}
}

func (q *taskIssueQueue) runRoster(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-q.roster:
		}
		q.mu.Lock()
		q.retryRoster = false
		q.mu.Unlock()
		if err := q.readRoster(ctx); err != nil && ctx.Err() == nil {
			q.work.log.Warn("could not reconcile the task issue roster", "project", q.work.dispatchProject, "error", err)
			q.mu.Lock()
			q.retryRoster = true
			q.mu.Unlock()
			wake(q.work.issueReconcileWake)
		}
	}
}

func (q *taskIssueQueue) owesRetry() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.retryRoster || len(q.retryReads) != 0
}

func (q *taskIssueQueue) retry(ctx context.Context) {
	q.mu.Lock()
	roster, reads := q.retryRoster, q.retryReads
	q.retryRoster, q.retryReads = false, nil
	q.mu.Unlock()
	if roster {
		q.requestRoster()
	}
	for issue, revision := range reads {
		hint := intake.IssueHint{Issue: issue, Revision: revision, Reload: true}
		if !q.offer(ctx, hint, q.retryAfter(ctx, hint)) && ctx.Err() == nil {
			q.deferRead(hint)
		}
	}
}

func (q *taskIssueQueue) retryAfter(ctx context.Context, hint intake.IssueHint) func(error) {
	return func(err error) {
		if err != nil && ctx.Err() == nil {
			q.work.log.Warn("could not reconcile a task issue", "issue", hint.Issue, "error", err)
			q.deferRead(hint)
		}
	}
}

func (q *taskIssueQueue) deferRead(hint intake.IssueHint) {
	q.mu.Lock()
	if q.retryReads == nil {
		q.retryReads = make(map[string]int64)
	}
	q.retryReads[hint.Issue] = max(q.retryReads[hint.Issue], hint.Revision)
	q.mu.Unlock()
	wake(q.work.issueReconcileWake)
}

func (q *taskIssueQueue) readRoster(ctx context.Context) error {
	listed, err := q.work.dispatch.ListIssues(ctx, q.work.dispatchProject, nil)
	if err != nil {
		return err
	}
	kept := make(map[string]int64, len(listed))
	for _, issue := range listed {
		if issue.HandedOver && issue.Status != "done" && !dispatch.Parked(issue.Status) {
			kept[issue.Key] = issue.LastSeq
		}
	}
	if q.retained != nil {
		retained, err := q.retained(ctx, q.work.dispatchProject)
		if err != nil {
			return err
		}
		for _, key := range retained {
			if _, exists := kept[key]; !exists {
				listed = append(listed, dispatch.IssueSummary{Key: key})
				kept[key] = 0
			}
		}
	}
	for _, issue := range listed {
		revision, found := kept[issue.Key]
		if !found {
			continue
		}
		delete(kept, issue.Key)
		hint := intake.IssueHint{Issue: issue.Key, Revision: revision, Reload: true}
		if !q.offer(ctx, hint, q.retryAfter(ctx, hint)) && ctx.Err() == nil {
			q.deferRead(hint)
		}
	}
	return ctx.Err()
}

func (q *taskIssueQueue) enqueue(ctx context.Context, hint intake.IssueHint, complete func(error)) error {
	if !claim.KeyOfProject(q.work.dispatchProject, hint.Issue) {
		return fmt.Errorf("cannot reconcile issue %q for project %s", hint.Issue, q.work.dispatchProject)
	}
	var stopped <-chan struct{}
	if q.life != nil {
		stopped = q.life.Done()
	}
	for ctx.Err() == nil {
		q.mu.Lock()
		room := q.room
		q.mu.Unlock()
		if q.offer(ctx, hint, complete) {
			return nil
		}
		select {
		case <-ctx.Done():
		case <-room:
		case <-stopped:
			return q.life.Err()
		}
	}
	return ctx.Err()
}

func (w *workflowRuntime) wakeTaskIssue(ctx context.Context, issue string) error {
	hint := intake.IssueHint{Issue: issue, Reload: true}
	return w.taskIssues.enqueue(ctx, hint, w.taskIssues.retryAfter(w.life, hint))
}

func (w *workflowRuntime) readAffectedTaskIssue(ctx context.Context, issue string) error {
	applied := make(chan error, 1)
	if err := w.taskIssues.enqueue(ctx, intake.IssueHint{Issue: issue, Reload: true}, func(err error) {
		applied <- err
	}); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-applied:
		return err
	}
}

type taskIssueFacts struct {
	admitted        bool
	generation      int64
	stoppedBy       string
	releasedForWait bool
}

func (w *workflowRuntime) applyTaskSnapshot(ctx context.Context, snapshot dispatch.WorkflowSnapshot, plans dispatch.TaskPlanClient, defaults []taskgraph.Role) error {
	if err := w.settleTaskDeliveries(ctx, snapshot); err != nil {
		return err
	}
	team, err := w.bootStore.TaskTeamRun(ctx, snapshot.Issue)
	if err != nil {
		return err
	}
	if err := w.scheduleTaskWaits(ctx, snapshot, team); err != nil {
		return err
	}
	local, err := store.ReadOnly(ctx, w.pool, "read task admission and stop source", func(ctx context.Context, tx pgx.Tx) (taskIssueFacts, error) {
		var local taskIssueFacts
		err := tx.QueryRow(ctx, `
			select exists (select 1 from slots where issue = target.key),
			       coalesce(issues.generation, 1), coalesce(issues.stopped_by, ''), issues.released_for_wait_at is not null
			from (values ($1::text)) as target(key)
			left join issues using (key)`, snapshot.Issue).Scan(&local.admitted, &local.generation, &local.stoppedBy, &local.releasedForWait)
		return local, err
	})
	if err != nil {
		return err
	}
	managed := snapshot.Labeled || snapshot.Parent != nil
	if local.stoppedBy == "" && !local.admitted && (snapshot.Admission.Eligible || snapshot.Status == "todo" && managed) {
		w.wakeIssueReconcile(snapshot.Issue)
	}
	closed := snapshot.Status == "done"
	stopped := local.stoppedBy != "" || dispatch.Parked(snapshot.Status) || !managed && !closed
	origin := snapshot.OpeningGitHubReference
	facts := taskgraph.Issue{
		Runnable:       snapshot.Open && !stopped && !closed && snapshot.Status != "todo" && snapshot.Status != "triage",
		Stopped:        stopped,
		Closed:         closed,
		Admitted:       local.admitted,
		Approved:       !snapshot.Approval.Required || snapshot.Approval.Approved,
		Selected:       snapshot.Plan != nil,
		DefaultBlocked: origin != nil && origin.Kind != "issue" && snapshot.OpeningPullRequest == nil,
		TeamRun:        team,
		Slots:          make([]taskgraph.Slot, 0, len(snapshot.Tasks)),
		SelectedWork:   selectedTaskWork(snapshot),
	}
	waitingOn, waitingAttempts := taskWaitStanding(snapshot, team)
	definitions := make(map[string]dispatch.WorkflowTask)
	if snapshot.Plan != nil {
		for _, task := range snapshot.Plan.Tasks {
			definitions[task.ID] = task
		}
	}
	slots := make(map[string]dispatch.WorkflowTaskSlot, len(snapshot.Tasks))
	for _, slot := range snapshot.Tasks {
		task := definitions[slot.ID]
		facts.Slots = append(facts.Slots, taskgraph.Slot{
			Key: slot.Key, Attempt: slot.Attempt, TeamRun: slot.TeamRun, Role: cmp.Or(slot.Role, task.Role), Type: task.Type,
			Ready: slot.Ready, LaunchReady: slot.LaunchReady && !waitingAttempts[slot.Attempt], Cancelled: slot.Cancelled, Releasing: slot.ClosedAt != nil,
		})
		slots[slot.Key] = slot
	}
	if err := w.reconcileTaskWaitAdmission(ctx, snapshot, facts, waitingOn, local.releasedForWait); err != nil {
		return err
	}
	var failures []error
	for _, action := range taskgraph.Decide(facts) {
		var err error
		switch action.Kind {
		case taskgraph.SelectDefault:
			err = w.selectDefaultTaskPlan(ctx, plans, snapshot, uint64(max(1, local.generation)), defaults)
		case taskgraph.Launch:
			err = w.launchSelectedTask(ctx, snapshot, slots[action.Task])
		case taskgraph.Release:
			err = w.releaseSelectedTask(ctx, snapshot, slots[action.Task])
		case taskgraph.RequestClose:
			err = w.requestSettledTaskClose(ctx, snapshot)
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func selectedTaskWork(snapshot dispatch.WorkflowSnapshot) []taskgraph.TaskSettlement {
	if snapshot.Plan == nil {
		return nil
	}
	type taskAttempt struct{ task, attempt string }
	finished := make(map[taskAttempt]bool)
	for _, attempt := range snapshot.Attempts {
		if attempt.Current && attempt.PassStands {
			finished[taskAttempt{attempt.TaskKey, attempt.ID}] = true
		}
	}
	if snapshot.People != nil {
		for _, wait := range snapshot.People.Waits {
			if wait.Current && wait.AcknowledgedEventID == nil && wait.TaskKey != nil && wait.Attempt != nil {
				delete(finished, taskAttempt{*wait.TaskKey, *wait.Attempt})
			}
		}
	}
	slots := make(map[string]dispatch.WorkflowTaskSlot, len(snapshot.Tasks))
	for _, slot := range snapshot.Tasks {
		slots[slot.ID] = slot
	}
	selected := make([]taskgraph.TaskSettlement, 0, len(snapshot.Plan.Tasks))
	for _, task := range snapshot.Plan.Tasks {
		if task.Role == "retro" {
			continue
		}
		slot := slots[task.ID]
		done := !slot.Ready && !slot.LaunchReady && finished[taskAttempt{slot.Key, slot.Attempt}]
		if child := slot.Child; child != nil {
			done = !child.Open && child.Status == "done"
		}
		selected = append(selected, taskgraph.TaskSettlement{
			Finished: done && slot.ClosedAt == nil, Cancelled: slot.Cancelled,
		})
	}
	return selected
}

func (w *workflowRuntime) requestSettledTaskClose(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	request := dispatch.CloseRequest{
		RequestID:        uuid.NewSHA1(closeRequestNamespace, fmt.Appendf(nil, "task/%s/%d", snapshot.Issue, snapshot.Revision)).String(),
		ExpectedRevision: snapshot.Revision,
	}
	_, err := w.requestClose(ctx, snapshot.Issue, request)
	if err == nil {
		return nil
	}
	var refusal *dispatch.Error
	if errors.As(err, &refusal) && refusal.Status == http.StatusConflict {
		switch refusal.Code {
		case dispatch.CloseRevisionStale, "CLOSE_CHILD_OPEN", "CLOSE_PULL_REQUEST_OPEN", "CLOSE_DELIVERY_MISSING",
			"CLOSE_CHECK_FAILED", "CLOSE_CHECK_PENDING", "CLOSE_DEFECT_OPEN", "CLOSE_ASK_OPEN":
			return nil
		}
	}
	return fmt.Errorf("ask Dispatch to close %s at revision %d: %w", snapshot.Issue, snapshot.Revision, err)
}

func (w *workflowRuntime) selectDefaultTaskPlan(ctx context.Context, plans dispatch.TaskPlanClient, snapshot dispatch.WorkflowSnapshot, generation uint64, defaults []taskgraph.Role) error {
	issue := snapshot.Issue
	group, err := store.ReadOnly(ctx, w.pool, "read the issue's assigned plan group", func(ctx context.Context, tx pgx.Tx) (string, error) {
		rows, err := w.records.AssignmentsFor(ctx, tx, []string{issue})
		return experiment.GroupOf(rows[issue]).Plan, err
	})
	if err != nil {
		return err
	}
	group = cmp.Or(group, string(config.PlanGroupOwner))
	graph := taskgraph.DefaultGraph(defaults, group == string(config.PlanGroupOwnerAlone), snapshot.OpeningPullRequest != nil)
	tasks := make([]dispatch.WorkflowTask, 0, len(graph))
	for _, task := range graph {
		definition := dispatch.WorkflowTask{
			ID: task.ID, Role: task.Role.Name, Type: task.Role.Type, Agent: task.Role.Agent, Model: task.Role.Model,
			Needs: append([]string{}, task.Needs...), Attests: task.Attests,
		}
		if task.MergeOpeningPull {
			definition.Repository = snapshot.OpeningPullRequest.Repository
			definition.PullRequest = snapshot.OpeningPullRequest.Number
			definition.Merges = new(true)
		}
		tasks = append(tasks, definition)
	}
	_, err = plans.PutTaskPlan(ctx, issue, workflow.PlanID(issue, generation), dispatch.TaskPlanWrite{
		Generation: generation, Source: "default", Group: group, Tasks: tasks, ProductionCheckRole: new(w.productionCheckRole()),
	})
	return err
}
