package api

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// relatedTermLimit is the most lexemes the related-item check's keyword query ORs together
	// as More Like This does: it keeps a text's 25 most distinctive terms, and a check's text can
	// be a 10,000-word spec.
	relatedTermLimit = 25
	// relatedMatchBudget bounds the chosen terms' summed df, and with it how many rows their OR
	// query can match and so its time: measured on production on 27 October 2026, 2,033 matches
	// answered in 92 ms and 4,759 in 170 ms. A word that would pass it is skipped, not the end of
	// the pick: the rarer words scored below it still fit.
	relatedMatchBudget = 3000
	// relatedProbeLimit is the most lexemes absent from the statistics the picker counts live, by
	// their frequency in the text. Each costs a bounded exists per kind; counting every lexeme of a
	// long spec that way would be thousands of probes.
	relatedProbeLimit = 50
	// relatedCommonFloor is the df at or under which a lexeme is never too common to pick, so a
	// small project, where a tenth of its items is a handful, still has terms.
	relatedCommonFloor = 10
)

// SearchTermStatsInterval is how often RunSearchTermStatsRefresh brings every project's term
// statistics up to date: it applies the items 20261101182522's triggers queued since the last
// pass, and counts every item of a project again only where no pass of this build has counted
// it. These are the release before's statistics (search_term_stats, search_term_totals), which
// its related-item check, near-copy gate and broadening read during a roll and after a rollback;
// no reader of this build reads them, since each reads the search table's own
// (searchItemsTermStats).
const SearchTermStatsInterval = 10 * time.Minute

// searchTermStatsLease names the lease one refresh pass runs under, as the suggestion-outcome
// sweep's does: two processes rebuilding the same rows would be the same work twice.
const searchTermStatsLease = "search-term-stats"

// relatedQOpener is the related-item check's q in place of search's (searchQOpener): the chosen
// lexemes as a tsquery already built (relatedTerms.TSQuery), never re-stemmed through
// websearch_to_tsquery, no issue named by key, since no issue key is the whole text, and none of
// search's three filters, which this check never narrows by. It names search's own columns so the
// two bodies it shares with search read one q whichever opener wrote it.
// The check's two queries (relatedKeywordQuery, relatedMeaningQuery) open with it.
const relatedQOpener = `
with q as (select $1::tsquery as tsq, $4::text as term, '{}'::text[] as own_keys,
                  ''::text as status_filter, ''::text as author_filter, null::timestamptz as updated_since),
`

// searchTermItemsSQL selects the search vector of every searchable item of the project
// {project} stands for, one row per item, each kind scoped exactly as searchKeywordLegsSQL scopes
// it: an issue, each doc artifact's row in document_search (the vector of the version search
// reads), a comment or an ask by its issue's project or else its document's, a message by its
// issue's.
//
// The document arm reads document_search (migration 20261101182447) where it read each
// artifact's latest version through a lateral join over artifact_versions, for two reasons.
// Search's own document arm reads that table, so counting any other vector would give the check
// a df for words search cannot find; and the queue's document rows are written from
// document_search too (migration 20261101182522), so a step pass and a full build hold one
// definition of a document's words. The two readings differ only for a document whose latest
// version carries no markdown, which document_search does not hold and the lateral read as a
// null vector.
const searchTermItemsSQL = `
select i.search from issues i where i.project_key = {project}
union all
select d.search from document_search d
  join artifacts a on a.id = d.artifact_id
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

// searchTermItemsTSStat is searchTermItemsSQL as the format() string ts_stat's query is built
// from in SQL: %1$L quotes the project key as a literal, so the key never enters SQL text by Go
// concatenation.
var searchTermItemsTSStat = strings.ReplaceAll(searchTermItemsSQL, "{project}", "%1$L")

// searchTermTotalsClaim makes the project's totals row exist, so the select after it can lock it:
// that row lock serialises two refreshes of one project (the leased pass, the search table
// worker's queue step, and the release before's check and pass), each of which writes the same
// keys. Locking the projects row instead would hold every event append of the project, which
// takes that row, for the whole rebuild. The row it writes carries no snapshot, which is what has
// the pass that claimed it count the project in full.
const (
	searchTermTotalsClaim = `insert into search_term_totals (project_key, items, refreshed_at) values ($1, 0, now())
on conflict (project_key) do nothing`
	// searchTermTotalsMode locks the project's totals row and answers its item count and whether
	// a pass of this build wrote that row last, which is when the queue may be applied on top of
	// it. It did when the row carries a snapshot of its own and refreshed_at is still the
	// snapshot_at written beside it. A null snapshot is a project no pass of this build has
	// counted; a refreshed_at that is not that snapshot_at is somebody else's write, which during
	// a roll is the release before this one, whose rebuild updates items and refreshed_at alone
	// and leaves this build's snapshot in place. Either way the project is counted in full, so
	// the queue is never applied on top of counts another writer already holds.
	searchTermTotalsMode = `select items, snapshot is not null and refreshed_at is not distinct from snapshot_at
