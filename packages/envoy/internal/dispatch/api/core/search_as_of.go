package core

import (
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
)

var SearchAsOfKeptTexts = `text_candidates as materialized (
  select w.kind, w.id::uuid as id, w.r
    from text_standing w join text_bounds b on b.kind = w.kind and w.r >= b.r
   where w.kind in ('comment', 'ask', 'message')
),
text_posts as materialized (
` + searchAsOfKept("comment", "c.id, c.issue_key, c.artifact_id, c.created_at", "public.comments", "c") + `
  union all
` + searchAsOfKept("ask", "k.id, k.issue_key, k.artifact_id, k.created_at",
	askrows.Now(askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.CreatedAt)), "k") + `
  union all
` + searchAsOfKept("message", "m.id, m.issue_key, null::uuid, m.created_at", "public.messages", "m") + `
),
`

func searchAsOfKept(kind, columns, posts, alias string) string {
	return `  select w.kind, ` + columns + `, w.r
    from text_candidates w
    join ` + posts + ` ` + alias + ` on ` + alias + `.id = w.id
   where w.kind = '` + kind + `'`
}

const SearchWordsDepthParam = "$3"

const SearchAsOfBoundedDocumentArm = `  select 'document' as kind, 'keyword', d.issue_key, case when d.issue_key is null then d.id else null::uuid end, d.id, d.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, d.project_key, d.slug, d.name,
         coalesce(i.updated_at, d.created_at),
         false, d.r
    from document_matched d join text_bounds b on b.kind = 'document' and d.r >= b.r
    left join text_issues i on i.key = d.issue_key`
