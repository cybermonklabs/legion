package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const heldPullRequestReadRetryCap = time.Hour

type startTaskInventory struct {
	reads     []startRead
	heldPulls map[pullRead]bool
}

// A held report uses the live enqueue's eligibility check and never lists a branch on GitHub.
// Keep the separate startup branch lookup for unheld tasks that have begun.
func (w *workflowRuntime) startTaskReads(ctx context.Context, tx pgx.Tx) (startTaskInventory, error) {
	var tasks startTaskInventory
	issues, err := w.records.LiveIssues(ctx, tx, w.dispatchProject)
	if err != nil {
		return tasks, err
	}
	issues = slices.DeleteFunc(issues, func(issue record.Issue) bool {
		return record.OutOfWorkflow(issue.Status) || issue.GitHubRepo == ""
	})
	if len(issues) == 0 {
		return tasks, nil
	}
	keys := make([]string, len(issues))
	for i, issue := range issues {
		keys[i] = issue.Key
	}
	pulls, err := w.records.TaskPullRequestRowsOf(ctx, tx, keys)
	if err != nil {
		return tasks, err
	}
	for _, issue := range issues {
		stored, err := w.records.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return tasks, err
		}
		var rows []record.PhaseRow
		var phaseErr error
		var loaded bool
		phases := func() ([]record.PhaseRow, error) {
			if !loaded {
				rows, phaseErr = w.records.Phases(ctx, tx, issue.Key)
				loaded = true
			}
			return rows, phaseErr
		}
		addHeld := func(task string) (bool, error) {
			_, pr, held, err := w.engine.HeldPullRequestReadIn(ctx, tx, issue, stored, task, phases)
			if err != nil || !held {
				return false, err
			}
			tasks.reads = append(tasks.reads, startRead{issue: issue.Key, task: task, held: true})
			if pr != nil && pr.State == record.PullRequestOpen && pr.Number > 0 {
				if tasks.heldPulls == nil {
					tasks.heldPulls = make(map[pullRead]bool)
				}
				tasks.heldPulls[pullReadOf(pr.Repo, pr.Number)] = true
			}
			return true, nil
		}
		if stored == nil {
			if _, err := addHeld(""); err != nil {
				return tasks, err
			}
			continue
		}
		for _, task := range stored.Tasks {
			if task.State != record.TaskRunning && task.State != record.TaskDone {
				continue
			}
			if task.State == record.TaskRunning {
				held, err := addHeld(task.Task)
				if err != nil {
					return tasks, err
				}
				if held {
					continue
				}
			}
			if !record.InWorkflow(issue) {
				continue
			}
			branch := task.BranchOf(issue.Key)
			if slices.ContainsFunc(pulls[issue.Key], func(pr record.PullRequest) bool {
				return pr.Branch == branch && record.LetsImplementationMove(&pr)
			}) {
				continue
			}
			tasks.reads = append(tasks.reads, startRead{issue: issue.Key, task: task.Task})
		}
	}
	return tasks, nil
}

// Restore rows for reports that were already held when this daemon started. The
// handoff and the restore hold the same exclusive project barrier, so they cannot queue twice.
func (w *workflowRuntime) restoreHeldPullRequestReads(ctx context.Context, reads []startRead) error {
	for _, read := range reads {
		if !read.held {
			continue
		}
		if _, err := w.enqueueHeldStartRead(ctx, read.issue, read.task); err != nil {
			return fmt.Errorf("restore the held pull request read for %s/%s: %w", read.issue, read.task, err)
		}
	}
	return nil
}

func (w *workflowRuntime) enqueueHeldStartRead(ctx context.Context, key, task string) (bool, error) {
	var queued bool
	err := store.TransactScoped(ctx, w.pool, "queue a held pull request read at startup", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		payload, _, held, err := w.engine.HeldPullRequestReadAt(ctx, tx, *issue, task)
		if err != nil || !held {
			return err
		}
		if err := w.engine.EnqueueHeldPullRequestRead(ctx, tx, issue.Key, payload); err != nil {
			return err
		}
		queued = true
		return nil
	})
	return queued, err
}

func (r *outbox) heldPullRequestRead(ctx context.Context, row record.OutboxRow, value record.HeldPullRequestRead) error {
	if r.readHeldPullRequest == nil {
		return errors.New("held pull request read executor has no read of a pull request from GitHub")
	}
	return r.readHeldPullRequest(ctx, row.Issue, value)
}

func (w *workflowRuntime) readHeldPullRequest(ctx context.Context, key string, queued record.HeldPullRequestRead) error {
	var pr *record.PullRequest
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, key)
		if err != nil || issue == nil || issue.Generation != queued.Generation {
			return err
		}
		current, candidate, held, err := w.heldPullRequestReadForTask(ctx, tx, *issue, queued.Task)
		if held && current == queued {
			pr = candidate
		}
		return err
	}); err != nil {
		return err
	}
	return w.readHandoffPullRequest(ctx, pr)
}

func (w *workflowRuntime) heldPullRequestReadForTask(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) (record.HeldPullRequestRead, *record.PullRequest, bool, error) {
	stored, err := w.records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return record.HeldPullRequestRead{}, nil, false, err
	}
	return w.engine.HeldPullRequestReadIn(ctx, tx, issue, stored, task, nil)
}

// Startup's inventory can miss a report committed just after it. Check the task again before
// listing its branch, or before taking a numbered answer into the legacy startup follow.
// A hold on one numbered pull request must not change the read of another pull request.
func (w *workflowRuntime) startReadIsHeld(ctx context.Context, read startRead) (held bool, err error) {
	err = store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		pr, eligible, err := w.heldStartupTask(ctx, tx, read.issue, read.task)
		held = eligible && (read.pull.number == 0 || pr != nil && pullReadOf(pr.Repo, pr.Number) == read.pull)
		return err
	})
	return held, err
}

func (w *workflowRuntime) heldStartupTask(ctx context.Context, tx pgx.Tx, key, task string) (*record.PullRequest, bool, error) {
	issue, err := w.records.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return nil, false, err
	}
	_, pr, held, err := w.heldPullRequestReadForTask(ctx, tx, *issue, task)
	return pr, held, err
}

var errStartupReportNowHeld = errors.New("the startup read's task now holds a report")

// A report can become held while GitHub answers. Check under the same transaction barrier as a
// completion before taking any action on the legacy list answer.
type startupReportGuard struct {
	runtime     *workflowRuntime
	issue, task string
}

func (g startupReportGuard) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	_, held, err := g.runtime.heldStartupTask(ctx, tx, g.issue, g.task)
	if err == nil && held {
		err = errStartupReportNowHeld
	}
	return intake.Result{}, err
}
