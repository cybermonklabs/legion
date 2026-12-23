package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
	// relatedCommonFloor is the df at or under which a lexeme is never too common to pick, so a
	// small project, where a tenth of its items is a handful, still has terms.
	relatedCommonFloor = 10
)

// SearchTermStatsInterval is how often RunSearchTermStatsRefresh brings every project's term
// statistics up to date: it applies the items 20261101182522's triggers queued since the last
// pass, and counts every item of a project again only where no pass of this build has counted
// it. The release before's related-item check reads them; this build's reads the word counts the
// database keeps on search_items (pickRelatedTerms).
const SearchTermStatsInterval = 10 * time.Minute

// searchTermStatsLease names the lease one refresh pass runs under, as the suggestion-outcome
// sweep's does: two processes rebuilding the same rows would be the same work twice.
const searchTermStatsLease = "search-term-stats"

// relatedQOpener is the related-item check's q in place of search's (searchQOpener): the chosen
// lexemes as a tsquery already built (relatedTerms.TSQuery), never re-stemmed through
// websearch_to_tsquery, no issue named by key, since no issue key is the whole text, none of
// search's three filters, which this check never narrows by. The caller's viewer is at $seen+1,
// following the acting credential at $seen; every arm holds its rows' projects to that viewer
// (searchReadable). It names search's own columns so the two bodies it shares with search read
// one q whichever opener wrote it.
// The check's two queries (relatedKeywordQuery, relatedMeaningBoundStatement) open with it. It names the
// project at $2 with its type: their keyword arms read rows the check's match already held to that
// project (relatedKeywordMatchesQuery) and name $2 nowhere, and Postgres refuses a statement one of
// whose parameters no part names (SQLSTATE 42P18).
func relatedQOpener(seen int) string {
	return fmt.Sprintf(`
with q as (select $1::tsquery as tsq, $2::text as check_project, $4::text as term, '{}'::text[] as own_keys,
                  ''::text as status_filter, ''::text as author_filter, null::timestamptz as updated_since,
                  $%d::jsonb as viewer),
`, seen+1)
}

// searchTermItemsSQL selects the search vector of every searchable item of the project
// {project} stands for, one row per item, each kind scoped exactly as the keyword legs over each
// kind's own search column scope it (searchColumnKeywordLegs, the tests' oracle of those legs): an
// issue, each doc artifact's row in document_search (the vector of the version search reads), a
// comment or an ask by its issue's project or else its document's, a message by its issue's.
//
// The document arm reads document_search (migration 20261101182447), one row per document holding
// its latest version's vector, for two reasons. The release before's related-item check, which
// reads these counts, searches documents through that table (searchColumnDocumentKeywordLeg), so
// counting any other vector would give it a df for words its search cannot find; and the queue's
// document rows are written from document_search too (migration 20261101182522), so a step pass
// and a full build hold one definition of a document's words. A document whose latest version
// carries no markdown has no row there, and is not counted.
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
// that row lock serialises two refreshes of one project (a check's and the leased pass), each of
// which writes the same keys. Locking the projects row instead would hold every event append of
// the project, which takes that row, for the whole rebuild. The row it writes carries no
// snapshot, which is what has the pass that claimed it count the project in full.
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
// project_key = $1`, after which the next pass counts every item of that project again. A
// document's removal (removeArtifact) deletes its artifact and leaves the document's queued rows to
// this sweep (artifactRemovalClears); no other production code path deletes an issue or an
// artifact.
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
// before that moment, which the release before's picker reads as the moment the counts were taken.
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
// the items themselves. refreshed_at is that statement's start, which is what the release before's
// picker compares item creation times with, and it writes the snapshot and the snapshot_at beside
// it that have the next pass read this row as one of its own.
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

// searchTermRefresh is what one project's refresh did: the project's item count (the picker's N),
// the mode it ran in, and how many items it applied - the queued items for a step, every item of
// the project for a full build, which counts them all again.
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

