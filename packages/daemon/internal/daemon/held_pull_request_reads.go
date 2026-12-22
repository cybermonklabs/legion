package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const heldPullRequestReadRetryCap = time.Hour

type startBranch struct{ issue, repo, branch string }

type startTaskInventory struct {
	reads        []startRead
	heldPulls    map[pullRead]bool
	heldBranches map[startBranch]bool
}

// A held report uses the live enqueue's eligibility check. An ordinary task that has
// begun but has no open or merged pull request still needs its branch listed once.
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
		addHeld := func(task, branch string) (bool, error) {
			_, pr, held, err := w.engine.HeldPullRequestReadIn(ctx, tx, issue, stored, task, phases)
			if err != nil || !held {
				return false, err
			}
			tasks.reads = append(tasks.reads, startRead{issue: issue.Key, task: task, held: true})
			if pr != nil {
				if tasks.heldPulls == nil {
					tasks.heldPulls = make(map[pullRead]bool)
				}
				tasks.heldPulls[pullReadOf(pr.Repo, pr.Number)] = true
			} else {
				if tasks.heldBranches == nil {
					tasks.heldBranches = make(map[startBranch]bool)
				}
				tasks.heldBranches[startBranch{issue.Key, strings.ToLower(issue.GitHubRepo), branch}] = true
			}
			return true, nil
		}
		if stored == nil {
			if _, err := addHeld("", claim.IssueBranch(issue.Key)); err != nil {
				return tasks, err
			}
			continue
		}
		for _, task := range stored.Tasks {
			if task.State != record.TaskRunning && task.State != record.TaskDone {
				continue
			}
			branch := task.BranchOf(issue.Key)
			if task.State == record.TaskRunning {
				held, err := addHeld(task.Task, branch)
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
// handoff and the restore take the same fact lock so they cannot queue beside each other.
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
	err := store.Transact(pg.InClass(ctx, pg.ClassFacts), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		issue, err := w.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		payload, held, err := w.engine.HeldPullRequestReadAt(ctx, tx, *issue, task)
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
	var stillHeld bool
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, key)
		if err != nil || issue == nil || issue.Generation != queued.Generation {
			return err
		}
		current, held, err := w.engine.HeldPullRequestReadAt(ctx, tx, *issue, queued.Task)
		stillHeld = held && current == queued
		return err
	}); err != nil || !stillHeld {
		return err
	}
	return w.readHandoffPullRequest(ctx, taskRead{issue: key, task: queued.Task})
}
