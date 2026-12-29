package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

func recordedBeneath(ctx context.Context, tx pgx.Tx, project, source string) ([]string, error) {
	rows, err := tx.Query(ctx, `with recursive below as (
			select key from issues where project = $1 and (parent = $2 or tree = $2)
			union
			select under.key from issues under
				join below on under.project = $1 and (under.parent = below.key or under.tree = below.key)
		)
		select key from below where key <> $2 order by key`, project, source)
	if err != nil {
		return nil, fmt.Errorf("read the issues recorded beneath %s: %w", source, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
