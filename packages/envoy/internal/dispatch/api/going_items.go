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

// goingIssuePullRequests works out the number of a link before it looks up the pull request: a policy keeps a comparison
// with a cast of another row's text out of the index.
const goingIssuePullRequests = `
	select h.repo, h.number, h.state from pull_request_heads h
	where h.issue_key = i.key and ` + delivery.HeadWinsItsSpellings + `
	union
	select m.repo, m.number,
		(select h.state from pull_request_heads h
			where lower(h.repo) = lower(m.repo) and h.number = m.number
				and ` + delivery.HeadWinsItsSpellings + `)
	from issue_external_links l
	cross join lateral (
		select part[1] || '/' || part[2] as repo, part[2] as name, part[3]::int as number
		from regexp_match(l.url, '` + refs.PullRequestURLPattern + `') part offset 0
	) m
	where l.issue_key = i.key and m.number is not null and m.name not in ('.', '..')`

var goingItemTextQuery = `with wanted as (
  select w.kind, w.id, w.block, ` + store.CastableUUID("w.id") + ` as uuid
    from unnest($1::text[], $2::text[], $3::text[]) as w(kind, id, block)
)
select 'document', w.id, substr(v.markdown, greatest(1, strpos(v.markdown, t.text) - 150), $4::int),
       null::text, null::text, null::int, null::text[], null::jsonb, null::text,
       v.project_key, v.owner, v.parties, '{}'::text[], false, '{}'::text[], v.id::text
  from wanted w
  join lateral (select ` + versions.TextOf("a") + ` as markdown, a.id, a.project_key, a.owner, a.parties
       from artifact_versions a where a.artifact_id = w.uuid order by a.number desc limit 1) v on true
  join lateral (select b.text from document_block_texts b where b.artifact_id = w.uuid and b.block_id = w.block order by b.version desc limit 1) t on true
 where w.kind = 'document' and t.text <> '' and strpos(v.markdown, t.text) > 0
union all
select 'issue', i.key, null, i.status, i.assignee,
       children.open, children.elsewhere, i.claimed_by,
       (select string_agg('#' || p.number || coalesce(' (' || p.state || ')', ''), ', ' order by p.number desc)
                 filter (where p.place <= 10)
               || case when count(*) > 10 then ', and ' || (count(*) - 10) || ' more' else '' end
          from (select q.number, q.state, row_number() over (order by q.number desc) as place
<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
                  from (select distinct candidate.number, candidate.state
                          from (` + goingIssuePullRequests + `) candidate
                         where $7::boolean or exists (
                           select from unnest($5::text[], $6::int[]) admitted(repo, number)
                            where lower(admitted.repo) = lower(candidate.repo) and admitted.number = candidate.number)) q) p),
       i.project_key, null::text, null::text[], '{}'::text[], false, '{}'::text[], i.key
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
       i.project_key, null::text, null::text[], children.projects, false, '{}'::text[], i.key
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
  from wanted w
  join issues i on i.key = w.id
  cross join lateral (
    select count(*)::int as open, array_agg(c.key) filter (where c.project_key <> i.project_key) as elsewhere,
           coalesce(array_agg(distinct c.project_key) filter (where c.project_key <> i.project_key), '{}') as projects
      from issues c where c.parent_key = i.key and c.status <> 'done' and ` + access.ProjectClause("c.project_key", "$5") + `
  ) children
 where w.kind = 'issue'`

<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
func goingItemTextProtected(ctx context.Context, pool store.Queryer, hits []going.Hit, runes int, admittedRepos []string, admittedNumbers []int, everyPull bool) (map[string]going.Body, goingCopyProtection, error) {
	texts := map[string]going.Body{}
	var protection goingCopyProtection
=======
func goingItemTextProtected(ctx context.Context, pool *store.Pool, viewer model.Viewer, hits []going.Hit, runes int) (texts map[string]going.Body, counted []string, protection goingCopyProtection, err error) {
	texts = map[string]going.Body{}
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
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
		return texts, nil, protection, nil
	}
<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
	rows, err := pool.Query(ctx, goingItemTextQuery, kinds, ids, blocks, runes, admittedRepos, admittedNumbers, everyPull)
=======
	rows, err := pool.Query(ctx, goingItemTextQuery, kinds, ids, blocks, runes, access.VisibilityArgument(viewer))
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
	if err != nil {
		return nil, nil, goingCopyProtection{}, err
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
		var elsewhere []string
		var source displaymodel.SearchProtection
		if err := rows.Scan(&kind, &id, &passage, &status, &assignee, &openChildren, &elsewhere, &claimed, &pulls,
			&source.Project, &source.Owner, &source.Parties, &source.TargetProjectKeys, &source.TargetOwnerRequired, &source.TargetParties, &source.ID); err != nil {
			return nil, nil, goingCopyProtection{}, err
		}
		counted = append(counted, elsewhere...)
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
		return nil, nil, goingCopyProtection{}, err
	}
	rows.Close()
	hides, err := hiddenActorsOf(ctx, pool, claimants...)
	if err != nil {
		return nil, nil, goingCopyProtection{}, err
	}
	for _, issue := range issues {
		switch {
		case issue.claimed == nil:
		case hides(*issue.claimed):
			issue.claimed = nil
		default:
			protection.addAgent(workflowActor(*issue.claimed))
		}
		body := texts[issue.key]
		body.Fields = issueFields(issue.status, issue.assignee, issue.open, issue.claimed, issue.pulls)
		texts[issue.key] = body
	}
	return texts, counted, protection, nil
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
