package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The flat texts of the block asks the tests of this file and block_ask_lists_test.go write: a
// question whose dollars are escaped, as the ask's row stores it once the block's escapes are
// gone, the first option's part of newFlatAskFixture's ask, and the question of the ask a request
// wrote beside it.
const (
	flatAskQuestion  = "Cost $n$ now?"
	flatAskPart      = "Pick $n$ — the cost"
	otherAskQuestion = "Cost $x$ now?"
)

// flatAskFixture is a block ask whose question and first option hold an escaped dollar pair,
// `Cost \$n\$ now?` and `Pick \$n\$: the cost`, written on one build; an ask a request wrote on
// the same issue, whose question `Cost $x$ now?` is the request's own text; and a comment of
// another issue citing the block ask, its option's part and the other ask.
type flatAskFixture struct {
	handler http.Handler
	// asked is the key of the issue both asks are on, citing that of the comment's issue.
	asked, citing string
	// ask is the block ask's id and part its first option's part id; other is the other ask's id.
	ask, part, other string
	comment          string
}

func newFlatAskFixture(t *testing.T) flatAskFixture {
	t.Helper()
	handler, _ := blockAskHandler(t)
	issue, ask := seedBlockAsk(t, handler, "Flat texts", "cost",
		":::ask{#cost urgency=\"med\"}\nCost \\$n\\$ now?\n\n- Pick \\$n\\$: the cost\n- Other\n:::\n", flatAskQuestion)
	read := readBlockAsk(t, handler, ask)
	if read.Question != flatAskQuestion || len(read.Options) != 2 || read.Options[0].ID == "" {
		t.Fatalf("the block ask reads %q with options %+v, want %q and two options carrying part ids", read.Question, read.Options, flatAskQuestion)
	}
	fixture := flatAskFixture{handler: handler, asked: issue.Key, ask: ask, part: read.Options[0].ID}
	fixture.other = createReferenceAPIAsk(t, handler, issue.Key, otherAskQuestion).ID
	fixture.citing = createReferenceAPIIssue(t, handler, "TEST").Key
	fixture.comment = createReferenceAPIComment(t, handler, fixture.citing, "See "+fixture.askRef(ask)+", "+
		refs.BlockRef(fixture.askRef(ask), fixture.part)+" and "+fixture.askRef(fixture.other)+".").ID
	return fixture
}

// askRef is the dispatch:// address of the ask id on the asked issue.
func (f flatAskFixture) askRef(id string) string {
	return "dispatch://" + f.asked + "/ask/" + id
}

// partNode is the graph node id of part partID of the ask id.
func (f flatAskFixture) partNode(id, partID string) string {
	return "ask/" + id + "#" + partID
}

// eachBuild runs read once on an ordinary build and once on a build that creates math.
func eachBuild(t *testing.T, read func(t *testing.T, creating bool)) {
	t.Helper()
	for _, creating := range []bool{false, true} {
		t.Run(fmt.Sprint("creating=", creating), func(t *testing.T) {
			if creating {
				defer pmdoc.CreateStagedForTest()()
			}
			read(t, creating)
		})
	}
}

// An issue's references name an ask by the head of its question, a block ask's a copy of its
// block's flat text, so both versions of the read draw a block ask's name with its dollars as text
// on every build; the ask a request wrote is named by its own question, which a build that creates
// math draws as a formula.
func TestABlockAsksReferenceNamesDrawItsDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		fixture := newFlatAskFixture(t)
		for _, target := range []string{
			"/api/v1/issues/" + fixture.citing + "/references",
			"/api/v2/issues/" + fixture.citing + "/references?relation=links",
		} {
			requireFlatTree(t, "GET "+target+": the block ask's name_tree", referenceNameTree(t, fixture.handler, target, "ask", fixture.ask), flatAskQuestion)
			requireDollarTree(t, referenceNameTree(t, fixture.handler, target, "ask", fixture.other), creating)
		}
	})
}

