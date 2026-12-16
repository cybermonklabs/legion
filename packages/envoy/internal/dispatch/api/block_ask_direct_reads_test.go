package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// requireCharactersTree states that tree, the tree what names, draws text as the characters it
// holds: no formula, and the text of its nodes is text's.
func requireCharactersTree(t *testing.T, what string, tree json.RawMessage, text string) {
	t.Helper()
	if tree == nil {
		t.Fatalf("%s drew no tree, want the text %q", what, text)
	}
	sources := mathCutTreeSources(t, displaymodel.DisplayTree(tree))
	if drawn := treeText(t, tree); len(sources) != 0 || strings.TrimSpace(drawn) != strings.TrimSpace(text) {
		t.Fatalf("%s drew the formulas %q and the text %q, want the text %q: %s", what, sources, drawn, text, tree)
	}
}

// stampReadsMath stamps every version of the document artifactID to read math, as a creating
// build writes it, so every read of its block asks reads it.
func stampReadsMath(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`update artifact_versions set renderer_version = $2 where artifact_id = $1`, artifactID, pmdoc.MathRendererVersion); err != nil {
		t.Fatalf("stamp the document's versions to read math: %v", err)
	}
}

// requireValidated states that page, an events page, carries its validator: the read of its block
// asks' documents did not fail, so the page is kept.
func requireValidated(t *testing.T, what string, page *httptest.ResponseRecorder) {
	t.Helper()
	if page.Header().Get("ETag") == "" {
		t.Fatalf("%s carries no ETag, want one: a state of the document is no failure of its read", what)
	}
}

// On a build that creates math, every copy of a block question whose document escapes its dollars,
// `Cost \$n\$ now?`, draws `$n$` as the characters it holds, whether the document reads math by its
// stamp or not: a head of the question - the excerpt an edge shows at the ask and the name an
// issue's references give it, the question's first 240 runes - as the flat text it is cut from
// (flatHeadInto), and the whole question - the excerpt an edge shows at its question part and a
// reply's excerpt of that part - as its row's flat text where the document gives it no formula.
func TestAHeadOfABlockQuestionDrawsItsEscapedDollarsAsTextOnABuildThatCreatesMath(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	const more = " Say more."
	question := "Cost $n$ now?" + strings.Repeat(more, 30)
	head := question[:240]
	markdown := ":::ask{#cost urgency=\"med\"}\nCost \\$n\\$ now?" + strings.Repeat(more, 30) + "\n\n- Yes\n- No\n:::\n"
	for _, stamped := range []bool{false, true} {
		t.Run(fmt.Sprint("math-stamped=", stamped), func(t *testing.T) {
			handler, _ := blockAskHandler(t)
			var issue, ask string
			func() {
				if stamped {
					defer pmdoc.CreateStagedForTest()()
				}
				seeded, id := seedBlockAsk(t, handler, "Escaped head", "cost", markdown, question)
				issue, ask = seeded.Key, id
			}()
			defer pmdoc.CreateStagedForTest()()
			askRef := "dispatch://" + issue + "/ask/" + ask
			citing := createReferenceAPIIssue(t, handler, "TEST").Key
			comment := createReferenceAPIComment(t, handler, citing, "See "+askRef+" and "+refs.BlockRef(askRef, "b1")+".").ID
			edges := "/api/v1/references?" + url.Values{"from": {"dispatch://" + citing + "/comment/" + comment}}.Encode()
			requireCharactersTree(t, "the edge's excerpt at the ask", referenceEdgeExcerptTree(t, handler, edges, edgeAt("ask", ask)), head)
			requireCharactersTree(t, "the edge's excerpt at the question part", referenceEdgeExcerptTree(t, handler, edges, edgeAt("block", "ask/"+ask+"#b1")), question)
			for _, target := range []string{
				"/api/v1/issues/" + citing + "/references",
				"/api/v2/issues/" + citing + "/references?relation=links",
			} {
				requireCharactersTree(t, "GET "+target+": the block ask's name_tree", referenceNameTree(t, handler, target, "ask", ask), head)
			}
			request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
				"body": "On the question.", "ask_id": ask, "reply_to_block": "b1",
			}, "alice")
			request.Header.Set(displayTreesHeader, "1")
			written := httptest.NewRecorder()
			handler.ServeHTTP(written, request)
			if written.Code != http.StatusCreated {
				t.Fatalf("reply to the block ask's question part: status=%d body=%s", written.Code, written.Body.String())
			}
			tree, _ := valueAt(t, written, "reply_block.text_tree")
			requireCharactersTree(t, "the write's reply_block.text_tree", tree, question)
			reply := decodeBody[model.Comment](t, written)
			requireCharactersTree(t, "GET the reply's reply_block.text_tree", treeAt(t, handler, "/api/v1/comments/"+reply.ID, "comment.reply_block.text_tree"), question)
		})
	}
}

