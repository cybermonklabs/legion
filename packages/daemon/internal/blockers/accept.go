package blockers

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func unfinishedStarted(rows map[string]Row, issue record.Issue) []string {
	row := rows[issue.Key]
	unfinished := []string{}
	for _, blocker := range row.Blockers {
		if generation, accepted := row.Accepted[blocker]; accepted && generation == issue.Generation {
			continue
		}
		if !finished(rows, blocker) {
			unfinished = append(unfinished, blocker)
		}
	}
	return unfinished
}

func AcceptMerges(ctx context.Context, tx pgx.Tx, store record.Store, rows map[string]Row, issue record.Issue) error {
	row := rows[issue.Key]
	var accepted []string
	for _, blocker := range row.Blockers {
		if generation, ok := row.Accepted[blocker]; ok && generation == issue.Generation {
			continue
		}
		if rows[blocker].confirmedMerge() {
			accepted = append(accepted, blocker)
		}
	}
	if len(accepted) == 0 {
		return nil
	}
	if err := store.AcceptBlockerMerges(ctx, tx, issue.Key, issue.Generation, accepted); err != nil {
		return err
	}
	if row.Accepted == nil {
		row.Accepted = make(map[string]uint64, len(accepted))
	}
	for _, blocker := range accepted {
		row.Accepted[blocker] = issue.Generation
	}
	rows[issue.Key] = row
	return nil
}

func AcceptStartedMerges(ctx context.Context, tx pgx.Tx, store record.Store, rows map[string]Row, issues []record.Issue, slots []record.Slot, facts record.LineFacts) error {
	if !hasMergeHistory(rows) {
		return nil
	}
	started := startedIssues(issues, record.OwnSlots(issues, slots), facts)
	for _, issue := range issues {
		if _, ok := started[issue.Key]; !ok {
			continue
		}
		if err := AcceptMerges(ctx, tx, store, rows, issue); err != nil {
			return err
		}
	}
	return nil
}

func hasMergeHistory(rows map[string]Row) bool {
	for _, row := range rows {
		if row.Merge != nil && row.Merge.HistoryKnown {
			return true
		}
	}
	return false
}