// searchTermStatsInputsGone names, comma-separated, each input a refresh pass reads that the
// database no longer holds, or answers empty. Each input is one table with a column the pass
// reads: the search columns the keyword triggers keep, document_search, the queue and the two
// tables of counts. The contract step drops them while a build that runs this refresh may still
// serve the database (a roll, a rollback), and a pass then reads and writes nothing
// (searchTermStatsSkip). The names resolve through the search path, as the pass's own statements
// do.
const searchTermStatsInputsGone = `
select coalesce(string_agg(input.rel || '.' || input.col, ', ' order by input.rel), '')
  from (values ('issues', 'search'), ('document_search', 'search'), ('comments', 'search'),
               ('asks', 'search'), ('messages', 'search'), ('search_term_queue', 'old_search'),
               ('search_term_stats', 'ndoc'), ('search_term_totals', 'snapshot')) as input(rel, col)
 where not exists (select 1 from pg_attribute a
                    where a.attrelid = to_regclass(input.rel) and a.attname = input.col and not a.attisdropped)`

// searchTermStatsSkip is what one process's refresh has said about inputs that are gone, so it
// says it once rather than once a pass.
type searchTermStatsSkip struct {
	logged bool
}

// gone reports whether a pass must skip: an input of it is gone, or the read of the catalogue
// failed, which no pass would get past either. The first pass that finds an input gone logs which.
func (skip *searchTermStatsSkip) gone(ctx context.Context, pool *store.Pool) bool {
	var gone string
	if err := pool.QueryRow(ctx, searchTermStatsInputsGone).Scan(&gone); err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: read whether the inputs of the search term statistics are there", "error", err)
		}
		return true
	}
	if gone == "" {
		return false
	}
	if !skip.logged {
		skip.logged = true
		slog.Info("dispatch: the search term statistics refresh reads and writes nothing, since an input it reads is gone",
			"gone", gone)
	}
	return true
}

// RefreshEverySearchTermStats is one pass of RunSearchTermStatsRefresh: every project, each in its
// own transaction, so one project's failure leaves the others' rows fresh, and then one sweep of
// the queued changes no project can apply. It is exported for cmd/dispatch-seed, which runs it
// at the end of a seed of a database at this head so that `search_term_totals` holds a row for
// every project and no measured refresh is a first-use full build.
//
// Every project it changes is logged on a line of its own, with the mode it ran in and how many
// items it applied, which is what says on a running server that the pass read a queue rather than
// every item of every project. Where an input of the pass is gone it reads and writes nothing
// (searchTermStatsSkip).
func RefreshEverySearchTermStats(ctx context.Context, pool *store.Pool) {
	refreshEverySearchTermStats(ctx, pool, &searchTermStatsSkip{})
}

