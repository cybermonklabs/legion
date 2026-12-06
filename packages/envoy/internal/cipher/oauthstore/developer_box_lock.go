package oauthstore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// developerBoxLockKey is the shared SQL expression for the advisory lock that orders every mint
// of a token that lists a project against the project's count (store.Store.LiveOutsideTokens) and
// its closing fence (store.Store.FenceClosing). Its key string stays developer-box/<project>, the
// one a broker of the release before took for its developer-box stores, so the two serialise
// against one count and one fence while a roll runs.
func developerBoxLockKey(projectSQL string) string {
	return `hashtextextended('developer-box/' || ` + projectSQL + `, 0)`
}

// LockDeveloperBoxProjects takes the projects' shared locks in the transaction ctx carries.
// Every store takes the distinct keys in the same order, so waiting counts cannot form a cycle
// between stores. Each lock gets its own statement: ORDER BY need not order function calls.
func (s *Store) LockDeveloperBoxProjects(ctx context.Context, projects []string) error {
	db := s.db(ctx)
	rows, err := db.Query(ctx, `select distinct `+developerBoxLockKey("p")+` as k from unnest($1::text[]) p order by k`, projects)
	if err != nil {
		return fmt.Errorf("read developer-box project lock keys: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return fmt.Errorf("read developer-box project lock keys: %w", err)
	}
	for _, key := range keys {
		if _, err := db.Exec(ctx, `select pg_advisory_xact_lock_shared($1)`, key); err != nil {
			return fmt.Errorf("lock developer-box project key %d: %w", key, err)
		}
	}
	return nil
}

// LockDeveloperBoxCount takes the project's exclusive lock in the caller's transaction: the count
// and the fence take it, so each waits for every mint that holds the shared lock.
func LockDeveloperBoxCount(ctx context.Context, tx pgx.Tx, project string) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(`+developerBoxLockKey("$1")+`)`, project)
	return err
}