// An answer part splits by the answer its ask holds as the ask's node holds it, the one read of an
// answer (asks.ReadAnswer), never by the copy the ask's row keeps: where the row's copy holds other
// words, the part still draws by the node's answer - on a build that creates math, the label's
// `$n$` as text beside the words' formula - as every other read of the answer shows it.
func TestAnAnswerPartSplitsByTheAnswerItsNodeHolds(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		handler, database := blockAskHandler(t)
		issue, ask := seedBlockAsk(t, handler, "Node answer", "which", ":::ask{#which urgency=\"med\"}\nWhich one?\n\n- Pick \\$n\\$\n- No\n:::\n", "Which one?")
		answerSearchAsk(t, handler, ask, map[string]any{"selected": []string{"Pick $n$"}, "text": "Use $x$"})
		answers := askPartIDs(t, database, ask)[refs.AskAnswerPart]
		if len(answers) != 1 {
			t.Fatalf("the answered block ask holds the answer parts %v, want one", answers)
		}
		changed, err := database.Pool.Exec(context.Background(),
			`update asks set answer = jsonb_set(answer, '{text}', '"Other words"') where id = $1::uuid and node_kind is not null`, ask)
		if err != nil || changed.RowsAffected() != 1 {
			t.Fatalf("give the row's copy of the answer other words: %v, %d rows", err, changed.RowsAffected())
		}
		part := refs.BlockRef("dispatch://"+issue.Key+"/ask/"+ask, answers[0])
		requireAnswerPartTree(t, "the part's text", treeAt(t, handler, "/api/v1/references?"+url.Values{"to": {part}}.Encode(), "node.text_tree"), creating)
	})
}

