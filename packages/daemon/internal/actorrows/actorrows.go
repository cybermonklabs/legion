// Package actorrows forgets the Agent Substrate actors of a project that Dispatch deletes.
package actorrows

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// actorPrefix starts the name of each table that records Agent Substrate actors.
const actorPrefix = "actor_"

// actorTables are the tables that record a project's actors, by owner.
var actorTables = []string{actorPrefix + "owners"}

// Forget deletes the rows of project's actors and returns how many it deleted. The caller holds the
// project's tree keys.
func Forget(ctx context.Context, tx pgx.Tx, project string) (int64, error) {
	var deleted int64
	for _, table := range actorTables {
		tag, err := tx.Exec(ctx, "delete from "+table+" where project = $1", project)
		if err != nil {
			return deleted, fmt.Errorf("forget the actors of %s in %s: %w", project, table, err)
		}
		deleted += tag.RowsAffected()
	}
	return deleted, nil
}
