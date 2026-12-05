// code_key_mention_test.go holds the one rule for a reference a text writes in code: a reference
// written bare there - an issue key, or a `#id` naming an ask - is shown rather than written, so
// no index holds it, while an address is written wherever it stands and keeps its edge. Every
// writer of an edge reads its scan through text.Indexed, by way of refs.Reader.Mentions, so a
// bare key or a `#id` in a code span, in a fenced block or in an indented block makes no edge of
// the source, no edge of one of its blocks and no backlink on its target, whichever source
// writes it - a document version, a comment, a reply, an issue message, an ask's question or an
// ask's answer - while a key the same text writes outside code, and every `dispatch://` address
// it writes, in code as in prose, makes its one edge.
package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// codeKeyBody is a text that writes four issue keys: one in prose, and one in each of the three
// code contexts text.CodeRanges reads - a code span, a fenced block and an indented block. It
// writes two more references in code: the `#id` of the citing issue's own question block, inside
// a code span, which is shown rather than written as a bare key is, and address, a `dispatch://`
// address, inside a fenced block, which keeps its edge wherever it stands.
func codeKeyBody(bare, span, fenced, indented, question, address string) string {
	return "Plain " + bare + " stands alone.\n\n" +
		"A span `" + span + "` of code.\n\n" +
		"```\n" + fenced + " in a fence.\n```\n\n" +
		"    " + indented + " four columns in.\n\n" +
		"A span `#" + question + "` of code.\n\n" +
		"```\nopen " + address + "\n```\n"
}

// indexedMentions is every node the source's edges name (`?from=`), sorted.
func indexedMentions(t *testing.T, handler http.Handler, from string) []string {
	t.Helper()
	named := []string{}
	for _, edge := range graphEdges(t, handler, url.Values{"from": {from}, "kind": {"mentions"}}).Edges {
		named = append(named, edge.Node.Ref)
	}
	slices.Sort(named)
	return named
}

// requireIndexedMentions fails unless the nodes the source's edges name are want: the key it
// writes in prose and the address it writes inside a fenced block, where the two keys and the
// `#id` it writes bare in code are no edges of it. A comment, a reply, an issue message and an
// ask are indexed by the write that stored them, so their edges are read once, here.
func requireIndexedMentions(t *testing.T, handler http.Handler, what, from string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if named := indexedMentions(t, handler, from); !slices.Equal(named, want) {
		t.Fatalf("the %s (%s) mentions %s, want %s: what it writes bare in code is no mention of it",
			what, from, strings.Join(named, ", "), strings.Join(want, ", "))
	}
}

// awaitIndexedMentions is requireIndexedMentions for the document version, whose edges the
// settlement the edit owes writes a moment later: it reads them until they are want and fails
// at the test binary's deadline naming what it last read.
func awaitIndexedMentions(t *testing.T, handler http.Handler, what, from string, want ...string) {
	t.Helper()
	slices.Sort(want)
	testwait.Until(t, "the mentions of the "+what+" ("+from+")", func() (string, bool) {
		named := indexedMentions(t, handler, from)
		if slices.Equal(named, want) {
			return "the mentions are " + strings.Join(named, ", "), true
		}
		return "the " + what + " mentions " + strings.Join(named, ", ") + ", want " + strings.Join(want, ", "), false
	})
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

// writeIntoSpec appends markdown to the document as an agent's edit, which the settlement after
// it writes as a version and indexes.
func writeIntoSpec(t *testing.T, handler http.Handler, artifactID, markdown string) {
	t.Helper()
	written := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"actor": sessionActor(),
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
	})
	if written.Code != http.StatusOK {
		t.Fatalf("write into the document %s: status=%d body=%s", artifactID, written.Code, written.Body.String())
	}
}

