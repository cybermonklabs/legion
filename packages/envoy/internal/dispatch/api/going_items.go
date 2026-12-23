package api

import (
	"context"
	"fmt"
	"html"
	"net/url"
	"strings"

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

// goingItemTextQuery reads one page of hits' passages and issue fields in one statement: the hits
// arrive as three parallel text[] parameters through unnest, each hit's kind, id and the block of
// it search matched ("" for none), so the statement costs four parameters and one round trip
// however many hits a page names.
//
// A document hit that names a block is given its passage: the text of its document's latest
// version that starts at most 150 characters before that block's start, cut to $4 characters. The
// block's start is where its stored text (document_block_history, its latest version) first stands
// in that markdown. A document no row holds, a block no row holds, or a block whose text the
// latest version no longer holds answers no row, and the hit is given its snippet instead
// (goingItemText).
//
// An issue hit is given its fields: its status, its assignee, how many of its children are open -
// any status but done, as an issue's progress counts its children done - who holds its claim, and
// its pull requests: the one attributed to it (pull_request_heads.issue_key) and each its external
// links name (refs.PullRequestURLPattern), newest number first, each with its state where Dispatch
// holds its row, a pull request named both ways named once. pull_request_heads keys a row by its
// repository as spelled, so one pull request can hold rows of two case spellings: both arms read
// it from the row that wins its spellings (delivery.HeadWinsItsSpellings), as delivery does. An
// issue's links are not bounded in number, so the list names the newest
// 10 and how many more. So a status, count, "who" or "which pull request" question is answered from
// the hit itself.
//
// The id is cast once, guarded (store.CastableUUID): an id in no uuid spelling resolves to no row
// rather than answering SQLSTATE 22P02 for the whole page. The cut is made here, where the row is
// read, so a whole document version never crosses the wire for a hit that shows a passage of it:
// substr and strpos count characters in a UTF-8 database, which is the cut a page of hits needs.
var goingItemTextQuery = `with wanted as (
  select w.kind, w.id, w.block, ` + store.CastableUUID("w.id") + ` as uuid
    from unnest($1::text[], $2::text[], $3::text[]) as w(kind, id, block)
)
select 'document', w.id, substr(v.markdown, greatest(1, strpos(v.markdown, t.text) - 150), $4::int),
       null::text, null::text, null::int, null::text, null::text, null::text
  from wanted w
  join lateral (select ` + versions.TextOf("a") + ` as markdown from artifact_versions a where a.artifact_id = w.uuid order by a.number desc limit 1) v on true
  join lateral (select b.text from document_block_history b where b.artifact_id = w.uuid and b.block_id = w.block order by b.version desc limit 1) t on true
 where w.kind = 'document' and t.text <> '' and strpos(v.markdown, t.text) > 0
union all
select 'issue', i.key, null, i.status, i.assignee,
       (select count(*)::int from issues c where c.parent_key = i.key and c.status <> 'done'),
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
                         where l.issue_key = i.key and m.part is not null and m.part[2] not in ('.', '..')) q) p)
  from wanted w
  join issues i on i.key = w.id
 where w.kind = 'issue'`

// goingItemText answers each hit's body, keyed as going.Hit.Key keys it: its passage, the text
// search matched cut to runes characters, and an issue's fields apart (going.Body), so a field
// cannot push a passage past the cut. A document hit whose href names a block (#b-<id>) is given
// the passage that block stands in (goingItemTextQuery); every other hit, and a block hit whose
// passage could not be read, is given search's own snippet for it (going.Hit.Snippet), cut in Go as
// text.HeadRunes cuts; and an issue hit is given a line of its fields, its status, assignee, open
// children, claim holder and pull requests (issueFields), read in the same statement as the page's
// passages. A hit with no passage, no fields and a snippet of white space alone is absent from the
// answer, which is a body that showed a reader nothing. A page that names no block and no issue
// makes no statement.
func goingItemText(ctx context.Context, pool *store.Pool, hits []going.Hit, runes int) (map[string]going.Body, error) {
	texts := map[string]going.Body{}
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
		return texts, nil
	}
	rows, err := pool.Query(ctx, goingItemTextQuery, kinds, ids, blocks, runes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, id string
		var passage, status, assignee, claimKind, claimID, pulls *string
		var openChildren *int32
		if err := rows.Scan(&kind, &id, &passage, &status, &assignee, &openChildren, &claimKind, &claimID, &pulls); err != nil {
			return nil, err
		}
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
		return nil, err
	}
	return texts, nil
}

// issueFields is the line of an issue hit's fields the model is given beside its snippet: its
// status, its assignee ("none" where it has none), how many of its children are open, who holds
// its claim, by kind and id ("nobody" where no one does), and its pull requests as
// goingItemTextQuery lists them ("none" where it has none), such as "status: done; assignee:
// ada@example.test; open children: 3; claimed by: session s-ada; pull requests: #12 (merged)".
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

// goingHitOf is one search result as the answerer is given it: what the model may cite, named as
// search names it (goingHitTitle), with search's snippet of it as plain text - the marks search
// draws the matched words with dropped, and the HTML search escapes read back - which is the body
// a hit that names no block is given (goingItemText), and the block search matched.
func goingHitOf(result displaymodel.SearchResult) going.Hit {
	snippet := html.UnescapeString(strings.NewReplacer("<mark>", "", "</mark>", "").Replace(result.Snippet))
	return going.Hit{Kind: result.Kind, ID: result.ID, Title: goingHitTitle(result), Href: result.Href, Snippet: snippet,
		Block: deref(result.BlockID)}
}

// goingNamedQuery reads the issues among $1 that project $2 holds (every project where $2 is
// empty) and the viewer $3 sees (access.ProjectClause over access.VisibilityArgument), with each
// one's title, in the order $1 names them.
var goingNamedQuery = `select i.key, i.title from issues i
 where i.key = any($1::text[]) and ($2 = '' or i.project_key = $2) and ` + access.ProjectClause("i.project_key", "$3") + `
 order by array_position($1::text[], i.key)`

// goingNamedIssues is each issue among keys that the run's project holds and viewer sees, as search
// gives an issue hit: kind issue, the key as its id, its title and its href. A key of another
// project, of a project the viewer does not see, or of no issue is answered nothing, so a key the
// words name joins the seed (going.Request.Named) only where the person asking could open the
// issue and the run's own search could have found it.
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
