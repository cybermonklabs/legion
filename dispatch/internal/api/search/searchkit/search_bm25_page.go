package searchkit

import (
	"fmt"
	"strings"

	askrows "github.com/cybermonklabs/legion/dispatch/internal/asks/rows"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/contracts"
)

func searchBM25NewestSQL(p searchBM25Params, kinds SearchKinds, label, filters, commentFilters string) string {
	var reads []string
	for index, kind := range SearchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		kindFilters := filters
		if kind == "comment" {
			kindFilters = commentFilters
		}
		if kind != "issue" {
			kindFilters += searchBM25WrittenIn(p, "s.written_at")
		}
		reads = append(reads, fmt.Sprintf(`(select %[1]s as list, s.kind, s.id, s.written_at, null::float8 as first, null::float8 as second
   from search_items s
  where s.kind = %[2]s and %[5]s and numnode(plainto_tsquery('english', $1)) = 0 and $3 <> ''%[3]s
  order by s.written_at desc, s.id
  limit %[4]d)`, store.QuoteLiteral(searchListKeyword), store.QuoteLiteral(kind), kindFilters, contracts.SearchKindDepth, label))
	}
	return strings.Join(reads, "\nunion all\n")
}

func searchBM25Top(p searchBM25Params) string {
	return fmt.Sprintf(`keyword_top as (
  select t.list, t.kind, t.id, t.written_at,
         -(row_number() over (partition by t.list order by t.at))::float8 as r
    from unnest($%[1]d::text[], $%[2]d::text[], $%[3]d::text[], $%[4]d::timestamptz[]) with ordinality as t(list, kind, id, written_at, at)
),
placement as (
  select $%[5]d::boolean as add_issue
),
`, p.top, p.top+1, p.top+2, p.top+3, p.addIssue)
}

