package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func mainSearchKeywordLegs(rank func(searchColumn string) string) string {
	return `
  select 'issue' as kind, 'keyword' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         i.key = any(q.own_keys) as own, ` + rank("i.search") + ` as r
    from issues i, q where i.search @@ q.tsq and ($2 = '' or i.project_key = $2)
  union all
` + mainDocumentKeywordLeg(rank) + `
  union all
  select 'comment' as kind, 'keyword', c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, ` + rank("c.search") + `
    from comments c
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where c.search @@ q.tsq and ($2 = '' or coalesce(i.project_key, p.key) = $2)
  union all
  select 'ask' as kind, 'keyword', k.issue_key, case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) else null::uuid end,
         coalesce(k.artifact_id, k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end)), k.id::text, case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name, coalesce(i.updated_at, k.created_at),
         false, ` + rank("k.search") + `
    from asks k
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where k.search @@ q.tsq and ($2 = '' or coalesce(i.project_key, p.key) = $2)
  union all
  select 'message' as kind, 'keyword', m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, ` + rank("m.search") + `
    from messages m join issues i on i.key = m.issue_key, q
   where m.search @@ q.tsq and ($2 = '' or i.project_key = $2)`
}

func mainDocumentKeywordLeg(rank func(searchColumn string) string) string {
	return `  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ` + rank("v.search") + `
    from artifacts a
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
    join lateral (select v.search, v.created_at from artifact_versions v
                  where v.artifact_id = a.id order by v.number desc limit 1) v on true, q
   where a.kind = 'doc' and v.search @@ q.tsq and ($2 = '' or p.key = $2)`
}

var mainSearchKeywordLegsSQL = mainSearchKeywordLegs(func(searchColumn string) string {
	return "ts_rank_cd(" + searchColumn + ", q.tsq, 32)"
})

func mainSearchPageAndTailSQL(legsSource string) string {
	return fmt.Sprintf(`page as (
  select l.*, f.score
    from %s l join fused f using (kind, id)
   order by f.score desc, l.updated_at desc, l.id
   limit $3 offset $6
)
select t.total, t.reachable, r.kind, case when r.owner_artifact_id is null then 'issue' else 'document' end,
       r.issue_key, r.issue_title, r.issue_status,
       r.owner_project, r.owner_slug, r.owner_artifact_id::text, r.owner_name,
       ar.slug, ar.name, coalesce(ar.is_primary, false), r.id, r.block_id, null::text, r.score::float8,
       %s
  from totals t cross join q
  left join (page r left join artifacts ar on ar.id = r.artifact_id) on true
  -- Mirrors the kind arms in kinds above (issue/document/comment/ask/message -> table and text
  -- column); the two must stay in sync. issue reuses r.issue_title, already carried from the
  -- same issues row by kinds, rather than re-reading it. ask reads the text its search vector is
  -- built from (asks_search: the question, then ask_search_suffix's option labels and
  -- descriptions, answer text and selected labels), so its snippet shows what the query matched,
  -- with the answer read from the ask's node (askSearchTextOf, which says why the vector is the
  -- row's).
  left join lateral (
    select case r.kind
      when 'issue' then r.issue_title
      when 'document' then (select v.markdown from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1) -- re-resolves the latest version kinds already found once; accepted, bounded by the page size
      when 'comment' then (select c.body from comments c where c.id = r.id::uuid)
      when 'ask' then (select k.question || ' ' || ask_search_suffix(k.options,
          case when k.node_kind is null then k.answer
               when (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
                       from graph_tuples t
                       where t.from_kind = 'ask' and t.from_id = k.id::text and t.kind = 'answer_state' and t.to_kind = 'value'
                       order by t.kind, t.seq desc) f where f.asserted offset 0) = 'answered'
               then jsonb_build_object(
                 'text', (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
                       from graph_tuples t
                       where t.from_kind = 'ask' and t.from_id = k.id::text and t.kind = 'answer' and t.to_kind = 'value'
                       order by t.kind, t.seq desc) f where f.asserted offset 0),
                 'selected', ((select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
                       from graph_tuples t
                       where t.from_kind = 'ask' and t.from_id = k.id::text and t.kind = 'selected' and t.to_kind = 'value'
                       order by t.kind, t.seq desc) f where f.asserted offset 0))::jsonb) end)
        from asks k where k.id = r.id::uuid)
      when 'message' then (select m.body from messages m where m.id = r.id::uuid)
    end as text
  ) txt on true
  left join lateral (
    select search_text(case when q.term <> '' and strpos(lower(txt.text), lower(q.term)) > 0
             then substr(txt.text, greatest(1, strpos(lower(txt.text), lower(q.term)) - 1500), 4000)
             else left(txt.text, 4000) end) as text
  ) src on true
 order by r.score desc, r.updated_at desc, r.id
`, legsSource, mainHeadlineColumns)
}

