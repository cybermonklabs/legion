package sessionpath

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/login/people"
)

// ReadLegacy reads only paths that positively identify listener-held project authority in tx's snapshot.
func (s Store) ReadLegacy(ctx context.Context, tx pgx.Tx) ([]people.Path, error) {
	rows, err := tx.Query(ctx, `select session, link from `+s.table("session_paths")+` where path = 'legacy' order by session`)
	if err != nil {
		return nil, fmt.Errorf("sessionpath: read legacy paths: %w", err)
	}
	paths, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (people.Path, error) {
		var path people.Path
		err := row.Scan(&path.Session, &path.ID)
		return path, err
	})
	if err != nil {
		return nil, fmt.Errorf("sessionpath: read legacy paths: %w", err)
	}
	return paths, nil
}
