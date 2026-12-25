package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

func (r *seedRun) settleOwedWork(ctx context.Context) error {
	if _, err := r.database.Pool.Exec(ctx, `delete from block_grammar_owed`); err != nil {
		return fmt.Errorf("empty the block grammar queue: %w", err)
	}
	if err := r.settleDocumentSearchFill(ctx); err != nil {
		return err
	}
	if r.taskProgressOwed {
		if err := r.settleTaskProgressOwed(ctx); err != nil {
			return err
		}
	}
	if err := r.checkNoOwedWork(ctx); err != nil {
		return err
	}
	if err := r.checkNoOwedWindows(ctx); err != nil {
		return err
	}
	// kept for one release: decisions-step
	if err := r.checkNoAsksOwed(ctx); err != nil {
		return err
	}
	if err := r.checkNoIssueAsksOwed(ctx); err != nil {
		return err
	}
	return r.checkKeywordFillCaughtUp(ctx)
}

func (r *seedRun) settleKeywordFill(ctx context.Context) error {
	started := time.Now()
	if err := textversions.FillToHorizonUnpaced(ctx, r.database, events.NewHorizon(r.database.Pool), r.form); err != nil {
		return fmt.Errorf("run the keyword fill: %w", err)
	}
	cursor, newest, err := r.keywordFillStanding(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(r.out, "  keyword fill cursor at event %d of %d in %s\n", cursor, newest, time.Since(started).Round(time.Millisecond))
	return nil
}

const keywordFillCursorAndNewest = `
	select coalesce((select event_id from search_text_versions_fill where id = 1), 0),
	       coalesce((select max(id) from events), 0)`

func (r *seedRun) keywordFillStanding(ctx context.Context) (cursor, newest int64, err error) {
	if err := r.database.Pool.QueryRow(ctx, keywordFillCursorAndNewest).Scan(&cursor, &newest); err != nil {
		return 0, 0, fmt.Errorf("read the keyword fill's cursor and the newest event: %w", err)
	}
	return cursor, newest, nil
}

func (r *seedRun) checkKeywordFillCaughtUp(ctx context.Context) error {
	cursor, newest, err := r.keywordFillStanding(ctx)
	if err != nil {
		return err
	}
	if cursor < newest {
		return fmt.Errorf("the keyword fill is behind: search_text_versions_fill's cursor stands at event %d and the newest event is %d, so a server would fill the keyword table over the seeded log after its boot (checkKeywordFillCaughtUp)",
			cursor, newest)
	}
	return nil
}

// kept for one release: decisions-step
func (r *seedRun) checkNoAsksOwed(ctx context.Context) error {
	owed, err := graphcensus.AsksOwed(ctx, r.database)
	if err != nil {
		return fmt.Errorf("ask graphcensus.AsksOwed whether the seed left an ask or a follower naming no node: %w", err)
	}
	if owed {
		return errors.New("the seed left the asks backfill owed: graphcensus.AsksOwed answers true, so an ask, an ask follower or an object of the store names no node, and a server's boot would run graphcensus.BackfillAsks over the seeded rows before it served")
	}
	return nil
}

func (r *seedRun) checkNoIssueAsksOwed(ctx context.Context) error {
	closedWithOpen, openWithWithdrawn, err := api.IssueAsksOwed(ctx, r.database)
	if err != nil {
		return fmt.Errorf("ask api.IssueAsksOwed whether the seed left an issue whose asks a repair would withdraw or restore: %w", err)
	}
	if closedWithOpen > 0 || openWithWithdrawn > 0 {
		return fmt.Errorf("the seed left asks a server's repair would act on: api.IssueAsksOwed counts %d closed issues holding an open ask and %d open issues holding a withdrawn ask, so a server's ask repair (api.RunIssueAskRepair) would act on them while it served",
			closedWithOpen, openWithWithdrawn)
	}
	return nil
}

func (r *seedRun) settleDocumentSearchFill(ctx context.Context) error {
	started := time.Now()
	written, err := r.database.FillDocumentSearch(ctx, r.form)
	if err != nil {
		return fmt.Errorf("run the document_search fill: %w", err)
	}
	fmt.Fprintf(r.out, "  document_search fill rows %d in %s\n", written, time.Since(started).Round(time.Millisecond))
	return nil
}

func (r *seedRun) settleSearchTable(ctx context.Context) error {
	if !r.searchItems {
		return nil
	}
	total, err := r.countSearchItemsOwed(ctx)
	if err != nil {
		return err
	}
	started := time.Now()
	for done := 0; ; {
		taken, err := r.database.DrainSearchItemsQueue(ctx, r.form)
		if err != nil {
			return fmt.Errorf("drain the search items queue after %d of its %d rows: %w", done, total, err)
		}
		done += taken
		r.progress("search items queue rows", done, total, started)
		if taken < store.SearchItemsQueueBatch {
			fmt.Fprintf(r.out, "  search items queue rows %d in %s\n", done, time.Since(started).Round(time.Millisecond))
			break
		}
	}
	owed, err := r.countSearchItemsOwed(ctx)
	if err != nil {
		return err
	}
	if owed != 0 {
		return fmt.Errorf("the seed left %d items owed a search table row", owed)
	}
	return nil
}

func (r *seedRun) countSearchItemsOwed(ctx context.Context) (int, error) {
	var owed int
	if err := r.database.Pool.QueryRow(ctx, searchItemsOwed).Scan(&owed); err != nil {
		return 0, fmt.Errorf("count the items owed a search table row: %w", err)
	}
	return owed, nil
}

const taskProgressOwedSettled = `
	delete from task_progress_owed o
	where not exists (select 1 from issues i where i.key = o.issue_key and ` + docs.TaskProgressDrift + `)`

func (r *seedRun) settleTaskProgressOwed(ctx context.Context) error {
	started := time.Now()
	tag, err := r.database.Pool.Exec(ctx, taskProgressOwedSettled)
	if err != nil {
		return fmt.Errorf("settle the issues owed their task count: %w", err)
	}
	fmt.Fprintf(r.out, "  task progress owed rows settled %d in %s\n", tag.RowsAffected(), time.Since(started).Round(time.Millisecond))
	return nil
}

const owedWorkCounts = `
	select (select count(*) from document_block_versions where version is null),
	       (select count(*) from block_grammar_owed),
	       (select count(*) from comment_block_state where owed_at is not null)
	         + (select count(*) from message_block_state where owed_at is not null)
	         + (select count(*) from ask_block_state where owed_at is not null),
	       (select count(*) from refs where from_kind = 'artifact' and excerpt_version is null),
	       (select count(*) from document_search_backfill where not done)`

const staleExcerptCounts = `
	select (select count(*) from refs r
	         cross join lateral (select coalesce(max(v.number), 0) as number from artifact_versions v
	                              where v.artifact_id = r.from_id::uuid) latest
	         where r.from_kind = 'artifact'
	           and r.excerpt_version < latest.number
	           and coalesce((select f.version from reference_excerpt_freshness f
	                          where f.artifact_id = r.from_id::uuid), 0) < latest.number),
	       (select count(*) from artifacts a
	         where exists (select 1 from refs r where r.from_kind = 'artifact' and r.from_id = a.id::text)
	           and coalesce((select f.version from reference_excerpt_freshness f where f.artifact_id = a.id), 0)
	               < (select coalesce(max(v.number), 0) from artifact_versions v where v.artifact_id = a.id))`

const staleExcerptCountsBeforeFreshness = `
	select (select count(*) from refs r
	         where r.from_kind = 'artifact'
	           and r.excerpt_version < (select coalesce(max(v.number), 0) from artifact_versions v
	                                     where v.artifact_id = r.from_id::uuid)),
	       0`

const searchItemsOwed = `select count(*) from search_items_queue`

const taskProgressOwedIssues = `select count(distinct issue_key) from task_progress_owed`

func (r *seedRun) checkNoOwedWork(ctx context.Context) error {
	var blocks, grammar, items, excerpts, docSearchFill, stale, staleDocuments, tasks int
	if err := r.database.Pool.QueryRow(ctx, owedWorkCounts).Scan(&blocks, &grammar, &items, &excerpts, &docSearchFill); err != nil {
		return fmt.Errorf("count the owed work: %w", err)
	}
	staleCounts := staleExcerptCountsBeforeFreshness
	if r.excerptFreshness {
		staleCounts = staleExcerptCounts
	}
	if err := r.database.Pool.QueryRow(ctx, staleCounts).Scan(&stale, &staleDocuments); err != nil {
		return fmt.Errorf("count the stale excerpts: %w", err)
	}
	if r.taskProgressOwed {
		if err := r.database.Pool.QueryRow(ctx, taskProgressOwedIssues).Scan(&tasks); err != nil {
			return fmt.Errorf("count the issues owed their task count: %w", err)
		}
	}
	if blocks|grammar|items|excerpts|docSearchFill|stale|staleDocuments|tasks != 0 {
		return fmt.Errorf("the seed left owed work: %d documents owed a block index, %d bodies owed a grammar pass, %d items owed a block index, %d mentions owed an excerpt, %d document_search fills not finished, %d mentions holding an excerpt older than their document's latest version that would be owed again, %d documents holding a mention whose excerpt freshness is behind their latest version and %d issues owed their task count",
			blocks, grammar, items, excerpts, docSearchFill, stale, staleDocuments, tasks)
	}
	return nil
}

func (r *seedRun) checkNoOwedWindows(ctx context.Context) error {
	documents, err := refs.DocumentsOwedWindows(ctx, r.database.Pool, "", 1)
	if err != nil {
		return fmt.Errorf("list the documents owed their windows: %w", err)
	}
	if len(documents) > 0 {
		return fmt.Errorf("the seed left document %s owed its embedding windows", documents[0])
	}
	for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemMessage, refs.ItemAsk} {
		items, err := refs.ItemsOwedWindows(ctx, r.database.Pool, kind, "", 1)
		if err != nil {
			return fmt.Errorf("list the %ss owed their windows: %w", kind, err)
		}
		if len(items) > 0 {
			return fmt.Errorf("the seed left %s %s owed its embedding windows", kind, items[0])
		}
	}
	return nil
}