func refreshEverySearchTermStats(ctx context.Context, pool *store.Pool, skip *searchTermStatsSkip) {
	if skip.gone(ctx, pool) {
		return
	}
	started := time.Now()
	projects, err := SearchTermStatsProjects(ctx, pool)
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

// SearchTermStatsProjects returns the project keys in key order. Both the server refresh and
// the seed build on the schema before snapshots read this list.
func SearchTermStatsProjects(ctx context.Context, pool *store.Pool) ([]string, error) {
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
// each interval. The loop outlives the contract step's drops of what it reads: a pass then reads
// and writes nothing, and the process says so once.
func RunSearchTermStatsRefresh(ctx context.Context, pool *store.Pool, interval time.Duration, leases duty.Leases) {
	skip := &searchTermStatsSkip{}
	duty.RunLeased(ctx, leases, searchTermStatsLease, interval, duty.TickAtStart, func(ctx context.Context) {
		refreshEverySearchTermStats(ctx, pool, skip)
	})
}

// relatedExclusion names the check's source owner, whose items are left out of df: an issue (a
// new issue, an ask's issue, exclude_issue) or an unlinked project document (an ask on it). Both
// empty excludes nothing.
type relatedExclusion struct {
	issueKey   string
	artifactID string
}

// artifact is the excluded document as the count statements bind it at $4: null for none.
func (exclude relatedExclusion) artifact() *string {
	if exclude.artifactID == "" {
		return nil
	}
	return &exclude.artifactID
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
	// rank (relatedKeywordCoordination); Score is the text's tf of it times IDF.
	IDF   float64
	Score float64
}

// relatedTerms is what pickRelatedTerms chose for a text.
type relatedTerms struct {
	Terms []relatedTerm
	// TSQuery is Terms as one tsquery text, each lexeme quoted by quote_literal and joined with
	// " | ", to be cast with ::tsquery (relatedQOpener); empty when Terms is.
	TSQuery string
	// Items is N: how many rows of the project that hold a word the pick's reader may be given
	// (readRelatedTermCounts); zero for a text none of whose lexemes is counted.
	Items int
	// NoLexemes is a text that holds no lexeme at all: blank, or stopwords alone.
	NoLexemes bool
	// TextLexemes is how many distinct lexemes the text itself holds, numbers and hashes aside,
	// before the cap and before a word is dropped as held by no row or as common. The near-copy
	// gate reads it to tell a short text from a long one whose pick came out short: a text holding
	// no more words than duplicateMinTerms is judged on whether its words are the same ones, not on
	// a share of them (duplicateEqualLexemesQuery).
	TextLexemes int
}

// relatedTermsSQL reads, for every lexeme of the text, its frequency there (tf) and its surface
// word in the title, in one statement that reads no table.
//
// The text is tokenized as a document version's vector is built (20261121060636): the ask blocks
// removed and then search_text, both through search_document_text, and then search_vector, so its
// lexemes are the ones stored vectors hold. Each lexeme's tf is its position count.
//
// A surface costs a to_tsvector per distinct word, so only the title's words are read for one:
// they are what a reader recognises (Suggestions.SearchQuery), and the title is a few words where
// a spec can be thousands.
//
// Parameters: $1 text, $2 the title.
const relatedTermsSQL = `
with body as (
  select search_document_text($1::text) as text
),
text_lexemes as (
  select u.lexeme, coalesce(array_length(u.positions, 1), 1) as tf
    from body cross join lateral unnest(search_vector('', body.text)) u
),
words as (
  select w.word, min(w.n) as n
    from regexp_split_to_table(search_text($2::text), '\s+') with ordinality w(word, n)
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
select l.lexeme, l.tf, quote_literal(l.lexeme), coalesce(sf.word, '')
  from text_lexemes l
  left join surfaces sf on sf.lexeme = l.lexeme`

// relatedTermRowReadable is the test of a row s of search_items that the pick's reader may be
// given, as a search of the present tests it: the live item and its owner of the project $2, the
// reader's projects at $6 (searchBM25OwnerFilter: no deleted item, and no row whose label the
// live owner no longer bears), and its node, not reserved for another author than the credential
// at $5 (refs.VisibleEnd).
var relatedTermRowReadable = searchBM25OwnerFilter(searchOneProject, "$6") + `
       and ` + refs.VisibleEnd(searchRowKinds, "s.node_kind", "s.node_id", true, "$5")

// relatedTermRowOwn is the test of a row s that the excluded owner holds: the issue $3 and every
// row on it (a row's issue_key is the issue itself for an issue), and the document $4 with the
// comments and asks on it, read live by the row's id, since a row does not name the document it
// sits on. $4 is tested only where it names a document. It answers false, never null, for a row
// on no issue, so its negation keeps such a row.
var relatedTermRowOwn = `(coalesce(s.issue_key = $3, false)
         or ($4::uuid is not null and (
               (s.kind = 'document' and s.id = $4::uuid::text)
            or (s.kind = 'comment' and exists (select 1 from comments c
                                               where c.id = ` + store.CastableUUID("s.id") + ` and c.artifact_id = $4::uuid))
            or (s.kind = 'ask' and exists (select 1 from asks k
                                           where k.id = ` + store.CastableUUID("s.id") + `
                                             and coalesce(k.artifact_id, k.block_artifact_id) = $4::uuid)))))`

// relatedTermRowWorded is the test of a row s that it holds a word, which is what puts it in its
// project's item count, as the kept counts test it (migration 20261219040000): a row with no word,
// such as a soft-deleted comment's, weighs nothing.
const relatedTermRowWorded = `length(s.search) > 0`

// relatedTermCountsSQL counts, live, the rows of search_items of the project that the pick's
// reader may be given (relatedTermRowReadable): how many of them hold a word, N, on the row whose
// lexeme is null, and for each lexeme of $1 its df, the rows holding it less the excluded owner's
// (relatedTermRowOwn). It is the pick's count where the kept counts do not answer for the project
// (readRelatedTermCounts), and its N is over the rows that hold a word, as the kept item count is,
// so that the two mean the same.
//
// A df is counted only as far as the pick can tell two apart: one past the df a lexeme is too
// common at, max(relatedCommonFloor, N/10), and one past relatedMatchBudget, since a lexeme above
// either is never chosen (chooseRelatedTerms). So the count of a common word stops early rather
// than read every row that holds it.
//
// Parameters: $1 the lexemes, $2 the project, $3 the excluded issue key (empty for none), $4 the
// excluded document artifact id (null for none), $5 the reader's credential (refs.VisibilityArg),
// $6 the reader's projects (access.VisibilityArgument).
var relatedTermCountsSQL = `
with total as materialized (
  select count(*)::int as items
    from search_items s
   where s.project_key = $2 and ` + relatedTermRowWorded + `
     and ` + relatedTermRowReadable + `
)
select null::text, t.items from total t
union all
select l.lexeme, (
  select count(*)::int from (
    select 1 from search_items s
     where s.search @@ quote_literal(l.lexeme)::tsquery and s.project_key = $2
       and ` + relatedTermRowReadable + `
       and not ` + relatedTermRowOwn + `
     limit (select least(greatest(` + strconv.Itoa(relatedCommonFloor) + `, t.items / 10), ` +
	strconv.Itoa(relatedMatchBudget) + `) + 1 from total t)) held)
  from unnest($1::text[]) l(lexeme)`

// relatedTermReadOptions is the transaction a pick reads its counts in: read-only and repeatable
// read, so that the queued items' keys, the live rows rebuilt for the keys its process holds no
// row of, the kept counts and the queue are read as of one moment (readRelatedTermCounts). The
// near-copy gate's read (readDuplicateCandidates) and the related-item check's stage 1
// (relatedKeywordSearch) open their transactions with them too, and each one's pick reads in it.
var relatedTermReadOptions = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

// relatedTermPickedOf is the lexemes of $1 that a row holds, as an array, where lexemes is the
// row's lexemes as an array (tsvector_to_array of its vector): the vector of $1 less those of its
// lexemes the row does not hold, each step by ts_delete's exact equality of lexemes. So a row's
// lexemes are cut to the pick's before they are unnested, and its vector is read once, by the
// tsvector_to_array that makes lexemes. Planned for its values (readRelatedTermCounts), the vector
// of $1 is a constant Postgres makes once as it plans.
func relatedTermPickedOf(lexemes string) string {
	const picked = `array_to_tsvector($1::text[])`
	return `tsvector_to_array(ts_delete(` + picked + `, tsvector_to_array(ts_delete(` + picked + `, ` + lexemes + `))))`
}

// relatedTermSetSQL reads the counts the database keeps for the project $2 and turns them into the
// counts of one set of the project's rows, the set a search of the present would read for the
// pick's reader: on the row whose lexeme is null, the item count, and on each other row a lexeme of
// $1 with its count. The kept counts are the project's item count (search_word_projects) and each
// word's count (search_word_counts); a project or a word with no row is held by no row. The set is
// the rows the counts hold, which for a project off the not-filled list are its rows of
// search_items, with these changes, each over the items a committed row of search_items_queue
// names (queued), the items whose row the worker has yet to write:
//
//   - live: each queued item of the project as the worker would write it now, from its kind's
//     source and with the one word function, read through the process's cache
//     (queuedLiveRowCache.read) in the pick's snapshot and bound here, that holds a word and that
//     the reader may be given (relatedTermRowReadable, read live) is one item more, and one more
//     for each lexeme of $1 it holds, unless the excluded owner holds it (relatedTermRowOwn), whose
//     words count nowhere;
//   - replaced: each queued item's row as search_items holds it, which the counts hold, is one
//     item less and one less for each lexeme it holds;
//   - hidden: each other row the counts hold whose node is reserved for another author than the
//     reader (refs.VisibleEnd, read live) is one item less and its lexemes less;
//   - owned: each other row the counts hold that the excluded owner holds and that is not hidden
//     is its lexemes less, and the item count as it is.
//
// So no row comes off twice: a queued item's row is live or replaced alone, hidden and owned take
// no queued item, owned takes none hidden, and a live row reserved from the reader is not added.
//
// The bound rows are the queued items of the project alone, each with the lexemes of the pick it
// holds: an item of another project counts nowhere in this one, and a row's other lexemes nowhere
// in the pick. Each stored row's lexemes are cut to the pick's (relatedTermPickedOf) before any is
// unnested, so no row's whole vector is. A stored row holds a word where the array of its lexemes
// the cut reads holds one, the kept counts' test (relatedTermRowWorded) read off that array, so its
// vector, toasted where it is long, is fetched once.
//
// search_items holds no index but its key that hidden and owned could read their rows by, so
// each finds its rows' keys first, and relatedTermRowOwn and refs.VisibleEnd then decide as the
// live count decides: hidden from each node reserved for its author (graph_nodes, read through
// the partial index graph_nodes_hidden, whose predicate `visibility <> 'project'` the read states
// word for word beside `visibility = 'author'` so that the planner takes it), mapped to the item
// whose row names it as searchItemSources writes a row's node, an issue, a comment, an ask and a
// message being their own node and a document its artifact's, by ref_key; owned from the items
// the excluded owner holds. A node reserved for its author is of no kind a search row names in
// production, so hidden reads nothing there.
//
// Parameters, which relatedTermSetArguments binds: $1 the lexemes, $2 the project, $3 the excluded
// issue key (empty for none), $4 the excluded document artifact id (null for none), $5 the
// reader's credential (refs.VisibilityArg), $6 the reader's projects (access.VisibilityArgument),
// $7 to $11 the kind, id, issue (null for none), node kind and node id of each live row of the
// project that holds a word, and $12 and $13 each lexeme of $1 such a row holds, beside the row's
// place among $7 to $11, from 1.
var relatedTermSetSQL = `
with queued as materialized (
  select distinct q.kind, q.item_id as id from search_items_queue q
),
live as materialized (
  select s.at, ` + relatedTermRowOwn + ` as own
    from unnest($7::text[], $8::text[], $9::text[], $10::text[], $11::text[])
         with ordinality as s (kind, id, issue_key, node_kind, node_id, at)
   where ` + relatedTermRowReadable + `
),
replaced as materialized (
  select ` + relatedTermPickedOf("w.lexemes") + ` as held
    from queued q
    join search_items s on s.kind = q.kind and s.id = q.id
    cross join lateral (select tsvector_to_array(s.search) offset 0) as w (lexemes)
   where s.project_key = $2 and cardinality(w.lexemes) > 0
),
reserved (kind, id) as materialized (
  select g.kind, g.id
    from graph_nodes g
   where g.visibility <> '` + graphstore.VisibilityProject + `' and g.visibility = '` + graphstore.VisibilityAuthor + `'
     and g.kind in ('issue', 'comment', 'ask', 'message')
  union all
  select 'document', a.id::text
    from graph_nodes g join artifacts a on a.ref_key = g.id
   where g.visibility <> '` + graphstore.VisibilityProject + `' and g.visibility = '` + graphstore.VisibilityAuthor + `'
     and g.kind = 'artifact'
),
hidden as materialized (
  select s.kind, s.id, ` + relatedTermPickedOf("w.lexemes") + ` as held
    from reserved r
    join search_items s on s.kind = r.kind and s.id = r.id
    cross join lateral (select tsvector_to_array(s.search) offset 0) as w (lexemes)
   where s.project_key = $2 and cardinality(w.lexemes) > 0
     and not exists (select from queued q where q.kind = s.kind and q.id = s.id)
     and not ` + refs.VisibleEnd(searchRowKinds, "s.node_kind", "s.node_id", true, "$5") + `
),
held (kind, id) as (
  select 'issue', $3::text where $3::text <> ''
  union
  select 'document', a.id::text from artifacts a where a.issue_key = $3::text
  union
  select 'comment', c.id::text from comments c where c.issue_key = $3::text
  union
  select 'ask', k.id::text from asks k where k.issue_key = $3::text
  union
  select 'message', m.id::text from messages m where m.issue_key = $3::text
  union
  select 'document', $4::uuid::text where $4::uuid is not null
  union
  select 'comment', c.id::text from comments c where c.artifact_id = $4::uuid
  union
  select 'ask', k.id::text from asks k
   where k.artifact_id = $4::uuid or coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid) = $4::uuid
),
owned as materialized (
  select ` + relatedTermPickedOf("tsvector_to_array(s.search)") + ` as held
    from held h join search_items s on s.kind = h.kind and s.id = h.id
   where s.project_key = $2 and ` + relatedTermRowOwn + `
     and not exists (select from queued q where q.kind = s.kind and q.id = s.id)
     and not exists (select from hidden x where x.kind = s.kind and x.id = s.id)
),
changed (lexeme, delta) as (
  select w.word, w.items from search_word_counts w where w.project_key = $2 and w.word = any($1::text[])
  union all
  select h.lexeme, 1
    from unnest($12::bigint[], $13::text[]) as h (at, lexeme) join live s on s.at = h.at
   where not s.own
  union all
  select u.lexeme, -1 from replaced r cross join lateral unnest(r.held) u (lexeme)
  union all
  select u.lexeme, -1 from hidden r cross join lateral unnest(r.held) u (lexeme)
  union all
  select u.lexeme, -1 from owned r cross join lateral unnest(r.held) u (lexeme)
)
select null::text, (coalesce((select p.items from search_word_projects p where p.project_key = $2), 0)
                    + (select count(*) from live) - (select count(*) from replaced) - (select count(*) from hidden))::int
union all
select c.lexeme, sum(c.delta)::int
  from changed c
 group by c.lexeme`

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
}

// dropUnheldTerms and priceUnheldTerms are pickRelatedTerms's two ways with a lexeme that no row
// its reader may be given holds (df 0). The related-item check drops it: it matches nothing the
// check could offer. The near-copy gate, which a create waits on before it is written, prices it
// at the rarest df the pick counted, the highest idf it carries: such a word is in no row of the
// project, a queued one's included, so it is new with the text. Df 1 would rank it above every
// counted word and reorder the pick, and zero weight would be wrong the other way: the text's
// new words would weigh nothing in the share of the picked weight a candidate is scored on
// (duplicateScoreQuery).
const (
	dropUnheldTerms  = true
	priceUnheldTerms = false
)

// pickRelatedTerms chooses the related-item check's keywords from text (as More Like This does):
// each lexeme scored tf × idf, idf = ln(1 + (N − df + 0.5)/(df + 0.5)) (Lucene's BM25 idf), where
// df is how many rows of the project the reader may be given hold it and N how many such rows
// hold a word at all, read from the counts the database keeps (readRelatedTermCounts), never from
// search_term_stats, which is the release before's. The reader is who under viewer's projects:
// the related-item check reads as nobody under its caller's, as its stage 1 reads them in the
// transaction it picks in (relatedKeywordSearch), and the near-copy gate as its creator. It keeps
// at most relatedTermLimit lexemes by score, ties by lower df then lexeme, and drops a lexeme in
// more than a tenth of the project (past relatedCommonFloor), numbers and hashes (relatedNoise),
// and one no row holds where drop says so (dropUnheldTerms, priceUnheldTerms); a lexeme whose df
// would take the summed df past relatedMatchBudget is skipped, and the next by score is weighed in
// its place. The excluded owner's items count toward no df. Each chosen term's surface is read
// from title alone (relatedTermsSQL).
//
// A q that is a transaction is the near-copy gate's read or the related-item check's stage 1, each
// read-only and repeatable read (relatedTermReadOptions); the counts are read in it. Any other q
// is a pool, on which the counts are read in a transaction of their own.
func (s *server) pickRelatedTerms(
	ctx context.Context, q queryer, project, text, title string, exclude relatedExclusion,
	who model.Actor, viewer model.Viewer, drop bool,
) (relatedTerms, error) {
	rows, err := q.Query(ctx, relatedTermsSQL, text, title)
	if err != nil {
		return relatedTerms{}, err
	}
	var candidates []relatedCandidate
	for rows.Next() {
		var candidate relatedCandidate
		if err := rows.Scan(&candidate.Lexeme, &candidate.tf, &candidate.quoted, &candidate.Surface); err != nil {
			rows.Close()
			return relatedTerms{}, err
		}
		candidates = append(candidates, candidate)
	}
	if err := rows.Err(); err != nil {
		return relatedTerms{}, err
	}
	if len(candidates) == 0 {
		return relatedTerms{NoLexemes: true}, nil
	}
	candidates = slices.DeleteFunc(candidates, func(candidate relatedCandidate) bool {
		return relatedNoise(candidate.Lexeme)
	})
	if len(candidates) == 0 {
		return chooseRelatedTerms(candidates, 0, drop), nil
	}
	lexemes := make([]string, len(candidates))
	for index, candidate := range candidates {
		lexemes[index] = candidate.Lexeme
	}
	items, df, err := s.readRelatedTermCounts(ctx, q, project, lexemes, exclude, who, viewer)
	if err != nil {
		return relatedTerms{}, err
	}
	for index := range candidates {
		candidates[index].DF = df[candidates[index].Lexeme]
	}
	return chooseRelatedTerms(candidates, items, drop), nil
}

// readRelatedTermCounts answers N and each lexeme's df as pickRelatedTerms weighs them, for who
// under viewer's projects, with the excluded owner's rows in no df; a lexeme no row holds is not
// in df.
//
// The reader's project test comes first: a reader who may not read project reads nothing, since
// every row of a project is readable by exactly the project's readers but for a node reserved for
// its author. Then, in one snapshot (beginRelatedTermRead), it reads the key of each queued item of
// the project (readRelatedTermQueuedKeys), reads each one's live row through the process's cache
// (queuedLiveRowCache.read), and reads the counts the database keeps, made the counts of the
// project's rows as a search of the present would read them for the reader (relatedTermSetSQL):
// each item of the project a committed row of search_items_queue names counts as the worker would
// write it now, so a pick reads every write committed before it whether or not the worker has
// taken it. Where the kept counts do not answer for the project, which is still on the not-filled
// list, or while the search_items fill is not done, which the read of the keys answers before it
// reads a key, it counts search_items as it stands (relatedTermCountsSQL), where a write the worker
// has not taken counts as it stood before that write.
//
// The test seam betweenKeptCountReads runs between the reads of the queued items' keys and live
// rows and the set statement, which reads the counts and the queue.
func (s *server) readRelatedTermCounts(
	ctx context.Context, q queryer, project string, lexemes []string, exclude relatedExclusion,
	who model.Actor, viewer model.Viewer,
) (int, map[string]int, error) {
	if !viewerReads(viewer, project) {
		return 0, nil, nil
	}
	tx, end, err := beginRelatedTermRead(ctx, q)
	if err != nil {
		return 0, nil, err
	}
	defer end()
	keys, kept, err := readRelatedTermQueuedKeys(ctx, tx, project)
	if err != nil {
		return 0, nil, err
	}
	items, df := 0, make(map[string]int, len(lexemes))
	if !kept {
		rows, err := tx.Query(ctx, relatedTermCountsSQL, lexemes, project, exclude.issueKey, exclude.artifact(),
			refs.VisibilityArg(who), access.VisibilityArgument(viewer))
		if err != nil {
			return 0, nil, err
		}
		if err := addRelatedTermCounts(rows, &items, df); err != nil {
			return 0, nil, err
		}
		return items, df, nil
	}
	live, err := s.queuedLiveRows.read(ctx, tx, project, keys, s.log())
	if err != nil {
		return 0, nil, err
	}
	if s.betweenKeptCountReads != nil {
		if err := s.betweenKeptCountReads(ctx); err != nil {
			return 0, nil, err
		}
	}
	// The set statement goes unnamed (pgx.QueryExecModeCacheDescribe), so Postgres plans it for
	// its values on every run, and makes the vector of the pick's lexemes each stored row is cut to
	// (relatedTermPickedOf) once, as it plans. A connection's prepared statement may run a generic
	// plan from its sixth run, and Postgres takes that plan once the queued items make each plan
	// for the values cost more than the generic plan's estimate; it reads $1 as a parameter, and
	// makes that vector again, twice, for each row it cuts.
	rows, err := tx.Query(ctx, relatedTermSetSQL,
		append([]any{pgx.QueryExecModeCacheDescribe}, relatedTermSetArguments(project, lexemes, exclude, who, viewer, live)...)...)
	if err != nil {
		return 0, nil, err
	}
	if err := addRelatedTermCounts(rows, &items, df); err != nil {
		return 0, nil, err
	}
	return items, df, nil
}

// beginRelatedTermRead answers the transaction a pick reads its counts in and what ends it: q
// itself where it is a transaction, the near-copy gate's or the related-item check's stage 1's,
// which its caller ends; on a pool, a transaction of the pick's own (relatedTermReadOptions),
// rolled back on a context of its own, as the gate's read is (readRollbackBound), since the pick's
// context can have ended under it.
func beginRelatedTermRead(ctx context.Context, q queryer) (pgx.Tx, func(), error) {
	if tx, ok := q.(pgx.Tx); ok {
		return tx, func() {}, nil
	}
	pool, ok := q.(interface {
		BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
	})
	if !ok {
		return nil, nil, fmt.Errorf("a pick reads its counts in a transaction or opens one on a pool, and %T is neither", q)
	}
	tx, err := pool.BeginTx(ctx, relatedTermReadOptions)
	if err != nil {
		return nil, nil, fmt.Errorf("begin the read of the pick's counts: %w", err)
	}
	return tx, func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), readRollbackBound)
		defer cancel()
		_ = tx.Rollback(rollback)
	}, nil
}

