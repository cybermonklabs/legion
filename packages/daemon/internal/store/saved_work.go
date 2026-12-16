package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// MarkSavedWork marks the current generation of issue, of the project whose token is project
// (claim.ProjectToken), as the one whose working copies a save pushed to origin
// (issues.saved_work_generation), so each launch of that generation restores them
// (runtime.SpawnSpec.RestoreSavedWork). The quiet replacement of a drifted pod writes it in its
// last word, once a save that pushed work is let through (internal/daemon's quietReplacementDue),
// or where its call found the saved pod gone (markQuietSaveOfGonePod); a move to backlog writes the same
// column with its own record (record.Postgres.BacklogSaved). An issue the project does not record
// is an error: its save would be restored by nothing.
func (s *Store) MarkSavedWork(ctx context.Context, project, issue string) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update issues set saved_work_generation = generation where key = $2 and lower(project) = $1`, project, issue)
		if err != nil {
			return fmt.Errorf("mark the saved work of %s: %w", issue, err)
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("mark the saved work of %s: the project %s records no such issue", issue, project)
		}
		return nil
	})
}
