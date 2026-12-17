package blockers

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// WithMergeRule selects whether blocker merges end waits. Off, every row reads with no merge and
// no acceptance, marked MergeRuleOff, through the mirror read that builds neither
// (record.Store.DispatchIssueRowsOf), and the stored facts stay as they are.
func WithMergeRule(records record.Store, enabled bool) record.Store {
	if enabled {
		return records
	}
	return doneOnlyRecords{Store: records}
}

type doneOnlyRecords struct {
	record.Store
}

func (s doneOnlyRecords) DispatchIssuesOf(ctx context.Context, tx pgx.Tx, keys []string) ([]record.DispatchIssueRow, error) {
	rows, err := s.Store.DispatchIssueRowsOf(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i].MergeRuleOff = true
	}
	return rows, nil
}