// A key in a code span, one in a fenced block, one in an indented block and a `#id` in a code
// span are indexed by no consumer of the located scan, while the key the same text writes in
// prose and the address it writes inside a fenced block are indexed by each of them: the
// document version the issue's spec is, a comment, a reply, an issue message, an ask's question
// and an ask's answer. Beside them, once: an address keeps its edge in a code span and in an
// indented block too, an address whose ask id is written short in code names the whole ask, and
// a document whose fenced block holds the address of another document's block makes that block
// edge, which is the case the browser row of the editor reads
// (packages/dispatch/e2e/issue-page-m.e2e.ts).
func TestAKeyInsideCodeIsIndexedByNoConsumer(t *testing.T) {
	t.Parallel()
	handler, database := blockAskHandler(t)
	createReferenceAPIProject(t, handler, "CODE")
	bare := mentionTargetIssue(t, handler, "CODE", "A key written in prose")
	span := mentionTargetIssue(t, handler, "CODE", "A key inside a code span")
	fenced := mentionTargetIssue(t, handler, "CODE", "A key inside a fenced block")
	indented := mentionTargetIssue(t, handler, "CODE", "A key inside an indented block")
	addressed := mentionTargetIssue(t, handler, "CODE", "An address inside a fenced block")
	spanAddress := mentionTargetIssue(t, handler, "CODE", "An address inside a code span")
	indentedAddress := mentionTargetIssue(t, handler, "CODE", "An address inside an indented block")
	base := backlinkBaselines(t, handler, bare.Key, span.Key, fenced.Key, indented.Key,
		addressed.Key, spanAddress.Key, indentedAddress.Key)

	created := createIssueRequest(t, handler, map[string]any{
		"project": "CODE", "title": "Every delimiter of a cited key", "spec": "Context.\n", "force": true,
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the citing issue: status=%d body=%s", created.Code, created.Body.String())
	}
	citing := decodeBody[model.Issue](t, created)
	// The question block every text below names by `#q1` inside a code span. It is settled
	// before any of those texts is written, so the `#id` resolves to its ask and the rule this
	// row holds - the text shows it rather than writing it - is what leaves it no edge.
	addAskBlock(t, handler, citing.PrimaryArtifactID, "q1", "Which way?")
	askID := blockAskID(t, handler, citing.Key, "q1")
	askRef := "dispatch://" + citing.Key + "/ask/" + askID
	address := "dispatch://" + addressed.Key
	body := codeKeyBody(bare.Key, span.Key, fenced.Key, indented.Key, "q1", address)

	writeIntoSpec(t, handler, citing.PrimaryArtifactID, body)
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

	// The document version is indexed by the settlement the edit owes, so its edges are waited
	// for; each item is indexed by the write that stored it, so its edges are read once.
	awaitIndexedMentions(t, handler, "document version", "dispatch://"+citing.Key+"/spec",
		"dispatch://"+bare.Key, address)
	for _, source := range []struct{ what, from string }{
		{"comment", "dispatch://" + citing.Key + "/comment/" + comment.ID},
		{"reply", "dispatch://" + citing.Key + "/comment/" + reply.ID},
		{"issue message", "dispatch://" + citing.Key + "/message/" + message.ID},
		{"ask's question", "dispatch://" + citing.Key + "/ask/" + asked.ID},
		{"ask's answer", "dispatch://" + citing.Key + "/ask/" + answered.ID},
	} {
		requireIndexedMentions(t, handler, source.what, source.from, "dispatch://"+bare.Key, address)
	}
	for _, target := range []struct{ where, key string }{
		{"in a code span", span.Key},
		{"in a fenced block", fenced.Key},
		{"in an indented block", indented.Key},
	} {
		requireNoBacklink(t, handler, database, base, target.where, target.key)
	}
	if backlinks := graphEdges(t, handler, url.Values{"to": {askRef}, "kind": {"mentions"}}).Edges; len(backlinks) != 0 {
		t.Fatalf("the ask of block q1, named by a `#q1` every text writes in a code span, has the backlinks %#v, want none",
			backlinks)
	}
	// The key written in prose is cited by each of those six sources, which every one of them
	// read of its text above (`?from=`), so the issue read counts six mentions above its own
	// baseline where the three keys written in code count none; the address written inside a
	// fenced block is cited by the same six.
	requireBacklinkCount(t, handler, database, base, bare.Key, 6)
	requireBacklinkCount(t, handler, database, base, addressed.Key, 6)

	// An address keeps its edge in a code span and in an indented block as it does in a fence,
	// and an address whose ask id is written short in code names the whole ask the resolver
	// answers with (text.IsIDPrefix).
	short := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+citing.Key+"/comments", map[string]any{
		"body": "A span `dispatch://" + spanAddress.Key + "` of code.\n\n" +
			"    open dispatch://" + indentedAddress.Key + "\n\n" +
			"A span `dispatch://" + citing.Key + "/ask/" + askID[:8] + "` of code.\n",
	}, "alice")
	if short.Code != http.StatusCreated {
		t.Fatalf("create the comment writing addresses in code: status=%d body=%s", short.Code, short.Body.String())
	}
	inCode := decodeBody[model.Comment](t, short)
	requireIndexedMentions(t, handler, "comment writing addresses in code",
		"dispatch://"+citing.Key+"/comment/"+inCode.ID,
		"dispatch://"+spanAddress.Key, "dispatch://"+indentedAddress.Key, askRef)
	requireBacklinkCount(t, handler, database, base, spanAddress.Key, 1)
	requireBacklinkCount(t, handler, database, base, indentedAddress.Key, 1)

	// The case the browser row reads: a note whose fenced block holds the address of a block of
	// another document, which that block's backlink names as a block of the note.
	target := uploadDocument(t, handler, "/api/v1/issues/"+citing.Key, "plan.md",
		"# Plan\n\n:::requirement{#t-draw}\nDraw the shape.\n:::\n")
	blockAddress := "dispatch://" + citing.Key + "/artifact/" + target.Artifact.Slug + "#b-t-draw"
	note := uploadDocument(t, handler, "/api/v1/issues/"+citing.Key, "notes.md",
		"The note.\n\n```\nopen "+blockAddress+"\n```\n")
	noteRef := "dispatch://" + citing.Key + "/artifact/" + note.Artifact.Slug
	testwait.Until(t, "the backlink of the block "+blockAddress+" the note's fenced block names", func() (string, bool) {
		backlinks := graphEdges(t, handler, url.Values{"to": {blockAddress}, "kind": {"mentions"}}).Edges
		if len(backlinks) == 1 && backlinks[0].Node.Kind == "block" && backlinks[0].Node.Document == noteRef {
			return "the block of " + noteRef + " names it", true
		}
		return fmt.Sprintf("the backlinks are %#v, want one from a block of %s", backlinks, noteRef), false
	})
}
