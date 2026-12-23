package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func readEngineAttemptState(ctx context.Context, tx pgx.Tx, project string) ([]api.EngineAttemptView, error) {
	rows, err := record.ReadEngineAttemptState(ctx, tx, project)
	if err != nil {
		return nil, err
	}
	var views []api.EngineAttemptView
	if len(rows) != 0 {
		views = make([]api.EngineAttemptView, len(rows))
		for i, row := range rows {
			views[i] = api.EngineAttemptView(row)
		}
	}
	return views, nil
}

func projectIssueRunEpochs(ctx context.Context, tx pgx.Tx, project, issue string, view map[string]api.Issue) error {
	rows, err := tx.Query(ctx, `select issue_key, run_epoch from engine_issues
		where project = $1 and ($2 = '' or issue_key = $2)`, project, issue)
	if err != nil {
		return err
	}
	var key string
	var epoch int64
	_, err = pgx.ForEachRow(rows, []any{&key, &epoch}, func() error {
		if record, ok := view[key]; ok {
			record.RunEpoch = new(epoch)
			view[key] = record
		}
		return nil
	})
	return err
}