from search_term_totals where project_key = $1 for update`
	searchTermStatsClear = `delete from search_term_stats where project_key = $1`
)

// searchTermQueueProjectSQL is the project the item of a queue row q belongs to, read exactly as
// searchTermItemsSQL reads an item's: an issue's and a message's from its issue, a comment's and
// an ask's from its issue else its document, a document's from its artifact, which must be a doc
// as that statement's arm requires. Each owner is a scalar subquery on a primary key, so the
// rows the queue holds bound what a pass reads: a pass with an empty queue reads no item at all,
// which is R1.
//
// A row whose owner is gone names no project. No pass can tell whose counts held that item, so
// searchTermQueueSweep drops the row, and the counts it was to correct stay as they are: a
// project that holds a snapshot is counted by step passes alone (searchTermTotalsMode), and
// nothing in this build clears a snapshot, so no full build comes to repair them. Clearing the
// project's snapshot is what asks for one - `update search_term_totals set snapshot = null where
// project_key = $1`, after which the next pass counts every item of that project again. No
// production code path deletes an issue or an artifact, so no row reaches this sweep today.
const searchTermQueueProjectSQL = `coalesce(
           (select i.project_key from issues i where i.key = q.issue_key),
           (select a.project_key from artifacts a where a.id = q.artifact_id and (q.kind <> 'document' or a.kind = 'doc')))`

// searchTermQueueItemKeySQL names the item a queue row is about, which is what a pass groups its
// rows by: a comment, an ask and a message are their own id, an issue is its key, and a document
// is its artifact. The owner columns are no part of it - an ask gains its block's artifact
// between two of its own changes, and grouping by the owner would read those two rows as two
// items and count the ask twice.
const searchTermQueueItemKeySQL = `coalesce(item_id::text, issue_key, artifact_id::text)`

// searchTermQueuedItemSQL selects the vector the item of the queued row `it` holds now, and that
// the project holds it at all, each kind scoped exactly as that kind's arm of searchTermItemsSQL
// scopes it. It answers no row for an item that has been deleted, which is what has a pass
// subtract that item's words and count one item fewer.
//
// Parameters: $1 the project key.
const searchTermQueuedItemSQL = `
    select i.search, true as present from issues i
     where it.kind = 'issue' and i.key = it.issue_key and i.project_key = $1
    union all
    select d.search, true from document_search d
      join artifacts a on a.id = d.artifact_id
     where it.kind = 'document' and d.artifact_id = it.artifact_id and a.kind = 'doc' and a.project_key = $1
    union all
    select c.search, true from comments c
      left join issues i on i.key = c.issue_key
      left join artifacts a on a.id = c.artifact_id
     where it.kind = 'comment' and c.id = it.item_id and coalesce(i.project_key, a.project_key) = $1
    union all
    select k.search, true from asks k
      left join issues i on i.key = k.issue_key
      left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
     where it.kind = 'ask' and k.id = it.item_id and coalesce(i.project_key, a.project_key) = $1
    union all
    select m.search, true from messages m
      join issues i on i.key = m.issue_key
     where it.kind = 'message' and m.id = it.item_id and i.project_key = $1`

// searchTermStatsStep applies the project's queued changes to its stored counts and answers the
// project's item count with how many items it applied. It answers no row, and writes nothing at
// all, when the queue holds nothing of the project that its snapshot sees.
//
// It takes one snapshot and one time and writes both beside the counts: refreshed_at and
// snapshot_at are the statement's statement_timestamp(), and snapshot is the
// pg_current_snapshot() it takes here. It applies and drops exactly the queue rows that snapshot
// sees, so a row whose transaction commits after it stays for the next pass and no row is applied
// twice. It drains every visible row of the project rather than a batch of them: moving
// refreshed_at after a partial drain would leave the counts behind for every item queued at or
// before that moment, which the release before's relatedTermsSQL reads as the moment the counts
// were taken.
//
// Of two queued rows for one item it reads the older one's vector, by id, which is the vector the
// stored counts hold: a writer takes the item's row lock, so one item's rows are written, and
// become visible, in that order. For each item it subtracts the lexemes that vector holds, adds
// the lexemes the item holds now, and moves items by the items the project now holds less those
// it held before - both for an edit, the second alone for a delete, the first alone for an insert.
//
// The queue is read once for each project, which is a scan of a table holding only what has
// changed since the last pass: every pass of the loop drains what it can see, so the rows left
// behind are the writes of the moment the pass ran.
//
// Parameters: $1 the project key.
const searchTermStatsStep = `
with snapshot as materialized (
  select pg_current_snapshot() as taken, statement_timestamp() as at
),
queued as (
  select q.id, q.kind, q.issue_key, q.artifact_id, q.item_id, q.old_search
    from search_term_queue q, snapshot sn
   where pg_visible_in_snapshot(q.xid, sn.taken) and ` + searchTermQueueProjectSQL + ` = $1
),
drained as (
  delete from search_term_queue d where d.id in (select id from queued)
),
changed as (
  select distinct on (kind, ` + searchTermQueueItemKeySQL + `)
         kind, issue_key, artifact_id, item_id, old_search
    from queued
   order by kind, ` + searchTermQueueItemKeySQL + `, id
),
held as (
  select it.old_search, v.search as now_search, v.present
    from changed it
    left join lateral (` + searchTermQueuedItemSQL + `
    ) v on true
),
held_before as (
  select u.lexeme, count(*) as n from held h cross join lateral unnest(h.old_search) u group by u.lexeme
),
held_now as (
  select u.lexeme, count(*) as n from held h cross join lateral unnest(h.now_search) u group by u.lexeme
),
counted as (
  select coalesce(b.lexeme, n.lexeme) as lexeme,
         coalesce(s.ndoc, 0) + coalesce(n.n, 0) - coalesce(b.n, 0) as ndoc
    from held_before b
    full join held_now n on n.lexeme = b.lexeme
    left join search_term_stats s on s.project_key = $1 and s.lexeme = coalesce(b.lexeme, n.lexeme)
   where coalesce(n.n, 0) <> coalesce(b.n, 0)
),
dropped as (
  delete from search_term_stats s
   where s.project_key = $1 and s.lexeme in (select lexeme from counted where ndoc <= 0)
),
written as (
  insert into search_term_stats (project_key, lexeme, ndoc)
  select $1, lexeme, ndoc from counted where ndoc > 0
  on conflict (project_key, lexeme) do update set ndoc = excluded.ndoc
)
update search_term_totals t
   set items = t.items + (select count(*) filter (where h.present)
                               - count(*) filter (where h.old_search is not null) from held h),
       refreshed_at = sn.at,
       snapshot = sn.taken,
       snapshot_at = sn.at
  from snapshot sn
 where t.project_key = $1 and exists (select 1 from queued)
returning t.items, (select count(*) from changed)`

