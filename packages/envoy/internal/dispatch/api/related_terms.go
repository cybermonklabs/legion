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
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	relatedTermLimit   = 25
	relatedMatchBudget = 3000
	relatedProbeLimit  = 50
	relatedCommonFloor = 10
)

// SearchTermStatsInterval is how often RunSearchTermStatsRefresh brings every project's term
// statistics up to date: it applies the items 20261101182522's triggers queued since the last
// pass, and counts every item of a project again only where no pass of this build has counted
// it. A lexeme written since the last pass is probed live (relatedProbeLimit), so a stale table
// costs probes, not results.
const SearchTermStatsInterval = 10 * time.Minute

const searchTermStatsLease = "search-term-stats"

func relatedQOpener(seen int) string {
	return fmt.Sprintf(`
with q as (select $1::tsquery as tsq, $4::text as term, '{}'::text[] as own_keys,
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

// RunSearchTermStatsRefresh keeps every project's term statistics, the related-item check's df
// and N, up to date at boot and then every interval, until ctx is done. Each pass runs under
// searchTermStatsLease for one interval, so one process refreshes per interval however many serve
// the database; leases is required, as it is of every leased loop. The ticks are
// duty.RunLeased's, a ticker's: the first at the moment the call starts, then one each interval.
func RunSearchTermStatsRefresh(ctx context.Context, pool *store.Pool, interval time.Duration, leases duty.Leases) {
	duty.RunLeased(ctx, leases, searchTermStatsLease, interval, duty.TickAtStart, func(ctx context.Context) {
		RefreshEverySearchTermStats(ctx, pool)
	})
}

func (s *server) ensureSearchTermStats(ctx context.Context, project string) <-chan singleflight.Result {
	store.AttemptFrom(ctx).RecordLaunch("related term refresh")
	return s.termStats.DoChan(project, func() (any, error) {
		ctx, cancel := context.WithTimeout(s.lifetime, SearchTermStatsInterval)
		defer cancel()
		started := time.Now()
		result, err := refreshSearchTermStats(ctx, s.deps.Store.Pool, project)
		if err != nil {
			slog.Warn("dispatch: refresh the search term statistics of a project the related-item check found without them",
				"project", project, "error", err)
			return nil, err
		}
		slog.Info("dispatch: search term statistics refreshed for a project the related-item check found without them",
			"project", project, "mode", result.Mode, "changes", result.Changes, "items", result.Items,
			"duration", time.Since(started).Round(time.Millisecond))
		return result.Items, nil
	})
}

type relatedExclusion struct {
	issueKey   string
	artifactID string
}

type relatedTerm struct {
	Lexeme  string
	Surface string
	DF      int
	IDF     float64
	Score   float64
}

type relatedTerms struct {
	Terms        []relatedTerm
	TSQuery      string
	StatsPresent bool
	Items        int
	NoLexemes    bool
	TextLexemes  int
}

var relatedTermsSQL = `
with body as (
  select search_document_text($2::text) as text
),
text_lexemes as (
  select u.lexeme, coalesce(array_length(u.positions, 1), 1) as tf
    from body cross join lateral unnest(search_vector('', body.text)) u
),
totals as (
  select items, refreshed_at from search_term_totals where project_key = $1
),
own_items as (
  select i.search from issues i cross join totals t
   where i.key = $3 and i.project_key = $1 and i.created_at <= t.refreshed_at
  union all
  select v.search from artifacts a cross join totals t
    join lateral (select ` + versions.SearchOf("v") + ` as search from artifact_versions v
                  where v.artifact_id = a.id and v.created_at <= t.refreshed_at
                  order by v.number desc limit 1) v on true
   where a.kind = 'doc' and a.project_key = $1 and (a.issue_key = $3 or a.id = $4::uuid)
  union all
  select c.search from comments c cross join totals t
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
   where (c.issue_key = $3 or c.artifact_id = $4::uuid) and coalesce(i.project_key, a.project_key) = $1
     and c.created_at <= t.refreshed_at
  union all
  select k.search from asks k cross join totals t
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
   where (k.issue_key = $3 or coalesce(k.artifact_id, k.block_artifact_id) = $4::uuid)
     and coalesce(i.project_key, a.project_key) = $1 and k.created_at <= t.refreshed_at
  union all
  select m.search from messages m cross join totals t
    join issues i on i.key = m.issue_key
   where m.issue_key = $3 and i.project_key = $1 and m.created_at <= t.refreshed_at
),
own_counts as (
  select u.lexeme, count(*) as n
    from own_items o cross join lateral unnest(o.search) u
   where u.lexeme in (select lexeme from text_lexemes)
   group by u.lexeme
),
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
select l.lexeme, l.tf, quote_literal(l.lexeme),
       case when s.ndoc is not null then greatest(s.ndoc - coalesce(o.n, 0), 0) end,
       coalesce(sf.word, ''), t.items
  from text_lexemes l
  left join totals t on true
  left join search_term_stats s on t.items is not null and s.project_key = $1 and s.lexeme = l.lexeme
  left join own_counts o on o.lexeme = l.lexeme
  left join surfaces sf on sf.lexeme = l.lexeme`

const relatedProbeSQL = `
with probe as (
  select l.lexeme, quote_literal(l.lexeme)::tsquery as tq from unnest($2::text[]) l(lexeme)
)
select p.lexeme from probe p
 where exists (select 1 from issues i where i.search @@ p.tq and i.project_key = $1 and i.key <> $3)
    or exists (select 1
                 from (select v.artifact_id from document_search v where v.search @@ p.tq offset 0) v
                 join artifacts a on a.id = v.artifact_id
                where a.kind = 'doc' and a.project_key = $1
                  and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
                  and a.issue_key is distinct from $3 and a.id is distinct from $4::uuid)
    or exists (select 1 from comments c
                 left join issues i on i.key = c.issue_key
                 left join artifacts a on a.id = c.artifact_id
                where c.search @@ p.tq and coalesce(i.project_key, a.project_key) = $1
                  and c.issue_key is distinct from $3 and ($4::uuid is null or c.artifact_id is distinct from $4::uuid))
    or exists (select 1 from asks k
                 left join issues i on i.key = k.issue_key
                 left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
                where k.search @@ p.tq and coalesce(i.project_key, a.project_key) = $1
                  and k.issue_key is distinct from $3
                  and ($4::uuid is null or coalesce(k.artifact_id, k.block_artifact_id) is distinct from $4::uuid))
    or exists (select 1 from messages m join issues i on i.key = m.issue_key
                where m.search @@ p.tq and i.project_key = $1 and m.issue_key <> $3)`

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
	known  bool
}

const (
	probeUnknownTerms = true
	priceUnknownTerms = false
)

func (s *server) pickRelatedTerms(
	ctx context.Context, q queryer, project, text, title string, exclude relatedExclusion, probe bool,
) (relatedTerms, error) {
	var artifactID *string
	if exclude.artifactID != "" {
		artifactID = &exclude.artifactID
	}
	rows, err := q.Query(ctx, relatedTermsSQL, project, text, exclude.issueKey, artifactID, title)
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
	} else if probe {
		s.ensureSearchTermStats(ctx, project)
	}

	candidates = slices.DeleteFunc(candidates, func(candidate relatedCandidate) bool {
		return relatedNoise(candidate.Lexeme)
	})
	picked.TextLexemes = len(candidates)
	if probe {
		if err := probeRelatedCandidates(ctx, q, project, exclude.issueKey, artifactID, candidates); err != nil {
			return relatedTerms{}, err
		}
	} else {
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

func probeRelatedCandidates(
	ctx context.Context, q queryer, project, excludeIssue string, excludeArtifact *string, candidates []relatedCandidate,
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
	rows, err := q.Query(ctx, relatedProbeSQL, project, lexemes, excludeIssue, excludeArtifact)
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
