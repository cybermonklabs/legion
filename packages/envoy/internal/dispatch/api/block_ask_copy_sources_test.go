package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// blockAskServer is blockAskHandler with the server it registered, whose document service a test
// wraps once its asks are seeded.
func blockAskServer(t *testing.T) (http.Handler, *store.Store, *server) {
	t.Helper()
	handler, database, _, served := newInteractionServer(t, func(database *store.Store) docs.API {
		documentService := docs.New(docs.Deps{Store: database, Identity: headerIdentity(database), Settle: 20 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	return handler, database, served
}

// askBlockReads is a document service that counts its reads of the blocks of asks (AskRenderings)
// and fails each once failing is set, as a document whose store or room cannot answer does, once
// notRead is set, as a document the service logged and did not read does
// (docs.ErrAskBlocksNotRead), or once canceling holds the end of the request that reads, as a read
// whose request has ended does. It calls that end itself, since an error that carries a
// cancellation while the request stands, as a failed room's cause can, draws the rows
// (drawsFromRows).
type askBlockReads struct {
	docs.API
	reads     atomic.Int64
	failing   atomic.Bool
	notRead   atomic.Bool
	canceling atomic.Pointer[context.CancelFunc]
}

func (d *askBlockReads) AskRenderings(ctx context.Context, artifactID string, blockIDs []string) (map[string]docs.AskBlockRendering, error) {
	d.reads.Add(1)
	switch end := d.canceling.Load(); {
	case end != nil:
		(*end)()
		return nil, fmt.Errorf("read the blocks of asks: %w", ctx.Err())
	case d.failing.Load():
		return nil, fmt.Errorf("read the blocks of asks: %w", docs.ErrServiceUnavailable)
	case d.notRead.Load():
		return nil, fmt.Errorf("%w: the fold panicked", docs.ErrAskBlocksNotRead)
	}
	return d.API.AskRenderings(ctx, artifactID, blockIDs)
}

// copiedAsk is a block ask whose question `Ship $x^2$ now?` holds a formula and whose option
// `Pick \$n\$` holds escaped dollars, answered with that option and the words `Use $x$`, so its
// answer part is answeredPartWhole; question is the row's question on the build that seeded it.
type copiedAsk struct {
	handler  http.Handler
	database *store.Store
	reads    *askBlockReads
	issue    string
	ask      string
	question string
	answer   string
}

// newCopiedAsk seeds a copiedAsk on the build the test runs on, the server's document service
// wrapped in an askBlockReads after the seed.
func newCopiedAsk(t *testing.T, creating bool) copiedAsk {
	t.Helper()
	fixture := copiedAsk{question: "Ship $x^2$ now?"}
	if creating {
		fixture.question = "Ship x^2 now?"
	}
	var served *server
	fixture.handler, fixture.database, served = blockAskServer(t)
	issue, ask := seedBlockAsk(t, fixture.handler, "Copied sources", "ship",
		":::ask{#ship urgency=\"med\"}\nShip $x^2$ now?\n\n- Pick \\$n\\$\n- No\n:::\n", fixture.question)
	fixture.issue, fixture.ask = issue.Key, ask
	answerSearchAsk(t, fixture.handler, ask, map[string]any{"selected": []string{"Pick $n$"}, "text": "Use $x$"})
	answers := askPartIDs(t, fixture.database, ask)[refs.AskAnswerPart]
	if len(answers) != 1 {
		t.Fatalf("the answered block ask holds the answer parts %v, want one", answers)
	}
	fixture.answer = answers[0]
	fixture.reads = &askBlockReads{API: served.deps.Docs}
	served.deps.Docs = fixture.reads
	return fixture
}

// reply writes a reply to block of the ask, read with `Dispatch-Trees: 1`, and answers it with the
// tree its write drew of the block's excerpt.
func (f copiedAsk) reply(t *testing.T, block string) (model.Comment, json.RawMessage) {
	t.Helper()
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{
		"body": "On the ask.", "ask_id": f.ask, "reply_to_block": block,
	}, "alice")
	request.Header.Set(displayTreesHeader, "1")
	written := httptest.NewRecorder()
	f.handler.ServeHTTP(written, request)
	if written.Code != http.StatusCreated {
		t.Fatalf("reply to block %s of the block ask: status=%d body=%s", block, written.Code, written.Body.String())
	}
	tree, _ := valueAt(t, written, "reply_block.text_tree")
	return decodeBody[model.Comment](t, written), tree
}

// edges writes, on an issue of its own, a comment that cites the ask and each of blocks, and
// answers that issue's key and the reference graph's read of the comment's edges.
func (f copiedAsk) edges(t *testing.T, blocks ...string) (string, string) {
	t.Helper()
	askRef := "dispatch://" + f.issue + "/ask/" + f.ask
	cited := []string{askRef}
	for _, block := range blocks {
		cited = append(cited, refs.BlockRef(askRef, block))
	}
	citing := createReferenceAPIIssue(t, f.handler, "TEST").Key
	comment := createReferenceAPIComment(t, f.handler, citing, "See "+strings.Join(cited, " and ")+".").ID
	return citing, "/api/v1/references?" + url.Values{"from": {"dispatch://" + citing + "/comment/" + comment}}.Encode()
}

// v2ReplyTrees reads the issue's v2 comment page with its trees, failing where it does not answer
// or leaves out a comment replies names.
func v2ReplyTrees(t *testing.T, handler http.Handler, issue string, replies map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	page := treesRequest(t, handler, "/api/v2/issues/"+issue+"/comments", true)
	if page.Code != http.StatusOK {
		t.Fatalf("GET the issue's v2 comments: status=%d body=%s", page.Code, page.Body.String())
	}
	for id := range replies {
		v2ItemIndex(t, page, id)
	}
	return page
}

// v2ItemIndex is the index in a v2 page's items of the item whose id is id.
func v2ItemIndex(t *testing.T, page *httptest.ResponseRecorder, id string) int {
	t.Helper()
	var read struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(page.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the v2 page: %v", err)
	}
	for index, item := range read.Items {
		if item.ID == id {
			return index
		}
	}
	t.Fatalf("the v2 page holds no item %s: %s", id, page.Body.String())
	return -1
}

// edgeAt picks the edge at the node id of kind.
func edgeAt(kind, id string) func(model.GraphNode) bool {
	return func(node model.GraphNode) bool { return node.Kind == kind && node.ID == id }
}

// listedReplyTrees reads the issue's comment list with its trees and answers the response and the
// reply_block.text_tree of each comment replies names, failing where a comment draws no body_tree
// or the list leaves a reply out.
func listedReplyTrees(t *testing.T, handler http.Handler, issue string, replies map[string]string) (*httptest.ResponseRecorder, map[string]json.RawMessage) {
	t.Helper()
	list := treesRequest(t, handler, "/api/v1/issues/"+issue+"/comments", true)
	if list.Code != http.StatusOK {
		t.Fatalf("GET the issue's comments: status=%d body=%s", list.Code, list.Body.String())
	}
	var comments []struct {
		ID         string          `json:"id"`
		BodyTree   json.RawMessage `json:"body_tree"`
		ReplyBlock *struct {
			TextTree json.RawMessage `json:"text_tree"`
		} `json:"reply_block"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &comments); err != nil {
		t.Fatalf("decode the issue's comments: %v", err)
	}
	trees := map[string]json.RawMessage{}
	for _, comment := range comments {
		if comment.BodyTree == nil {
			t.Errorf("the comment list drew no body_tree of comment %s", comment.ID)
		}
		if _, replied := replies[comment.ID]; replied && comment.ReplyBlock != nil {
			trees[comment.ID] = comment.ReplyBlock.TextTree
		}
	}
	if len(trees) != len(replies) {
		t.Fatalf("the comment list shows %d of the %d replies' blocks: %s", len(trees), len(replies), list.Body.String())
	}
	return list, trees
}

// A copy of a block ask's text that a read shows beside other texts - an edge's excerpt at the ask,
// its question part or its answer part, and a reply's excerpt of a part, as the write answers the
// reply, as a read of the reply does and in the issue's comment list - draws as the flat text it
// is a copy of where a read of its sources fails, the ask's document or its answer's stored label
// renderings, and the failure is logged: the read answers, and every other text keeps its tree.
// The comment list drawn so goes out with no validator and its bytes are kept under no key, so
// once the sources answer again the next read draws each copy from them. A read of the document that fails because
// its request ended fails the read instead. On the ordinary build the document is never read for a
// copy (its stamp reads no math), so only the answer's failure is logged.
func TestACopyOfABlockAsksTextDrawsAsItsFlatTextWhereItsSourcesFail(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy, and
	// captureDebugLog swaps the default logger.
	eachBuild(t, func(t *testing.T, creating bool) {
		ctx := context.Background()
		fixture := newCopiedAsk(t, creating)
		_, edges := fixture.edges(t, "b1", fixture.answer)
		if creating {
			requestCtx, endRequest := context.WithCancel(ctx)
			defer endRequest()
			fixture.reads.canceling.Store(&endRequest)
			request := httptest.NewRequestWithContext(requestCtx, http.MethodGet, edges, nil)
			request.Header.Set("X-Dispatch-User", "alice")
			request.Header.Set(displayTreesHeader, "1")
			ended := httptest.NewRecorder()
			fixture.handler.ServeHTTP(ended, request)
			if ended.Code == http.StatusOK {
				t.Fatalf("GET %s whose document read ended with its request: status=200, want a failure: %s", edges, ended.Body.String())
			}
			fixture.reads.canceling.Store(nil)
		}
		fixture.reads.failing.Store(true)
		if _, err := fixture.database.Pool.Exec(ctx, `alter table ask_chosen_label_sources rename to unavailable_chosen_sources`); err != nil {
			t.Fatalf("make the stored label renderings unreadable: %v", err)
		}
		logged := captureDebugLog(t)

		requireFlatTree(t, "the edge's excerpt at the ask", referenceEdgeExcerptTree(t, fixture.handler, edges, edgeAt("ask", fixture.ask)), fixture.question)
		requireFlatTree(t, "the edge's excerpt at the question part", referenceEdgeExcerptTree(t, fixture.handler, edges,
			edgeAt("block", "ask/"+fixture.ask+"#b1")), fixture.question)
		requireFlatTree(t, "the edge's excerpt at the answer part", referenceEdgeExcerptTree(t, fixture.handler, edges,
			edgeAt("block", "ask/"+fixture.ask+"#"+fixture.answer)), answeredPartWhole)

		wholes := map[string]string{"b1": fixture.question, fixture.answer: answeredPartWhole}
		replies := map[string]string{}
		for block, whole := range wholes {
			reply, written := fixture.reply(t, block)
			replies[reply.ID] = block
			requireFlatTree(t, "the write's reply_block.text_tree of block "+block, written, whole)
			requireFlatTree(t, "GET the reply's reply_block.text_tree of block "+block,
				treeAt(t, fixture.handler, "/api/v1/comments/"+reply.ID, "comment.reply_block.text_tree"), whole)
		}
		list, trees := listedReplyTrees(t, fixture.handler, fixture.issue, replies)
		for id, block := range replies {
			requireFlatTree(t, "the comment list's reply_block.text_tree of block "+block, trees[id], wholes[block])
		}
		if etag := list.Header().Get("ETag"); etag != "" {
			t.Fatalf("the comment list that drew its copies flat carries the ETag %s, want none", etag)
		}
		// The v2 page that drew its copies flat goes out validated by its own bytes, and is kept by
		// no one: the read after the sources answer is drawn from them again.
		v2ReplyTrees(t, fixture.handler, fixture.issue, replies)

		warned := func(message string) bool {
			return slices.ContainsFunc(strings.Split(logged.String(), "\n"), func(line string) bool {
				return strings.Contains(line, "level=WARN") && strings.Contains(line, message)
			})
		}
		if !warned("read the answers of the block asks whose answer part a read copies failed") {
			t.Errorf("no warning says the answers' sources failed: %s", logged.String())
		}
		if documents := warned("read a document's block asks failed"); documents != creating {
			t.Errorf("a warning says the documents failed: %t, want %t: %s", documents, creating, logged.String())
		}

		fixture.reads.failing.Store(false)
		if _, err := fixture.database.Pool.Exec(ctx, `alter table unavailable_chosen_sources rename to ask_chosen_label_sources`); err != nil {
			t.Fatalf("make the stored label renderings readable again: %v", err)
		}
		list, trees = listedReplyTrees(t, fixture.handler, fixture.issue, replies)
		if list.Header().Get("ETag") == "" {
			t.Fatalf("the comment list read from its sources carries no ETag")
		}
		pageV2 := v2ReplyTrees(t, fixture.handler, fixture.issue, replies)
		for id, block := range replies {
			tree, _ := valueAt(t, pageV2, fmt.Sprintf("items.%d.reply_block.text_tree", v2ItemIndex(t, pageV2, id)))
			var got, want any
			if json.Unmarshal(tree, &got) != nil || json.Unmarshal(trees[id], &want) != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("the v2 comment page's reply_block.text_tree of block %s once its sources answer is %s, want the v1 list's %s", block, tree, trees[id])
			}
		}
		for id, block := range replies {
			what := "the comment list's reply_block.text_tree of block " + block + " once its sources answer"
			switch {
			case block == fixture.answer:
				requireAnswerPartTree(t, what, trees[id], creating)
			case creating:
				requireFormula(t, what, trees[id], "x^2")
			default:
				requireFlatTree(t, what, trees[id], fixture.question)
			}
		}
	})
}

// A copy of a block ask's question reads the ask's document only where the document's newest
// version reads math by its stamp, the only version settlement writes beside the row that can give
// the question a formula. So on the ordinary build no read of a copy - an edge's excerpt at the
// ask or at its question part, the name an issue's references give the ask, the question part's
// text and the text a pin to it recorded, its text as a reference target, the Decisions read's
// entry and decision of the ask, and a reply's excerpt of the question part as its write answers
// it, as a read of the reply does and in the issue's comment list - reads the document, and each
// draws the row's flat text; on a build that creates math, where the question's formula draws from
// the document, they read it.
func TestACopyOfABlockAsksQuestionReadsItsDocumentOnlyWhereItsStampReadsMath(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		fixture := newCopiedAsk(t, creating)
		citing, edges := fixture.edges(t, "b1")
		fixture.reads.reads.Store(0)
		draws := func(what string, tree json.RawMessage) {
			t.Helper()
			if creating {
				requireFormula(t, what, tree, "x^2")
				return
			}
			requireFlatTree(t, what, tree, fixture.question)
		}

		referenceEdgeExcerptTree(t, fixture.handler, edges, edgeAt("ask", fixture.ask))
		draws("the edge's excerpt at the question part", referenceEdgeExcerptTree(t, fixture.handler, edges, edgeAt("block", "ask/"+fixture.ask+"#b1")))
		for _, target := range []string{
			"/api/v1/issues/" + citing + "/references",
			"/api/v2/issues/" + citing + "/references?relation=links",
		} {
			referenceNameTree(t, fixture.handler, target, "ask", fixture.ask)
		}
		question := refs.BlockRef("dispatch://"+fixture.issue+"/ask/"+fixture.ask, "b1")
		graph := func(ref string) string { return "/api/v1/references?" + url.Values{"to": {ref}}.Encode() }
		draws("the question part's text", treeAt(t, fixture.handler, graph(question), "node.text_tree"))
		draws("the question part's pinned text", treeAt(t, fixture.handler, graph(question+"@v1"), "node.pin.text_tree"))
		draws("the question part's reference target", treeAt(t, fixture.handler,
			"/api/v1/reference-targets?"+url.Values{"ref": {question}}.Encode(), "targets.0.text_tree"))
		entry, decision := decisionTextTrees(t, fixture.handler, fixture.issue, fixture.ask)
		draws("the Decisions read's entry", entry)
		draws("the Decisions read's decision", decision)
		reply, written := fixture.reply(t, "b1")
		draws("the write's reply_block.text_tree", written)
		draws("GET the reply's reply_block.text_tree", treeAt(t, fixture.handler, "/api/v1/comments/"+reply.ID, "comment.reply_block.text_tree"))
		_, trees := listedReplyTrees(t, fixture.handler, fixture.issue, map[string]string{reply.ID: "b1"})
		draws("the comment list's reply_block.text_tree", trees[reply.ID])
		if reads := fixture.reads.reads.Load(); (reads > 0) != creating {
			t.Fatalf("the copies of the question read the ask's document %d time(s), want reads: %t", reads, creating)
		}
	})
}

// requireTaskWithoutComment states that tree draws a task and no html node: its task-form comment
// left out.
func requireTaskWithoutComment(t *testing.T, what string, tree json.RawMessage) {
	t.Helper()
	var drawn drawnNode
	if err := json.Unmarshal(tree, &drawn); err != nil {
		t.Fatalf("decode %s: %v", what, err)
	}
	if task, html := drawnTask(drawn); task == nil || html {
		t.Fatalf("%s %s draws a task: %t and an html node: %t, want the task and no html node", what, tree, task != nil, html)
	}
}

// requireFlatWithoutComment states that tree is the reading of whole as the flat text it is, cut
// as an excerpt is, with its task-form comment left out. Where whole holds a dollar, the tree also
// holds no formula, so a break of the flat-text grammar that moved the reading compared with would
// still fail it, as requireFlatTree does.
func requireFlatWithoutComment(t *testing.T, what string, tree json.RawMessage, whole string) {
	t.Helper()
	hidden := []int{strings.Index(whole, pmdoc.TaskFormComment)}
	if want := pmdoc.DisplayFlatTextGrammar().Cut().DisplayJSONWithout(whole, pmdoc.DisplayLatest, hidden); !jsonEqual(t, tree, string(want)) {
		t.Fatalf("%s drew %s, want the flat reading of %q with its comment left out: %s", what, tree, whole, want)
	}
	if strings.Contains(whole, "$") {
		if sources := mathCutTreeSources(t, displaymodel.DisplayTree(tree)); len(sources) != 0 {
			t.Fatalf("%s drew the formulas %q in %s, want each dollar of %q as itself", what, sources, tree, whole)
		}
	}
}

// An edge's excerpt at a block ask's answer part leaves out a task-form comment the answerer's
// words hold, as a cut of a request's text does (graph_excerpt_comments.go), while each piece
// draws as its own reading does: on a build that creates math the chosen label's `$n$` as the
// characters it holds and the words' `$x$` as a formula, with the task's box and no html node; on
// the ordinary build the one reading of the whole part with the comment left out, as main draws
// it. Where the part draws as the flat text it is - here because its answer's stored label
// renderings cannot be read - the comment is left out of that reading too, on every build.
func TestAnAnswerPartsExcerptLeavesOutTheTaskFormCommentsOfItsWords(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		const words = "Use $x$\n\n- [x] <!-- -->\n  # KEEP\n\nDone."
		const whole = "Pick $n$ - " + words
		handler, database := blockAskHandler(t)
		issue, ask := seedBlockAsk(t, handler, "Answer tasks", "which", ":::ask{#which urgency=\"med\"}\nWhich one?\n\n- Pick \\$n\\$\n- No\n:::\n", "Which one?")
		answerSearchAsk(t, handler, ask, map[string]any{"selected": []string{"Pick $n$"}, "text": words})
		answers := askPartIDs(t, database, ask)[refs.AskAnswerPart]
		if len(answers) != 1 {
			t.Fatalf("the answered block ask holds the answer parts %v, want one", answers)
		}
		part := refs.BlockRef("dispatch://"+issue.Key+"/ask/"+ask, answers[0])
		citing := createReferenceAPIIssue(t, handler, "TEST").Key
		comment := createReferenceAPIComment(t, handler, citing, "See "+part+".").ID
		edges := "/api/v1/references?" + url.Values{"from": {"dispatch://" + citing + "/comment/" + comment}}.Encode()
		tree := referenceEdgeExcerptTree(t, handler, edges, edgeAt("block", "ask/"+ask+"#"+answers[0]))

		requireTaskWithoutComment(t, "the excerpt's tree", tree)
		if creating {
			sources := mathCutTreeSources(t, displaymodel.DisplayTree(tree))
			if text := treeText(t, tree); !slices.Equal(sources, []string{"x"}) || !strings.HasPrefix(text, "Pick $n$ - Use x") {
				t.Fatalf("the excerpt drew the formulas %q and the text %q, want the label's $n$ as text and the formula x: %s", sources, text, tree)
			}
		} else {
			requireFlatWithoutComment(t, "the excerpt", tree, whole)
		}

		if _, err := database.Pool.Exec(context.Background(), `alter table ask_chosen_label_sources rename to unavailable_chosen_sources`); err != nil {
			t.Fatalf("make the stored label renderings unreadable: %v", err)
		}
		flat := referenceEdgeExcerptTree(t, handler, edges, edgeAt("block", "ask/"+ask+"#"+answers[0]))
		requireTaskWithoutComment(t, "the excerpt drawn as its flat text", flat)
		requireFlatWithoutComment(t, "the excerpt drawn as its flat text", flat, whole)
	})
}

// A block question's flat text holds a task-form comment where its document writes the task's
// line as escaped text, and an edge's excerpt at the question part leaves that comment out as the
// excerpt of any flat text does, while drawing as every copy of the question draws: on the
// ordinary build, whose document's stamp reads no math, as the flat text with the comment left
// out, as main draws it; on a build that creates math, from its document, which gives the
// question's formula and keeps the escaped line as text.
func TestABlockQuestionsExcerptLeavesOutTheTaskFormCommentOfItsFlatText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		question := "Ship $x^2$ now?\n\n- [x] <!-- -->\n\n# KEEP"
		if creating {
			question = "Ship x^2 now?\n\n- [x] <!-- -->\n\n# KEEP"
		}
		handler, _ := blockAskHandler(t)
		issue, ask := seedBlockAsk(t, handler, "Question tasks", "ship",
			":::ask{#ship urgency=\"med\"}\nShip $x^2$ now?\n\n\\- [x] \\<!-- -->\n\n\\# KEEP\n\n- Yes\n- No\n:::\n", question)
		part := refs.BlockRef("dispatch://"+issue.Key+"/ask/"+ask, "b1")
		citing := createReferenceAPIIssue(t, handler, "TEST").Key
		comment := createReferenceAPIComment(t, handler, citing, "See "+part+".").ID
		edges := "/api/v1/references?" + url.Values{"from": {"dispatch://" + citing + "/comment/" + comment}}.Encode()
		tree := referenceEdgeExcerptTree(t, handler, edges, edgeAt("block", "ask/"+ask+"#b1"))
		if !creating {
			requireTaskWithoutComment(t, "the excerpt at the question part", tree)
			requireFlatWithoutComment(t, "the excerpt at the question part", tree, question)
			return
		}
		requireFormula(t, "the excerpt at the question part", tree, "x^2")
		var drawn drawnNode
		if err := json.Unmarshal(tree, &drawn); err != nil {
			t.Fatalf("decode the excerpt's tree: %v", err)
		}
		if _, html := drawnTask(drawn); html {
			t.Fatalf("the excerpt at the question part %s draws an html node", tree)
		}
	})
}
