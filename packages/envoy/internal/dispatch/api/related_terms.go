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
// it. The release before's related-item check reads them; this build's counts each frequency live
// (pickRelatedTerms).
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
// The check's two queries (relatedKeywordQuery, relatedMeaningQuery) open with it.
func relatedQOpener(seen int) string {
	return fmt.Sprintf(`
with q as (select $1::tsquery as tsq, $4::text as term, '{}'::text[] as own_keys,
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
	// Items is N: how many rows of search_items of the project the pick's reader may be given
	// (relatedTermCountsSQL); zero for a text none of whose lexemes is counted.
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

// relatedTermCountsSQL counts, live, the rows of search_items of the project that the pick's
// reader may be given (relatedTermRowReadable): their number, N, on the row whose lexeme is null,
// and for each lexeme of $1 its df, the rows holding it less the excluded owner's
// (relatedTermRowOwn).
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
   where s.project_key = $2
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
// at the rarest df the pick counted, the highest idf it carries: such a word is new, or in a write
// the search items worker has not taken yet, as a copy filed seconds after its original is. Df 1
// would rank it above every counted word and reorder the pick, and zero weight would be wrong the
// other way: that copy would lose exactly the words that make it a copy.
const (
	dropUnheldTerms  = true
	priceUnheldTerms = false
)

// pickRelatedTerms chooses the related-item check's keywords from text (as More Like This does):
// each lexeme scored tf × idf, idf = ln(1 + (N − df + 0.5)/(df + 0.5)) (Lucene's BM25 idf), where
// df is how many rows of search_items of the project the reader may be given hold it and N how
// many such rows the project has, both counted live by each pick (relatedTermCountsSQL), never
// from search_term_stats, which is the release before's. The reader is who under viewer's
// projects: the related-item check reads as nobody under its caller's, and the near-copy gate as
// its creator. It keeps at most relatedTermLimit lexemes by score, ties by lower df then lexeme,
// and drops a lexeme in more than a tenth of the project (past relatedCommonFloor), numbers and
// hashes (relatedNoise), and one no row holds where drop says so (dropUnheldTerms,
// priceUnheldTerms); a lexeme whose df would take the summed df past relatedMatchBudget is
// skipped, and the next by score is weighed in its place. The excluded owner's items count toward
// no df. Each chosen term's surface is read from title alone (relatedTermsSQL).
//
// The pick reads search_items as it stands: a server whose process runs no search items worker
// drains the queue before it, outside any transaction its caller holds
// (drainSearchItemsBeforeSearch).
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
	items, err := countRelatedTerms(ctx, q, project, candidates, exclude, who, viewer)
	if err != nil {
		return relatedTerms{}, err
	}
	return chooseRelatedTerms(candidates, items, drop), nil
}

// countRelatedTerms sets each candidate's df and answers N, as relatedTermCountsSQL counts them for
// who under viewer's projects. It reads nothing for no candidate.
func countRelatedTerms(
	ctx context.Context, q queryer, project string, candidates []relatedCandidate, exclude relatedExclusion,
	who model.Actor, viewer model.Viewer,
) (int, error) {
	if len(candidates) == 0 {
		return 0, nil
	}
	lexemes := make([]string, len(candidates))
	for index, candidate := range candidates {
		lexemes[index] = candidate.Lexeme
	}
	var artifactID *string
	if exclude.artifactID != "" {
		artifactID = &exclude.artifactID
	}
	rows, err := q.Query(ctx, relatedTermCountsSQL, lexemes, project, exclude.issueKey, artifactID,
		refs.VisibilityArg(who), access.VisibilityArgument(viewer))
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	items := 0
	df := make(map[string]int, len(candidates))
	for rows.Next() {
		var lexeme *string
		var count int
		if err := rows.Scan(&lexeme, &count); err != nil {
			return 0, err
		}
		if lexeme == nil {
			items = count
		} else {
			df[*lexeme] = count
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for index := range candidates {
		candidates[index].DF = df[candidates[index].Lexeme]
	}
	return items, nil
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