// relatedTermSetArguments binds relatedTermSetSQL for a pick of lexemes in project by who under
// viewer's projects, leaving exclude out, over live, the live rows of the project's queued items:
// of those, the rows that hold a word, each with the lexemes of the pick it holds.
func relatedTermSetArguments(
	project string, lexemes []string, exclude relatedExclusion, who model.Actor, viewer model.Viewer, live []*queuedLiveRow,
) []any {
	picked := make(map[string]struct{}, len(lexemes))
	for _, lexeme := range lexemes {
		picked[lexeme] = struct{}{}
	}
	kinds, ids, issues := make([]string, 0, len(live)), make([]string, 0, len(live)), make([]*string, 0, len(live))
	nodeKinds, nodeIDs := make([]string, 0, len(live)), make([]string, 0, len(live))
	heldAt, held := []int64{}, []string{}
	for _, row := range live {
		if row.lexemes == "" {
			continue
		}
		var issue *string
		if row.issueKey != "" {
			issue = &row.issueKey
		}
		kinds, ids, issues = append(kinds, row.item.Kind), append(ids, row.item.ID), append(issues, issue)
		nodeKinds, nodeIDs = append(nodeKinds, row.nodeKind), append(nodeIDs, row.nodeID)
		at := int64(len(kinds))
		for rest := row.lexemes; rest != ""; {
			end := strings.IndexByte(rest, 0)
			if _, ok := picked[rest[:end]]; ok {
				heldAt, held = append(heldAt, at), append(held, rest[:end])
			}
			rest = rest[end+1:]
		}
	}
	return []any{lexemes, project, exclude.issueKey, exclude.artifact(), refs.VisibilityArg(who), access.VisibilityArgument(viewer),
		kinds, ids, issues, nodeKinds, nodeIDs, heldAt, held}
}

