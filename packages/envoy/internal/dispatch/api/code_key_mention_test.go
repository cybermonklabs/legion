// code_key_mention_test.go holds the one rule for a reference a text writes in code: the text
// shows it rather than writes it, so no index holds it. Every writer of an edge reads its scan
// through text.Indexed, by way of refs.Reader.Mentions, so a key in a code span, in a fenced
// block or in an indented block makes no edge of the source, no edge of one of its blocks and no
// backlink on its target, whichever source writes it - a document version, a comment, a reply, an
// issue message, an ask's question or an ask's answer - while a key the same text writes outside
// code makes its one edge.
package api

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// codeKeyBody is a text that writes four issue keys: one in prose, and one in each of the three
// code contexts text.CodeRanges reads - a code span, a fenced block and an indented block.
func codeKeyBody(bare, span, fenced, indented string) string {
	return "Plain " + bare + " stands alone.\n\n" +
		"A span `" + span + "` of code.\n\n" +
		"```\n" + fenced + " in a fence.\n```\n\n" +
		"    " + indented + " four columns in.\n"
}

// requireOneBareMention reads every edge the source writes (`?from=`) and fails unless the one
// node it names is the issue its text writes in prose: the three keys it writes in code are no
// edges of it.
func requireOneBareMention(t *testing.T, handler http.Handler, what, from, bare string) {
	t.Helper()
	named := map[string]bool{}
	for _, edge := range graphEdges(t, handler, url.Values{"from": {from}, "kind": {"mentions"}}).Edges {
		named[edge.Node.Ref] = true
	}
	want := map[string]bool{"dispatch://" + bare: true}
	if len(named) != 1 || !named["dispatch://"+bare] {
		t.Fatalf("the %s (%s) mentions %v, want %v: the keys it writes in code are no mentions", what, from, named, want)
	}
}

