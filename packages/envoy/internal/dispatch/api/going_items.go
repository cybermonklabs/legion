package api

import (
	"context"
	"fmt"
	"html"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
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
select 'document', w.id, substr(v.markdown, greatest(1, strpos(v.markdown, t.text) - 150), $4::int),
       null::text, null::text, null::int, null::jsonb, null::text,
       v.project_key, v.owner, v.parties, '{}'::text[], false, '{}'::text[], v.id::text
  from wanted w
  join lateral (select ` + versions.TextOf("a") + ` as markdown, a.id, a.project_key, a.owner, a.parties
       from artifact_versions a where a.artifact_id = w.uuid order by a.number desc limit 1) v on true
  join lateral (select b.text from document_block_texts b where b.artifact_id = w.uuid and b.block_id = w.block order by b.version desc limit 1) t on true
 where w.kind = 'document' and t.text <> '' and strpos(v.markdown, t.text) > 0
union all
select 'issue', i.key, null, i.status, i.assignee,
       (select count(*)::int from issues c where c.parent_key = i.key and c.status <> 'done'),
       i.claimed_by,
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
                          cross join lateral (select regexp_match(l.url, '` + refs.PullRequestURLPattern + `') as part offset 0) m
                         where l.issue_key = i.key and m.part is not null and m.part[2] not in ('.', '..')) q) p),
       i.project_key, null::text, null::text[], '{}'::text[], false, '{}'::text[], i.key
  from wanted w
  join issues i on i.key = w.id
 where w.kind = 'issue'`

func goingItemTextProtected(ctx context.Context, pool *store.Pool, hits []going.Hit, runes int) (map[string]going.Body, goingCopyProtection, error) {
	texts := map[string]going.Body{}
	var protection goingCopyProtection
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
		return texts, protection, nil
	}
	rows, err := pool.Query(ctx, goingItemTextQuery, kinds, ids, blocks, runes)
	if err != nil {
		return nil, goingCopyProtection{}, err
	}
	defer rows.Close()
	type issueText struct {
		key, status, assignee, pulls string
		open                         int
		claimed                      *model.Actor
	}
	var issues []issueText
	var claimants []model.Actor
	for rows.Next() {
		var kind, id string
		var passage, status, assignee, pulls *string
		var openChildren *int32
		var claimed *model.Actor
		var source displaymodel.SearchProtection
		if err := rows.Scan(&kind, &id, &passage, &status, &assignee, &openChildren, &claimed, &pulls,
			&source.Project, &source.Owner, &source.Parties, &source.TargetProjectKeys, &source.TargetOwnerRequired, &source.TargetParties, &source.ID); err != nil {
			return nil, goingCopyProtection{}, err
		}
		table := "issues"
		if kind == "document" {
			table = "artifact_versions"
		}
		protection.add(store.SourceOf(table, source.ID, source))
		key := going.Hit{Kind: kind, ID: id}.Key()
		switch {
		case kind == "issue":
			issue := issueText{key: key, status: deref(status), assignee: deref(assignee), pulls: deref(pulls), claimed: claimed}
			if openChildren != nil {
				issue.open = int(*openChildren)
			}
			if claimed != nil {
				claimants = append(claimants, *claimed)
			}
			issues = append(issues, issue)
		case passage != nil && strings.TrimSpace(*passage) != "":
			texts[key] = going.Body{Passage: *passage}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, goingCopyProtection{}, err
	}
	rows.Close()
	hides, err := hiddenActorsOf(ctx, pool, claimants...)
	if err != nil {
		return nil, goingCopyProtection{}, err
	}
	for _, issue := range issues {
		switch {
		case issue.claimed == nil:
		case hides(*issue.claimed):
			issue.claimed = &model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
		default:
			protection.addAgent(workflowActor(*issue.claimed))
		}
		body := texts[issue.key]
		body.Fields = issueFields(issue.status, issue.assignee, issue.open, issue.claimed, issue.pulls)
		texts[issue.key] = body
	}
	return texts, protection, nil
}

func issueFields(status, assignee string, openChildren int, claimed *model.Actor, pulls string) string {
	if assignee == "" {
		assignee = "none"
	}
	claim := "nobody"
	if claimed != nil && claimed.ID != "" {
		claim = strings.TrimSpace(claimed.Kind + " " + claimed.ID)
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
		Block: deref(result.BlockID)}
}

var goingNamedQuery = `select i.key, i.title, i.project_key from issues i
 where i.key = any($1::text[]) and ($2 = '' or i.project_key = $2) and ` + access.ProjectClause("i.project_key", "$3") + `
 order by array_position($1::text[], i.key)`

func goingNamedProtected(ctx context.Context, pool *store.Pool, keys []string, project string, viewer model.Viewer) ([]going.Hit, goingCopyProtection, error) {
	rows, err := pool.Query(ctx, goingNamedQuery, keys, project, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, goingCopyProtection{}, err
	}
	defer rows.Close()
	var hits []going.Hit
	var protection goingCopyProtection
	for rows.Next() {
		var key, title, project string
		if err := rows.Scan(&key, &title, &project); err != nil {
			return nil, goingCopyProtection{}, err
		}
		protection.projects = append(protection.projects, project)
		hits = append(hits, going.Hit{Kind: "issue", ID: key, Title: title, Href: "/issues/" + url.PathEscape(key)})
	}
	return hits, protection, rows.Err()
}
