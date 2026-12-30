package api

import (
	"context"
	"fmt"
	"html"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var goingItemTextQuery = `with wanted as (
  select w.kind, w.id, w.block, ` + store.CastableUUID("w.id") + ` as uuid
    from unnest($1::text[], $2::text[], $3::text[]) as w(kind, id, block)
)
select 'document', w.id, substr(v.markdown, s.start, $4::int),
       null::text, null::text, null::int, null::text[], null::text, null::text, null::text,
       split_part(left(v.markdown, s.start - 1), E'\n', -1), split_part(substr(v.markdown, s.start + $4::int), E'\n', 1)
  from wanted w
  join lateral (select ` + versions.TextOf("a") + ` as markdown from artifact_versions a where a.artifact_id = w.uuid order by a.number desc limit 1) v on true
  join lateral (select b.text from document_block_history b where b.artifact_id = w.uuid and b.block_id = w.block order by b.version desc limit 1) t on true
  cross join lateral (select greatest(1, strpos(v.markdown, t.text) - 150) as start) s
 where w.kind = 'document' and t.text <> '' and strpos(v.markdown, t.text) > 0
union all
select 'issue', i.key, null, i.status, i.assignee,
       children.open, children.elsewhere,
       i.claimed_by->>'kind', i.claimed_by->>'id',
       (select string_agg('#' || p.number || coalesce(' (' || p.state || ')', ''), ', ' order by p.number desc)
                 filter (where p.place <= 10)
               || case when count(*) > 10 then ', and ' || (count(*) - 10) || ' more' else '' end
          from (select q.number, q.state, row_number() over (order by q.number desc) as place
                  from (select h.number, h.state from pull_request_heads h
                         where h.issue_key = i.key and ` + delivery.HeadWinsItsSpellings + `
                        union
                        select m.part[3]::int,
                               (select h.state from pull_request_heads h
                                 where lower(h.repo) = lower(m.part[1] || '/' || m.part[2]) and h.number = m.part[3]::int
                                 and ` + delivery.HeadWinsItsSpellings + `)
                          from issue_external_links l
                          -- offset 0 keeps Postgres from inlining this lateral, which runs the pattern once per expression reading it
                          cross join lateral (select regexp_match(l.url, '` + refs.PullRequestURLPattern + `') as part offset 0) m
                         where l.issue_key = i.key and m.part is not null and m.part[2] not in ('.', '..')) q) p),
       null, null
  from wanted w
  join issues i on i.key = w.id
  cross join lateral (
    select count(*)::int as open, array_agg(c.key) filter (where c.project_key <> i.project_key) as elsewhere
      from issues c where c.parent_key = i.key and c.status <> 'done' and ` + access.ProjectClause("c.project_key", "$5") + `
  ) children
 where w.kind = 'issue'`

func goingItemText(ctx context.Context, pool *store.Pool, viewer model.Viewer, hits []going.Hit, runes int) (texts map[string]going.Body, counted []string, err error) {
	texts = map[string]going.Body{}
	var kinds, ids, blocks []string
	for _, hit := range hits {
		if strings.TrimSpace(hit.Snippet) != "" {
			texts[hit.Key()] = going.Body{Passage: text.HeadRunes(hit.Snippet, runes)}
		}
		if hit.Kind == "issue" || hit.Kind == "document" && hit.Block != "" {
			kinds, ids, blocks = append(kinds, hit.Kind), append(ids, hit.ID), append(blocks, hit.Block)
		}
	}
	if len(ids) == 0 {
		return texts, nil, nil
	}
	rows, err := pool.Query(ctx, goingItemTextQuery, kinds, ids, blocks, runes, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var documents, planPieces []string
	var windows [][2]int
	for rows.Next() {
		var kind, id string
		var passage, status, assignee, claimKind, claimID, pulls, lead, rest *string
		var openChildren *int32
		var elsewhere []string
		if err := rows.Scan(&kind, &id, &passage, &status, &assignee, &openChildren, &elsewhere, &claimKind, &claimID, &pulls, &lead, &rest); err != nil {
			return nil, nil, err
		}
		counted = append(counted, elsewhere...)
		key := going.Hit{Kind: kind, ID: id}.Key()
		switch {
		case kind == "issue":
			open := 0
			if openChildren != nil {
				open = int(*openChildren)
			}
			body := texts[key]
			body.Fields = issueFields(core.Deref(status), core.Deref(assignee), open, core.Deref(claimKind), core.Deref(claimID), core.Deref(pulls))
			texts[key] = body
		case passage != nil && strings.TrimSpace(*passage) != "":
			texts[key] = going.Body{Passage: *passage}
			start := len(core.Deref(lead))
			end := start + len(*passage)
			if piece := core.Deref(lead) + *passage + core.Deref(rest); strings.Contains(piece, core.SavedPlanTaskOpener) {
				documents, planPieces, windows = append(documents, key), append(planPieces, piece), append(windows, [2]int{start, end})
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if len(planPieces) == 0 {
		return texts, counted, nil
	}
	projections, err := core.PlanProjectionsFor(ctx, pool, viewer, planPieces, core.PlanPieceOpenings)
	if err != nil {
		return nil, nil, err
	}
	for i, projection := range projections {
		start, end := windows[i][0], windows[i][1]
		for _, edit := range projection.Edits {
			if edit.Opening.From < start {
				start = max(start, edit.Opening.To)
			}
			if edit.Opening.From < end {
				end = max(end, edit.Opening.To)
			}
		}
		passage := projection.Markdown[projection.ProjectOffset(start):projection.ProjectOffset(end)]
		texts[documents[i]] = going.Body{Passage: text.HeadRunes(passage, runes)}
	}
	return texts, counted, nil
}

func issueFields(status, assignee string, openChildren int, claimKind, claimID, pulls string) string {
	if assignee == "" {
		assignee = "none"
	}
	claim := "nobody"
	if claimID != "" {
		claim = strings.TrimSpace(claimKind + " " + claimID)
	}
	if pulls == "" {
		pulls = "none"
	}
	return fmt.Sprintf("status: %s; assignee: %s; open children: %d; claimed by: %s; pull requests: %s",
		status, assignee, openChildren, claim, pulls)
}

func goingHitOf(result displaymodel.SearchResult) going.Hit {
	snippet := html.UnescapeString(strings.NewReplacer("<mark>", "", "</mark>", "").Replace(result.Snippet))
	return going.Hit{Kind: result.Kind, ID: result.ID, Title: goingHitTitle(result), Href: result.Href, Snippet: snippet,
		Block: core.Deref(result.BlockID)}
}

var goingNamedQuery = `select i.key, i.title from issues i
 where i.key = any($1::text[]) and ($2 = '' or i.project_key = $2) and ` + access.ProjectClause("i.project_key", "$3") + `
 order by array_position($1::text[], i.key)`

func goingNamedIssues(ctx context.Context, pool *store.Pool, keys []string, project string, viewer model.Viewer) ([]going.Hit, error) {
	rows, err := pool.Query(ctx, goingNamedQuery, keys, project, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hits []going.Hit
	for rows.Next() {
		var key, title string
		if err := rows.Scan(&key, &title); err != nil {
			return nil, err
		}
		hits = append(hits, going.Hit{Kind: "issue", ID: key, Title: title, Href: "/issues/" + url.PathEscape(key)})
	}
	return hits, rows.Err()
}