// searchTermStatsRebuild writes the project's lexemes with the number of items holding each
// (ts_stat's ndoc) and its item count, in one statement so both read the same moment, and drops
// the queue rows that statement's snapshot sees, which are the changes it has counted by reading
// the items themselves. refreshed_at is that statement's start, which is what the release
// before's picker compares item creation times with (its relatedTermsSQL), and it writes the
// snapshot and the snapshot_at beside it that have the next pass read this row as one of its own.
//
// Parameters: $1 the project key, $2 searchTermItemsTSStat.
var searchTermStatsRebuild = `
with snapshot as materialized (
  select pg_current_snapshot() as taken, statement_timestamp() as at
),
stats as (
  insert into search_term_stats (project_key, lexeme, ndoc)
  select $1, word, ndoc from ts_stat(format($2::text, $1::text))
),
drained as (
  delete from search_term_queue q using snapshot sn
   where pg_visible_in_snapshot(q.xid, sn.taken) and ` + searchTermQueueProjectSQL + ` = $1
)
update search_term_totals t
   set items = (select count(*) from (` + strings.ReplaceAll(searchTermItemsSQL, "{project}", "$1::text") + `
       ) items),
       refreshed_at = sn.at,
       snapshot = sn.taken,
       snapshot_at = sn.at
  from snapshot sn
 where t.project_key = $1
returning t.items`

// searchTermQueueSweep drops the queued changes no pass can apply: a row whose owner names no
// project, which is an item whose issue or artifact has been deleted, and a document row for an
// artifact that is no doc, which no project's counts ever held - migration 20261101182454 puts
// no kind filter on document_search, deliberately, because every reader of it joins artifacts.
// A row is read only once its writer's transaction has committed, and that writer could not
// have written an item whose owner it could not see, so a row naming no project here names none
// later either.
const searchTermQueueSweep = `delete from search_term_queue q where ` + searchTermQueueProjectSQL + ` is null`

// searchTermRefresh is what one project's refresh did: the project's item count (the release
// before's picker's N), the mode it ran in, and how many items it applied - the queued items for
// a step, every item of the project for a full build, which counts them all again.
type searchTermRefresh struct {
	Items   int
	Mode    string
	Changes int
}

const (
	searchTermModeStep = "step"
	searchTermModeFull = "full"
)

// refreshSearchTermStats brings the project's search_term_stats rows and its search_term_totals
// row up to date in one transaction, and answers what that took. It applies the queued changes
// where a pass of this build wrote the totals row last, and counts every item of the project
// again where one did not: a project with no totals row (one created since the last pass), one no
// pass of this build has counted, and one whose refreshed_at another writer moved.
func refreshSearchTermStats(ctx context.Context, pool *store.Pool, project string) (searchTermRefresh, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return searchTermRefresh{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, searchTermTotalsClaim, project); err != nil {
		return searchTermRefresh{}, err
	}
	var items int
	var step bool
	if err := tx.QueryRow(ctx, searchTermTotalsMode, project).Scan(&items, &step); err != nil {
		return searchTermRefresh{}, err
	}
	if step {
		var changes int
		err := tx.QueryRow(ctx, searchTermStatsStep, project).Scan(&items, &changes)
		// No row means the pass had nothing of the project to apply and so wrote nothing: the
		// totals row keeps the counts, the moment and the snapshot of the pass that last changed it.
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return searchTermRefresh{}, err
		}
		return searchTermRefresh{Items: items, Mode: searchTermModeStep, Changes: changes}, tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, searchTermStatsClear, project); err != nil {
		return searchTermRefresh{}, err
	}
	if err := tx.QueryRow(ctx, searchTermStatsRebuild, project, searchTermItemsTSStat).Scan(&items); err != nil {
		return searchTermRefresh{}, err
	}
	return searchTermRefresh{Items: items, Mode: searchTermModeFull, Changes: items}, tx.Commit(ctx)
}

