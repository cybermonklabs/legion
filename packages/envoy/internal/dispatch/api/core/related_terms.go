package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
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

func relatedQOpener(seen int) string {
	return fmt.Sprintf(`
with q as (select $1::tsquery as tsq, $2::text as check_project, $4::text as term, '{}'::text[] as own_keys,
                  ''::text as status_filter, ''::text as author_filter, null::timestamptz as updated_since,
                  $%d::jsonb as viewer),
`, seen+1)
}

var searchTermItemsSQL = `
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
select k.search from ` + askrows.Unchecked(askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.Search) + ` k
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

const SearchTermQueueProjectSQL = `coalesce(
           (select i.project_key from issues i where i.key = q.issue_key),
           (select a.project_key from artifacts a where a.id = q.artifact_id and (q.kind <> 'document' or a.kind = 'doc')))`

const searchTermQueueItemKeySQL = `coalesce(item_id::text, issue_key, artifact_id::text)`

var searchTermQueuedItemSQL = `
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
    select k.search, true from ` + askrows.Unchecked(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.Search) + ` k
      left join issues i on i.key = k.issue_key
      left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
     where it.kind = 'ask' and k.id = it.item_id and coalesce(i.project_key, a.project_key) = $1
    union all
    select m.search, true from messages m
      join issues i on i.key = m.issue_key
     where it.kind = 'message' and m.id = it.item_id and i.project_key = $1`

var searchTermStatsStep = `
with snapshot as materialized (
  select pg_current_snapshot() as taken, statement_timestamp() as at
),
queued as (
  select q.id, q.kind, q.issue_key, q.artifact_id, q.item_id, q.old_search
    from search_term_queue q, snapshot sn
   where pg_visible_in_snapshot(q.xid, sn.taken) and ` + SearchTermQueueProjectSQL + ` = $1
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
   where pg_visible_in_snapshot(q.xid, sn.taken) and ` + SearchTermQueueProjectSQL + ` = $1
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

type searchTermRefresh struct {
	Items   int
	Mode    string
	Changes int
}

const (
	searchTermModeStep = "step"
	SearchTermModeFull = "full"
)

func RefreshSearchTermStats(ctx context.Context, pool *store.Pool, project string) (searchTermRefresh, error) {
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
	return searchTermRefresh{Items: items, Mode: SearchTermModeFull, Changes: items}, tx.Commit(ctx)
}

const searchTermRefreshStatementTimeout = 140 * time.Second

func beginSearchTermRefresh(ctx context.Context, pool *store.Pool) (pgx.Tx, error) {
	return BeginBounded(ctx, pool, searchTermRefreshStatementTimeout)
}

func BeginBounded(ctx context.Context, pool *store.Pool, bound time.Duration) (pgx.Tx, error) {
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
       and ` + refs.VisibleEnd(SearchRowKinds, "s.node_kind", "s.node_id", true, "$5")

var relatedTermRowOwn = `(coalesce(s.issue_key = $3, false)
         or ($4::uuid is not null and (
               (s.kind = 'document' and s.id = $4::uuid::text)
            or (s.kind = 'comment' and exists (select 1 from comments c
                                               where c.id = ` + store.CastableUUID("s.id") + ` and c.artifact_id = $4::uuid))
            or (s.kind = 'ask' and exists (select 1 from ` + askrows.Judged(askrows.ID, askrows.ArtifactID, askrows.BlockArtifactID) + ` k
                                           where k.id = ` + store.CastableUUID("s.id") + `
                                             and coalesce(k.artifact_id, k.block_artifact_id) = $4::uuid)))))`

const relatedTermRowWorded = `length(s.search) > 0`

var relatedTermCountsSQL = relatedTermCountsOf("", "", "")

var relatedTermShownCountsSQL = relatedTermCountsOf(relatedHiddenKeysOf("$6")+`,
`, `
       and not `+relatedUnseenMessageSQL("$6"), `
       and (not (s.kind = 'comment' and `+refs.StatusCommentAuthorSQL("s.author")+` and `+refs.ViewerHidesProjectsSQL("$6")+`
                 and (coalesce(s.search @@ (select h.query from hidden_keys h), false) or (select h.keyless from hidden_keys h)))
            or exists (select 1 from comments c where c.id = `+store.CastableUUID("s.id")+`
                         and `+searchStatusCommentVectorSQL(refs.StatusCommentCountedSQL("c.body", "$6"))+` @@ quote_literal(l.lexeme)::tsquery))`)

func relatedTermCountsOf(hidden, unseen, status string) string {
	return `
with ` + hidden + `total as materialized (
  select count(*)::int as items
    from search_items s
   where s.project_key = $2 and ` + relatedTermRowWorded + `
     and ` + relatedTermRowReadable + unseen + `
)
select null::text, t.items from total t
union all
select l.lexeme, (
  select count(*)::int from (
    select 1 from search_items s
     where s.search @@ quote_literal(l.lexeme)::tsquery and s.project_key = $2
       and ` + relatedTermRowReadable + unseen + `
       and not ` + relatedTermRowOwn + status + `
     limit (select least(greatest(` + strconv.Itoa(relatedCommonFloor) + `, t.items / 10), ` +
		strconv.Itoa(relatedMatchBudget) + `) + 1 from total t)) held)
  from unnest($1::text[]) l(lexeme)`
}

func relatedUnseenMessageSQL(viewer string) string {
	sees := `array(select jsonb_array_elements_text(` + viewer + `::jsonb->'sees'))`
	return `(s.kind = 'message' and ` + refs.ViewerHidesProjectsSQL(viewer) + ` and not coalesce(
            (s.target_project_keys <@ ` + sees + ` and array_position(s.target_project_keys, null) is null)
         or ('` + store.EveryProjectTarget + `' = any(s.target_project_keys) and ` + access.OpenClause(viewer) + ` and ` + access.EveryProjectClause(viewer) + `)
         or (s.target_project_keys is null and ` + access.OpenClause(viewer) + `), false))`
}

func relatedUnseenMessagesOf(viewer string) string {
	return `unseen_messages as materialized (
  select tsvector_to_array(s.search) as stored,
         exists (select 1 from held h where h.kind = s.kind and h.id = s.id) as held
    from search_items s
   where s.project_key = $2 and s.kind = 'message' and ` + relatedTermRowWorded + `
     and ` + relatedUnseenMessageSQL(viewer) + `
)`
}

func relatedHiddenKeysOf(viewer string) string {
	return `hidden_keys as materialized (
  select string_agg(quote_literal(k.lexeme), ' | ')::tsquery as query,
         coalesce(bool_or(k.lexeme is null), false) as keyless
    from projects p
    left join lateral unnest(tsvector_to_array(to_tsvector('english', p.key))) k (lexeme) on true
   where not ` + access.ProjectClause("p.key", viewer) + `
)`
}

func relatedUnreadRowsOf(viewer, seen string) string {
	notHeld := `not exists (select 1 from held h where h.kind = s.kind and h.id = s.id)`
	status := `select tsvector_to_array(s.search) as stored, c.body
    from search_items s
    join comments c on c.id = ` + store.CastableUUID("s.id") + `
   where s.project_key = $2 and s.kind = 'comment' and ` + relatedTermRowWorded + `
     and s.author->>'id' = ` + store.QuoteLiteral(contracts.DispatchStatusCommentActor) + `
     and ` + refs.StatusCommentAuthorSQL("s.author") + ` and ` + refs.ViewerHidesProjectsSQL(viewer) + `
     and ` + refs.VisibleEnd(SearchRowKinds, "s.node_kind", "s.node_id", true, seen) + `
     and ` + notHeld
	picked := `cardinality(` + relatedTermPickedOf("tsvector_to_array(s.search)") + `) > 0`
	return `unread as materialized (
  ` + status + `
     and s.search @@ (select h.query from hidden_keys h)
     and ` + picked + `
  union all
  ` + status + `
     and (select h.keyless from hidden_keys h)
     and not coalesce(s.search @@ (select h.query from hidden_keys h), false)
     and ` + picked + `
)`
}

var relatedTermReadOptions = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

func relatedTermPickedOf(lexemes string) string {
	const picked = `array_to_tsvector($1::text[])`
	return `tsvector_to_array(ts_delete(` + picked + `, tsvector_to_array(ts_delete(` + picked + `, ` + lexemes + `))))`
}

var relatedTermSetSQL = relatedTermSetOf("", "", "")

var relatedTermShownSetSQL = relatedTermSetOf(`,
`+relatedHiddenKeysOf("$6")+`,
`+relatedUnreadRowsOf("$6", "$5")+`,
`+relatedUnseenMessagesOf("$6"), `
  union all
  select u.lexeme, -1 from unread r cross join lateral unnest(`+relatedTermPickedOf("r.stored")+`) u (lexeme)
  union all
  select u.lexeme, 1 from unread r
   cross join lateral unnest(`+relatedTermPickedOf("tsvector_to_array("+searchStatusCommentVectorSQL(refs.StatusCommentCountedSQL("r.body", "$6"))+")")+`) u (lexeme)
   where r.body is not null
  union all
  select u.lexeme, -1 from unseen_messages m cross join lateral unnest(`+relatedTermPickedOf("m.stored")+`) u (lexeme)
   where not m.held`, ` - (select count(*)::int from unseen_messages)`)

func relatedTermSetOf(unread, changes, unseen string) string {
	return `
with kept as materialized (
  select not coalesce(p.listed, false) as answers,
         coalesce(p.items, 0) as items
    from (select $2::text as key) k left join search_word_projects p on p.project_key = k.key
),
held (kind, id) as (
  select 'issue', $3::text where $3::text <> ''
  union
  select 'document', a.id::text from artifacts a where a.issue_key = $3::text
  union
  select 'comment', c.id::text from comments c where c.issue_key = $3::text
  union
  select 'ask', k.id::text from ` + askrows.Judged(askrows.ID, askrows.IssueKey) + ` k where k.issue_key = $3::text
  union
  select 'message', m.id::text from messages m where m.issue_key = $3::text
  union
  select 'document', $4::uuid::text where $4::uuid is not null
  union
  select 'comment', c.id::text from comments c where c.artifact_id = $4::uuid
  union
  select 'ask', k.id::text from ` + askrows.Judged(askrows.ID, askrows.ArtifactID, askrows.BlockArtifactID, askrows.Anchor) + ` k
   where k.artifact_id = $4::uuid or coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid) = $4::uuid
),
owned as materialized (
  select ` + relatedTermPickedOf("tsvector_to_array(s.search)") + ` as held
    from held h join search_items s on s.kind = h.kind and s.id = h.id
   where s.project_key = $2 and ` + relatedTermRowOwn + `
)` + unread + `,
changed (lexeme, delta) as (
  select w.word, w.items from search_word_counts w where w.project_key = $2 and w.word = any($1::text[])
  union all
  select u.lexeme, -1 from owned r cross join lateral unnest(r.held) u (lexeme)` + changes + `
)
select null::text, case when k.answers then k.items` + unseen + ` end from kept k
union all
select c.lexeme, sum(c.delta)::int
  from changed c
 where (select k.answers from kept k)
 group by c.lexeme`
}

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

func (s *Server) PickRelatedTerms(
	ctx context.Context, q Queryer, project, text, title string, exclude relatedExclusion,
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
	items, df, err := readRelatedTermCounts(ctx, q, project, lexemes, exclude, who, viewer)
	if err != nil {
		return relatedTerms{}, err
	}
	for index := range candidates {
		candidates[index].DF = df[candidates[index].Lexeme]
	}
	return chooseRelatedTerms(candidates, items, drop), nil
}

func readRelatedTermCounts(
	ctx context.Context, q Queryer, project string, lexemes []string, exclude relatedExclusion,
	who model.Actor, viewer model.Viewer,
) (int, map[string]int, error) {
	if !viewer.Reads(project) {
		return 0, nil, nil
	}
	var items *int
	var df map[string]int
	err := weighRelatedTermsAsOwner(ctx, q, func(q store.Queryer) error {
		var err error
		items, df, err = queryRelatedTermSet(ctx, q, project, lexemes, exclude, who, viewer)
		return err
	})
	if err != nil {
		return 0, nil, err
	}
	return *items, df, nil
}

func weighRelatedTermsAsOwner(ctx context.Context, q Queryer, read func(store.Queryer) error) error {
	if tx, ok := q.(pgx.Tx); ok {
		return store.AsOwner(ctx, tx, store.OwnerWeighsRelatedTerms, func(tx pgx.Tx) error { return read(tx) })
	}
	return store.AsOwnerIn(ctx, q, store.OwnerWeighsRelatedTerms, read)
}

func queryRelatedTermSet(
	ctx context.Context, q store.Queryer, project string, lexemes []string, exclude relatedExclusion,
	who model.Actor, viewer model.Viewer,
) (*int, map[string]int, error) {
	arguments := []any{lexemes, project, exclude.issueKey, exclude.artifact()}
	withViewer := append(slices.Clone(arguments), refs.VisibilityArg(who), access.VisibilityArgument(viewer))
	set, counts, read := relatedTermSetSQL, relatedTermCountsSQL, arguments
	if !viewer.All {
		set, counts, read = relatedTermShownSetSQL, relatedTermShownCountsSQL, withViewer
	}
	items, df, err := queryRelatedTermCounts(ctx, q, set, append([]any{pgx.QueryExecModeCacheDescribe}, read...)...)
	if err != nil || items != nil {
		return items, df, err
	}
	return queryRelatedTermCounts(ctx, q, counts, withViewer...)
}

func queryRelatedTermCounts(ctx context.Context, q store.Queryer, statement string, arguments ...any) (*int, map[string]int, error) {
	rows, err := q.Query(ctx, statement, arguments...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var items *int
	df := make(map[string]int)
	for rows.Next() {
		var lexeme *string
		var count *int
		if err := rows.Scan(&lexeme, &count); err != nil {
			return nil, nil, err
		}
		if lexeme == nil {
			items = count
		} else {
			df[*lexeme] = *count
		}
	}
	return items, df, rows.Err()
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
