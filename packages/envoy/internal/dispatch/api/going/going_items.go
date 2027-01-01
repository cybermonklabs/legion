package going

import (
	"context"
	"fmt"
	"html"
	"net/url"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	goingLeadAsks     = 3
	goingLeadChildren = 15
)

var goingItemTextQuery = `with wanted as (
  select w.kind, w.id, w.block, ` + store.CastableUUID("w.id") + ` as uuid
    from unnest($1::text[], $2::text[], $3::text[]) as w(kind, id, block)
)
select 'document', w.id, substr(v.markdown, greatest(1, strpos(v.markdown, t.text) - 150), $4::int),
       null::text, null::text, null::int, null::text[], null::text, null::text, null::text, null::text, null::text, null::int
  from wanted w
  join lateral (select ` + versions.TextOf("a") + ` as markdown from artifact_versions a where a.artifact_id = w.uuid order by a.number desc limit 1) v on true
  join lateral (select b.text from document_block_history b where b.artifact_id = w.uuid and b.block_id = w.block order by b.version desc limit 1) t on true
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
       case when i.key = any($6::text[]) then (
         select string_agg(format('"%s" (waits on %s)', o.question, coalesce(o.person, 'nobody')), '; ' order by o.created_at, o.id)
                || case when max(o.total) > ` + strconv.Itoa(goingLeadAsks) + ` then '; and ' || (max(o.total) - ` + strconv.Itoa(goingLeadAsks) + `) || ' more' else '' end
           from (select k.id, left(k.question, 300) as question, k.created_at, k.person, count(*) over () as total
                   from ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.Question, askrows.CreatedAt, askrows.State, askrows.Person) + ` k
                  where k.issue_key = i.key and k.state = '` + askrows.StateOpen + `'
                  order by k.created_at, k.id limit ` + strconv.Itoa(goingLeadAsks) + `) o) end,
       case when i.key = any($6::text[]) then (
         select string_agg(format('%s %s (%s)', s.key, s.title, s.status), '; ' order by s.done, s.project_key, s.number)
                || case when max(s.total) > ` + strconv.Itoa(goingLeadChildren) + ` then '; and ' || (max(s.total) - ` + strconv.Itoa(goingLeadChildren) + `) || ' more' else '' end
           from (select c.key, left(c.title, 120) as title, c.status, c.status = 'done' as done, c.project_key, c.number, count(*) over () as total
                   from issues c where c.parent_key = i.key and ` + access.ProjectClause("c.project_key", "$5") + `
                  order by c.status = 'done', c.project_key, c.number limit ` + strconv.Itoa(goingLeadChildren) + `) s) end,
       i.priority::int
  from wanted w
  join issues i on i.key = w.id
  cross join lateral (
    select count(*) filter (where c.status <> 'done')::int as open,
           array_agg(c.key) filter (where c.project_key <> i.project_key and (c.status <> 'done' or i.key = any($6::text[]))) as elsewhere
      from issues c where c.parent_key = i.key and ` + access.ProjectClause("c.project_key", "$5") + `
  ) children
 where w.kind = 'issue'`

func goingItemText(ctx context.Context, pool *store.Pool, viewer model.Viewer, hits []going.Hit, runes int) (texts map[string]going.Body, counted []string, err error) {
	texts = map[string]going.Body{}
	var kinds, ids, blocks, leads []string
	for _, hit := range hits {
		if hit.Kind == "issue" && hit.Lead {
			leads = append(leads, hit.ID)
		}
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
	rows, err := pool.Query(ctx, goingItemTextQuery, kinds, ids, blocks, runes, access.VisibilityArgument(viewer), leads)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, id string
		var passage, status, assignee, claimKind, claimID, pulls, asks, children *string
		var openChildren, priority *int32
		var elsewhere []string
		if err := rows.Scan(&kind, &id, &passage, &status, &assignee, &openChildren, &elsewhere, &claimKind, &claimID, &pulls, &asks, &children, &priority); err != nil {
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
			holderKind, holder := core.ActorToldTo(viewer, core.Deref(claimKind), core.Deref(claimID))
			body := texts[key]
			body.Fields = issueFields(core.Deref(status), priorityWords(priority), core.Deref(assignee), open, holderKind, holder, core.Deref(pulls))
			if asks != nil {
				body.Fields += "; open asks: " + *asks
			}
			if children != nil {
				body.Fields += "; sub-issues: " + *children
			}
			texts[key] = body
		case passage != nil && strings.TrimSpace(*passage) != "":
			texts[key] = going.Body{Passage: *passage}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return texts, counted, nil
}

func priorityWords(priority *int32) string {
	if priority == nil {
		return "none"
	}
	return "P" + strconv.Itoa(int(*priority))
}

func issueFields(status, priority, assignee string, openChildren int, claimKind, claimID, pulls string) string {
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
	return fmt.Sprintf("status: %s; priority: %s; assignee: %s; open children: %d; claimed by: %s; pull requests: %s",
		status, priority, assignee, openChildren, claim, pulls)
}

func goingHitOf(result displaymodel.SearchResult) going.Hit {
	snippet := html.UnescapeString(strings.NewReplacer("<mark>", "", "</mark>", "").Replace(result.Snippet))
	return going.Hit{Kind: result.Kind, ID: result.ID, Title: goingHitTitle(result), Href: result.Href, Snippet: snippet,
		Block: core.Deref(result.BlockID), Owner: result.Owner}
}

var goingNamedQuery = `select i.key, i.title, i.status from issues i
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
		var key, title, status string
		if err := rows.Scan(&key, &title, &status); err != nil {
			return nil, err
		}
		hits = append(hits, going.Hit{Kind: "issue", ID: key, Title: title, Href: "/issues/" + url.PathEscape(key),
			Owner: model.SearchOwner{Kind: "issue", Key: key, Title: title, Status: status}})
	}
	return hits, rows.Err()
}