// RefreshEverySearchTermStats is one pass of RunSearchTermStatsRefresh: every project, each in its
// own transaction, so one project's failure leaves the others' rows fresh, and then one sweep of
// the queued changes no project can apply. It is exported for cmd/dispatch-seed, which runs it
// at the end of a seed of a database at this head so that `search_term_totals` holds a row for
// every project and no measured refresh is a first-use full build.
//
// Every project it changes is logged on a line of its own, with the mode it ran in and how many
// items it applied, which is what says on a running server that the pass read a queue rather than
// every item of every project.
func RefreshEverySearchTermStats(ctx context.Context, pool *store.Pool) {
	started := time.Now()
	projects, err := searchTermStatsProjects(ctx, pool)
	if err != nil {
		slog.Warn("dispatch: list the projects whose search term statistics to refresh", "error", err)
		return
	}
	refreshed, items, changes := 0, 0, 0
	for _, project := range projects {
		result, err := refreshSearchTermStats(ctx, pool, project)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("dispatch: refresh a project's search term statistics", "project", project, "error", err)
			continue
		}
		refreshed++
		items += result.Items
		changes += result.Changes
		if result.Mode == searchTermModeFull || result.Changes > 0 {
			slog.Info("dispatch: search term statistics refreshed for a project",
				"project", project, "mode", result.Mode, "changes", result.Changes)
		}
	}
	swept := sweepSearchTermQueue(ctx, pool)
	slog.Info("dispatch: search term statistics refreshed",
		"projects", refreshed, "failed", len(projects)-refreshed, "items", items, "changes", changes,
		"swept", swept, "duration", time.Since(started).Round(time.Millisecond))
}

// searchTermStatsProjects is every project a whole pass builds, in key order: the pass of this
// release and the pass cmd/dispatch-seed runs on the schema of the release before its snapshot
// columns read the same list in the same order.
func searchTermStatsProjects(ctx context.Context, pool *store.Pool) ([]string, error) {
	rows, err := pool.Query(ctx, `select key from projects order by key`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// sweepSearchTermQueue drops the queued changes no project's pass can apply and answers how many
// it dropped; searchTermQueueSweep says which rows those are. A failure is logged and no more:
// the rows it leaves cost the queue its space, never a wrong count.
func sweepSearchTermQueue(ctx context.Context, pool *store.Pool) int64 {
	tag, err := pool.Exec(ctx, searchTermQueueSweep)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: drop the queued search term changes that name no project", "error", err)
		}
		return 0
	}
	return tag.RowsAffected()
}

// RunSearchTermStatsRefresh keeps every project's term statistics, the release before's
// related-item check's df and N, up to date at boot and then every interval, until ctx is done.
// Each pass runs under searchTermStatsLease for one interval, so one process refreshes per
// interval however many serve the database; leases is required, as it is of every leased loop.
// The ticks are duty.RunLeased's, a ticker's: the first at the moment the call starts, then one
// each interval.
func RunSearchTermStatsRefresh(ctx context.Context, pool *store.Pool, interval time.Duration, leases duty.Leases) {
	duty.RunLeased(ctx, leases, searchTermStatsLease, interval, duty.TickAtStart, func(ctx context.Context) {
		RefreshEverySearchTermStats(ctx, pool)
	})
}

// relatedExclusion names the check's source owner, whose items are left out of df and out of the
// probes: an issue (a new issue, an ask's issue, exclude_issue) or an unlinked project document
// (an ask on it). Both empty excludes nothing.
type relatedExclusion struct {
	issueKey   string
	artifactID string
}

// relatedTerm is one lexeme the picker chose.
type relatedTerm struct {
	Lexeme string
	// Surface is the lexeme as the title spells it (the first whitespace-separated word of the
	// title whose own vector holds the lexeme, a word that is only that lexeme first, its outer
	// punctuation trimmed), or empty where no single word of the title yields it.
	Surface string
	DF      int
	// IDF is the lexeme's idf as the picker weighed it, and its weight in the check's keyword
	// rank (relatedCoordinationRank); Score is the text's tf of it times IDF.
	IDF   float64
	Score float64
}

// relatedTerms is what pickRelatedTerms chose for a text.
type relatedTerms struct {
	Terms []relatedTerm
	// TSQuery is Terms as one tsquery text, each lexeme quoted by quote_literal and joined with
	// " | ", to be cast with ::tsquery (relatedQOpener); empty when Terms is.
	TSQuery string
	// StatsPresent is whether the project had a totals row of the search table's term statistics.
	// Without one every lexeme was probed (probe mode); no build of them is started, since the
	// search table's worker builds them in its next pass.
	StatsPresent bool
	// Items is the project's item count as its statistics hold it (N); zero in probe mode.
	Items int
	// NoLexemes is a text that holds no lexeme at all: blank, or stopwords alone.
	NoLexemes bool
	// TextLexemes is how many distinct lexemes the text itself holds, numbers and hashes aside,
	// before the cap and before a word is dropped as unpriced or as common. The near-copy gate
	// reads it to tell a short text from a long one whose pick came out short: a text holding no
	// more words than duplicateMinTerms is judged on whether its words are the same ones, not on
	// a share of them (duplicateEqualLexemesQuery).
	TextLexemes int
}

