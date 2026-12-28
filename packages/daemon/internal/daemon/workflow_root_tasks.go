package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) rootTask(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, error) {
	if len(d.Resume) > 0 {
		task, err := w.resumeTaskNow(ctx, c, d)
		if err != nil {
			return "", nil, err
		}
		return task, d.Kept, nil
	}
	if len(d.Kept) == 0 {
		return d.Task, d.Kept, nil
	}
	var named record.KeptDecisions
	if err := json.Unmarshal(d.Kept, &named); err != nil {
		return "", nil, fmt.Errorf("decode what the task held for %s names: %w", c.Token, err)
	}
	var stays record.KeptDecisions
	var decided string
	var narrowed bool
	var root *record.Issue
	var start workflow.ArchitectStart
	var left []record.DecisionMark
	if err := store.TransactScoped(ctx, w.pool, "narrow a root", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		holds, err := w.records.HeldKeptRefs(ctx, tx, c.Token, d.ID)
		if err != nil {
			return err
		}
		stays, left, root = record.KeptDecisions{}, nil, nil
		for _, mark := range named.Decisions {
			if !slices.Contains(holds, mark.Ref) {
				continue
			}
			issue, err := w.records.Issue(ctx, tx, mark.Issue)
			if err != nil {
				return err
			}
			if issue != nil && issue.Tree != c.Tree {
				left = append(left, mark)
				continue
			}
			stays.Decisions = append(stays.Decisions, mark)
		}
		decided = workflow.KeptDecisionsTask(c.Tree, stays)
		narrowed = len(stays.Decisions) != len(named.Decisions) || !strings.Contains(d.Task, decided)
		if narrowed {
			if root, err = w.records.Issue(ctx, tx, c.Tree); err != nil {
				return err
			}
			if root != nil {
				if start, err = workflow.ArchitectStartOf(ctx, tx, w.records, w.renames(), *root); err != nil {
					return err
				}
			}
		}
		if len(left) == 0 {
			return nil
		}
		trees, err := w.records.ReleaseHeldDecisions(ctx, tx, c.Token, d.ID, left)
		if err != nil {
			return err
		}
		return w.engine.CatchUpTheTreesOwed(ctx, tx, trees, time.Now().UTC())
	}); err != nil {
		return "", nil, fmt.Errorf("read what the task held for %s still names of %s's tree: %w", c.Token, c.Tree, err)
	}
	if !narrowed {
		return d.Task, d.Kept, nil
	}
	task := decided
	if root != nil {
		task = workflow.NarrowRootTask(start, d.Entry, decided)
	}
	if task == "" {
		return "", nil, nil
	}
	var kept []byte
	if len(stays.Decisions) > 0 {
		var err error
		if kept, err = keptJSON(&stays); err != nil {
			return "", nil, fmt.Errorf("encode what the task held for %s still names: %w", c.Token, err)
		}
	}
	return task, kept, nil
}

func (w *workflowRuntime) resumeTaskNow(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, error) {
	var waiting record.Awaiting
	if err := json.Unmarshal(d.Resume, &waiting); err != nil {
		return "", fmt.Errorf("decode the wait the resume task of %s answers: %w", c.Token, err)
	}
	var task string
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		task, err = workflow.ResumeAwaitedRootTask(ctx, tx, w.records, c.Tree, waiting)
		return err
	}); err != nil {
		return "", fmt.Errorf("read the ask of %s for its resume task: %w", c.Tree, err)
	}
	return task, nil
}

func resumeJSON(waiting *record.Awaiting) ([]byte, error) {
	if waiting == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(waiting)
	if err != nil {
		return nil, fmt.Errorf("encode the wait a resume task answers: %w", err)
	}
	return encoded, nil
}