const mainSearchQOpener = `
with q as (select websearch_to_tsquery('english', $1) as tsq, $4::text as term, array[upper(btrim($1))]::text[] as own_keys),
`

const mainFusedSQL = `fused as (
  select kind, id,
         sum(case list when 'keyword' then 1 * r else 0.4 * r end) / ($8 + 1)
           + case when bool_or(own) then 1 else 0 end as score
    from legs group by kind, id
),
`

const mainRelatedFusedSQL = `fused as (
  select kind, id, bool_or(own) as own_lead, sum(1.0 / ($8 + pos)) as score
    from legs group by kind, id
),
`

func mainSearchQueryBody(keywordLegs, fused string) string {
	return `kinds as (` + keywordLegs + `
),
ranked as (
  select *, row_number() over (partition by kind order by own desc, r desc, updated_at desc, id) as pos,
         count(*) over (partition by kind) as matches
    from kinds
),
legs as (
  select * from ranked where pos <= $7
),
` + fused + `totals as (
  select (select coalesce(sum(matches), 0) from (select max(matches) as matches from legs group by kind) each_kind) as total,
         (select count(*) from fused) as reachable
),
` + mainSearchPageAndTailSQL("legs")
}

func mainSearchQueryMeaningBody(keywordLegs string) string {
	return `meaning_issue_candidates as (
  select i.key as issue_key, i.key as id, i.title as issue_title, i.status as issue_status, i.updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join issues i on i.key = e.id
   where e.kind = 'issue' and e.embedding is not null and e.model = $11 and ($2 = '' or i.project_key = $2)
   order by e.embedding <=> $9::vector
   limit $7
),
meaning_issue as (
  select 'issue' as kind, 'meaning' as list, issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         issue_title, issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, updated_at,
         false as own, r
    from meaning_issue_candidates where r >= $10
),
meaning_document_candidates as (
  select a.issue_key, a.id, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, v.created_at) as updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join artifacts a on a.id::text = e.id
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
    join lateral (select created_at from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) v on true
   where e.kind = 'document' and a.kind = 'doc' and e.embedding is not null and e.model = $11 and ($2 = '' or p.key = $2)
   order by e.embedding <=> $9::vector
   limit $7
),
meaning_document as (
  select 'document' as kind, 'meaning' as list, issue_key, case when issue_key is null then id else null::uuid end, id, id::text, null::text,
         null::text, null::text[],
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, r
    from meaning_document_candidates where r >= $10
),
meaning_comment_candidates as (
  select c.issue_key, c.artifact_id, c.anchor, c.id, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, c.created_at) as updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join comments c on c.id::text = e.id
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key
   where e.kind = 'comment' and e.embedding is not null and e.model = $11 and ($2 = '' or coalesce(i.project_key, p.key) = $2)
   order by e.embedding <=> $9::vector
   limit $7
),
meaning_comment as (
  select 'comment' as kind, 'meaning' as list, issue_key, artifact_id, coalesce(artifact_id, (anchor->>'artifact_id')::uuid), id::text, null::text,
         null::text, null::text[],
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, r
    from meaning_comment_candidates where r >= $10
),
meaning_ask_candidates as (
  select k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor, k.id, case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end as block_id, i.title as issue_title, i.status as issue_status,
         p.key as owner_project, a.slug as owner_slug, a.name as owner_name, coalesce(i.updated_at, k.created_at) as updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join asks k on k.id::text = e.id
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key
   where e.kind = 'ask' and e.embedding is not null and e.model = $11 and ($2 = '' or coalesce(i.project_key, p.key) = $2)
   order by e.embedding <=> $9::vector
   limit $7
),
meaning_ask as (
  select 'ask' as kind, 'meaning' as list, issue_key, case when issue_key is null then coalesce(artifact_id, block_artifact_id) else null::uuid end,
         coalesce(artifact_id, block_artifact_id, (case when pg_input_is_valid(anchor->>'artifact_id', 'uuid') then (anchor->>'artifact_id')::uuid end)), id::text, block_id,
         null::text, null::text[],
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, r
    from meaning_ask_candidates where r >= $10
),
meaning_message_candidates as (
  select m.issue_key, m.id, i.title as issue_title, i.status as issue_status, i.updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join messages m on m.id::text = e.id
    join issues i on i.key = m.issue_key
   where e.kind = 'message' and e.embedding is not null and e.model = $11 and ($2 = '' or i.project_key = $2)
   order by e.embedding <=> $9::vector
   limit $7
),
meaning_message as (
  select 'message' as kind, 'meaning' as list, issue_key, null::uuid, null::uuid, id::text, null::text,
         null::text, null::text[],
         issue_title, issue_status, null::text, null::text, null::text, updated_at,
         false, r
    from meaning_message_candidates where r >= $10
),
kinds as (` + keywordLegs + `
  union all select * from meaning_issue
  union all select * from meaning_document
  union all select * from meaning_comment
  union all select * from meaning_ask
  union all select * from meaning_message
),
ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds
),
legs as (
  select * from ranked where pos <= $7
),
fused as (
  select kind, id,
         sum(case list when 'keyword' then 1 * r else 0.4 * r end) / ($8 + 1)
           + case when bool_or(own) then 1 else 0 end as score
    from legs group by kind, id
),
legs_unique as (
  select distinct on (kind, id) kind, issue_key, owner_artifact_id, artifact_id, id, block_id,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at
    from legs
   order by kind, id
),
totals as (
  select (select count(*) from (select distinct kind, id from kinds) u) as total,
         (select count(*) from fused) as reachable
),
` + mainSearchPageAndTailSQL("legs_unique")
}