// searchItemsTermStats is the read of the search table's term statistics that every statement
// weighing a text's words by them shares (nearCopyTermsSQL, which the near-copy gate and the
// related-item check's weights read, and relatedTermsSQL, which the check picks its words by), so
// the statistics are corrected for what a reader may not read in one form. It is CTEs over
// text_lexemes (lexeme), the text's lexemes, which the statement defines before them, for the
// project $1 names, read by the reader whose projects the statement binds at sees
// (access.VisibilityArgument).
//
// The statistics (search_items_terms and search_items_term_totals, 20261202123349) count each
// item of the project whose node was not reserved for its author when the search table's worker
// took it (store's countSearchItemsQuery). An item reserved since by a change of visibility alone
// stays counted until the worker takes its `keyword` mark, so the read subtracts, from each
// lexeme's ndoc and from the item count, the counted items of the project (search_items_counted)
// whose node is reserved for its author now (graph_nodes, read through graph_nodes_author_only,
// 20261202123350): no item some reader may not read moves a df or N, from the moment its
// visibility changes. subtracted names a CTE of further counted items, (kind, id, lexemes) as
// search_items_counted holds them, that each df leaves out, or is empty for none; an item both
// name is subtracted once.
//
// It sums only over a project of its scope that the reader may read: each of its reads of the
// three tables keeps a row of a project the reader's projects pass (access.ProjectClause over the
// row's own project_key), so the statistics of a project the reader may not read are none at all,
// as those of a project no build has made are: no totals row, and every df null.
//
// It writes four CTEs:
//
//   - hidden, the counted items of the project whose node is reserved for its author now;
//   - subtracted_counts, for each lexeme of the text, how many of those and of subtracted hold it;
//   - totals, the project's item count less the hidden items, as items, and no row where the
//     project has no totals row the reader may read: statistics no build has made yet, which the
//     worker builds in its next pass (store's RebuildUnbuiltSearchItemsTerms), or those of a
//     project the reader may not read;
//   - term_stats, one row for each lexeme of the text: df, the lexeme's ndoc less the items
//     subtracted_counts holds of it, never below 0, and null where the statistics hold no such
//     lexeme or no totals row; and items, totals' item count, null where it has no row.
func searchItemsTermStats(subtracted, sees string) string {
	counted := `select h.kind, h.id, h.lexemes from hidden h`
	if subtracted != "" {
		counted += ` union select x.kind, x.id, x.lexemes from ` + subtracted + ` x`
	}
	return `hidden as (
  select c.kind, c.id, c.lexemes
    from public.graph_nodes g
    left join public.artifacts a on g.kind = 'artifact' and a.ref_key = g.id
    join public.search_items_counted c
      on c.kind = case when g.kind = 'artifact' then 'document' else g.kind end
     and c.id = case when g.kind = 'artifact' then a.id::text else g.id end
   where g.visibility = 'author' and c.project_key = $1 and ` + access.ProjectClause("c.project_key", sees) + `
),
subtracted_counts as (
  select u.lexeme, count(*) as n
    from (` + counted + `) x cross join lateral unnest(x.lexemes) u(lexeme)
   where u.lexeme in (select lexeme from text_lexemes)
   group by u.lexeme
),
totals as (
  select greatest(t.items - (select count(*) from hidden), 0) as items
    from public.search_items_term_totals t
   where t.project_key = $1 and ` + access.ProjectClause("t.project_key", sees) + `
),
term_stats as (
  select l.lexeme,
         case when t.items is not null and s.ndoc is not null then greatest(s.ndoc - coalesce(x.n, 0), 0) end as df,
         t.items
    from text_lexemes l
    left join totals t on true
    left join public.search_items_terms s on s.project_key = $1 and s.lexeme = l.lexeme and ` + access.ProjectClause("s.project_key", sees) + `
    left join subtracted_counts x on x.lexeme = l.lexeme
)`
}

