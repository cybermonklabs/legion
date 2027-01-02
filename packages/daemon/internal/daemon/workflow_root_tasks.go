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
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) rootTask(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, []byte, error) {
	if len(d.Resume) > 0 {
		task, err := w.resumeTaskNow(ctx, c, d)
		if err != nil {
			return "", nil, nil, err
		}
		task, news, err := w.narrowedNews(ctx, c, d, task)
		if err != nil {
			return "", nil, nil, err
		}
		return task, d.Kept, news, nil
	}
	if len(d.Kept) == 0 {
		if d.Entry > 0 {
			return w.refreshHeldRootStart(ctx, c, d)
		}
		return d.Task, d.Kept, d.News, nil
	}
	var named record.KeptDecisions
	if err := json.Unmarshal(d.Kept, &named); err != nil {
		return "", nil, nil, fmt.Errorf("decode what the task held for %s names: %w", c.Token, err)
	}
	var stays record.KeptDecisions
	var decided string
	var narrowed bool
	var start workflow.ArchitectStart
	var left []record.DecisionMark
	if err := store.TransactKept(ctx, w.pool, "narrow a root", func(ctx context.Context, tx pgx.Tx) error {
		holds, err := w.records.HeldKeptRefs(ctx, tx, c.Token, d.ID)
		if err != nil {
			return err
		}
		stays, left, start = record.KeptDecisions{KeptApproval: named.KeptApproval}, nil, workflow.ArchitectStart{}
		// kept for one release: design-gate-rows
		if stays.Step != "" && !stays.Step.Valid() {
			stays.KeptApproval = record.KeptApproval{}
		}
		if stays.Approved > 0 {
			withdrawn, err := w.records.KeptApprovalWithdrawn(ctx, tx, stays.KeptApproval)
			if err != nil {
				return err
			}
			if withdrawn {
				stays.KeptApproval = record.KeptApproval{}
			}
		}
		var takenBack record.KeptDecisions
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
			withdrawn, err := record.KeptDecisionTakenBack(ctx, tx, w.records, mark)
			if err != nil {
				return err
			}
			if withdrawn {
				takenBack.Decisions = append(takenBack.Decisions, mark)
				continue
			}
			stays.Decisions = append(stays.Decisions, mark)
		}
		if len(takenBack.Decisions) > 0 {
			if _, err := w.records.ForgetKeptDecisions(ctx, tx, c.Tree, takenBack, 0); err != nil {
				return err
			}
		}
		gates, err := workflow.ForgetSuperseded(ctx, tx, w.records, w.gatedSteps, c.Tree, stays)
		if err != nil {
			return err
		}
		decided, stays = workflow.KeptDecisionsTask(gates, w.gatedSteps, c.Tree, stays)
		if workflow.KeptApprovalWithheld(gates, w.gatedSteps, c.Tree, named.KeptApproval) {
			if err := w.records.ReleaseHeldApproval(ctx, tx, c.Token, d.ID, c.Tree, named.KeptApproval); err != nil {
				return err
			}
		}
		narrowed = len(stays.Decisions) != len(named.Decisions) || stays.KeptApproval != named.KeptApproval ||
			!strings.Contains(d.Task, decided)
		for _, approval := range named.GateApprovals {
			withdrawn, err := w.records.KeptApprovalWithdrawn(ctx, tx, approval)
			if err != nil {
				return err
			}
			narrowed = narrowed || withdrawn
		}
		if narrowed || d.Entry > 0 {
			if start, err = w.readRootStart(ctx, tx, c.Tree); err != nil {
				return err
			}
			narrowed = narrowed || len(start.WithdrawnApprovals) > 0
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
		return "", nil, nil, fmt.Errorf("read what the task held for %s still names of %s's tree: %w", c.Token, c.Tree, err)
	}
	if !narrowed {
		return d.Task, d.Kept, d.News, nil
	}
	task := decided
	if start.Root.Key != "" {
		task = workflow.NarrowRootTask(start, d.Entry, decided)
		if d.Entry > 0 {
			stays.GateApprovals = start.ReportedGateApprovals()
		}
	}
	if task == "" {
		return "", nil, nil, nil
	}
	var kept []byte
	if len(stays.Decisions) > 0 || stays.Approved != 0 || len(stays.GateApprovals) > 0 {
		var err error
		if kept, err = keptJSON(&stays); err != nil {
			return "", nil, nil, fmt.Errorf("encode what the task held for %s still names: %w", c.Token, err)
		}
	}
	task, news, err := w.narrowedNews(ctx, c, d, task)
	if err != nil {
		return "", nil, nil, err
	}
	return task, kept, news, nil
}

func (w *workflowRuntime) refreshHeldRootStart(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, []byte, error) {
	start, err := store.ReadOnly(ctx, w.pool, "read the gate named by the held architect start", func(ctx context.Context, tx pgx.Tx) (workflow.ArchitectStart, error) {
		return w.readRootStart(ctx, tx, c.Tree)
	})
	if err != nil {
		return "", nil, nil, err
	}
	if len(start.WithdrawnApprovals) == 0 {
		return d.Task, d.Kept, d.News, nil
	}
	task := workflow.NarrowRootTask(start, d.Entry, "")
	if task == "" {
		return "", nil, nil, nil
	}
	task, news, err := w.narrowedNews(ctx, c, d, task)
	return task, d.Kept, news, err
}

func (w *workflowRuntime) readRootStart(ctx context.Context, tx pgx.Tx, tree string) (workflow.ArchitectStart, error) {
	root, err := w.records.Issue(ctx, tx, tree)
	if err != nil || root == nil {
		return workflow.ArchitectStart{}, err
	}
	return workflow.ArchitectStartOf(ctx, tx, w.records, w.renames(), w.gatedSteps, *root)
}

func (w *workflowRuntime) narrowedNews(ctx context.Context, c supervise.Claim, d supervise.Delivery, task string) (string, []byte, error) {
	if len(d.News) == 0 {
		return task, nil, nil
	}
	carried, err := heldNews(c, d.News)
	if err != nil {
		return "", nil, err
	}
	carried.Task = task
	narrowed := d
	if narrowed.News, err = json.Marshal(carried); err != nil {
		return "", nil, fmt.Errorf("encode the news the narrowed task held for %s carries: %w", c.Token, err)
	}
	narrowed.Task = task
	return w.designNews(ctx, c, narrowed)
}

func (w *workflowRuntime) resumeTaskNow(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, error) {
	var waiting record.Awaiting
	if err := json.Unmarshal(d.Resume, &waiting); err != nil {
		return "", fmt.Errorf("decode the wait the resume task of %s answers: %w", c.Token, err)
	}
	var task string
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		task, err = workflow.ResumeAwaitedRootTask(ctx, tx, w.records, c.Tree, waiting, w.gatedSteps)
		return err
	}); err != nil {
		return "", fmt.Errorf("read how the gate of %s stands for its resume task: %w", c.Tree, err)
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