// The reference graph's read draws a block ask's texts with their dollars as text on every build:
// the excerpt an edge shows at the ask, the head of its question, and at a part of it, the part's
// stored excerpt, and a part's own text and the text a pin to the ask's first revision recorded.
// The ask a request wrote draws its question's `$x$` as a formula on a build that creates math, at
// an edge and as its question part's text.
func TestABlockAsksGraphTextsDrawItsDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		fixture := newFlatAskFixture(t)
		edges := "/api/v1/references?" + url.Values{"from": {"dispatch://" + fixture.citing + "/comment/" + fixture.comment}}.Encode()
		requireFlatTree(t, "the edge's excerpt at the block ask", referenceEdgeExcerptTree(t, fixture.handler, edges, func(node model.GraphNode) bool {
			return node.Kind == "ask" && node.ID == fixture.ask
		}), flatAskQuestion)
		requireFlatTree(t, "the edge's excerpt at the block ask's part", referenceEdgeExcerptTree(t, fixture.handler, edges, func(node model.GraphNode) bool {
			return node.Kind == "block" && node.ID == fixture.partNode(fixture.ask, fixture.part)
		}), flatAskPart)
		requireDollarTree(t, referenceEdgeExcerptTree(t, fixture.handler, edges, func(node model.GraphNode) bool {
			return node.Kind == "ask" && node.ID == fixture.other
		}), creating)

		graph := func(ref string) string { return "/api/v1/references?" + url.Values{"to": {ref}}.Encode() }
		part := refs.BlockRef(fixture.askRef(fixture.ask), fixture.part)
		requireFlatTree(t, "the part's text", treeAt(t, fixture.handler, graph(part), "node.text_tree"), flatAskPart)
		requireFlatTree(t, "the part's pinned text", treeAt(t, fixture.handler, graph(part+"@v1"), "node.pin.text_tree"), flatAskPart)
		question := refs.BlockRef(fixture.askRef(fixture.ask), "b1")
		requireFlatTree(t, "the question part's text", treeAt(t, fixture.handler, graph(question), "node.text_tree"), flatAskQuestion)
		requireDollarTree(t, treeAt(t, fixture.handler, graph(refs.BlockRef(fixture.askRef(fixture.other), "b1")), "node.text_tree"), creating)
	})
}

// A reply naming a part of a block ask quotes its words as their flat text reads, `$n$` included,
// on every build, and the reply's write and every read of it draw the part's excerpt with its
// dollars as text. A reply naming a part of the ask a request wrote draws its `$x$` as a formula
// on a build that creates math.
func TestAReplyToABlockAsksPartQuotesItAndDrawsItsDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		fixture := newFlatAskFixture(t)
		request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+fixture.asked+"/comments", map[string]any{
			"body": "On the cost.", "ask_id": fixture.ask, "reply_to_block": fixture.part, "quote": "Pick $n$",
		}, "alice")
		request.Header.Set("Dispatch-Trees", "1")
		written := httptest.NewRecorder()
		fixture.handler.ServeHTTP(written, request)
		if written.Code != http.StatusCreated {
			t.Fatalf("reply quoting %q of the block ask's part: status=%d body=%s", "Pick $n$", written.Code, written.Body.String())
		}
		reply := decodeBody[model.Comment](t, written)
		if reply.ReplyBlock == nil || reply.ReplyBlock.Text != flatAskPart || reply.ReplyBlock.Quote == nil || *reply.ReplyBlock.Quote != "Pick $n$" {
			t.Fatalf("the reply names %+v, want the part %q quoting %q", reply.ReplyBlock, flatAskPart, "Pick $n$")
		}
		answered, _ := valueAt(t, written, "reply_block.text_tree")
		requireFlatTree(t, "the write's reply_block.text_tree", answered, flatAskPart)
		requireFlatTree(t, "GET the reply's reply_block.text_tree", treeAt(t, fixture.handler, "/api/v1/comments/"+reply.ID, "comment.reply_block.text_tree"), flatAskPart)

		other := dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/issues/"+fixture.asked+"/comments", map[string]any{
			"body": "On the other question.", "ask_id": fixture.other, "reply_to_block": "b1",
		}, "alice")
		if other.Code != http.StatusCreated {
			t.Fatalf("reply to the other ask's question: status=%d body=%s", other.Code, other.Body.String())
		}
		requireDollarTree(t, treeAt(t, fixture.handler, "/api/v1/comments/"+decodeBody[model.Comment](t, other).ID, "comment.reply_block.text_tree"), creating)
	})
}