// relatedTermsSQL reads, for every lexeme of the text, its frequency there (tf), its df from the
// project's term statistics, and its surface word in the title, in one statement.
//
// The text is tokenized as a document version's vector is built (20261121060636): the ask blocks
// removed and then search_text, both through search_document_text, and then search_vector, so its
// lexemes are the ones stored vectors hold. Each lexeme's tf is its position count.
//
// df and the item count are the search table's term statistics less what a reader may not read
// (searchItemsTermStats), and df leaves out the excluded owner's items too (own_items): the
// issue $3, its documents and the document $4, and the comments, asks and messages on either,
// each with the lexemes the statistics counted of it (search_items_counted), so what is
// subtracted is exactly what was counted. df is null for a lexeme the statistics do not hold, and
// for every lexeme when the project has no totals row; the caller probes those. A df brought to
// zero is probed too (pickRelatedTerms): the statistics count no item the worker has not taken,
// and the search table can hold such an item's row, written by the release before's queue drain.
//
// A surface costs a to_tsvector per distinct word, so only the title's words are read for one:
// they are what a reader recognises (Suggestions.SearchQuery), and the title is a few words where
// a spec can be thousands.
//
// Parameters: $1 project, $2 text, $3 excluded issue key (empty for none), $4 excluded document
// artifact id (null for none), $5 the title, $6 the reader's projects (access.VisibilityArgument),
// which the statistics and the subtraction of the excluded owner's items bind
// (searchItemsTermStats).
var relatedTermsSQL = `
with body as (
  select search_document_text($2::text) as text
),
text_lexemes as (
  select u.lexeme, coalesce(array_length(u.positions, 1), 1) as tf
    from body cross join lateral unnest(search_vector('', body.text)) u
),
own_items as (
  select c.kind, c.id, c.lexemes
    from public.search_items_counted c
   where c.kind = 'issue' and c.id = $3 and c.project_key = $1 and ` + access.ProjectClause("c.project_key", "$6") + `
  union all
  select c.kind, c.id, c.lexemes
    from public.artifacts a
    join public.search_items_counted c on c.kind = 'document' and c.id = a.id::text
   where a.kind = 'doc' and (a.issue_key = $3 or a.id = $4::uuid) and c.project_key = $1 and ` + access.ProjectClause("c.project_key", "$6") + `
  union all
  select c.kind, c.id, c.lexemes
    from public.comments m
    join public.search_items_counted c on c.kind = 'comment' and c.id = m.id::text
   where (m.issue_key = $3 or m.artifact_id = $4::uuid) and c.project_key = $1 and ` + access.ProjectClause("c.project_key", "$6") + `
  union all
  select c.kind, c.id, c.lexemes
    from public.asks k
    join public.search_items_counted c on c.kind = 'ask' and c.id = k.id::text
   where (k.issue_key = $3 or coalesce(k.artifact_id, k.block_artifact_id) = $4::uuid) and c.project_key = $1 and ` + access.ProjectClause("c.project_key", "$6") + `
  union all
  select c.kind, c.id, c.lexemes
    from public.messages m
    join public.search_items_counted c on c.kind = 'message' and c.id = m.id::text
   where m.issue_key = $3 and c.project_key = $1 and ` + access.ProjectClause("c.project_key", "$6") + `
),
` + searchItemsTermStats("own_items", "$6") + `,
words as (
  select w.word, min(w.n) as n
    from regexp_split_to_table(search_text($5::text), '\s+') with ordinality w(word, n)
   where w.word <> ''
   group by w.word
),
surfaces as (
  select distinct on (u.lexeme) u.lexeme, regexp_replace(w.word, '^[^[:alnum:]]+|[^[:alnum:]]+$', '', 'g') as word
    from words w
    cross join lateral (select to_tsvector('english', w.word) as vector) wv
    cross join lateral unnest(wv.vector) u
   order by u.lexeme, length(wv.vector) > 1, w.n
)
select l.lexeme, l.tf, quote_literal(l.lexeme), s.df, coalesce(sf.word, ''), s.items
  from text_lexemes l
  join term_stats s on s.lexeme = l.lexeme
  left join surfaces sf on sf.lexeme = l.lexeme`

// relatedProbeSQL answers which of the given lexemes some item of the project holds that the term
// statistics would count, leaving out the excluded owner's items: a row of the search table
// (search_items, 20261201082431) of the project whose vector holds the lexeme and whose node is
// not reserved for its author now (graph_nodes, read through graph_nodes_author_only), the items
// the statistics count (searchItemsTermStats), in a project the reader may read (searchItemAccess
// over the row's own project_key, bound at $5), as the statistics sum over no other. It is the
// picker's read of a lexeme the statistics do not hold, or whose df they bring to zero: a row the
// release before's queue drain wrote, which moves no statistics, or the rows of a project the
// worker has built no statistics for yet. An item the worker has not taken is in neither, and the
// check reads it nowhere.
//
// The lexeme test is a subquery of its own, which `offset 0` keeps the planner from folding into
// the exists around it. Folded in, it is costed as the search for a single row, for which a scan
// of the whole table starts cheapest, and that scan then detoasts one vector after another until
// it meets a match - a cost paid again for every lexeme, which is what made a probe of twenty rare
// words cost seconds. Planned on its own it is costed for every row it matches, and there the GIN
// index (search_items_search, 20261202203343) is cheapest, so each lexeme is answered from the
// index.
//
// A row's issue_key is the issue itself for an issue and the issue the item is on for every other
// kind, so `is distinct from $3` leaves out the excluded issue and everything on it. The excluded
// document's own items are a comment and an ask on it, which the row does not name, so they are
// read live by the row's id; that test applies only when $4 names a document.
//
// Parameters: $1 project, $2 lexemes, $3 excluded issue key (empty for none), $4 excluded document
// artifact id (null for none), $5 the reader's projects (access.VisibilityArgument).
var relatedProbeSQL = `
with probe as (
  select l.lexeme, quote_literal(l.lexeme)::tsquery as tq from unnest($2::text[]) l(lexeme)
)
select p.lexeme from probe p
 where exists (
   select 1
     from (select s.kind, s.id, s.issue_key, s.node_kind, s.node_id
             from public.search_items s
            where s.search @@ p.tq and s.project_key = $1
              and ` + searchItemAccess("s.kind", "s.id", "null::text", "s.project_key", "$5") + `
           offset 0) s
    where s.issue_key is distinct from $3
      and not exists (select 1 from public.graph_nodes g
                       where g.kind = s.node_kind and g.id = s.node_id and g.visibility = 'author')
      and ($4::uuid is null or not (
            (s.kind = 'document' and s.id = $4::uuid::text)
         or (s.kind = 'comment' and exists (
               select 1 from public.comments c
                where c.id = case when s.kind = 'comment' then s.id::uuid end and c.artifact_id = $4::uuid))
         or (s.kind = 'ask' and exists (
               select 1 from public.asks k
                where k.id = case when s.kind = 'ask' then s.id::uuid end
                  and coalesce(k.artifact_id, k.block_artifact_id) = $4::uuid)))))`