// vacuumJobs is how many relations the vacuum step works on at once, each in a backend of its own,
// as vacuumdb --jobs does: a database-wide vacuum runs every relation in one backend, one after the
// other, on one CPU.
const vacuumJobs = 4

// vacuumedRelations lists what a database-wide `vacuum (analyze)` processes (PostgreSQL's
// get_all_vacuum_rels and vacuum_is_permitted_for_relation): every table, materialized view and
// partitioned table the role may maintain, which is any relation it holds MAINTAIN on and, when the
// role owns the database, every relation that is not shared. A partition whose root the role may
// maintain is left to the root's vacuum, which takes every partition. No temporary table outlives
// the transaction that makes it here. The largest come first, a partitioned table by the size of
// its partition tree, so no job is left with a large one at the end. The second column is whether
// the role may use the relation's schema, without which a statement cannot name it.
const vacuumedRelations = `
	with maintained as (
		select c.oid, c.relispartition, format('%I.%I', n.nspname, c.relname) as name,
		       has_schema_privilege(n.oid, 'USAGE') as nameable
		  from pg_class c
		  join pg_namespace n on n.oid = c.relnamespace
		 where c.relkind in ('r', 'm', 'p') and c.relpersistence <> 't'
		   and ((not c.relisshared
		         and pg_has_role((select datdba from pg_database where datname = current_database()), 'USAGE'))
		        or has_table_privilege(c.oid, 'MAINTAIN')))
	select m.name, m.nameable
	  from maintained m
	 where not m.relispartition or pg_partition_root(m.oid)::oid not in (select oid from maintained)
	 order by coalesce((select sum(pg_total_relation_size(t.relid)) from pg_partition_tree(m.oid) t),
	                   pg_total_relation_size(m.oid)) desc, 1`

