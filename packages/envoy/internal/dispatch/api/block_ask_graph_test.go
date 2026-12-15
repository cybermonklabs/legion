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

// The flat texts of the block ask newFlatAskFixture writes: its question and its first option's
// part, as the ask's row and its parts store them once the block's escapes are gone, and the
// question of the ask a request wrote beside it.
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

// eachBuildOverAFlatAsk runs read once on an ordinary build and once on a build that creates
// math, each over a fixture of its own written on that build.
func eachBuildOverAFlatAsk(t *testing.T, read func(t *testing.T, fixture flatAskFixture, creating bool)) {
	t.Helper()
	for _, creating := range []bool{false, true} {
		t.Run(fmt.Sprint("creating=", creating), func(t *testing.T) {
			if creating {
				defer pmdoc.CreateStagedForTest()()
			}
			read(t, newFlatAskFixture(t), creating)
		})
	}
}

// linkNameTree is the name and the name_tree, read with `Dispatch-Trees: 1`, of the row an issue's
// references read at target lists for the node picked chooses: a row of links in GET
// /api/v1/issues/{key}/references, a row of items in a page of GET /api/v2/issues/{key}/references.
func linkNameTree(t *testing.T, handler http.Handler, target string, picked func(model.GraphNode) bool) (string, json.RawMessage) {
	t.Helper()
	answer := treesRequest(t, handler, target, true)
	type row struct {
		Node     model.GraphNode `json:"node"`
		Name     string          `json:"name"`
		NameTree json.RawMessage `json:"name_tree"`
	}
	var read struct {
		Links []row `json:"links"`
		Items []row `json:"items"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode GET %s: %v", target, err)
	}
	for _, listed := range append(read.Links, read.Items...) {
		if picked(listed.Node) && listed.NameTree != nil {
			return listed.Name, listed.NameTree
		}
	}
	t.Fatalf("GET %s lists no wanted node with a name_tree: %s", target, answer.Body.String())
	return "", nil
}

// An issue's references name an ask by the head of its question, a block ask's a copy of its
// block's flat text, so both versions of the read draw a block ask's name with its dollars as text
// on every build; the ask a request wrote is named by its own question, which a build that creates
// math draws as a formula.
func TestABlockAsksReferenceNamesDrawItsDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuildOverAFlatAsk(t, func(t *testing.T, fixture flatAskFixture, creating bool) {
		for _, target := range []string{
			"/api/v1/issues/" + fixture.citing + "/references",
			"/api/v2/issues/" + fixture.citing + "/references?relation=links",
		} {
			name, tree := linkNameTree(t, fixture.handler, target, func(node model.GraphNode) bool {
				return node.Kind == "ask" && node.ID == fixture.ask
			})
			if name != flatAskQuestion {
				t.Errorf("GET %s names the block ask %q, want %q", target, name, flatAskQuestion)
			}
			requireFlatTree(t, "GET "+target+": the block ask's name_tree", tree, flatAskQuestion)
			_, tree = linkNameTree(t, fixture.handler, target, func(node model.GraphNode) bool {
				return node.Kind == "ask" && node.ID == fixture.other
			})
			requireDollarTree(t, tree, creating)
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
	eachBuildOverAFlatAsk(t, func(t *testing.T, fixture flatAskFixture, creating bool) {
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
	eachBuildOverAFlatAsk(t, func(t *testing.T, fixture flatAskFixture, creating bool) {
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

// A person's decision is its ask's question, so the Decisions read draws a block ask's entry, and
// once answered the old decisions member's copy of it, with the question's dollars as text on
// every build. The ask a request wrote draws its question's `$x$` as a formula on a build that
// creates math, in both members.
func TestAPersonDecisionOfABlockAskDrawsItsQuestionsDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuildOverAFlatAsk(t, func(t *testing.T, fixture flatAskFixture, creating bool) {
		answerSearchAsk(t, fixture.handler, fixture.ask, map[string]any{"selected": []string{"Other"}})
		answerSearchAsk(t, fixture.handler, fixture.other, map[string]any{"selected": []string{"Yes"}})
		read := "/api/v1/issues/" + fixture.asked + "/decisions"
		view := readIssueDecisions(t, fixture.handler, fixture.asked)
		entry := func(id string) json.RawMessage {
			t.Helper()
			for index, held := range view.Entries {
				if held.Node.Kind == "ask" && held.Node.ID == id {
					return treeAt(t, fixture.handler, read, fmt.Sprintf("entries.%d.text_tree", index))
				}
			}
			t.Fatalf("the Decisions read holds no entry of ask %s: %s", id, asJSON(t, view.Entries))
			return nil
		}
		compat := func(id string) json.RawMessage {
			t.Helper()
			for index, decision := range view.Decisions {
				if slices.Contains(decision.Asks, id) {
					return treeAt(t, fixture.handler, read, fmt.Sprintf("decisions.%d.text_tree", index))
				}
			}
			t.Fatalf("the decisions member holds no decision of ask %s: %s", id, asJSON(t, view.Decisions))
			return nil
		}
		requireFlatTree(t, "the block ask's entry text_tree", entry(fixture.ask), flatAskQuestion)
		requireFlatTree(t, "the block ask's decision text_tree", compat(fixture.ask), flatAskQuestion)
		requireDollarTree(t, entry(fixture.other), creating)
		requireDollarTree(t, compat(fixture.other), creating)
	})
}

// The batched reference read draws a part of a block ask whole, its question part and its option
// part each with its dollars as text on every build, and the question part of the ask a request
// wrote with its `$x$` as a formula on a build that creates math.
func TestABlockAsksPartAsAReferenceTargetDrawsItsDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuildOverAFlatAsk(t, func(t *testing.T, fixture flatAskFixture, creating bool) {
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
