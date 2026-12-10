package api

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// This file holds the statements of R1 as main writes them, copied from the text this change
// replaces: their document arm reads each document's latest version through a lateral join over
// artifact_versions and tests `v.search @@ q.tsq` there. They are the oracle of the equality
// tests in document_search_test.go, which run each statement beside the package's own and
// compare the rows.
//
// Every piece is a literal copy, including the pieces this change does not touch (the fused
// score, searchPageAndTailSQL, the meaning CTEs, relatedCoordinationRank) and the three
// expressions the package builds in Go (store.CastableUUID's cast, askBlockNodeSQL and
// askSearchTextOf), so that nothing of the oracle is built from the package's own helpers: an
// oracle sharing a helper with the statement under test changes with it, and the comparison then
// holds nothing. The cost is that an edit to a part of these statements this change leaves alone
// has to be copied here too,
// which is what the equality tests report when it is not - INFRA-1042's one scored list across
// the kinds (mainFusedSQL for search and mainRelatedFusedSQL for the related-item check,
// ts_rank_cd's normalisation flag, a page that names no kind) and this change's text of an ask
// hit, its answer read from the ask's node (askSearchTextOf), are
// copied below for exactly that reason, so the only thing these statements still answer
// differently by is their document arm.
//
// INFRA-370 is such an edit, and two of its three parts are copied here. Every keyword arm now
// carries two more columns, window_id and covers; a keyword arm matched no window and has
// nothing to put in them, so main's arms carry them as nulls, for the column shape alone. The
// page names one output column more, the block a meaning hit matched, which the package computes
// in a lateral over covers; what stands in its place here is a literal null, which is that
// column's own value for every row this file's statements can produce, and is argued where it
// is written.
//
// The third part could not be copied. Meaning search itself moved from one vector per item to
// one per window of neighbouring blocks (migration 20261102233625), and this release's indexers
// write the window kinds and delete the whole-text rows main's meaning arms read. Four of
// mainSearchQueryMeaningBody's five arms therefore find nothing at all over this release's rows,
// so a meaning statement built from it decides nothing: it would hold a working statement
// against a blind one. The equality test's two meaning cases run against main's meaning
// statements as main ran them at 497581c7 instead (mainAt4975SearchQueryMeaningScoped and
// mainAt4975RelatedMeaningScopedQuery, search_oracle_test.go), which read the windows and are
// written out whole, so no line of either moves with the package's own text.
// mainSearchQueryMeaningBody is kept for the timing harness, which measures it on a database at
// the schema before this release, where it is still the text that ran.

// mainSearchKeywordLegs is main's searchKeywordLegs: the five-kind keyword union whose document
// arm this change moves to document_search. That arm is a named piece of its own
// (mainDocumentKeywordLeg), the side the measurement holds this change's arm against.
//
// Each arm carries window_id and covers as nulls, which main's arms did not: INFRA-370 added the
// two columns to every arm of both unions, and a keyword arm has nothing to put in them.
// mainSearchQueryMeaningBody's meaning arms carry the same two nulls, so its union keeps one
// column shape. Nothing reads either column out of a keyword row.
//
// The issue arm's own column reads q.own_keys, the array INFRA-1042 made of main's scalar
// own_key: main's two openers below bind it as the one key, or the none, that main's own_key
// was, and `= any(<one key>)` is main's `= <that key>` row for row.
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

// mainDocumentKeywordLeg is main's document arm alone, the before side of the one arm this
// change rewrote: it tests `v.search @@ q.tsq` against each document's latest version through a
// lateral over artifact_versions, which no index can answer. Like the arm that replaces it, the
// text carries no newline of its own at either end.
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

// mainSearchKeywordLegsSQL is main's searchKeywordLegsSQL, those legs ranked by ts_rank_cd with
// INFRA-1042's length normalisation (32).
var mainSearchKeywordLegsSQL = mainSearchKeywordLegs(func(searchColumn string) string {
	return "ts_rank_cd(" + searchColumn + ", q.tsq, 32)"
})