// decisionTextTrees is the text_tree of the Decisions read's entry of the ask askID on issue key,
// and of the old decisions member's copy of it, both read with `Dispatch-Trees: 1`; the ask must
// be answered for the member to hold it.
func decisionTextTrees(t *testing.T, handler http.Handler, key, askID string) (entry, decision json.RawMessage) {
	t.Helper()
	read := "/api/v1/issues/" + key + "/decisions"
	view := readIssueDecisions(t, handler, key)
	for index, held := range view.Entries {
		if held.Node.Kind == "ask" && held.Node.ID == askID {
			entry = treeAt(t, handler, read, fmt.Sprintf("entries.%d.text_tree", index))
		}
	}
	for index, held := range view.Decisions {
		if slices.Contains(held.Asks, askID) {
			decision = treeAt(t, handler, read, fmt.Sprintf("decisions.%d.text_tree", index))
		}
	}
	if entry == nil || decision == nil {
		t.Fatalf("the Decisions read holds no entry or no decision of ask %s: %s %s", askID, asJSON(t, view.Entries), asJSON(t, view.Decisions))
	}
	return entry, decision
}

// A person's decision is its ask's question, so the Decisions read draws a block ask's entry, and
// once answered the old decisions member's copy of it, with the question's dollars as text on
// every build. The ask a request wrote draws its question's `$x$` as a formula on a build that
// creates math, in both members.
func TestAPersonDecisionOfABlockAskDrawsItsQuestionsDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		fixture := newFlatAskFixture(t)
		answerSearchAsk(t, fixture.handler, fixture.ask, map[string]any{"selected": []string{"Other"}})
		answerSearchAsk(t, fixture.handler, fixture.other, map[string]any{"selected": []string{"Yes"}})
		entry, decision := decisionTextTrees(t, fixture.handler, fixture.asked, fixture.ask)
		requireFlatTree(t, "the block ask's entry text_tree", entry, flatAskQuestion)
		requireFlatTree(t, "the block ask's decision text_tree", decision, flatAskQuestion)
		entry, decision = decisionTextTrees(t, fixture.handler, fixture.asked, fixture.other)
		requireDollarTree(t, entry, creating)
		requireDollarTree(t, decision, creating)
	})
}

// The batched reference read draws a part of a block ask whole, its question part and its option
// part each with its dollars as text on every build, and the question part of the ask a request
// wrote with its `$x$` as a formula on a build that creates math.
func TestABlockAsksPartAsAReferenceTargetDrawsItsDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		fixture := newFlatAskFixture(t)
		target := "/api/v1/reference-targets?" + url.Values{"ref": {
			refs.BlockRef(fixture.askRef(fixture.ask), fixture.part),
			refs.BlockRef(fixture.askRef(fixture.ask), "b1"),
			refs.BlockRef(fixture.askRef(fixture.other), "b1"),
		}}.Encode()
		requireFlatTree(t, "the option part's text_tree", treeAt(t, fixture.handler, target, "targets.0.text_tree"), flatAskPart)
		requireFlatTree(t, "the question part's text_tree", treeAt(t, fixture.handler, target, "targets.1.text_tree"), flatAskQuestion)
		requireDollarTree(t, treeAt(t, fixture.handler, target, "targets.2.text_tree"), creating)
	})
}
