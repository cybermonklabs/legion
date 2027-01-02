package core

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const projectsServing = `
	from projects p
	where p.key in (select i.project_key from priority_members m join issues i on i.key = m.issue_key where m.priority_id = $1)
		and exists (select 1 from project_controllers c where c.project_key = p.key and c.publication_revision is not null)
	order by p.key`

// LockOwnersServing takes the owner lock of each project whose controller a change of the priority id
// reaches. The rows of these projects are only tried in an opening, and each new issue takes the owner
// lock before it writes its project's row: with these locks a change of a priority has its place among
// the new issues.
func LockOwnersServing(ctx context.Context, tx pgx.Tx, id string) error {
	rows, err := tx.Query(ctx, `select p.key`+projectsServing, id)
	if err != nil {
		return err
	}
	owners, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.Owner, error) {
		key, err := pgx.RowTo[string](row)
		return store.ProjectOwner(key), err
	})
	if err != nil || len(owners) == 0 {
		return err
	}
	return store.LockOwners(ctx, tx, owners...)
}

// LockProjectsServing takes, as ControllerFeed.LockProjects does, the rows of these projects.
func LockProjectsServing(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := store.LockRows(ctx, tx, `select 1`+projectsServing+` for no key update of p`, id)
	return err
}