// A read of a block ask itself - the ask's own read, its issue's ask list and its issue's events
// page, whose ask events draw its question - reads the ask's document only where the document's
// newest version reads math by its stamp, the only version that can give a row's text a formula.
// On the ordinary build no such read reads the document, and each draws the row's flat text; on a
// build that creates math they read it, and the question draws its formula. A failed read of the
// document - its store or room failing, or the document service not reading it - draws the row's
// text, and the events page drawn so goes out with no validator and is kept by no one, so the read
// after it reads the document again; a read whose request ended fails.
func TestADirectReadOfABlockAskReadsItsDocumentOnlyWhereItsStampReadsMath(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		fixture := newCopiedAsk(t, creating)
		fixture.reads.reads.Store(0)
		draws := func(what string, tree json.RawMessage) {
			t.Helper()
			if creating {
				requireFormula(t, what, tree, "x^2")
				return
			}
			requireFlatTree(t, what, tree, fixture.question)
		}
		ask := "/api/v1/asks/" + fixture.ask
		events := "/api/v1/issues/" + fixture.issue + "/events"
		draws("the ask's question", treeAt(t, fixture.handler, ask, "ask.question_tree"))
		treesRequest(t, fixture.handler, "/api/v1/issues/"+fixture.issue+"/asks?state=all", true)
		if reads := fixture.reads.reads.Load(); (reads > 0) != creating {
			t.Fatalf("the reads of the block ask read its document %d time(s), want reads: %t", reads, creating)
		}

		for index, fault := range []struct {
			name string
			flag *atomic.Bool
		}{
			{"the document's store fails", &fixture.reads.failing},
			{"the document service does not read the document", &fixture.reads.notRead},
		} {
			if index > 0 {
				// A new event moves the page's validator, so the page is built again under this fault.
				sessionComment(t, fixture.handler, "/api/v1/issues/"+fixture.issue+"/comments", map[string]any{"body": "Noted."})
			}
			fault.flag.Store(true)
			requireFlatTree(t, "the ask's question where "+fault.name, treeAt(t, fixture.handler, ask, "ask.question_tree"), fixture.question)
			page := treesRequest(t, fixture.handler, events, true)
			if etag := page.Header().Get("ETag"); (etag == "") != creating {
				t.Fatalf("the events page where %s carries the ETag %q, want one: %t", fault.name, etag, !creating)
			}
			fault.flag.Store(false)
		}
		if creating {
			requestCtx, endRequest := context.WithCancel(context.Background())
			defer endRequest()
			fixture.reads.canceling.Store(&endRequest)
			request := httptest.NewRequestWithContext(requestCtx, http.MethodGet, ask, nil)
			request.Header.Set("X-Dispatch-User", "alice")
			request.Header.Set(displayTreesHeader, "1")
			ended := httptest.NewRecorder()
			fixture.handler.ServeHTTP(ended, request)
			if ended.Code == http.StatusOK {
				t.Fatalf("GET %s whose document read ended with its request: status=200, want a failure: %s", ask, ended.Body.String())
			}
			fixture.reads.canceling.Store(nil)
		}
		if page := treesRequest(t, fixture.handler, events, true); page.Header().Get("ETag") == "" {
			t.Fatal("the events page read from its documents carries no ETag")
		}
		if !creating && fixture.reads.reads.Load() != 0 {
			t.Fatalf("the ordinary build read the document of a block ask whose stamp reads no math %d time(s)", fixture.reads.reads.Load())
		}
	})
}

// The Inbox's subject of a block ask's thread is a head of the ask's question, so it draws as every
// copy of the question does (askQuestionHead): on a build that creates math, a question written
// `Ship $x^2$ now?` draws its formula from its document; on the ordinary build, the row's flat text.
func TestTheInboxSubjectOfABlockAsksThreadDrawsAsEveryCopyOfItsQuestion(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		fixture := newCopiedAsk(t, creating)
		sessionComment(t, fixture.handler, "/api/v1/issues/"+fixture.issue+"/comments", map[string]any{"body": "Noted.", "ask_id": fixture.ask})
		page := decodeBody[displaymodel.MyRepliesResponse](t, treesRequest(t, fixture.handler, "/api/v1/me/replies", true))
		row := replyRow(t, page, fixture.ask)
		if row.Subject != fixture.question {
			t.Fatalf("the block ask's subject is %q, want %q", row.Subject, fixture.question)
		}
		if creating {
			requireFormula(t, "the block ask's subject tree", json.RawMessage(row.SubjectTree), "x^2")
			return
		}
		requireFlatTree(t, "the block ask's subject tree", json.RawMessage(row.SubjectTree), fixture.question)
	})
}

