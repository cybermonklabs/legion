// Package accessstore owns typed project-module SQL operations.
package accessstore

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var liftSeedTimeout = store.NewStatement("projects.seedLiftTimeout", `select set_config('statement_timeout', '0', true)`, store.Read)
var seedProjects = store.NewStatement("projects.seedProjects", `insert into projects (key, name, default_assignee, next_number, default_repo) select key, key, 'alice', next, repo from unnest($1::text[], $2::int[], $3::text[]) as seeded(key, next, repo) on conflict (key) do update set default_repo = excluded.default_repo where projects.default_repo is null and excluded.default_repo is not null`, store.Write)

// SeedProjects inserts synthetic projects in one transaction with statement_timeout lifted,
// preserving existing default repositories on conflict.
func SeedProjects(ctx context.Context, db *store.Pool, project string, keys []string, numbers []int32, repos []*string) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the write of the projects of %s: %w", project, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := liftSeedTimeout.Exec(ctx, tx); err != nil {
		return fmt.Errorf("lift the statement_timeout of the write of the projects of %s: %w", project, err)
	}
	if _, err := seedProjects.Exec(ctx, tx, keys, numbers, repos); err != nil {
		return fmt.Errorf("write the projects of %s: %w", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the write of the projects of %s: %w", project, err)
	}
	return nil
}
