package access

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// RequireProject answers pgx.ErrNoRows where no project has key.
func RequireProject(ctx context.Context, q store.Queryer, key string) error {
	return q.QueryRow(ctx, `select key from projects where key = $1`, key).Scan(new(string))
}

// IssueProjectQuery reads the project of issue $1, whether it is private, and the issue's assignee.
// In a read at a past time it answers that time, where core.IssueProject answers the present.
const IssueProjectQuery = `select i.project_key, p.visibility = 'private', i.assignee
	from issues i join projects p on p.key = i.project_key where i.key = $1`

// ProjectKeys answers the key of every project, in order.
func ProjectKeys(ctx context.Context, q store.Queryer) ([]string, error) {
	rows, err := q.Query(ctx, `select key from projects order by key`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
