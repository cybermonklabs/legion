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
	relatedTermLimit   = 25
	relatedMatchBudget = 3000
	relatedCommonFloor = 10
)

const SearchTermStatsInterval = 10 * time.Minute

const searchTermStatsLease = "search-term-stats"

func relatedQOpener(seen int) string {
	return fmt.Sprintf(`
with q as (select $1::tsquery as tsq, $2::text as check_project, $4::text as term, '{}'::text[] as own_keys,
                  ''::text as status_filter, ''::text as author_filter, null::timestamptz as updated_since,
                  $%d::jsonb as viewer),
`, seen+1)
}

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

var searchTermItemsTSStat = strings.ReplaceAll(searchTermItemsSQL, "{project}", "%1$L")

const (
	searchTermTotalsClaim = `insert into search_term_totals (project_key, items, refreshed_at) values ($1, 0, now())
on conflict (project_key) do nothing`
	searchTermTotalsMode = `select items, snapshot is not null and refreshed_at is not distinct from snapshot_at
from search_term_totals where project_key = $1 for update`
	searchTermStatsClear = `delete from search_term_stats where project_key = $1`
)

const searchTermQueueProjectSQL = `coalesce(
           (select i.project_key from issues i where i.key = q.issue_key),
           (select a.project_key from artifacts a where a.id = q.artifact_id and (q.kind <> 'document' or a.kind = 'doc')))`

const searchTermQueueItemKeySQL = `coalesce(item_id::text, issue_key, artifact_id::text)`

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

const searchTermQueueSweep = `delete from search_term_queue q where ` + searchTermQueueProjectSQL + ` is null`

type searchTermRefresh struct {
	Items   int
	Mode    string
	Changes int
}

const (
	searchTermModeStep = "step"
	searchTermModeFull = "full"
)

func refreshSearchTermStats(ctx context.Context, pool *store.Pool, project string) (searchTermRefresh, error) {
	tx, err := beginSearchTermRefresh(ctx, pool)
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

const searchTermRefreshStatementTimeout = 140 * time.Second

func beginSearchTermRefresh(ctx context.Context, pool *store.Pool) (pgx.Tx, error) {
	return beginBounded(ctx, pool, searchTermRefreshStatementTimeout)
}

func beginBounded(ctx context.Context, pool *store.Pool, bound time.Duration) (pgx.Tx, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(bound)); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, err
	}
	return tx, nil
}

const searchTermStatsInputsGone = `
select coalesce(string_agg(input.rel || '.' || input.col, ', ' order by input.rel), '')
  from (values ('issues', 'search'), ('document_search', 'search'), ('comments', 'search'),
               ('asks', 'search'), ('messages', 'search'), ('search_term_queue', 'old_search'),
               ('search_term_stats', 'ndoc'), ('search_term_totals', 'snapshot')) as input(rel, col)
 where not exists (select 1 from pg_attribute a
                    where a.attrelid = to_regclass(input.rel) and a.attname = input.col and not a.attisdropped)`

type searchTermStatsSkip struct {
	logged bool
}

func (skip *searchTermStatsSkip) gone(ctx context.Context, pool *store.Pool) (string, error) {
	var gone string
	if err := pool.QueryRow(ctx, searchTermStatsInputsGone).Scan(&gone); err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: read whether the inputs of the search term statistics are there", "error", err)
		}
		return "", fmt.Errorf("read the search term statistics refresh inputs: %w", err)
	}
	if gone == "" {
		return "", nil
	}
	if !skip.logged {
		skip.logged = true
		slog.Info("dispatch: the search term statistics refresh reads and writes nothing, since an input it reads is gone",
			"gone", gone)
	}
	return gone, nil
}

type SearchTermStatsRefreshOutcome struct {
	MissingInputs string
}

func RefreshEverySearchTermStats(ctx context.Context, pool *store.Pool) (SearchTermStatsRefreshOutcome, error) {
	return refreshEverySearchTermStats(ctx, pool, &searchTermStatsSkip{})
}