var (
	// relatedDigitsLexeme is a lexeme of digits and separators alone: a number, a version, a date
	// or a part of one.
	relatedDigitsLexeme = regexp.MustCompile(`^[0-9[:punct:]]+$`)
	// relatedHexLexeme is a hash, a uuid or a part of one: hex digits and separators with a run
	// of 12 or more hex digits.
	relatedHexLexeme = regexp.MustCompile(`^[0-9a-f[:punct:]]*[0-9a-f]{12,}[0-9a-f[:punct:]]*$`)
)

// relatedNoise reports a lexeme the picker never chooses: a number or a hash matches nothing a
// person would call related. A lexeme holding a backslash is left out too: quote_literal writes
// it as E'...', a form tsquery input does not read.
func relatedNoise(lexeme string) bool {
	return relatedDigitsLexeme.MatchString(lexeme) || relatedHexLexeme.MatchString(lexeme) ||
		strings.ContainsRune(lexeme, '\\')
}

// relatedCandidate is a lexeme of the text while the picker weighs it.
type relatedCandidate struct {
	relatedTerm
	tf     int
	quoted string
	known  bool
}

// probeUnknownTerms and priceUnknownTerms are pickRelatedTerms's two ways with a lexeme the
// project's statistics do not hold. The related-item check probes: an exists over the search
// table per lexeme (relatedProbeSQL), up to relatedProbeLimit of them, which costs a text of many
// unseen words hundreds of milliseconds. The near-copy gate, which a create waits on before it
// is written, prices instead: such a lexeme is taken at the rarest document frequency the
// statistics did price, the highest idf they carry, because a word they have not seen is almost
// always rare or in a write the search table's worker has not taken yet. Document frequency 1
// would rank it above every priced word and reorder the pick, and zero weight would be wrong the
// other way: a copy filed seconds after its original would lose exactly the words that make it a
// copy.
const (
	probeUnknownTerms = true
	priceUnknownTerms = false
)

