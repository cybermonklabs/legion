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