// addRelatedTermCounts adds what rows answer, an item count on the row whose lexeme is null and a
// lexeme's count on each other, to items and df, and closes rows.
func addRelatedTermCounts(rows pgx.Rows, items *int, df map[string]int) error {
	defer rows.Close()
	for rows.Next() {
		var lexeme *string
		var count int
		if err := rows.Scan(&lexeme, &count); err != nil {
			return err
		}
		if lexeme == nil {
			*items += count
		} else {
			df[*lexeme] += count
		}
	}
	return rows.Err()
}

// chooseRelatedTerms chooses among candidates, a text's lexemes with their df counted, in a project
// of items rows, as pickRelatedTerms says. It reorders and cuts candidates.
func chooseRelatedTerms(candidates []relatedCandidate, items int, drop bool) relatedTerms {
	picked := relatedTerms{Items: items, TextLexemes: len(candidates)}
	if !drop {
		rarest := 0
		for _, candidate := range candidates {
			if candidate.DF > 0 && (rarest == 0 || candidate.DF < rarest) {
				rarest = candidate.DF
			}
		}
		if rarest == 0 {
			rarest = 1
		}
		for index := range candidates {
			if candidates[index].DF == 0 {
				candidates[index].DF = rarest
			}
		}
	}

	commonAbove := max(float64(relatedCommonFloor), float64(items)/10)
	candidates = slices.DeleteFunc(candidates, func(candidate relatedCandidate) bool {
		return candidate.DF == 0 || float64(candidate.DF) > commonAbove
	})
	for index := range candidates {
		candidate := &candidates[index]
		// N is floored at df: the gate prices a word no row holds at df 1 in a project whose rows
		// its reader may be given none of, and an idf below zero would rank the words the text
		// repeats lowest.
		n := float64(max(items, candidate.DF))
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
	return picked
}
