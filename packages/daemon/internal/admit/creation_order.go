package admit

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (a *operation) creationOrderHolds(ctx context.Context, tx pgx.Tx, line []record.LineEntry,
	rows map[string]blockers.Row, facts record.LineFacts, held record.SlotHolders, gate passGate, heldKey func(string) bool,
) (map[string]record.SlotPassedReason, error) {
	if !facts.RankFallback || len(line) < 2 || !slices.ContainsFunc(line, func(entry record.LineEntry) bool {
		return slotFor(entry, facts) && rows[entry.Issue.Key].CreatedAt == nil
	}) {
		return nil, nil
	}
	var contenders []record.LineEntry
	all, beforeWithUndated := held, held
	hasUndated := false
	for _, entry := range line {
		issue := entry.Issue
		if !slotFor(entry, facts) || heldKey(issue.Key) || !a.capLets(entry, held, facts, gate) ||
			entry.WaitingOn != "" || entry.Kind == record.LineQueuedRoot && store.InAdmission(ctx) && issue.MembersOwed {
			continue
		}
		if entry.Kind == record.LineQueuedRoot {
			lifecycle := facts.Lifecycles[issue.Tree]
			if lifecycle.HeldByOperator() || lifecycle.CleanupStarted && lifecycle.CleanupConfirmedAt.IsZero() {
				continue
			}
		}
		ready, err := a.mayContestSlot(ctx, tx, entry, rows)
		if err != nil {
			return nil, err
		}
		if !ready {
			continue
		}
		contenders = append(contenders, entry)
		all.Add(issue)
		if rows[issue.Key].CreatedAt == nil {
			hasUndated = true
			beforeWithUndated.Add(issue)
		}
	}
	if !hasUndated {
		return nil, nil
	}
	holds := make(map[string]record.SlotPassedReason)
	beforeKnown := held
	for _, entry := range contenders {
		issue := entry.Issue
		if rows[issue.Key].CreatedAt == nil {
			allOthers := all
			if issue.StartsNow() {
				allOthers.P0--
			} else {
				allOthers.Capped--
			}
			if !a.capLets(entry, allOthers, facts, gate) {
				holds[issue.Key] = record.PassedCreationOrder
			}
			continue
		}
		if reason := a.capHold(entry, beforeKnown, facts, gate); reason != "" {
			holds[issue.Key] = reason
		} else if !a.capLets(entry, beforeWithUndated, facts, gate) {
			holds[issue.Key] = record.PassedCreationOrder
		}
		beforeKnown.Add(issue)
		beforeWithUndated.Add(issue)
	}
	return holds, nil
}

func (a *operation) mayContestSlot(ctx context.Context, tx pgx.Tx, entry record.LineEntry, rows map[string]blockers.Row) (bool, error) {
	issue := entry.Issue
	canonical := a.readsTaskAdmission(entry)
	if (!canonical || entry.Kind == record.LineWaitingOnIssue) && len(blockers.LineWaitsOn(rows, entry)) != 0 {
		return false, nil
	}
	if entry.Kind == record.LineWaitingOnIssue && issue.ReleasedForWaitAt != nil {
		standing, err := a.taskWaitHoldsReturn(ctx, tx, issue.Key)
		if err != nil || standing {
			return false, err
		}
	}
	if entry.Kind == record.LineAnswered {
		reason, err := workflow.Unresumable(ctx, a.store, tx, a.project, issue)
		return reason == "" && err == nil, err
	}
	if !canonical {
		return true, nil
	}
	read, known := knownTaskAdmission(ctx, issue)
	if !known {
		return true, nil
	}
	if entry.Kind == record.LineFirstPhase && issue.Status == "todo" && issue.Key != issue.Tree && !issue.HandedOver &&
		(read.parent == "" || read.parent != intake.ParentKey(issue.Parent)) {
		return false, nil
	}
	if dispatch.NoRouteAtV2(read.err) {
		return len(blockers.LineWaitsOn(rows, entry)) == 0, nil
	}
	return read.err == nil && read.facts.Eligible, nil
}
