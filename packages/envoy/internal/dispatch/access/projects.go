package access

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RequireProject answers pgx.ErrNoRows where no project has key.
func RequireProject(ctx context.Context, q store.Queryer, key string) error {
	return q.QueryRow(ctx, `select key from projects where key = $1`, key).Scan(new(string))
}

// ProjectKeys answers the key of every project, in order.
func ProjectKeys(ctx context.Context, q store.Queryer) ([]string, error) {
	rows, err := q.Query(ctx, `select key from projects order by key`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
