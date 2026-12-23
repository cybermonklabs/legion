package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var searchTermItemsBeforeSnapshotsSQL = `
select i.search from issues i where i.project_key = {project}
union all
select v.search from artifacts a
  join lateral (select ` + versions.BaseForm.SearchOf("v") + ` as search from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) v on true
 where a.kind = 'doc' and a.project_key = {project}
union all
select c.search from comments c
  left join issues i on i.key = c.issue_key
  left join artifacts a on a.id = c.artifact_id
 where coalesce(i.project_key, a.project_key) = {project}
union all
select k.search from asks k
  left join issues i on i.key = k.issue_key
  left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
 where coalesce(i.project_key, a.project_key) = {project}
union all
select m.search from messages m join issues i on i.key = m.issue_key where i.project_key = {project}`

var searchTermItemsBeforeSnapshotsTSStat = strings.ReplaceAll(searchTermItemsBeforeSnapshotsSQL, "{project}", "%1$L")

const (
	searchTermTotalsClaimBeforeSnapshots = `insert into search_term_totals (project_key, items, refreshed_at) values ($1, 0, now())
on conflict (project_key) do nothing`
	searchTermTotalsLockBeforeSnapshots = `select 1 from search_term_totals where project_key = $1 for update`
	searchTermStatsClearBeforeSnapshots = `delete from search_term_stats where project_key = $1`
)

var searchTermStatsRebuildBeforeSnapshots = `
with stats as (
  insert into search_term_stats (project_key, lexeme, ndoc)
  select $1, word, ndoc from ts_stat(format($2::text, $1::text))
)
update search_term_totals
   set items = (select count(*) from (` + strings.ReplaceAll(searchTermItemsBeforeSnapshotsSQL, "{project}", "$1::text") + `
       ) items),
       refreshed_at = statement_timestamp()
 where project_key = $1
returning items`

const searchTermTotalsSnapshotColumn = `select exists (
  select 1 from information_schema.columns
   where table_schema = current_schema() and table_name = 'search_term_totals'
     and column_name = 'snapshot')`

func buildEverySearchTermStats(ctx context.Context, pool *store.Pool) error {
	var snapshots bool
	if err := pool.QueryRow(ctx, searchTermTotalsSnapshotColumn).Scan(&snapshots); err != nil {
		return fmt.Errorf("read whether search_term_totals carries a snapshot column: %w", err)
	}
	if snapshots {
		api.RefreshEverySearchTermStats(ctx, pool)
		return nil
	}
	return buildEverySearchTermStatsBeforeSnapshots(ctx, pool)
}

func buildEverySearchTermStatsBeforeSnapshots(ctx context.Context, pool *store.Pool) error {
	started := time.Now()
	projects, err := api.SearchTermStatsProjects(ctx, pool)
	if err != nil {
		return fmt.Errorf("list the projects whose search term statistics to build: %w", err)
	}
	built, items := 0, 0
	for _, project := range projects {
		count, err := refreshSearchTermStatsBeforeSnapshots(ctx, pool, project)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			slog.Warn("dispatch: build a project's search term statistics on the schema before snapshots",
				"project", project, "error", err)
			continue
		}
		built++
		items += count
	}
	slog.Info("dispatch: search term statistics built on the schema before snapshots",
		"projects", built, "failed", len(projects)-built, "items", items,
		"duration", time.Since(started).Round(time.Millisecond))
	return nil
}

func refreshSearchTermStatsBeforeSnapshots(ctx context.Context, pool *store.Pool, project string) (int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, searchTermTotalsClaimBeforeSnapshots, project); err != nil {
		return 0, err
	}
	if err := lockSearchTermTotalsBeforeSnapshots(ctx, tx, project); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, searchTermStatsClearBeforeSnapshots, project); err != nil {
		return 0, err
	}
	var items int
	if err := tx.QueryRow(ctx, searchTermStatsRebuildBeforeSnapshots, project, searchTermItemsBeforeSnapshotsTSStat).Scan(&items); err != nil {
		return 0, err
	}
	return items, tx.Commit(ctx)
}

// lockSearchTermTotalsBeforeSnapshots takes project's totals row in tx with that release's row
// lock (searchTermTotalsLockBeforeSnapshots), a wait that lifts the session's default
// statement_timeout and keeps any bound the transaction set of its own (store.ExecLockWait): a
// refresh of the same project ahead holds the row through its whole transaction.
func lockSearchTermTotalsBeforeSnapshots(ctx context.Context, tx pgx.Tx, project string) error {
	return store.ExecLockWait(ctx, tx, searchTermTotalsLockBeforeSnapshots, project)
}
