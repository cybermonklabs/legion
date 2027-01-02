package core

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ControllerFeed names what the events of a write reach: the issues it closes, and the issues whose
// priority, parent or served priorities it changes. A change reaches the projects of all issues below it.
type ControllerFeed struct {
	Closed, Changed []string
}

// LockProjects takes the row of each project whose events the write can number, in one statement and
// in the order of the keys, as the trigger events_controller_feed_lock does. It stands before the
// write's first write, and in the opening only when no work on a document follows: a write that waits
// for such a row during that work has written its event, and the live feed waits for that write. The
// trigger still waits for a project that the feed comes to reach after this read.
func (feed ControllerFeed) LockProjects(ctx context.Context, tx pgx.Tx) error {
	if len(feed.Closed)+len(feed.Changed) == 0 {
		return nil
	}
	_, err := store.LockRows(ctx, tx, `
		with recursive below (key, project_key, depth) as (
			select i.key, i.project_key, 0 from issues i where i.key = any($2::text[])
			union all
			select i.key, i.project_key, b.depth + 1 from below b join issues i on i.parent_key = b.key where b.depth < 32
		)
		select 1 from projects p
		where p.key in (
				select i.project_key from issues i where i.key = any($1::text[])
				union all select b.project_key from below b
			)
			and exists (select 1 from project_controllers c where c.project_key = p.key and c.publication_revision is not null)
		order by p.key for no key update of p`, feed.Closed, feed.Changed)
	return err
}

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
