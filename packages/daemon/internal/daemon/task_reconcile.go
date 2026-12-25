package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

type taskHintRead struct {
	hint intake.IssueHint
	complete func(error)
}

type pendingTaskIssue struct {
	count  int
	reload *taskHintRead
}

type taskIssueQueue struct {
	engine *engine.Engine
	work   *workflowRuntime
	client dispatch.TaskWorkflowClient
	apply  func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error
	mu sync.Mutex
	issues map[string]*pendingTaskIssue
	room chan struct{}
	roster chan struct{}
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
	q.mu.Lock()
	pending := q.issues[hint.Issue]
	if pending == nil {
		pending = &pendingTaskIssue{}
	}
	if hint.Reload && pending.reload != nil {
		if hint.Revision >= pending.reload.hint.Revision {
			pending.reload.hint = hint
		}
		q.mu.Unlock()
		if complete != nil {
			complete(nil)
		}
		return true
	}
	// A fast stream for one issue cannot occupy the other issues' queue space.
	if pending.count >= 2 {
		q.mu.Unlock()
		return false
	}
	item := &taskHintRead{hint: hint, complete: complete}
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
		if item.complete != nil {
			item.complete(err)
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
		if dispatch.Missing(err) {
			return nil
		}
		return err
	}
	if snapshot.Project != q.work.dispatchProject {
		return fmt.Errorf("received workflow for %s from project %s", hint.Issue, snapshot.Project)
	}
	if snapshot.Revision < hint.Revision {
		return fmt.Errorf("workflow of %s is at revision %d, need at least %d", hint.Issue, snapshot.Revision, hint.Revision)
	}
	return q.apply(ctx, snapshot, hint)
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
	listed, err := q.work.dispatch.ListIssues(ctx, q.work.dispatchProject, nil)
	if err != nil {
		return err
	}
	for _, issue := range listed {
		if issue.Status == "done" || dispatch.Parked(issue.Status) && !issue.HandedOver {
			continue
		}
		hint := intake.IssueHint{Issue: issue.Key, Revision: issue.LastSeq, Reload: true}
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
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-room:
			}
		}
	}
	return nil
}