const mainRelatedQOpener = `
with q as (select $1::tsquery as tsq, $4::text as term, '{}'::text[] as own_keys),
`

func mainRelatedTermWeights(lexemes int) string {
	return fmt.Sprintf(`term_weights as (
  select quote_literal(w.lexeme)::tsquery as tq, w.idf from unnest($%d::text[], $%d::float8[]) w(lexeme, idf)
),
`, lexemes, lexemes+1)
}

func mainRelatedCoordinationRank(searchColumn string) string {
	return "((select sum(w.idf) from term_weights w where " + searchColumn + " @@ w.tq) + 0.001 * ts_rank_cd(" + searchColumn + ", q.tsq, 32))"
}

var (
	mainSearchQuery               = mainSearchQOpener + mainSearchQueryBody(mainSearchKeywordLegsSQL, mainFusedSQL)
	mainSearchQueryMeaning        = mainSearchQOpener + mainSearchQueryMeaningBody(mainSearchKeywordLegsSQL)
	mainRelatedKeywordLegs        = mainSearchKeywordLegs(mainRelatedCoordinationRank)
	mainRelatedDocumentKeywordLeg = mainDocumentKeywordLeg(mainRelatedCoordinationRank)
	mainRelatedKeywordQuery       = mainRelatedQOpener + mainRelatedTermWeights(9) + mainSearchQueryBody(mainRelatedKeywordLegs, mainRelatedFusedSQL)
	mainRelatedMeaningQuery       = mainRelatedQOpener + mainRelatedTermWeights(12) + mainSearchQueryMeaningBody(mainRelatedKeywordLegs)
)

