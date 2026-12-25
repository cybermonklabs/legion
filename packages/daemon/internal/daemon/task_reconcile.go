package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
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
	client      dispatch.TaskIssueClient
	apply       func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error
	mu          sync.Mutex
	issues      map[string]*pendingTaskIssue
	outside     taskIssueLinks
	teamSources taskIssueLinks
	room        chan struct{}
	roster      chan struct{}
}

func newTaskIssueQueue(w *workflowRuntime, client dispatch.TaskIssueClient, apply func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error) (*taskIssueQueue, error) {
	workers, err := engine.New(engine.Config{Pool: w.pool.PG(), Project: w.dispatchProject, Log: w.log, Now: w.clockNow})
	if err != nil {
		return nil, err
	}
	return &taskIssueQueue{engine: workers, work: w, client: client, apply: apply, issues: make(map[string]*pendingTaskIssue),
		outside: make(taskIssueLinks), teamSources: make(taskIssueLinks), room: make(chan struct{}), roster: make(chan struct{}, 1)}, nil
}

func (q *taskIssueQueue) configureIntake(spec *intake.ConsumerSpec) {
	spec.OutsideIssue = q.tracksOutsideIssue
	spec.HandoffIssue = q.offer
	spec.DispatchGap = q.requestRoster
}

func (q *taskIssueQueue) wakeOutsideIssue(issue string) {
	if q.tracksOutsideIssue(issue) && !q.offer(q.work.life, intake.IssueHint{Issue: issue, Reload: true}, nil) {
		q.requestRoster()
	}
}

func (q *taskIssueQueue) offer(ctx context.Context, hint intake.IssueHint, complete func(error)) bool {
	q.mu.Lock()
	pending := q.issues[hint.Issue]
	if pending == nil {
		pending = &pendingTaskIssue{}
	}
	if hint.Reload && pending.reload != nil {
		if hint.Revision >= pending.reload.hint.Revision {
			pending.reload.hint = hint
		}
		if complete != nil {
			pending.reload.complete = append(pending.reload.complete, complete)
		}
		q.mu.Unlock()
		return true
	}
	// A fast stream for one issue cannot occupy the other issues' queue space.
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
			return q.reconcile(ctx, current)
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
	snapshot, err := q.client.WorkflowSnapshot(ctx, hint.Issue)
	if err != nil {
		if dispatch.Missing(err) && claim.KeyOfProject(q.work.dispatchProject, hint.Issue) {
			return nil
		}
		return err
	}
	if snapshot.Issue != hint.Issue {
		return fmt.Errorf("received workflow of %s for %s", snapshot.Issue, hint.Issue)
	}
	if snapshot.Revision < hint.Revision {
		return fmt.Errorf("workflow of %s is at revision %d, need at least %d", hint.Issue, snapshot.Revision, hint.Revision)
	}
	if snapshot.Project == q.work.dispatchProject {
		if err := q.apply(ctx, snapshot, hint); err != nil {
			return err
		}
		if hint.Kind != "issue.updated" && hint.Kind != "issue.reopened" && hint.Kind != "issue.closed" {
			return nil
		}
		for _, source := range q.outsideOfTeam(snapshot.Issue) {
			if !q.offer(ctx, intake.IssueHint{Issue: source, Reload: true}, nil) {
				return fmt.Errorf("could not schedule outside work on %s held by %s", source, snapshot.Issue)
			}
		}
		return nil
	}
	filtered, teams, err := q.outsideWorkflow(ctx, snapshot)
	if err != nil {
		return err
	}
	pending, err := store.PendingOutsideTasks(ctx, q.work.pool, q.work.dispatchProject, snapshot.Issue)
	if err != nil {
		return err
	}
	for _, take := range pending {
		teams[take.Team] = struct{}{}
	}
	q.mu.Lock()
	replaceTaskIssueLinks(q.outside, q.teamSources, snapshot.Issue, teams)
	q.mu.Unlock()
	if filtered.PlanTask == nil && len(filtered.Tasks) == 0 {
		return nil
	}
	return q.apply(ctx, filtered, hint)
}

func (q *taskIssueQueue) outsideWorkflow(ctx context.Context, source dispatch.WorkflowSnapshot) (dispatch.WorkflowSnapshot, map[string]struct{}, error) {
	work := source
	work.PlanTask, work.Tasks, work.Attempts = nil, nil, nil
	if source.Plan != nil {
		plan := *source.Plan
		plan.Tasks = nil
		work.Plan = &plan
	}
	attempts := make(map[string]dispatch.WorkflowAttempt, len(source.Attempts))
	for _, attempt := range source.Attempts {
		attempts[attempt.ID] = attempt
	}
	slots := source.Tasks
	if source.PlanTask != nil {
		slots = append(append([]dispatch.WorkflowTaskSlot(nil), slots...), *source.PlanTask)
	}
	teams := make(map[string]struct{})
	for _, slot := range slots {
		attempt, found := attempts[slot.Attempt]
		if !found || !outsideAttemptMatches(q.work.dispatchProject, source.Issue, slot, attempt) {
			continue
		}
		local, err := store.ReadTaskTeam(ctx, q.work.pool, q.work.dispatchProject, attempt.TeamIssue, attempt.TeamRun)
		if err != nil {
			return dispatch.WorkflowSnapshot{}, nil, err
		}
		if local.Tree == "" {
			continue
		}
		teams[attempt.TeamIssue] = struct{}{}
		if slot.ClosedAt == nil && local.Admitted {
			team, err := q.client.WorkflowSnapshot(ctx, attempt.TeamIssue)
			if err != nil {
				return dispatch.WorkflowSnapshot{}, nil, err
			}
			if !holdsOwnPlan(team, q.work.dispatchProject, attempt.TeamRun) {
				continue
			}
		}
		attempt.TeamAdmitted = local.Admitted
		if slot.Key == "@plan" {
			work.PlanTask = &slot
		} else {
			work.Tasks = append(work.Tasks, slot)
			if work.Plan != nil {
				for _, definition := range source.Plan.Tasks {
					if definition.ID == slot.ID {
						work.Plan.Tasks = append(work.Plan.Tasks, definition)
						break
					}
				}
			}
		}
		work.Attempts = append(work.Attempts, attempt)
	}
	return work, teams, nil
}

