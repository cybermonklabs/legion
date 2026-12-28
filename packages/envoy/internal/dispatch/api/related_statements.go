package api

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	relatedMatchesSeen          = 5
	relatedKeywordSeen          = 14
	relatedKeywordExcludingSeen = 15
	relatedMeaningSeen          = 17
	relatedMeaningExcludingSeen = 18
)

var (
	relatedKeywordMatchesQuery = relatedMatchesQOpener(relatedMatchesSeen) + relatedTermWeights(3) +
		relatedKeywordMatches(relatedMatchesSeen) + `select kind, id, issue_key, written_at, r from keyword_matches`
	relatedKeywordQuery           = relatedKeywordStatementOf("", relatedKeywordSeen)
	relatedKeywordExcludingQuery  = relatedKeywordStatementOf(relatedExcludedOwners(relatedKeywordExcludingSeen-1), relatedKeywordExcludingSeen)
	relatedKeywordStatement       = relatedStatement{plain: relatedKeywordQuery, excluding: relatedKeywordExcludingQuery}
	relatedMeaningScopedStatement = relatedStatement{
		plain:     relatedMeaningStatementOf("", relatedMeaningSeen),
		excluding: relatedMeaningStatementOf(relatedExcludedOwners(relatedMeaningExcludingSeen-1), relatedMeaningExcludingSeen),
	}
)

func relatedKeywordStatementOf(exclude string, seen int) string {
	return relatedOpener(9, seen) +
		searchQueryBodyReading(relatedKeywordLegs, relatedFusedSQL, exclude, searchPresentTexts, "", relatedShortOfDepth(13), seen)
}

func relatedMeaningStatementOf(exclude string, seen int) string {
	return relatedOpener(12, seen) +
		buildSearchMeaningBody(relatedKeywordLegs, relatedFusedSQL, exclude, relatedShortOfDepth(16), seen, meaningOneProject, searchSince, 0)
}

// relatedShortOfDepth tells whether a kind of the parameter cut, whose matches were cut to those
// that can stand among its first $7 (reachableMatches), has fewer than $7 left: a match can be
// deleted, or lie with an excluded owner, and one that was cut would then take its place.
func relatedShortOfDepth(cut int) string {
	return fmt.Sprintf(`exists (select from unnest($%d::text[]) cut(kind)
                  where not exists (select from legs where legs.kind = cut.kind and legs.list = 'keyword' and legs.pos = $7))`, cut)
}

func relatedOpener(matches, seen int) string {
	return relatedQOpener(seen) + fmt.Sprintf(`keyword_matches as materialized (
  select m.kind, m.id, m.written_at, m.r
    from unnest($%d::text[], $%d::text[], $%d::timestamptz[], $%d::float8[]) m(kind, id, written_at, r)
),
`, matches, matches+1, matches+2, matches+3)
}

func relatedMatchesQOpener(seen int) string {
	return fmt.Sprintf(`
with q as (select $1::tsquery as tsq, $%d::jsonb as viewer),
`, seen+1)
}

func relatedKeywordMatches(seen int) string {
	return `keyword_matches as (
  select s.kind, s.id, s.issue_key, s.written_at, s.c as r
    from (` + relatedKeywordCoordination() + `) s, q
   where ` + searchBM25OwnerFilter(searchOneProject, searchViewer) + `
     and ` + refs.VisibleEnd(searchRowKinds, "s.node_kind", "s.node_id", true, searchParam(seen)) + `
)
`
}

func relatedKeywordCoordination() string {
	return `select s.kind, s.id, s.issue_key, s.written_at, s.node_kind, s.node_id, sum(w.idf order by w.at) as c
      from term_weights w
     cross join lateral (select s.kind, s.id, s.issue_key, s.written_at, s.node_kind, s.node_id from search_items s
                          where s.search @@ w.tq and ` + searchOneProject.of("s.project_key") + relatedRawStatusCommentExclusion + `
                         offset 0) s
     group by s.kind, s.id, s.issue_key, s.written_at, s.node_kind, s.node_id
    union all
    select s.kind, s.id, s.issue_key, s.written_at, s.node_kind, s.node_id, sum(w.idf order by w.at)
      from (select c.id, c.body from public.comments c
             where ` + searchStatusProjectFilterSQL(searchViewer) + `
               and c.deleted_at is null and ` + searchStatusCommentAuthorSQL("c.author") + `
            offset 0) c
     cross join lateral (select status_item.* from search_items status_item
                          where status_item.kind = 'comment' and status_item.id = c.id::text
                         offset 0) s
     cross join lateral (select ` + searchStatusCommentVectorSQL(searchStatusProjectedBodySQL("c.body", searchViewer)) + ` as search
                         offset 0) projected
      join term_weights w on projected.search @@ w.tq
     where ` + searchOneProject.of("s.project_key") + `
     group by s.kind, s.id, s.issue_key, s.written_at, s.node_kind, s.node_id
    offset 0`
}

var relatedRawStatusCommentExclusion = `
       and not (s.kind = 'comment' and ` + searchBM25StatusComment(searchViewer) + `)`

var relatedKeywordLegs = `
  select 'issue' as kind, 'keyword' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, s.r
    from keyword_matches s
    join issues i on i.key = s.id
   where s.kind = 'issue'
  union all
  select 'document', 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, s.written_at),
         false, s.r
    from keyword_matches s
    join artifacts a on a.id = ` + store.CastableUUID("s.id") + `
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
   where s.kind = 'document' and a.kind = 'doc'
     and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
  union all
  select 'comment', 'keyword', c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, s.r
    from keyword_matches s
    join comments c on c.id = ` + store.CastableUUID("s.id") + `
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key
   where s.kind = 'comment' and c.deleted_at is null
  union all
  select 'ask', 'keyword', k.issue_key, case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) else null::uuid end,
         coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `), k.id::text, ` + askBlockNodeSQL + `,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name, coalesce(i.updated_at, k.created_at),
         false, s.r
    from keyword_matches s
    join asks k on k.id = ` + store.CastableUUID("s.id") + `
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key
   where s.kind = 'ask'
  union all
  select 'message', 'keyword', m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, s.r
    from keyword_matches s
    join messages m on m.id = ` + store.CastableUUID("s.id") + `
    join issues i on i.key = m.issue_key
   where s.kind = 'message' and m.deleted_at is null`

type relatedStatement struct {
	plain     string
	excluding string
}

func relatedTermWeights(lexemes int) string {
	return fmt.Sprintf(`term_weights as materialized (
  select quote_literal(w.lexeme)::tsquery as tq, w.idf, w.at from unnest($%d::text[], $%d::float8[]) with ordinality w(lexeme, idf, at)
),
`, lexemes, lexemes+1)
}

const relatedFusedSQL = `fused as (
  select kind, id, bool_or(own) as own_lead, sum(1.0 / ($8 + pos)) as score
    from legs group by kind, id
),
`