// edgeRowsTo is every stored edge pointing at the issue key, each as "<table> <source> <kind>",
// so a failure names what still cites it rather than only how many do.
func edgeRowsTo(t *testing.T, database *store.Store, key string) string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select 'refs ' || from_kind || ' ' || from_id from refs where to_kind = 'issue' and to_id = $1
		union all
		select 'block_refs ' || artifact_id::text || '#' || block_id || ' ' || kind
		from block_refs where to_kind = 'issue' and to_id = $1
		union all
		select 'comment_block_refs ' || comment_id::text || '#' || block_id || ' ' || kind
		from comment_block_refs where to_kind = 'issue' and to_id = $1
		union all
		select 'message_block_refs ' || message_id::text || '#' || block_id || ' ' || kind
		from message_block_refs where to_kind = 'issue' and to_id = $1
		union all
		select 'ask_block_refs ' || ask_id::text || '#' || block_id || ' ' || kind
		from ask_block_refs where to_kind = 'issue' and to_id = $1
		order by 1
	`, key)
	if err != nil {
		t.Fatalf("read the edges pointing at %s: %v", key, err)
	}
	defer rows.Close()
	listed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the edges pointing at %s: %v", key, err)
	}
	if len(listed) == 0 {
		return "no stored edge"
	}
	return strings.Join(listed, "; ")
}

// backlinkBaselines is the referenced_by_count of each key before any text of the test cites it.
// An issue carries the inbound edges of its own content whatever cites it - its spec document is
// about it - so a test that counts the mentions of a key counts them above this.
func backlinkBaselines(t *testing.T, handler http.Handler, keys ...string) map[string]int {
	t.Helper()
	base := make(map[string]int, len(keys))
	for _, key := range keys {
		base[key] = issueBacklinkCount(t, handler, key)
	}
	return base
}

// issueBacklinkCount is the referenced_by_count the issue read carries.
func issueBacklinkCount(t *testing.T, handler http.Handler, key string) int {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read issue %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	return decodeBody[struct {
		ReferencedByCount int `json:"referenced_by_count"`
	}](t, response).ReferencedByCount
}

// requireNoBacklink fails unless the key has no backlink at all: no edge points at it, and the
// issue read counts no more than it did before the test wrote anything (base).
func requireNoBacklink(t *testing.T, handler http.Handler, database *store.Store, base map[string]int, where, key string) {
	t.Helper()
	backlinks := graphEdges(t, handler, url.Values{"to": {"dispatch://" + key}, "kind": {"mentions"}}).Edges
	if len(backlinks) != 0 {
		t.Fatalf("%s, written %s, has the backlinks %#v, want none; its stored edges are %s",
			key, where, backlinks, edgeRowsTo(t, database, key))
	}
	requireBacklinkCount(t, handler, database, base, key, 0)
}

// requireBacklinkCount fails unless the issue read counts want mentions above the key's own
// baseline, naming the stored edges when it does.
func requireBacklinkCount(t *testing.T, handler http.Handler, database *store.Store, base map[string]int, key string, want int) {
	t.Helper()
	count := issueBacklinkCount(t, handler, key)
	if count != base[key]+want {
		t.Fatalf("issue %q referenced_by_count = %d, want %d (%d before anything cited it, and %d mention); its stored edges are %s",
			key, count, base[key]+want, base[key], want, edgeRowsTo(t, database, key))
	}
}

// mentionTargetIssue is an issue a test's texts name, with a title of its own so the duplicate
// check lets each of a set through (it compares the words of the titles).
func mentionTargetIssue(t *testing.T, handler http.Handler, project, title string) model.Issue {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "force": true,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the target issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return decodeBody[model.Issue](t, response)
}

// A key in a code span, one in a fenced block and one in an indented block are indexed by no
// consumer of the located scan, and the key the same text writes in prose is indexed by each of
// them: the document version the issue's spec is, a comment, a reply, an issue message, an ask's
// question and an ask's answer.
func TestAKeyInsideCodeIsIndexedByNoConsumer(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "CODE")
	bare := mentionTargetIssue(t, handler, "CODE", "A key written in prose")
	span := mentionTargetIssue(t, handler, "CODE", "A key inside a code span")
	fenced := mentionTargetIssue(t, handler, "CODE", "A key inside a fenced block")
	indented := mentionTargetIssue(t, handler, "CODE", "A key inside an indented block")
	body := codeKeyBody(bare.Key, span.Key, fenced.Key, indented.Key)
	base := backlinkBaselines(t, handler, bare.Key, span.Key, fenced.Key, indented.Key)

	created := createIssueRequest(t, handler, map[string]any{
		"project": "CODE", "title": "Every delimiter of a cited key", "spec": body, "force": true,
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the citing issue: status=%d body=%s", created.Code, created.Body.String())
	}
	citing := decodeBody[model.Issue](t, created)

	comment := createReferenceAPIComment(t, handler, citing.Key, body)
	replied := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+citing.Key+"/comments", map[string]any{
		"body": body, "reply_to": comment.ID,
	}, "alice")
	if replied.Code != http.StatusCreated {
		t.Fatalf("create the reply: status=%d body=%s", replied.Code, replied.Body.String())
	}
	reply := decodeBody[model.Comment](t, replied)
	message := createIssueMessage(t, handler, citing.Key, map[string]any{"body": body}, "alice")
	asked := createReferenceAPIAsk(t, handler, citing.Key, body)

	// A second ask whose question cites nothing, answered with the same text: the answer is the
	// one part of it that holds a key, so the edges the ask writes are the answer's.
	answering := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+citing.Key+"/asks", map[string]any{
		"question": "What did the run say?",
	}, "alice")
	if answering.Code != http.StatusCreated {
		t.Fatalf("create the ask to answer: status=%d body=%s", answering.Code, answering.Body.String())
	}
	answered := decodeBody[model.Ask](t, answering)
	if written := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+answered.ID+"/answer", map[string]any{
		"text": body, "expected_edited_at": nil,
	}, "alice"); written.Code != http.StatusOK {
		t.Fatalf("answer the ask: status=%d body=%s", written.Code, written.Body.String())
	}

	for _, source := range []struct{ what, from string }{
		{"document version", "dispatch://" + citing.Key + "/spec"},
		{"comment", "dispatch://" + citing.Key + "/comment/" + comment.ID},
		{"reply", "dispatch://" + citing.Key + "/comment/" + reply.ID},
		{"issue message", "dispatch://" + citing.Key + "/message/" + message.ID},
		{"ask's question", "dispatch://" + citing.Key + "/ask/" + asked.ID},
		{"ask's answer", "dispatch://" + citing.Key + "/ask/" + answered.ID},
	} {
		requireOneBareMention(t, handler, source.what, source.from, bare.Key)
	}
	for _, target := range []struct{ where, key string }{
		{"in a code span", span.Key},
		{"in a fenced block", fenced.Key},
		{"in an indented block", indented.Key},
	} {
		requireNoBacklink(t, handler, database, base, target.where, target.key)
	}
	// The key written in prose is cited by each of those six sources, which every one of them
	// read of its text above (`?from=`), so the issue read counts six mentions above its own
	// baseline where the three keys written in code count none.
	requireBacklinkCount(t, handler, database, base, bare.Key, 6)
}