func outsideAttemptMatches(project, source string, slot dispatch.WorkflowTaskSlot, attempt dispatch.WorkflowAttempt) bool {
	return attempt.TeamProject == project && attempt.TeamIssue != source && claim.IsIssueKey(attempt.TeamIssue) &&
		claim.KeyOfProject(project, attempt.TeamIssue) && attempt.TeamRun != "" && attempt.TeamRun == slot.TeamRun &&
		attempt.TaskKey == slot.Key && attempt.Task == slot.ID && !slot.Cancelled &&
		(attempt.Current || slot.ClosedAt != nil && slot.ReleaseID != "")
}

func holdsOwnPlan(team dispatch.WorkflowSnapshot, project, run string) bool {
	plan := team.PlanTask
	if team.Project != project || !team.Open || plan == nil || plan.Key != "@plan" ||
		plan.Attempt == "" || plan.TeamRun != run || plan.ClosedAt != nil || plan.Cancelled {
		return false
	}
	for _, attempt := range team.Attempts {
		if attempt.ID == plan.Attempt && attempt.Current && attempt.TaskKey == plan.Key &&
			attempt.TeamProject == project && attempt.TeamRun == run &&
			(attempt.TeamIssue == "" || attempt.TeamIssue == team.Issue) {
			return true
		}
	}
	return false
}

type taskIssueLinks map[string]map[string]struct{}

func addTaskIssueLink(links taskIssueLinks, issue, related string) {
	if links[issue] == nil {
		links[issue] = make(map[string]struct{})
	}
	links[issue][related] = struct{}{}
}

func replaceTaskIssueLinks(forward, reverse taskIssueLinks, issue string, related map[string]struct{}) {
	old := forward[issue]
	for previous := range old {
		if _, kept := related[previous]; kept {
			continue
		}
		delete(reverse[previous], issue)
		if len(reverse[previous]) == 0 {
			delete(reverse, previous)
		}
	}
	for current := range related {
		if _, kept := old[current]; !kept {
			addTaskIssueLink(reverse, current, issue)
		}
	}
	if len(related) == 0 {
		delete(forward, issue)
	} else {
		forward[issue] = related
	}
}

func (q *taskIssueQueue) tracksOutsideIssue(issue string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.outside[issue]) != 0
}

func (q *taskIssueQueue) trackOutsideIssue(issue, team string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	addTaskIssueLink(q.outside, issue, team)
	addTaskIssueLink(q.teamSources, team, issue)
}

func (q *taskIssueQueue) outsideOfTeam(team string) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	sources := make([]string, 0, len(q.teamSources[team]))
	for source := range q.teamSources[team] {
		sources = append(sources, source)
	}
	return sources
}

func (q *taskIssueQueue) requestRoster() {
	select {
	case q.roster <- struct{}{}:
	default:
	}
}

func (q *taskIssueQueue) runRoster(ctx context.Context) {
	q.requestRoster()
	for {
		select {
		case <-ctx.Done():
			return
		case <-q.roster:
		}
		if err := q.readRoster(ctx); err != nil && ctx.Err() == nil {
			q.work.log.Warn("could not reconcile the task issue roster", "project", q.work.dispatchProject, "error", err)
			pace := time.NewTimer(q.work.catchUpRetryDelay)
			select {
			case <-ctx.Done():
				pace.Stop()
				return
			case <-pace.C:
				q.requestRoster()
			}
		}
	}
}

func (q *taskIssueQueue) readRoster(ctx context.Context) error {
	pending, err := store.PendingOutsideTasks(ctx, q.work.pool, q.work.dispatchProject, "")
	if err != nil {
		return err
	}
	for _, take := range pending {
		q.trackOutsideIssue(take.Source, take.Team)
	}
	listed, err := q.work.dispatch.ListIssues(ctx, q.work.dispatchProject, nil)
	if err != nil {
		return err
	}
	hints := make(map[string]int64)
	for _, issue := range listed {
		if issue.Status != "done" && (!dispatch.Parked(issue.Status) || issue.HandedOver) {
			hints[issue.Key] = issue.LastSeq
		}
	}
	grants, err := q.client.OutsideTaskGrants(ctx, q.work.dispatchProject)
	rosterErr := err
	for _, grant := range grants {
		q.trackOutsideIssue(grant.Issue, grant.TeamIssue)
		hints[grant.Issue] = max(hints[grant.Issue], grant.Revision)
	}
	for issue, revision := range hints {
		hint := intake.IssueHint{Issue: issue, Revision: revision, Reload: true}
		if err := q.offerRosterIssue(ctx, hint); err != nil {
			return err
		}
	}
	return rosterErr
}

func (q *taskIssueQueue) offerRosterIssue(ctx context.Context, hint intake.IssueHint) error {
	for {
		q.mu.Lock()
		room := q.room
		q.mu.Unlock()
		if q.offer(ctx, hint, func(err error) {
			if err != nil && ctx.Err() == nil {
				q.work.log.Warn("could not restore an issue from the roster", "issue", hint.Issue, "error", err)
				q.requestRoster()
			}
		}) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-room:
		}
	}
}