type vacuumedRelation struct {
	Name     string
	Nameable bool
}

// relationsToVacuum is what vacuumedRelations lists, or false where vacuuming them one at a time
// would not leave what a database-wide vacuum leaves: on a server before PostgreSQL 17, which has
// no MAINTAIN privilege to list them by, or where the role may maintain a relation in a schema it
// may not use, which the database-wide vacuum reaches by its OID and a statement cannot name.
func (r *seedRun) relationsToVacuum(ctx context.Context) ([]string, bool, error) {
	var version int
	if err := r.database.Pool.QueryRow(ctx, `select current_setting('server_version_num')::int`).Scan(&version); err != nil {
		return nil, false, fmt.Errorf("read the server's version: %w", err)
	}
	if version < 170000 {
		return nil, false, nil
	}
	rows, err := r.database.Pool.Query(ctx, vacuumedRelations)
	if err != nil {
		return nil, false, fmt.Errorf("list the relations to vacuum: %w", err)
	}
	listed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[vacuumedRelation])
	if err != nil {
		return nil, false, fmt.Errorf("list the relations to vacuum: %w", err)
	}
	relations := make([]string, len(listed))
	for index, relation := range listed {
		if !relation.Nameable {
			return nil, false, nil
		}
		relations[index] = relation.Name
	}
	return relations, true, nil
}