// mainSearchPageAndTailSQL is main's searchPageAndTailSQL, which this change leaves as it is: its
// own lateral over artifact_versions reads the page's documents' markdown for the snippet, and
// tests no tsquery.
//
// Some output columns are not main's. Where the package's page names the block a meaning hit
// matched (hit.block_id, INFRA-370), this writes a literal null. The package computes that column
// in a lateral over r.covers, and no row either body here hands this page carries any: a keyword
// leg writes null for covers, and so do main's meaning arms, which know no windows. unnest of no
// covers is no row, so the package's own lateral answers null for every one of those rows too.
// The null written here is therefore that column's own value rather than a stand-in, and the
// lateral's twenty-five lines are not copied into a place where they could only ever answer
// null. The statements whose rows can carry covers are this release's own meaning ones, and
// they are held against main's meaning statements as search_oracle_test.go freezes them, whose
// page carries that lateral. The others are the text the headline is cut from, which the package
// selects beside the headline for the snippet's reading (pmdoc.SearchSnippet), copied here as the
// package writes it, a lateral the headline reads too, since its value is a row's own, and the
// hit's sentinel pair and whether it is free, written as mainHeadlineColumns says.
//
// The last two output columns are not main's either: where the headline's window cut the text it
// was read out of (cut_start, cut_end), which the package's page measures beside the headline.
// They are no part of the document arm this oracle is about, and what they answer is what the
// headline and the text answer, which both sides compute alike; so the laterals that measure them
// are copied here letter for letter, the excerpt and the headline among them, rather than the
// comparison taught to read past two columns. search_oracle_test.go's page tails copy them too.
// The package reads the pair's is_free beside them, which for these texts, holding no
// private-use character, is whether the excerpt is there at all, and so changes no answer.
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
       %s,
       case when length(located.words) > 0 and located.at > 0 then excerpt.start > 1
            else (excerpt.start = 1 and edge.before !~ '[[:alnum:]]') is not true end as cut_start,
       case when length(located.words) > 0 and located.at > 0 then excerpt.start + 4000 <= length(txt.text)
            else (excerpt.start + 4000 > length(txt.text) and edge.after !~ '[[:alnum:]]') is not true end as cut_end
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
    offset 0
  ) txt on true
  left join lateral (
    select cut.start, search_text(substr(txt.text, cut.start, 4000)) as text
      from (select greatest(1, coalesce(nullif(case when q.term <> '' then strpos(lower(txt.text), lower(q.term)) end, 0), 1) - 1500) as start
            offset 0) cut
    offset 0
  ) excerpt on true
  left join lateral (
    select ts_headline('english', excerpt.text, q.tsq,
             'StartSel=' || U&'\E000' || ', StopSel=' || U&'\E001' || ', ' || $5) as headline
    offset 0
  ) hl on true
  left join lateral (
    select shown.words, strpos(excerpt.text, shown.words) as at
      from (select replace(replace(hl.headline, E'\uE000', ''), E'\uE001', '') as words) shown
    offset 0
  ) located on true
  left join lateral (
    select left(printed.text, printed.at - 1) as before, substr(printed.text, printed.at + length(located.words)) as after
      from (select whole.text, strpos(whole.text, located.words) as at
              from (select ts_headline('english', excerpt.text, $$' '$$::tsquery, 'MaxWords=1000000, MinWords=999999, MaxFragments=1') as text
                    offset 0) whole) printed
     where length(located.words) > 0 and located.at = 0 and printed.at > 0
  ) edge on true
 order by r.score desc, r.updated_at desc, r.id