func refreshEverySearchTermStats(ctx context.Context, pool *store.Pool, skip *searchTermStatsSkip) (SearchTermStatsRefreshOutcome, error) {
	gone, err := skip.gone(ctx, pool)
	if err != nil {
		return SearchTermStatsRefreshOutcome{}, err
	}
	if gone != "" {
		return SearchTermStatsRefreshOutcome{MissingInputs: gone}, nil
	}
	started := time.Now()
	projects, err := SearchTermStatsProjects(ctx, pool)
	if err != nil {
		slog.Warn("dispatch: list the projects whose search term statistics to refresh", "error", err)
		return SearchTermStatsRefreshOutcome{}, fmt.Errorf("list the projects whose search term statistics to refresh: %w", err)
	}
	refreshed, items, changes := 0, 0, 0
	var failures []error
	for _, project := range projects {
		result, err := refreshSearchTermStats(ctx, pool, project)
		if err != nil {
			failures = append(failures, fmt.Errorf("refresh project %s's search term statistics: %w", project, err))
			if ctx.Err() != nil {
				return SearchTermStatsRefreshOutcome{}, errors.Join(failures...)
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
	swept, err := sweepSearchTermQueue(ctx, pool)
	if err != nil {
		failures = append(failures, err)
	}
	slog.Info("dispatch: search term statistics refreshed",
		"projects", refreshed, "failed", len(projects)-refreshed, "items", items, "changes", changes,
		"swept", swept, "duration", time.Since(started).Round(time.Millisecond))
	return SearchTermStatsRefreshOutcome{}, errors.Join(failures...)
}

func SearchTermStatsProjects(ctx context.Context, pool *store.Pool) ([]string, error) {
	rows, err := pool.Query(ctx, `select key from projects order by key`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func sweepSearchTermQueue(ctx context.Context, pool *store.Pool) (int64, error) {
	tag, err := pool.Exec(ctx, searchTermQueueSweep)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: drop the queued search term changes that name no project", "error", err)
		}
		return 0, fmt.Errorf("drop the queued search term changes that name no project: %w", err)
	}
	return tag.RowsAffected(), nil
}

func RunSearchTermStatsRefresh(ctx context.Context, pool *store.Pool, interval time.Duration, leases duty.Leases) {
	skip := &searchTermStatsSkip{}
	duty.RunLeased(ctx, leases, searchTermStatsLease, interval, duty.TickAtStart, func(ctx context.Context) {
		_, _ = refreshEverySearchTermStats(ctx, pool, skip)
	})
}

type relatedExclusion struct {
	issueKey   string
	artifactID string
}

func (exclude relatedExclusion) artifact() *string {
	if exclude.artifactID == "" {
		return nil
	}
	return &exclude.artifactID
}

type relatedTerm struct {
	Lexeme  string
	Surface string
	DF      int
	IDF     float64
	Score   float64
}

type relatedTerms struct {
	Terms       []relatedTerm
	TSQuery     string
	Items       int
	NoLexemes   bool
	TextLexemes int
}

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

var relatedTermRowReadable = searchBM25OwnerFilter(searchOneProject, "$6") + `
       and ` + refs.VisibleEnd(searchRowKinds, "s.node_kind", "s.node_id", true, "$5")

var relatedTermRowOwn = `(coalesce(s.issue_key = $3, false)
         or ($4::uuid is not null and (
               (s.kind = 'document' and s.id = $4::uuid::text)
            or (s.kind = 'comment' and exists (select 1 from comments c
                                               where c.id = ` + store.CastableUUID("s.id") + ` and c.artifact_id = $4::uuid))
            or (s.kind = 'ask' and exists (select 1 from asks k
                                           where k.id = ` + store.CastableUUID("s.id") + `
                                             and coalesce(k.artifact_id, k.block_artifact_id) = $4::uuid)))))`

const relatedTermRowWorded = `length(s.search) > 0`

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

var relatedTermReadOptions = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

func relatedTermPickedOf(lexemes string) string {
	const picked = `array_to_tsvector($1::text[])`
	return `tsvector_to_array(ts_delete(` + picked + `, tsvector_to_array(ts_delete(` + picked + `, ` + lexemes + `))))`
}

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
	relatedDigitsLexeme = regexp.MustCompile(`^[0-9[:punct:]]+$`)
	relatedHexLexeme    = regexp.MustCompile(`^[0-9a-f[:punct:]]*[0-9a-f]{12,}[0-9a-f[:punct:]]*$`)
)

func relatedNoise(lexeme string) bool {
	return relatedDigitsLexeme.MatchString(lexeme) || relatedHexLexeme.MatchString(lexeme) ||
		strings.ContainsRune(lexeme, '\\')
}

type relatedCandidate struct {
	relatedTerm
	tf     int
	quoted string
}

const (
	dropUnheldTerms  = true
	priceUnheldTerms = false
)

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
