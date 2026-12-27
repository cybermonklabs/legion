package api

import (
	"context"
	"fmt"
	"html"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const goingIssuePullRequests = `
	select h.repo, h.number, h.state from pull_request_heads h
	where h.issue_key = i.key and ` + delivery.HeadWinsItsSpellings + `
	union
	select m.part[1] || '/' || m.part[2], m.part[3]::int,
		(select h.state from pull_request_heads h
			where lower(h.repo) = lower(m.part[1] || '/' || m.part[2]) and h.number = m.part[3]::int
				and ` + delivery.HeadWinsItsSpellings + `)
	from issue_external_links l
	cross join lateral (select regexp_match(l.url, '` + refs.PullRequestURLPattern + `') as part offset 0) m
	where l.issue_key = i.key and m.part is not null and m.part[2] not in ('.', '..')`

var goingItemTextQuery = `with wanted as (
  select w.kind, w.id, w.block, ` + store.CastableUUID("w.id") + ` as uuid
    from unnest($1::text[], $2::text[], $3::text[]) as w(kind, id, block)
)
select 'document', w.id, substr(v.markdown, greatest(1, strpos(v.markdown, t.text) - 150), $4::int),
       null::text, null::text, null::int, null::text, null::text, null::text,
       v.project_key, v.owner, v.parties, '{}'::text[], false, '{}'::text[], v.id::text
  from wanted w
  join lateral (select ` + versions.TextOf("a") + ` as markdown, a.id, a.project_key, a.owner, a.parties
       from artifact_versions a where a.artifact_id = w.uuid order by a.number desc limit 1) v on true
  join lateral (select b.text from document_block_texts b where b.artifact_id = w.uuid and b.block_id = w.block order by b.version desc limit 1) t on true
 where w.kind = 'document' and t.text <> '' and strpos(v.markdown, t.text) > 0
union all
select 'issue', i.key, null, i.status, i.assignee,
       (select count(*)::int from issues c where c.parent_key = i.key and c.status <> 'done'),
       i.claimed_by->>'kind', i.claimed_by->>'id',
       (select string_agg('#' || p.number || coalesce(' (' || p.state || ')', ''), ', ' order by p.number desc)
                 filter (where p.place <= 10)
               || case when count(*) > 10 then ', and ' || (count(*) - 10) || ' more' else '' end
          from (select q.number, q.state, row_number() over (order by q.number desc) as place
<<<<<<< 05a4f6ee
                  from (select distinct candidate.number, candidate.state
                          from (` + goingIssuePullRequests + `) candidate
                         where $7::boolean or exists (
                           select from unnest($5::text[], $6::int[]) admitted(repo, number)
                            where lower(admitted.repo) = lower(candidate.repo) and admitted.number = candidate.number)) q) p),
       i.project_key, null::text, null::text[], '{}'::text[], false, '{}'::text[]
||||||| d853902591c6066fe414bd7f2036c97f2a665487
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
       i.project_key, null::text, null::text[], '{}'::text[], false, '{}'::text[]
=======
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
>>>>>>> origin/legion/i19-e812
  from wanted w
  join issues i on i.key = w.id
 where w.kind = 'issue'`

func goingItemText(ctx context.Context, pool *store.Pool, hits []going.Hit, runes int) (map[string]going.Body, error) {
	texts, _, err := goingItemTextProtected(ctx, pool, hits, runes, nil, nil, true)
	return texts, err
}

func goingItemTextProtected(ctx context.Context, pool store.Queryer, hits []going.Hit, runes int, admittedRepos []string, admittedNumbers []int, everyPull bool) (map[string]going.Body, goingCopyProtection, error) {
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
	rows, err := pool.Query(ctx, goingItemTextQuery, kinds, ids, blocks, runes, admittedRepos, admittedNumbers, everyPull)
	if err != nil {
		return nil, goingCopyProtection{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, id string
		var passage, status, assignee, claimKind, claimID, pulls *string
		var openChildren *int32
		var source displaymodel.SearchProtection
		if err := rows.Scan(&kind, &id, &passage, &status, &assignee, &openChildren, &claimKind, &claimID, &pulls,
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
			open := 0
			if openChildren != nil {
				open = int(*openChildren)
			}
			body := texts[key]
			body.Fields = issueFields(deref(status), deref(assignee), open, deref(claimKind), deref(claimID), deref(pulls))
			texts[key] = body
		case passage != nil && strings.TrimSpace(*passage) != "":
			texts[key] = going.Body{Passage: *passage}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, goingCopyProtection{}, err
	}
	return texts, protection, nil
}

func (s *server) goingItemBodies(ctx context.Context, hits []going.Hit, runes int) (map[string]going.Body, goingCopyProtection, error) {
	ctx, tx, viewer, err := s.beginItemRead(ctx)
	if err != nil {
		return nil, goingCopyProtection{}, err
	}
	defer tx.Rollback(ctx)
	var keys []string
	for _, hit := range hits {
		if hit.Kind == "issue" {
			keys = append(keys, hit.ID)
		}
	}
	var pulls []delivery.PullRequestKey
	if len(keys) > 0 {
		rows, err := tx.Query(ctx, `select distinct candidate.repo, candidate.number
			from issues i cross join lateral (`+goingIssuePullRequests+`) candidate
			where i.key = any($1::text[])`, keys)
		if err != nil {
			return nil, goingCopyProtection{}, err
		}
		pulls, err = pgx.CollectRows(rows, pgx.RowToStructByPos[delivery.PullRequestKey])
		if err != nil {
			return nil, goingCopyProtection{}, err
		}
	}
	uses, err := s.readPullRequestItemUses(ctx, tx, viewer, pulls)
	if err != nil {
		return nil, goingCopyProtection{}, err
	}
	repositories, numbers := []string{}, []int{}
	var targets []string
	for i, pull := range pulls {
		if uses[i].Hidden || uses[i].UnobservedKind {
			continue
		}
		repositories, numbers = append(repositories, pull.Repo), append(numbers, pull.Number)
		targets = append(targets, uses[i].TargetProjectKeys...)
	}
	texts, protection, err := goingItemTextProtected(ctx, tx, hits, runes, repositories, numbers, false)
	if err != nil {
		return nil, goingCopyProtection{}, err
	}
	protection.projects = append(protection.projects, targets...)
	return texts, protection, nil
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
		Block: deref(result.BlockID)}
}

var goingNamedQuery = `select i.key, i.title, i.project_key from issues i
 where i.key = any($1::text[]) and ($2 = '' or i.project_key = $2) and ` + access.ProjectClause("i.project_key", "$3") + `
 order by array_position($1::text[], i.key)`

func goingNamedIssues(ctx context.Context, pool *store.Pool, keys []string, project string, viewer model.Viewer) ([]going.Hit, error) {
	hits, _, err := goingNamedProtected(ctx, pool, keys, project, viewer)
	return hits, err
}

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
