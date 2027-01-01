package core

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ControllerFeed names what a write tells the controllers of projects: the projects in which it
// creates an issue, the issues it closes, and the issues whose priority, parent or served priorities
// it changes. A change reaches the projects of all issues below it.
type ControllerFeed struct {
	Projects, Closed, Changed []string
}

// LockProjects takes the row of each project that the feed can number, in the order of the keys. The
// trigger events_controller_feed_lock takes the same rows when the event is stored, and would wait
// there with the write's connection and its other locks. It still waits there for a project that the
// feed comes to reach after this read.
func (feed ControllerFeed) LockProjects(ctx context.Context, tx pgx.Tx) error {
	if len(feed.Projects)+len(feed.Closed)+len(feed.Changed) == 0 {
		return nil
	}
	_, err := store.LockRows(ctx, tx, `
		with recursive below (key, project_key, depth) as (
			select i.key, i.project_key, 0 from issues i where i.key = any($3::text[])
			union all
			select i.key, i.project_key, b.depth + 1 from below b join issues i on i.parent_key = b.key where b.depth < 32
		)
		select 1 from projects p
		where p.key in (
				select unnest($1::text[])
				union all select i.project_key from issues i where i.key = any($2::text[])
				union all select b.project_key from below b
			)
			and exists (select 1 from project_controllers c where c.project_key = p.key and c.publication_revision is not null)
		order by p.key for no key update of p`, feed.Projects, feed.Closed, feed.Changed)
	return err
}