// vacuum runs `vacuum (analyze)` on every relation relationsToVacuum lists, vacuumJobs at a time,
// each job on a connection of its own (vacuumOn). Each one skips the database's frozen-xid update
// that a vacuum statement ends with, which runs once after all of them (only_database_stats). Where
// relationsToVacuum answers false, one database-wide `vacuum (analyze)` runs instead.
func (r *seedRun) vacuum(ctx context.Context) error {
	relations, eachRelation, err := r.relationsToVacuum(ctx)
	if err != nil {
		return err
	}
	if !eachRelation {
		return r.vacuumOn(ctx, func(connection *pgx.Conn) error {
			if _, err := connection.Exec(ctx, `vacuum (analyze)`); err != nil {
				return fmt.Errorf("vacuum the database: %w", err)
			}
			return nil
		})
	}
	queued := make(chan string, len(relations))
	for _, relation := range relations {
		queued <- relation
	}
	close(queued)
	vacuuming, vacuumCtx := errgroup.WithContext(ctx)
	for range min(vacuumJobs, len(relations)) {
		vacuuming.Go(func() error {
			return r.vacuumOn(vacuumCtx, func(connection *pgx.Conn) error {
				for relation := range queued {
					if _, err := connection.Exec(vacuumCtx, `vacuum (analyze, skip_database_stats) `+relation); err != nil {
						return fmt.Errorf("vacuum %s: %w", relation, err)
					}
				}
				return nil
			})
		})
	}
	if err := vacuuming.Wait(); err != nil {
		return err
	}
	return r.vacuumOn(ctx, func(connection *pgx.Conn) error {
		_, err := connection.Exec(ctx, `vacuum (only_database_stats)`)
		return err
	})
}

func (r *seedRun) vacuumOn(ctx context.Context, vacuum func(*pgx.Conn) error) error {
	connection, err := r.database.Pool.Dedicated(ctx, "dispatch-seed-vacuum")
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = connection.Close(closeCtx)
	}()
	if _, err := connection.Exec(ctx, `set statement_timeout = 0`); err != nil {
		return err
	}
	return vacuum(connection)
}