// pickRelatedTerms chooses the related-item check's keywords from text (as More Like
// This does): each lexeme scored tf × idf, idf = ln(1 + (N − df + 0.5)/(df + 0.5)) (Lucene's BM25
// idf), where df is how many of the project's items hold it and N how many items the project
// has. It keeps at most relatedTermLimit lexemes by score, ties by lower df then lexeme, and drops
// a lexeme no other item holds (df 0), one in more than a tenth of the project (past
// relatedCommonFloor), and numbers and hashes (relatedNoise); a lexeme whose df would take the
// summed df past relatedMatchBudget is skipped, and the next by score is weighed in its place. The
// excluded owner's items count toward no df.
//
// df comes from the search table's term statistics of the project less the items a reader may
// not read (searchItemsTermStats): the related-item check's through relatedTermsSQL, which also
// leaves out the excluded owner's items and reads each term's surface, and the near-copy gate's,
// the one price caller, through nearCopyTermsSQL, which excludes no owner and reads no surface. A
// lexeme they do not hold, or whose df the subtracted items bring to zero, is probed in the search
// table (relatedProbeSQL), the relatedProbeLimit most frequent in the text, and a hit counts as
// df 1, or is priced instead where the caller asks for that (priceUnknownTerms).
//
// A project with no totals row has statistics no build has made yet, and the related-item check
// falls back as its keyword weights do (weighRelatedTerms): it starts no build, since the search
// table's worker builds them in its next pass (store's RebuildUnbuiltSearchItemsTerms), and is
// picked with N taken as 0. A probe caller probes the relatedProbeLimit most frequent lexemes, as
// above, while a price caller probes nothing, so no lexeme is priced and each is taken at df 1,
// the fallback rarest when nothing is priced. Each chosen term's surface is read from title alone
// (relatedTermsSQL).
//
// viewer is the reader whose projects every statement of the pick binds (access.VisibilityArgument):
// the related-item check's caller, or the near-copy gate's creator. The statistics of a project
// it may not read are none (searchItemsTermStats), and the probe finds no row of one.
func (s *server) pickRelatedTerms(
	ctx context.Context, q queryer, project, text, title string, exclude relatedExclusion, viewer model.Viewer, probe bool,
) (relatedTerms, error) {
	var artifactID *string
	if exclude.artifactID != "" {
		artifactID = &exclude.artifactID
	}
	sees := access.VisibilityArgument(viewer)
	var rows pgx.Rows
	var err error
	if probe {
		rows, err = q.Query(ctx, relatedTermsSQL, project, text, exclude.issueKey, artifactID, title, sees)
	} else {
		rows, err = q.Query(ctx, nearCopyTermsSQL, project, text, sees)
	}
	if err != nil {
		return relatedTerms{}, err
	}
	var candidates []relatedCandidate
	var items *int
	for rows.Next() {
		var candidate relatedCandidate
		var df *int
		if err := rows.Scan(&candidate.Lexeme, &candidate.tf, &candidate.quoted, &df, &candidate.Surface, &items); err != nil {
			rows.Close()
			return relatedTerms{}, err
		}
		if df != nil && *df > 0 {
			candidate.DF, candidate.known = *df, true
		}
		candidates = append(candidates, candidate)
	}
	if err := rows.Err(); err != nil {
		return relatedTerms{}, err
	}
	if len(candidates) == 0 {
		return relatedTerms{NoLexemes: true}, nil
	}
	picked := relatedTerms{StatsPresent: items != nil}
	if items != nil {
		picked.Items = *items
	}

	candidates = slices.DeleteFunc(candidates, func(candidate relatedCandidate) bool {
		return relatedNoise(candidate.Lexeme)
	})
	picked.TextLexemes = len(candidates)
	if probe {
		if err := probeRelatedCandidates(ctx, q, project, exclude.issueKey, artifactID, sees, candidates); err != nil {
			return relatedTerms{}, err
		}
	} else {
		// The rarest document frequency the statistics did price, which is the highest idf they
		// hold: an unpriced lexeme is taken at that, never below it, so a word the statistics
		// have not seen weighs as much as the rarest word they have and no more. Giving it df 1
		// outright would rank it above every priced word and reorder the pick; weight zero would
		// lose a copy filed seconds after its original exactly the words that make it a copy.
		rarest := 0
		for _, candidate := range candidates {
			if candidate.known && candidate.DF > 0 && (rarest == 0 || candidate.DF < rarest) {
				rarest = candidate.DF
			}
		}
		if rarest == 0 {
			rarest = 1
		}
		for index := range candidates {
			if !candidates[index].known {
				candidates[index].DF, candidates[index].known = rarest, true
			}
		}
	}

	commonAbove := max(float64(relatedCommonFloor), float64(picked.Items)/10)
	candidates = slices.DeleteFunc(candidates, func(candidate relatedCandidate) bool {
		return !candidate.known || candidate.DF == 0 || float64(candidate.DF) > commonAbove
	})
	for index := range candidates {
		candidate := &candidates[index]
		// N is floored at df: in probe mode N is 0, and an idf below zero would rank the words the
		// text repeats lowest.
		n := float64(max(picked.Items, candidate.DF))
		df := float64(candidate.DF)
		candidate.IDF = math.Log(1 + (n-df+0.5)/(df+0.5))
		candidate.Score = float64(candidate.tf) * candidate.IDF
	}
	slices.SortFunc(candidates, func(a, b relatedCandidate) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(a.DF, b.DF), strings.Compare(a.Lexeme, b.Lexeme))
	})

	quoted := make([]string, 0, relatedTermLimit)
	matches := 0
	for _, candidate := range candidates {
		if len(picked.Terms) == relatedTermLimit {
			break
		}
		if matches+candidate.DF > relatedMatchBudget {
			continue
		}
		matches += candidate.DF
		picked.Terms = append(picked.Terms, candidate.relatedTerm)
		quoted = append(quoted, candidate.quoted)
	}
	picked.TSQuery = strings.Join(quoted, " | ")
	return picked, nil
}

// probeRelatedCandidates counts live, as df 1 or 0, the relatedProbeLimit most frequent of the
// candidates the statistics do not hold, marking each probed one known; the rest stay unknown and
// are not picked. sees is the reader's projects (access.VisibilityArgument), which the probe binds.
func probeRelatedCandidates(
	ctx context.Context, q queryer, project, excludeIssue string, excludeArtifact *string, sees []byte, candidates []relatedCandidate,
) error {
	var unknown []*relatedCandidate
	for index := range candidates {
		if !candidates[index].known {
			unknown = append(unknown, &candidates[index])
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	slices.SortFunc(unknown, func(a, b *relatedCandidate) int {
		return cmp.Or(cmp.Compare(b.tf, a.tf), strings.Compare(a.Lexeme, b.Lexeme))
	})
	unknown = unknown[:min(len(unknown), relatedProbeLimit)]
	lexemes := make([]string, len(unknown))
	byLexeme := make(map[string]*relatedCandidate, len(unknown))
	for index, candidate := range unknown {
		lexemes[index] = candidate.Lexeme
		byLexeme[candidate.Lexeme] = candidate
		candidate.known = true
	}
	rows, err := q.Query(ctx, relatedProbeSQL, project, lexemes, excludeIssue, excludeArtifact, sees)
	if err != nil {
		return err
	}
	hits, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, lexeme := range hits {
		byLexeme[lexeme].DF = 1
	}
	return nil
}
