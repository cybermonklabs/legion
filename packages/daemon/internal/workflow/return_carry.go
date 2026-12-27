package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) carryReturn(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) ([]record.Defect, error) {
	open, err := e.store.OpenDefects(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for i, defect := range open {
		if record.CarriedNow(defect, issue) || defect.Generation != issue.Generation || defect.Kind != record.DefectKindDefect {
			continue
		}
		ids = append(ids, defect.ID)
		open[i].CarriedBy, open[i].CarriedTask = issue.Generation, task
	}
	if len(ids) > 0 {
		if err := e.store.CarryDefects(ctx, tx, issue.Key, issue.Generation, task, ids); err != nil {
			return nil, err
		}
		e.logOnCommit(ctx, "workflow: a return carries the defects of its generation", "issue", issue.Key, "generation", issue.Generation,
			"task", task, "defects", ids)
	}
	return carriedForTask(open, issue, task), nil
}

func carriedForTask(open []record.Defect, issue record.Issue, task string) []record.Defect {
	var carried []record.Defect
	for _, defect := range open {
		if defect.Open() && defect.Kind == record.DefectKindDefect && defect.CarriedBy == issue.Generation && defect.CarriedTask == task {
			carried = append(carried, defect)
		}
	}
	return carried
}

func withNamed(reason, lead string, carried []record.Defect) string {
	if len(carried) == 0 {
		return reason
	}
	named := lead + bulleted(reasonLines(carried))
	if reason == "" {
		return named
	}
	return sentence(reason) + " " + named
}

func withCarried(reason string, carried []record.Defect) string {
	return withNamed(reason, "This return carries these defects of the change, which your work takes:", carried)
}

func (e *Engine) carriedByChange(ctx context.Context, tx pgx.Tx, trigger TriggerKind, issue record.Issue) ([]record.Defect, error) {
	if trigger != TriggerGateOpened || !record.OnNextChange(issue) {
		return nil, nil
	}
	open, err := e.store.OpenDefects(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	var carried []record.Defect
	for _, reason := range open {
		// An unmerged_head reason instructs the change to merge the commit it names. The daemon reads
		// no GitHub, so nothing left in it can prove such a reason (record.ProveCarriedUnmergedHeads has
		// no caller) and the withdrawal refuses it by kind, so nothing can end it either. Its text can
		// no longer be acted on, so the next change's work does not take it. The record keeps and
		// reports the row: only this instruction stops naming it.
		if reason.CarriedBy == issue.Generation && reason.Kind != record.DefectKindUnmergedHead {
			carried = append(carried, reason)
		}
	}
	return carried, nil
}

func withChangeReasons(reason string, carried []record.Defect) string {
	return withNamed(reason, "This next change carries these reasons, which its work takes:", carried)
}

func reasonLines(reasons []record.Defect) []string {
	var named []string
	for _, reason := range reasons {
		text := reason.Text
		if reason.Check != "" {
			text = "check " + reason.Check + ": " + text
		}
		named = append(named, fmt.Sprintf("%d (%s) %s", reason.ID, reason.Kind, text))
	}
	return named
}

func bulleted(items []string) string {
	var text strings.Builder
	for _, item := range items {
		text.WriteString("\n- " + item)
	}
	return text.String()
}