func searchBM25Legs(projects searchProjectScope, window searchWindow, kinds SearchKinds) string {
	issue := `
  select 'issue' as kind, b.list as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, b.r, i.created_by as issue_author
    from keyword_top b join issues i on i.key = b.id, q
   where b.kind = 'issue' and not (i.key = any(q.own_keys))
  union all
  select 'issue', ` + store.QuoteLiteral(searchListKeyword) + `, i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, coalesce((select b.r from keyword_top b where b.list = ` + store.QuoteLiteral(searchListKeyword) + ` and b.kind = 'issue' and b.id = i.key), 0), i.created_by
    from q, unnest(q.own_keys) as named(key), issues i
   where i.key = named.key and ` + projects.ofReadable("i.project_key") +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", window) + `
     and ` + searchNamedKeyMeets(`exists (select from search_items s where s.kind = 'issue' and s.id = i.key and s.search @@ q.tsq)`)
	document := `
  select 'document' as kind, b.list, a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, b.written_at),
         false, b.r, i.created_by
    from keyword_top b
    join artifacts a on a.id = ` + store.CastableUUID("b.id") + `
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
   where b.kind = 'document' and (a.kind = 'doc' or a.kind = 'file')`
	comment := `
  select 'comment' as kind, b.list, c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, b.r, i.created_by
    from keyword_top b
    join comments c on c.id = ` + store.CastableUUID("b.id") + `
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key
   where b.kind = 'comment'
     -- A second check of the one in the read (searchBM25OwnerFilter), at no cost on the comment row this arm joined.
     and c.deleted_at is null`
	ask := `
  select 'ask' as kind, b.list, k.issue_key, case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) else null::uuid end,
         coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `), k.id::text, ` + askBlockNodeSQL + `,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name, coalesce(i.updated_at, k.created_at),
         false, b.r, i.created_by
    from keyword_top b
    join ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.BlockID, askrows.Anchor, askrows.CreatedAt) + ` k on k.id = ` + store.CastableUUID("b.id") + `
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key
   where b.kind = 'ask'`
	message := `
  select 'message' as kind, b.list, m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, b.r, i.created_by
    from keyword_top b
    join messages m on m.id = ` + store.CastableUUID("b.id") + `
    join issues i on i.key = m.issue_key
   where b.kind = 'message'
     -- A second check of the one in the read (searchBM25OwnerFilter), at no cost on the message row this arm joined.
     and m.deleted_at is null`
	return joinKeywordSearchArms(kinds, [...]string{issue, "\n" + document, comment, ask, message}, "issue_author")
}

func searchNamedKeyMeets(matches string) string {
	return `(not (position('"' in $1) > 0 or position('!' in q.tsq::text) > 0 or position(' | ' in q.tsq::text) > 0)
          or ` + matches + `)`
}

func searchBM25Fused(addIssues bool, window searchWindow) string {
	return searchBM25FusedAs(addIssues, window, "fused")
}

func searchBM25FusedAs(addIssues bool, window searchWindow, fused string) string {
	added := ""
	if addIssues {
		added = fmt.Sprintf(`
  union all
  select 'issue', b.issue_key, false, b.score + %g, b.document_id, b.score
    from documents_best b, q
   where not exists (select 1 from fused_lists f where f.kind = 'issue' and f.id = b.issue_key)`,
			searchIssueAboveItsDocument) + searchIssueAddedFilters(window)
	}
	return fmt.Sprintf(`fused_lists as (
  select kind, id, bool_or(own) as own_lead,
         case when bool_or(own)
              then %[1]s
              else sum(1.0 / ($8 + place)) end as score
    from (select kind, id, list, own,
                 row_number() over (partition by list order by r desc, updated_at desc, kind, id) as place
            from (select kind, id, list, bool_or(own) as own, max(r) as r, max(updated_at) as updated_at
                    from legs group by kind, id, list) per_list) placed
   group by kind, id
),
documents_best as (
  select distinct on (l.issue_key) l.issue_key, d.id as document_id, d.score,
         l.issue_title, l.issue_status, l.issue_author, l.updated_at
    from fused_lists d
    join (select distinct on (id) id, issue_key, issue_title, issue_status, issue_author, updated_at
            from legs where kind = 'document' order by id) l on l.id = d.id
   where d.kind = 'document' and l.issue_key is not null
   order by l.issue_key, d.score desc, l.id
),
%[4]s as (
  select f.kind, f.id, f.own_lead,
         case when f.kind = 'issue'
              then greatest(f.score, coalesce(b.score + %[2]g, 0))
              else f.score end as score,
         case when f.kind = 'issue' then b.document_id end as passage_id,
         case when f.kind = 'issue' and b.score + %[2]g >= f.score then b.score end as passage_score
    from fused_lists f
    left join documents_best b on f.kind = 'issue' and b.issue_key = f.id%[3]s
),
`, searchOwnKeyScoreSQL, searchIssueAboveItsDocument, added, fused)
}

func searchIssueAddedFilters(window searchWindow) string {
	return "\n     and (select add_issue from placement)" +
		searchRowFilters("b.issue_status", "b.issue_author", "b.updated_at", window)
}

const searchIssueAboveItsDocument = 1e-9

func searchBM25QueryBody(projects searchProjectScope, window searchWindow, kinds SearchKinds, exclude string, p searchBM25Params, missing store.SearchIndexSet) string {
	return searchBM25KeywordCandidates(projects, window, kinds, exclude, p) + searchBM25FusedPage(projects, window, kinds, p, missing)
}

func searchBM25KeywordCandidates(projects searchProjectScope, window searchWindow, kinds SearchKinds, exclude string, p searchBM25Params) string {
	return searchBM25Top(p) + searchKindsCTE(searchBM25Legs(projects, window, kinds), exclude, "", p.seen) + `ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds
),
legs as (
  select * from ranked where ` + searchPageCut(p.lists) + `
),
`
}

func searchBM25FusedPage(projects searchProjectScope, window searchWindow, kinds SearchKinds, p searchBM25Params, missing store.SearchIndexSet) string {
	addIssues := kinds&(1<<searchIssueKind) == 0
	return searchBM25Fused(addIssues, window) + searchBM25LegsUnique + searchBM25Totals(projects, kinds, p, missing) + searchPresentPageAndTail(p.seen, p.rerank)
}

const searchBM25LegsUnique = `legs_unique as (
  (select distinct on (kind, id) kind, issue_key, owner_artifact_id, artifact_id, id, block_id, covers,
          issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at
     from legs
    order by kind, id, (window_id is null), r desc)
  union all
  select 'issue' as kind, b.issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id,
         b.issue_key as id, null::text as block_id, null::text[] as covers,
         b.issue_title, b.issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, b.updated_at
    from documents_best b
    join fused f on f.kind = 'issue' and f.id = b.issue_key
   where not exists (select 1 from fused_lists l where l.kind = 'issue' and l.id = b.issue_key)
),
`

func searchBM25MeaningPage(projects searchProjectScope, window searchWindow, kinds, meaningKinds SearchKinds, exclude string, p searchBM25Params, missing store.SearchIndexSet) string {
	return searchBM25MeaningCandidates(projects, window, kinds, meaningKinds, exclude, p) + searchBM25FusedPage(projects, window, kinds, p, missing)
}

func searchBM25MeaningCandidates(projects searchProjectScope, window searchWindow, kinds, meaningKinds SearchKinds, exclude string, p searchBM25Params) string {
	var arms strings.Builder
	arms.WriteString(searchBM25Legs(projects, window, kinds))
	for index, kind := range SearchIndexedKinds {
		if meaningKinds&(1<<index) == 0 {
			author := "null::jsonb"
			if index == searchDocumentKind {
				author = "(select i.created_by from issues i where i.key = meaning_document.issue_key)"
			}
			arms.WriteString("\n  union all select *, " + author + " as issue_author from meaning_")
			arms.WriteString(kind)
		}
	}
	must := searchParam(p.must)
	return searchBM25Top(p) + searchKindsCTE(arms.String(), exclude, "", p.seen) + `ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds k
   where k.list <> 'meaning' or ` + must + ` = ''
      or exists (select from search_items s
                  where s.kind = k.kind and s.id = k.id
                    and s.search @@ ` + must + `::tsquery)
),
` + searchOwnWindowLegs(kinds, p.seen, p.vectors, p.lists, "issue_author")
}
