package api

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	relatedMatchesSeen          = 5
	relatedKeywordSeen          = 13
	relatedKeywordExcludingSeen = 14
	relatedMeaningSeen          = 16
	relatedMeaningExcludingSeen = 17
)

var (
	relatedKeywordMatchesQuery = relatedMatchesQOpener(relatedMatchesSeen) + relatedTermWeights(3) +
		relatedKeywordMatches(relatedMatchesSeen) + `select kind, id, written_at, r from keyword_matches`
	relatedKeywordQuery          = relatedOpener(9, relatedKeywordSeen) + searchQueryBody(relatedKeywordLegs, relatedFusedSQL, "", relatedKeywordSeen)
	relatedKeywordExcludingQuery = relatedOpener(9, relatedKeywordExcludingSeen) +
		searchQueryBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(13), relatedKeywordExcludingSeen)
	relatedKeywordStatement      = relatedStatement{plain: relatedKeywordQuery, excluding: relatedKeywordExcludingQuery}
	relatedMeaningBoundStatement = relatedStatement{
		plain:     relatedMeaningBoundQuery("", relatedMeaningSeen),
		excluding: relatedMeaningBoundQuery(relatedExcludedOwners(16), relatedMeaningExcludingSeen),
	}
	relatedMeaningScopedBeforeFillStatement = relatedStatement{
		plain: relatedOpener(12, relatedMeaningSeen) +
			searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, "", relatedMeaningSeen, meaningOneProject, relatedMeaningVectors(relatedMeaningSeen)),
		excluding: relatedOpener(12, relatedMeaningExcludingSeen) +
			searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(16), relatedMeaningExcludingSeen, meaningOneProject, relatedMeaningVectors(relatedMeaningExcludingSeen)),
	}
	relatedMeaningJoinedBeforeFillStatement = relatedStatement{
		plain: relatedOpener(12, relatedMeaningSeen) +
			searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, "", relatedMeaningSeen, meaningOneProjectJoined, relatedMeaningVectors(relatedMeaningSeen)),
		excluding: relatedOpener(12, relatedMeaningExcludingSeen) +
			searchQueryMeaningBody(relatedKeywordLegs, relatedFusedSQL, relatedExcludedOwners(16), relatedMeaningExcludingSeen, meaningOneProjectJoined, relatedMeaningVectors(relatedMeaningExcludingSeen)),
	}
)

func relatedMeaningVectors(seen int) meaningVectorParams {
	return meaningVectorParams{first: seen + 4}
}

func relatedMeaningBoundQuery(exclude string, seen int) string {
	vectors := relatedMeaningVectors(seen)
	return relatedOpener(12, seen) + meaningArmsBoundSQL(vectors, vectors.noProject()+1, searchMeaningVectorArms) +
		searchMeaningRankedPageOver(relatedKeywordLegs, relatedFusedSQL, exclude, searchPresentTexts, "", seen, searchMeaningUnindexedKinds, searchOwnWindowLegs(0, seen, 0))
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
  select s.kind, s.id, s.written_at, s.c as r
    from (` + relatedKeywordCoordination() + `) s, q
   where ` + searchBM25OwnerFilter(searchOneProject, searchViewer) + `
     and ` + refs.VisibleEnd(searchRowKinds, "s.node_kind", "s.node_id", true, searchParam(seen)) + `
)
`
}

func relatedKeywordCoordination() string {
	return `select s.kind, s.id, s.written_at, s.node_kind, s.node_id, sum(w.idf order by w.at) as c
      from term_weights w
      join search_items s on s.search @@ w.tq
     where ` + searchOneProject.of("s.project_key") + relatedRawStatusCommentExclusion + `
     group by s.kind, s.id, s.written_at, s.node_kind, s.node_id
    union all
    select s.kind, s.id, s.written_at, s.node_kind, s.node_id, sum(w.idf order by w.at)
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
     group by s.kind, s.id, s.written_at, s.node_kind, s.node_id
    offset 0`
}

// relatedRawStatusCommentExclusion keeps a status comment's stored words from matching for a
// reader whose access hides issues the comment may name: relatedKeywordCoordination matches that
// reader's projection of the comment instead, as search does (searchBM25ReadSQL).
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
   where s.kind = 'comment'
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
   where s.kind = 'message'`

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
