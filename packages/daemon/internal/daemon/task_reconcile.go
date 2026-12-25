package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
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
	records := q.work.records
	var changed []string
	if err := store.Transact(ctx, q.work.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := records.MarkProcessed(ctx, tx, "dispatch", intake.DispatchEventID(hint.Event))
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
		read := intake.IssueHint{Issue: key, Reload: true}
		if !q.offer(ctx, read, q.retryAfter(ctx, read)) && ctx.Err() == nil {
			q.deferRead(read)
		}
	}
	return nil
}

func (q *taskIssueQueue) lifecycleIssues(ctx context.Context, source string) ([]string, error) {
	pending := []string{source}
	targets := []string{source}
	seen := map[string]bool{source: true}
	for len(pending) != 0 {
		parent := pending[0]
		pending = pending[1:]
		children, err := q.work.dispatch.ListChildren(ctx, parent)
		if err != nil {
			return nil, fmt.Errorf("read Dispatch children of %s for the stop or resume of %s: %w", parent, source, err)
		}
		for _, child := range children {
			if seen[child.Key] || !claim.KeyOfProject(q.work.dispatchProject, child.Key) {
				continue
			}
			seen[child.Key] = true
			pending = append(pending, child.Key)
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
	admitted   bool
	generation int64
	stoppedBy  string
}

func (w *workflowRuntime) applyTaskSnapshot(ctx context.Context, snapshot dispatch.WorkflowSnapshot, plans dispatch.TaskPlanClient, defaults []taskgraph.Role) error {
	if err := w.settleTaskDeliveries(ctx, snapshot); err != nil {
		return err
	}
	if err := w.closeDelivered(ctx, snapshot); err != nil {
		return err
	}
	team, err := w.bootStore.TaskTeamRun(ctx, snapshot.Issue)
	if err != nil {
		return err
	}
	local, err := store.ReadOnly(ctx, w.pool, "read task admission and stop source", func(ctx context.Context, tx pgx.Tx) (taskIssueFacts, error) {
		var local taskIssueFacts
		err := tx.QueryRow(ctx, `
			select exists (select 1 from slots where issue = target.key),
			       coalesce(issues.generation, 1), coalesce(issues.stopped_by, '')
			from (values ($1::text)) as target(key)
			left join issues using (key)`, snapshot.Issue).Scan(&local.admitted, &local.generation, &local.stoppedBy)
		return local, err
	})
	if err != nil {
		return err
	}
	if local.stoppedBy == "" && !local.admitted && (snapshot.Admission.Eligible || snapshot.Status == "todo" && snapshot.Labeled) {
		w.wakeIssueReconcile(snapshot.Issue)
	}
	closed := snapshot.Status == "done"
	stopped := local.stoppedBy != "" || dispatch.Parked(snapshot.Status) || !snapshot.Labeled && !closed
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
	}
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
			Ready: slot.Ready, LaunchReady: slot.LaunchReady, Cancelled: slot.Cancelled, Releasing: slot.ClosedAt != nil,
		})
		slots[slot.Key] = slot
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
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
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

func closesDelivered(snapshot dispatch.WorkflowSnapshot) bool {
	if !snapshot.Open || snapshot.Status == record.DoneStatus || len(snapshot.Tasks) == 0 || len(snapshot.PullRequests) == 0 {
		return false
	}
	attempts := make(map[string]dispatch.WorkflowAttempt, len(snapshot.Attempts))
	for _, attempt := range snapshot.Attempts {
		attempts[attempt.ID] = attempt
	}
	delivered := false
	for _, slot := range snapshot.Tasks {
		if slot.Cancelled {
			continue
		}
		attempt, held := attempts[slot.Attempt]
		if !held || !attempt.Delivered && !attempt.PassStands {
			return false
		}
		delivered = delivered || attempt.Delivered
	}
	for _, pull := range snapshot.PullRequests {
		if pull.State != "merged" || !pull.Protected {
			return false
		}
	}
	for _, set := range snapshot.Checks {
		if !set.Current {
			continue
		}
		for _, check := range set.Checks {
			if check.State != "yes" {
				return false
			}
		}
	}
	return delivered
}

func (w *workflowRuntime) closeDelivered(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	if w.engine == nil || !closesDelivered(snapshot) {
		return nil
	}
	return store.TransactScoped(ctx, w.pool, "ask the close of a delivered issue", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		return w.engine.CloseDelivered(ctx, tx, snapshot.Issue, snapshot.Status)
	})
}
