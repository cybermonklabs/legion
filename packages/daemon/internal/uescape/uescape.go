// Package uescape forgets the Agent Substrate actors of a project, naming their table with
// PostgreSQL's Unicode escapes.
package uescape

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// forget deletes the rows of a project's actors.
const forget = `delete from U&"actor\005Fowners" where project = $1`

// Forget deletes the rows of project's actors and returns how many it deleted. The caller holds the
// project's tree keys.
func Forget(ctx context.Context, tx pgx.Tx, project string) (int64, error) {
	tag, err := tx.Exec(ctx, forget, project)
	if err != nil {
		return 0, fmt.Errorf("forget the actors of %s: %w", project, err)
	}
	return tag.RowsAffected(), nil
}