`, legsSource, mainHeadlineColumns)
}

// mainSearchQOpener is main's searchQOpener, its own_key as the one-key array the legs above
// read (`= any(array[k])` is `= k`).
const mainSearchQOpener = `
with q as (select websearch_to_tsquery('english', $1) as tsq, $4::text as term, array[upper(btrim($1))]::text[] as own_keys),
`

// mainFusedSQL is main's fused CTE for search's own statement: the weighted sum of the legs'
// scores, searchFusedSQL's numbers written out.
const mainFusedSQL = `fused as (
  select kind, id,
         sum(case list when 'keyword' then 1 * r else 0.4 * r end) / ($8 + 1)
           + case when bool_or(own) then 1 else 0 end as score
    from legs group by kind, id
),
`

// mainRelatedFusedSQL is main's fused CTE for the related-item check's two statements:
// relatedFusedSQL's reciprocal rank fusion written out. The check's keyword leg is ranked by a
// sum of idf, which the weighted sum above cannot weigh against a cosine, so copying that sum
// here instead would hold the check's statement against an oracle scoring its rows by something
// the check does not run.
const mainRelatedFusedSQL = `fused as (
  select kind, id, bool_or(own) as own_lead, sum(1.0 / ($8 + pos)) as score
    from legs group by kind, id
),
`

// mainSearchQueryBody is main's searchQueryBody, over the fused CTE its caller scores with
// (mainFusedSQL for search's own statement, mainRelatedFusedSQL for the related-item check's),
// as the package's own searchQueryBody takes one.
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

// mainSearchQueryMeaningBody is main's searchQueryMeaningBody. Its four non-issue arms read the
// whole-text embedding kinds ('document', 'comment', 'ask', 'message'), which this release's
// indexers no longer write and delete as each owner gains a window (migration 20261102233625),
// so those four answer nothing at all over this release's rows. That is why the equality test
// holds its two meaning statements against main's meaning statements of 497581c7
// (search_oracle_test.go) rather than against this text, and why this text is left here for the
// timing harness alone, which measures it on a database at the schema before this release.
//
// Its meaning arms carry window_id and covers as nulls for the reason mainSearchKeywordLegs' arms
// do: the keyword legs this body unions carry them, and a union's arms need one column shape.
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

// mainRelatedQOpener is main's relatedQOpener, its own_key as the empty array the legs above
// read: main's empty string matched no issue's key, and neither does an array of none.
const mainRelatedQOpener = `
with q as (select $1::tsquery as tsq, $4::text as term, '{}'::text[] as own_keys),
`

// mainRelatedTermWeights is main's relatedTermWeights.
func mainRelatedTermWeights(lexemes int) string {
	return fmt.Sprintf(`term_weights as (
  select quote_literal(w.lexeme)::tsquery as tq, w.idf from unnest($%d::text[], $%d::float8[]) w(lexeme, idf)
),
`, lexemes, lexemes+1)
}

// mainRelatedCoordinationRank is main's relatedCoordinationRank.
func mainRelatedCoordinationRank(searchColumn string) string {
	return "((select sum(w.idf) from term_weights w where " + searchColumn + " @@ w.tq) + 0.001 * ts_rank_cd(" + searchColumn + ", q.tsq, 32))"
}

// The whole statements of R1 the bodies above make. Main's two keyword statements are the oracle
// of the equality test's keyword cases, as mainRelatedProbeSQL is of its probe case; the two
// meaning statements are the timing harness's alone, for the reason given at the top of this
// file.
var (
	mainSearchQuery        = mainSearchQOpener + mainSearchQueryBody(mainSearchKeywordLegsSQL, mainFusedSQL)
	mainSearchQueryMeaning = mainSearchQOpener + mainSearchQueryMeaningBody(mainSearchKeywordLegsSQL)
	mainRelatedKeywordLegs = mainSearchKeywordLegs(mainRelatedCoordinationRank)
	// mainRelatedDocumentKeywordLeg is the document arm of those legs alone, the before side the
	// measurement holds relatedDocumentKeywordLeg against.
	mainRelatedDocumentKeywordLeg = mainDocumentKeywordLeg(mainRelatedCoordinationRank)
	mainRelatedKeywordQuery       = mainRelatedQOpener + mainRelatedTermWeights(9) + mainSearchQueryBody(mainRelatedKeywordLegs, mainRelatedFusedSQL)
	mainRelatedMeaningQuery       = mainRelatedQOpener + mainRelatedTermWeights(12) + mainSearchQueryMeaningBody(mainRelatedKeywordLegs)
)

// mainRelatedProbeSQL is main's relatedProbeSQL, the fifth statement of R1.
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

// pairVectorSQL is a vector of embed.Dimension as SQL, built as angledVector builds one in Go: a
// unit vector holding similarity at the 1-based position axis and the rest of its length at the
// position other, above axis, so that its cosine with the unit vector of axis is similarity. Each
// argument is an SQL expression, similarity a number between 0 and 1. A fixture writes a corpus's
// vectors with it in one statement, where a vector built in Go would be a parameter of its own
// per row.
func pairVectorSQL(axis, other, similarity string) string {
	return fmt.Sprintf(`('[' || repeat('0,', (%[1]s) - 1) || ((%[3]s)::float8)::text
	        || ',' || repeat('0,', (%[2]s) - (%[1]s) - 1) || sqrt(1 - ((%[3]s)::float8) ^ 2)::text
	        || repeat(',0', %[4]d - (%[2]s)) || ']')::vector`, axis, other, similarity, embed.Dimension)
}