// The answerer's words stand on the answer part's line after its chosen labels, so words that
// would open a list where they started a line, `1. Use $x$`, draw as the line's text on every build,
// as the part read whole draws them: on the ordinary build the one paragraph of the part, and on a
// build that creates math the label's `$n$` as the characters it holds beside the words' formula, in
// one paragraph. A reply quotes those words as they draw.
func TestAnAnswerPartsWordsContinueItsLine(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		handler, database := blockAskHandler(t)
		issue, ask := seedBlockAsk(t, handler, "Answer line", "which", ":::ask{#which urgency=\"med\"}\nWhich one?\n\n- Pick \\$n\\$\n- No\n:::\n", "Which one?")
		answerSearchAsk(t, handler, ask, map[string]any{"selected": []string{"Pick $n$"}, "text": "1. Use $x$"})
		answers := askPartIDs(t, database, ask)[refs.AskAnswerPart]
		if len(answers) != 1 {
			t.Fatalf("the answered block ask holds the answer parts %v, want one", answers)
		}
		part := refs.BlockRef("dispatch://"+issue.Key+"/ask/"+ask, answers[0])
		want := map[bool]string{
			false: `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Pick $n$ - 1. Use $x$"}]}]}`,
			true: `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Pick $n$"},{"type":"text","text":" - "},` +
				`{"type":"text","text":"1. Use "},{"type":"math_inline","content":[{"type":"text","text":"x"}]}]}]}`,
		}[creating]
		tree := treeAt(t, handler, "/api/v1/references?"+url.Values{"to": {part}}.Encode(), "node.text_tree")
		if !jsonEqual(t, tree, want) {
			t.Fatalf("the answer part drew %s, want %s", tree, want)
		}
		quoted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": "On the answer.", "ask_id": ask, "reply_to_block": answers[0], "quote": "1. Use",
		}, "alice")
		if quoted.Code != http.StatusCreated {
			t.Fatalf("reply quoting the words as they draw: status=%d body=%s", quoted.Code, quoted.Body.String())
		}
		if reply := decodeBody[model.Comment](t, quoted); reply.ReplyBlock == nil || reply.ReplyBlock.Quote == nil || *reply.ReplyBlock.Quote != "1. Use" {
			t.Fatalf("the reply names %+v, want the answer part quoting %q", reply.ReplyBlock, "1. Use")
		}
	})
}