const mainRelatedProbeSQL = `
with probe as (
  select l.lexeme, quote_literal(l.lexeme)::tsquery as tq from unnest($2::text[]) l(lexeme)
),
any_probe as (
  select string_agg(quote_literal(lexeme), ' | ')::tsquery as tq from probe
),
document_hits as (
  select distinct u.lexeme
    from artifacts a
    join lateral (select v.search from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) v on true
    cross join any_probe
    cross join lateral unnest(v.search) u
   where a.kind = 'doc' and a.project_key = $1
     and a.issue_key is distinct from $3 and a.id is distinct from $4::uuid
     and v.search @@ any_probe.tq and u.lexeme = any($2::text[])
)
select p.lexeme from probe p
 where exists (select 1 from issues i where i.search @@ p.tq and i.project_key = $1 and i.key <> $3)
    or exists (select 1 from document_hits d where d.lexeme = p.lexeme)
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

var meaningDocumentDateBase = time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC)

const meaningDocumentDateWord = "heron"

type meaningDocumentDateFixture struct {
	database              *store.Store
	embedder              *fakeEmbedder
	project, otherProject string
	issueKey              string
	since                 time.Time
	documents             []meaningDocumentDateDocument
}

type meaningDocumentDateDocument struct {
	id, project    string
	issueUpdatedAt *time.Time
	versions       []time.Time
}

func newMeaningDocumentDateFixture(t *testing.T) meaningDocumentDateFixture {
	t.Helper()
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	fixture := meaningDocumentDateFixture{
		database: database, embedder: embedder, project: "MARSH", otherProject: "DELTA", issueKey: "MARSH-1",
		since: meaningDocumentDateBase.Add(18*24*time.Hour + 12*time.Hour),
	}
	createTestProject(t, handler, fixture.project, fixture.otherProject)
	ctx := context.Background()
	for _, step := range []struct {
		what, statement string
		arguments       []any
	}{
		{"the issues", `
			insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at)
			select $1::text || '-' || n, $1::text, n, 'Heron survey ' || n, case when n % 2 = 0 then 'done' else 'todo' end,
			       '{"kind":"user","id":"alice"}', lpad(n::text, 20, '0'),
			       $2::timestamptz, $2::timestamptz + make_interval(days => n)
			from generate_series(1, 6) n
		`, []any{fixture.project, meaningDocumentDateBase}},
		{"the documents", `
			insert into artifacts (project_key, issue_key, slug, name, kind, created_by)
			select case when n <= 10 then $1::text else $2::text end, case when n <= 6 then $1::text || '-' || n end,
			       'heron-notes-' || n, 'Heron notes ' || n || '.md', 'doc', '{"kind":"user","id":"alice"}'
			from generate_series(1, 12) n
		`, []any{fixture.project, fixture.otherProject}},
		{"their versions", `
			insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
			select a.id, v,
			       '# Heron notes ' || d.n || E'\n\n' || case when v = 3 then 'Heron counts at the marsh, sheet ' || d.n
			                                                  else 'Draft ' || v || ' of sheet ' || d.n end || E'.\n',
			       '[]', $1::timestamptz + make_interval(days => d.n + 5 * v)
			from artifacts a
			cross join lateral (select split_part(a.slug, '-', 3)::int as n) d
			cross join generate_series(1, 3) v
			where a.slug like 'heron-notes-%'
		`, []any{meaningDocumentDateBase}},
		{"their windows", `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
			select 'document_block', a.id::text || '#b' || w, 'Window b' || w || ' of ' || a.name,
			       md5(a.id::text || w), md5(a.id::text || w), $1,
			       ` + pairVectorSQL("1", "2 + 2 * d.n + w", "0.9 - 0.02 * d.n - 0.01 * w") + `,
			       now(), array['b' || w]
			from artifacts a
			cross join lateral (select split_part(a.slug, '-', 3)::int as n) d
			cross join generate_series(1, 2) w
			where a.slug like 'heron-notes-%'
		`, []any{embedder.Identity()}},
		{"the statistics", `analyze`, nil},
	} {
		if _, err := database.Pool.Exec(ctx, step.statement, step.arguments...); err != nil {
			t.Fatalf("write %s: %v", step.what, err)
		}
	}
	rows, err := database.Pool.Query(ctx, `
		select a.id::text, a.project_key, i.updated_at, array_agg(v.created_at order by v.number)
		from artifacts a
		left join issues i on i.key = a.issue_key
		join artifact_versions v on v.artifact_id = a.id
		where a.slug like 'heron-notes-%'
		group by a.id, a.project_key, i.updated_at`)
	if err != nil {
		t.Fatalf("read the documents back: %v", err)
	}
	defer rows.Close()
	straddled := 0
	for rows.Next() {
		var document meaningDocumentDateDocument
		if err := rows.Scan(&document.id, &document.project, &document.issueUpdatedAt, &document.versions); err != nil {
			t.Fatalf("scan a document: %v", err)
		}
		if newest := len(document.versions) - 1; newest > 0 && document.versions[newest-1].Before(fixture.since) && !document.versions[newest].Before(fixture.since) {
			straddled++
		}
		fixture.documents = append(fixture.documents, document)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the documents back: %v", err)
	}
	if len(fixture.documents) != 12 || straddled == 0 {
		t.Fatalf("the fixture holds %d documents, %d straddling since; want 12 and some", len(fixture.documents), straddled)
	}
	return fixture
}

func pairVectorSQL(axis, other, similarity string) string {
	return fmt.Sprintf(`('[' || repeat('0,', (%[1]s) - 1) || ((%[3]s)::float8)::text
	        || ',' || repeat('0,', (%[2]s) - (%[1]s) - 1) || sqrt(1 - ((%[3]s)::float8) ^ 2)::text
	        || repeat(',0', %[4]d - (%[2]s)) || ']')::vector`, axis, other, similarity, embed.Dimension)
}

func fullMeaningArmStatement(scope meaningProjectScope, kinds searchKinds) string {
	arms := kinds.candidateKinds()
	return searchQOpener(12, true) + searchMeaningArms(searchMeaningSeenParam, scope, searchSince, arms) +
		searchMeaningRankedPage(searchKeywordLegsSQL, searchFusedSQL, kinds.exclusion(), searchPresentTexts, "", searchMeaningSeenParam, arms)
}

func fullRelatedMeaningArmStatement(scope meaningProjectScope, excluding bool) string {
	seen, excluded := 14, ""
	if excluding {
		seen, excluded = 15, relatedExcludedOwners(14)
	}
	return relatedQOpener(seen) + relatedTermWeights(12) + searchMeaningArms(seen, scope, searchSince, 0) +
		searchMeaningRankedPage(relatedKeywordLegs, relatedFusedSQL, excluded, searchPresentTexts, "", seen, 0)
}

type meaningDocumentArmStatement struct {
	name, live, main         string
	mainArm                  string
	project                  string
	since                    *time.Time
	arguments, mainArguments []any
}

func (f meaningDocumentDateFixture) statements(t *testing.T) []meaningDocumentArmStatement {
	t.Helper()
	word := meaningDocumentDateWord
	related := func(project string, excluding bool) []any {
		arguments := slices.Concat(
			[]any{"'" + word + "'", project, suggestionSearchDepth, word, headlineOptions, 0, contracts.SearchKindDepth, searchFusionK},
			[]any{embed.Literal(queryVector()), searchMeaningFloor, f.embedder.Identity()},
			[]any{[]string{word}, []float64{2.5}})
		if excluding {
			arguments = append(arguments, []string{"issue:" + f.issueKey})
		}
		return append(arguments, documentSearchSeen()...)
	}
	var statements []meaningDocumentArmStatement
	for _, search := range []struct {
		name, main, mainArm string
		scope               meaningProjectScope
		projects            []string
	}{
		{"meaningEvery", mainAt4975SearchQueryMeaning, mainAt4975MeaningDocumentCandidates, meaningEveryProject, []string{""}},
		{"meaningScoped", mainAt4975SearchQueryMeaningScoped, mainAt4975MeaningDocumentCandidatesScoped, meaningOneProject, []string{f.project}},
		{"meaningJoined", mainAt4975SearchQueryMeaningJoined, mainAt4975MeaningDocumentCandidatesJoined, meaningOneProjectJoined, []string{"", f.project}},
	} {
		for _, project := range search.projects {
			for _, since := range []*time.Time{nil, &f.since} {
				name := search.name + ", every project"
				if project != "" {
					name = search.name + ", " + project
				}
				if since != nil {
					name += ", updated since"
				}
				parameters := searchParameters{text: word, project: project, limit: searchDefaultLimit, since: since, viewer: everyProjectViewer}
				arguments := searchMeaningQueryArguments(t.Context(), parameters, queryVector(), f.embedder.Identity())
				statements = append(statements, meaningDocumentArmStatement{
					name: name, live: fullMeaningArmStatement(search.scope, 0), main: search.main, mainArm: search.mainArm, project: project, since: since,
					arguments:     arguments,
					mainArguments: mainAt4975Arguments(arguments, true),
				})
			}
		}
	}
	for _, check := range []meaningDocumentArmStatement{
		{name: "relatedMeaningQuery", live: fullRelatedMeaningArmStatement(meaningEveryProject, false), main: mainAt4975RelatedMeaningQuery,
			arguments: related("", false)},
		{name: "relatedMeaningScopedQuery", live: fullRelatedMeaningArmStatement(meaningOneProject, false), main: mainAt4975RelatedMeaningScopedQuery,
			project: f.project, arguments: related(f.project, false)},
		{name: "relatedMeaningJoinedQuery", live: fullRelatedMeaningArmStatement(meaningOneProjectJoined, false), main: mainAt4975RelatedMeaningJoinedQuery,
			project: f.project, arguments: related(f.project, false)},
		{name: "relatedMeaningExcludingQuery", live: fullRelatedMeaningArmStatement(meaningEveryProject, true),
			main: mainAt4975RelatedMeaningExcludingQuery, arguments: related("", true)},
		{name: "relatedMeaningScopedExcludingQuery", live: fullRelatedMeaningArmStatement(meaningOneProject, true),
			main: mainAt4975RelatedMeaningScopedExcludingQuery, project: f.project, arguments: related(f.project, true)},
		{name: "relatedMeaningJoinedExcludingQuery", live: fullRelatedMeaningArmStatement(meaningOneProjectJoined, true),
			main: mainAt4975RelatedMeaningJoinedExcludingQuery, project: f.project, arguments: related(f.project, true)},
	} {
		check.mainArguments = withoutViewer(searchArgumentsWithoutOrigins(check.arguments))
		statements = append(statements, check)
	}
	return statements
}

type meaningDocumentArmRow struct {
	id, window string
	updatedAt  time.Time
	r          float64
}

const (
	meaningArmsStart        = "meaning_issue_candidates as ("
	meaningDocumentArmStart = "meaning_document_candidates as ("
	meaningDocumentArmEnd   = "\n),\nmeaning_document as ("
)

func meaningDocumentArmOf(t *testing.T, statement string) (opener, arm string) {
	t.Helper()
	arms := strings.Index(statement, meaningArmsStart)
	start := strings.Index(statement, meaningDocumentArmStart)
	if arms < 0 || start < arms {
		t.Fatalf("the statement holds no %q after its opener:\n%s", meaningDocumentArmStart, statement)
	}
	length := strings.Index(statement[start:], meaningDocumentArmEnd)
	if length < 0 {
		t.Fatalf("the statement's document arm is followed by no %q:\n%s", meaningDocumentArmEnd, statement)
	}
	return statement[:arms], statement[start : start+length+len("\n)")]
}

func meaningDocumentArmRows(t *testing.T, connection *pgxpool.Conn, statement, similarity string, arguments []any) []meaningDocumentArmRow {
	t.Helper()
	ctx := context.Background()
	opener, arm := meaningDocumentArmOf(t, statement)
	types, _ := statementLiterals(t, connection, statement, arguments)
	typed := make([]string, len(types))
	for index, name := range types {
		typed[index] = fmt.Sprintf("$%d::%s", index+1, name)
	}
	rows, err := connection.Query(ctx, opener+arm+",\nevery_parameter as (select "+strings.Join(typed, ", ")+")\n"+
		"select id::text, window_id, updated_at, "+similarity+" from meaning_document_candidates order by id, window_id", arguments...)
	if err != nil {
		t.Fatalf("run the meaning document arm alone: %v", err)
	}
	defer rows.Close()
	var read []meaningDocumentArmRow
	for rows.Next() {
		var row meaningDocumentArmRow
		if err := rows.Scan(&row.id, &row.window, &row.updatedAt, &row.r); err != nil {
			t.Fatalf("scan a row of the meaning document arm: %v", err)
		}
		row.updatedAt = row.updatedAt.UTC()
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the meaning document arm: %v", err)
	}
	return read
}

func (f meaningDocumentDateFixture) requireDocumentsAndDates(t *testing.T, rows []meaningDocumentArmRow, project string, since *time.Time) {
	t.Helper()
	answered := map[string][]meaningDocumentArmRow{}
	for _, row := range rows {
		answered[row.id] = append(answered[row.id], row)
	}
	for _, document := range f.documents {
		windows := answered[document.id]
		delete(answered, document.id)
		newest := document.versions[len(document.versions)-1]
		if project != "" && document.project != project || since != nil && newest.Before(*since) {
			if len(windows) > 0 {
				t.Errorf("the arm answered document %s of %s, newest version %s, which the project or updated_since leaves out: %v",
					document.id, document.project, newest, windows)
			}
			continue
		}
		if len(windows) != 2 {
			t.Errorf("the arm answered %d windows of document %s, want its two: %v", len(windows), document.id, windows)
		}
		want, whose := newest, "its newest version's created_at"
		if document.issueUpdatedAt != nil {
			want, whose = *document.issueUpdatedAt, "its issue's updated_at"
		}
		for _, window := range windows {
			if !window.updatedAt.Equal(want) {
				t.Errorf("the arm dated window %s %s, want %s, %s", window.window, window.updatedAt, want, whose)
			}
		}
	}
	for id, windows := range answered {
		t.Errorf("the arm answered %s, no document of the fixture: %v", id, windows)
	}
}

// TestTheMeaningDocumentArmAnswersMainsRowsAndDates compares the shared arm generator's rows,
// dates and complete weighted answers with the frozen statements for every scope and exclusion.
// Present-time statements mask this arm; separate tests check their actual mask and keyword hits.
func TestTheMeaningDocumentArmAnswersMainsRowsAndDates(t *testing.T) {
	t.Parallel()
	fixture := newMeaningDocumentDateFixture(t)
	ctx := context.Background()
	connection, err := fixture.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the arm's reads: %v", err)
	}
	defer connection.Release()

	for _, statement := range fixture.statements(t) {
		t.Run(statement.name, func(t *testing.T) {
			if statement.mainArm != "" {
				if _, arm := meaningDocumentArmOf(t, statement.main); arm != statement.mainArm {
					t.Fatalf("the arm cut from main's statement is not main's frozen arm:\n%s\nwant\n%s", arm, statement.mainArm)
				}
			}
			want := meaningDocumentArmRows(t, connection, statement.main, "r", statement.mainArguments)
			got := meaningDocumentArmRows(t, connection, statement.live, searchMeaningSimilarity, statement.arguments)
			if !slices.Equal(got, want) {
				t.Errorf("this build's meaning document arm answered\n%v\nwant main's\n%v", got, want)
			}
			fixture.requireDocumentsAndDates(t, got, statement.project, statement.since)

			settings := searchScanSettings(searchMeaningScan, searchStatementBound)
			wantAnswer := readStatementAnswer(t, ctx, fixture.database, statement.main, statement.mainArguments, settings)
			gotAnswer := readStatementAnswer(t, ctx, fixture.database, statement.live, statement.arguments, settings)
			if !slices.Equal(gotAnswer.uncapped, wantAnswer.rows) {
				t.Errorf("this build's statement answered\n%s\nwant main's\n%s", strings.Join(gotAnswer.uncapped, "\n"), strings.Join(wantAnswer.rows, "\n"))
			}
			answer := strings.Join(wantAnswer.rows, "\n")
			if !slices.ContainsFunc(fixture.documents, func(document meaningDocumentDateDocument) bool {
				return strings.Contains(answer, document.id)
			}) {
				t.Errorf("main's statement named no document of the fixture, so the comparison decided nothing:\n%s", answer)
			}
		})
	}
}
