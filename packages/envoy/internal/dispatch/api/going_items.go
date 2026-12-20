package api

import (
	"context"
	"fmt"
	"html"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// goingItemTextQuery reads one page of hits' passages and issue fields in one statement: the hits
// arrive as three parallel text[] parameters through unnest, each hit's kind, id and the block of
// it search matched ("" for none), so the statement costs four parameters and one round trip
// however many hits a page names.
//
// A document hit that names a block is given its passage: the text of its document's latest
// version that starts at most 150 characters before that block's start, cut to $4 characters. The
// block's start is where its stored text (document_block_texts, its latest version) first stands
// in that markdown. A document no row holds, a block no row holds, or a block whose text the
// latest version no longer holds answers no row, and the hit is given its snippet instead
// (goingItemText).
//
// An issue hit is given its fields: its status, its assignee, how many of its children are open -
// any status but done, as an issue's progress counts its children done - and who holds its claim,
// so a status, count or "who" question is answered from the hit itself.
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
       null::text, null::text, null::int, null::text, null::text
  from wanted w
  join lateral (select a.markdown from artifact_versions a where a.artifact_id = w.uuid order by a.number desc limit 1) v on true
  join lateral (select b.text from document_block_texts b where b.artifact_id = w.uuid and b.block_id = w.block order by b.version desc limit 1) t on true
 where w.kind = 'document' and t.text <> '' and strpos(v.markdown, t.text) > 0
union all
select 'issue', i.key, null, i.status, i.assignee,
       (select count(*)::int from issues c where c.parent_key = i.key and c.status <> 'done'),
       i.claimed_by->>'kind', i.claimed_by->>'id'
  from wanted w
  join issues i on i.key = w.id
 where w.kind = 'issue'`

// goingItemText answers each hit's body, cut to runes characters, keyed as going.Hit.Key keys it:
// the passage search matched, and an issue's fields. A document hit whose href names a block
// (#b-<id>) is given the passage that block stands in (goingItemTextQuery); every other hit, and a
// block hit whose passage could not be read, is given search's own snippet for it
// (going.Hit.Snippet), cut in Go as text.HeadRunes cuts; and an issue hit's body ends with a line
// of its fields, its status, assignee, open children and claim holder (issueFields), read in the
// same statement as the page's passages. A hit with no passage, no fields and a snippet of white
// space alone is absent from the answer, which is a body that showed a reader nothing. A page that
// names no block and no issue makes no statement.
func goingItemText(ctx context.Context, pool *store.Pool, hits []going.Hit, runes int) (map[string]string, error) {
	texts := map[string]string{}
	var kinds, ids, blocks []string
	for _, hit := range hits {
		if strings.TrimSpace(hit.Snippet) != "" {
			texts[hit.Key()] = text.HeadRunes(hit.Snippet, runes)
		}
		block, named := hrefBlock(hit.Href)
		if hit.Kind == "issue" || named && hit.Kind == "document" {
			kinds, ids, blocks = append(kinds, hit.Kind), append(ids, hit.ID), append(blocks, block)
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
		var passage, status, assignee, claimKind, claimID *string
		var openChildren *int32
		if err := rows.Scan(&kind, &id, &passage, &status, &assignee, &openChildren, &claimKind, &claimID); err != nil {
			return nil, err
		}
		key := going.Hit{Kind: kind, ID: id}.Key()
		switch {
		case kind == "issue":
			open := 0
			if openChildren != nil {
				open = int(*openChildren)
			}
			fields := issueFields(deref(status), deref(assignee), open, deref(claimKind), deref(claimID))
			if snippet := texts[key]; snippet != "" {
				fields = snippet + "\n" + fields
			}
			texts[key] = fields
		case passage != nil && strings.TrimSpace(*passage) != "":
			texts[key] = *passage
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return texts, nil
}

// issueFields is the line of an issue hit's fields the model is given beside its snippet: its
// status, its assignee ("none" where it has none), how many of its children are open, and who
// holds its claim, by kind and id ("nobody" where no one does), such as "status: in_progress;
// assignee: ada@example.test; open children: 3; claimed by: session s-ada".
func issueFields(status, assignee string, openChildren int, claimKind, claimID string) string {
	if assignee == "" {
		assignee = "none"
	}
	claim := "nobody"
	if claimID != "" {
		claim = strings.TrimSpace(claimKind + " " + claimID)
	}
	return fmt.Sprintf("status: %s; assignee: %s; open children: %d; claimed by: %s", status, assignee, openChildren, claim)
}

// hrefBlock is the block a hit's href names, the id after its "#b-" as search writes it
// (text.EncodeBlockID), and false where it names none.
func hrefBlock(href string) (string, bool) {
	at := strings.LastIndex(href, "#b-")
	if at < 0 {
		return "", false
	}
	block, err := url.PathUnescape(href[at+len("#b-"):])
	return block, err == nil && block != ""
}

// goingHitOf is one search result as the answerer is given it: what the model may cite, named as
// search names it (goingHitTitle), with search's snippet of it as plain text - the marks search
// draws the matched words with dropped, and the HTML search escapes read back - which is the body
// a hit whose href names no block is given (goingItemText).
func goingHitOf(result displaymodel.SearchResult) going.Hit {
	snippet := html.UnescapeString(strings.NewReplacer("<mark>", "", "</mark>", "").Replace(result.Snippet))
	return going.Hit{Kind: result.Kind, ID: result.ID, Title: goingHitTitle(result), Href: result.Href, Snippet: snippet}
}