// An answer to a block ask takes its chosen labels' renderings from the ask's document only where
// the document's newest version reads math by its stamp: on the ordinary build, whose document
// reads none, the answer reads no document and a failing document service fails nothing. Where
// the document service does not read the document the answer is taken and stores no rendering of
// its label, as an answer whose labels hold no formula does, so the label draws as its plain text
// with no math grammar; where the read of a document stamped to read math fails at its store or
// room, the answer fails under that name.
func TestAnAnswerToABlockAskReadsItsDocumentOnlyWhereItsStampReadsMath(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		question, label := "Ship $x^2$ now?", "Pick $y$"
		if creating {
			question, label = "Ship x^2 now?", "Pick y"
		}
		// answer answers label to a block ask of a server of its own, whose document service fault
		// marks, and answers the ask, the response, the server and the document reads the answer
		// made.
		answer := func(title string, fault func(*askBlockReads) *atomic.Bool) (string, *httptest.ResponseRecorder, http.Handler, *store.Store, int64) {
			handler, database, served := blockAskServer(t)
			_, ask := seedBlockAsk(t, handler, title, "ship", ":::ask{#ship urgency=\"med\"}\nShip $x^2$ now?\n\n- Pick $y$\n- No\n:::\n", question)
			reads := &askBlockReads{API: served.deps.Docs}
			served.deps.Docs = reads
			fault(reads).Store(true)
			answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"selected": []string{label}}, "alice")
			return ask, answered, handler, database, reads.reads.Load()
		}

		unread, answered, handler, database, got := answer("Answer of an unread document", func(reads *askBlockReads) *atomic.Bool { return &reads.notRead })
		if answered.Code != http.StatusOK {
			t.Fatalf("answer the block ask whose document the service did not read: status=%d body=%s", answered.Code, answered.Body.String())
		}
		if (got > 0) != creating {
			t.Fatalf("the answer read the ask's document %d time(s), want reads: %t", got, creating)
		}
		var stored int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from ask_chosen_label_sources where ask_id = $1::uuid`, unread).Scan(&stored); err != nil {
			t.Fatalf("count the answer's stored label renderings: %v", err)
		}
		if stored != 0 {
			t.Fatalf("the answer stored %d rendering(s) of its label, want none", stored)
		}
		requireFlatTree(t, "the answer's chosen label", treeAt(t, handler, "/api/v1/asks/"+unread, "ask.answer.selected_trees.0"), label)

		failed, refused, _, database, _ := answer("Answer of a failing document", func(reads *askBlockReads) *atomic.Bool { return &reads.failing })
		switch {
		case creating && (refused.Code != http.StatusServiceUnavailable || !strings.Contains(refused.Body.String(), "DOC_SERVICE_UNAVAILABLE")):
			t.Fatalf("answer the block ask whose document's store fails: status=%d body=%s, want 503 DOC_SERVICE_UNAVAILABLE", refused.Code, refused.Body.String())
		case !creating && refused.Code != http.StatusOK:
			t.Fatalf("answer the block ask on the ordinary build beside a failing document service: status=%d body=%s, want the answer taken", refused.Code, refused.Body.String())
		}
		var state string
		var holdsAnswer bool
		if err := database.Pool.QueryRow(context.Background(), `select state, answer is not null from asks where id = $1::uuid`, failed).Scan(&state, &holdsAnswer); err != nil {
			t.Fatalf("read the ask after its answer: %v", err)
		}
		if creating && (state != "open" || holdsAnswer) {
			t.Fatalf("the refused answer left the ask %s, answered: %t, want it open with no answer", state, holdsAnswer)
		}
	})
}

// An edit of a block ask reads the ask's document for the formulas of the wording it replaces only
// where the document's newest version reads math by its stamp: on the ordinary build, whose
// document reads none, the edit reads no document and a failing document service fails nothing.
// Where the document service does not read the document the edit is made, keeping no previous
// source, as an edit of wording with no formula does; where the read of a document stamped to read
// math fails at its store or room, the edit fails under that name.
func TestAnEditOfABlockAskReadsItsDocumentOnlyWhereItsStampReadsMath(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		question := "Ship $x^2$ now?"
		if creating {
			question = "Ship x^2 now?"
		}
		handler, database, served := blockAskServer(t)
		_, ask := seedBlockAsk(t, handler, "Edited sources", "ship", ":::ask{#ship urgency=\"med\"}\nShip $x^2$ now?\n\n- Yes\n- No\n:::\n", question)
		reads := &askBlockReads{API: served.deps.Docs}
		served.deps.Docs = reads
		edit := func(question string) *httptest.ResponseRecorder {
			t.Helper()
			return sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+ask, map[string]any{
				"question": question, "actor": sessionActor(),
			})
		}
		if edited := edit("Ship it today?"); edited.Code != http.StatusOK {
			t.Fatalf("edit the block ask: status=%d body=%s", edited.Code, edited.Body)
		}
		if count := reads.reads.Load(); (count > 0) != creating {
			t.Fatalf("the edit read the ask's document %d time(s), want reads: %t", count, creating)
		}
		reads.notRead.Store(true)
		if edited := edit("Ship it tomorrow?"); edited.Code != http.StatusOK {
			t.Fatalf("edit the block ask whose document the service did not read: status=%d body=%s", edited.Code, edited.Body)
		}
		reads.notRead.Store(false)
		reads.failing.Store(true)
		refused := edit("Ship it next week?")
		reads.failing.Store(false)
		switch {
		case creating && (refused.Code != http.StatusServiceUnavailable || !strings.Contains(refused.Body.String(), "DOC_SERVICE_UNAVAILABLE")):
			t.Fatalf("edit the block ask whose document's store fails: status=%d body=%s, want 503 DOC_SERVICE_UNAVAILABLE", refused.Code, refused.Body)
		case !creating && refused.Code != http.StatusOK:
			t.Fatalf("edit the block ask on the ordinary build beside a failing document service: status=%d body=%s, want the edit made", refused.Code, refused.Body)
		}
		want := "Ship it next week?"
		if creating {
			want = "Ship it tomorrow?"
		}
		var stored string
		if err := database.Pool.QueryRow(context.Background(), `select question from asks where id = $1::uuid`, ask).Scan(&stored); err != nil {
			t.Fatalf("read the ask's question after its edits: %v", err)
		}
		if stored != want {
			t.Fatalf("the ask's question is %q after its edits, want %q", stored, want)
		}
	})
}

// An edit of a block ask whose document reads math by its stamp reads that document on the edit's
// transaction, which first takes the document owner's lock there. Where that lock's statement fails
// - here the table it reads is gone - the edit fails at the read under the store's name, 503
// DOC_SERVICE_UNAVAILABLE, rather than at its next statement as one of a transaction that failure
// aborted, and leaves the ask as it was. On the ordinary build the edit reads no document, and
// fails at its own write's lock of that owner, as main's does, under the same missing table.
func TestAnEditWhoseDocumentReadFailsItsTransactionFailsUnderTheStoresName(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, creating bool) {
		question := "Ship $x^2$ now?"
		if creating {
			question = "Ship x^2 now?"
		}
		logs, logger := serverLog()
		handler, database, _, _ := newInteractionServer(t, func(database *store.Store) docs.API {
			documentService := docs.New(docs.Deps{Store: database, Identity: headerIdentity(database), Settle: 20 * time.Millisecond, Logger: logger})
			testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
			return documentService
		}, func(input *DepsInput) { input.Logger = logger })
		issue, ask := seedBlockAsk(t, handler, "Edit of an unlockable owner", "ship", ":::ask{#ship urgency=\"med\"}\nShip $x^2$ now?\n\n- Yes\n- No\n:::\n", question)
		if creating {
			stampReadsMath(t, database, issue.PrimaryArtifactID)
		}
		rename := func(from, to string) {
			t.Helper()
			if _, err := database.Pool.Exec(context.Background(), `alter table `+from+` rename to `+to); err != nil {
				t.Fatalf("rename the table %s to %s: %v", from, to, err)
			}
		}
		// The document owner's lock reads whether the document is retired (docs' lockArtifactOwner),
		// and no statement of the edit before it reads that table.
		rename("artifact_retirements", "artifact_retirements_held")
		refused := sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+ask, map[string]any{
			"question": "Ship it today?", "actor": sessionActor(),
		})
		rename("artifact_retirements_held", "artifact_retirements")

		switch {
		case creating && (refused.Code != http.StatusServiceUnavailable || !strings.Contains(refused.Body.String(), "DOC_SERVICE_UNAVAILABLE")):
			t.Fatalf("edit the block ask whose document owner's lock fails: status=%d body=%s, want 503 DOC_SERVICE_UNAVAILABLE; the log:\n%s",
				refused.Code, refused.Body, logs.String())
		case !creating && refused.Code != http.StatusInternalServerError:
			t.Fatalf("edit the block ask on the ordinary build whose document owner's lock fails: status=%d body=%s, want main's 500; the log:\n%s",
				refused.Code, refused.Body, logs.String())
		}
		if logged := logs.String(); strings.Contains(logged, "25P02") || !strings.Contains(logged, "42P01") {
			t.Fatalf("the refused edit's lines name an aborted transaction (25P02), or not the missing table (42P01):\n%s", logged)
		}
		var stored string
		if err := database.Pool.QueryRow(context.Background(), `select question from asks where id = $1::uuid`, ask).Scan(&stored); err != nil {
			t.Fatalf("read the ask's question after the refused edit: %v", err)
		}
		if stored != question {
			t.Fatalf("the ask's question is %q after the refused edit, want %q", stored, question)
		}
	})
}

// A read a write makes and main's write does not, run apart from the write's transaction
// (readApart), leaves that transaction usable where it fails, so the write still commits; on no
// transaction it runs as it is.
func TestAFailedReadApartLeavesItsTransactionUsable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	failing := func(q queryer) error {
		var quotient int
		return q.QueryRow(ctx, `select 1 / 0`).Scan(&quotient)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := readApart(ctx, tx, failing); err == nil {
		t.Fatal("a division by zero read apart from its transaction answered no error")
	}
	var one int
	if err := tx.QueryRow(ctx, `select 1`).Scan(&one); err != nil {
		t.Fatalf("the transaction after a failed read apart from it: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the transaction after a failed read apart from it: %v", err)
	}
	if err := readApart(ctx, database.Pool, failing); err == nil {
		t.Fatal("a division by zero read on the pool answered no error")
	}
}
