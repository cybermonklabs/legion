// as_of_undated_writes_test.go holds the comment and ask routes at a cut to the three writes that
// change a field with no event that dates the change: the orphaning of a comment's anchor, which
// an accept or a reject that found the mark gone wrote with no event before its 409 appended one,
// the restore of a decided ask's wording, which an agent's answers and a search give too, and the
// backfill of anchor blocks, which writes the block id of a comment's or an ask's anchor. A field
// such a write changed reads at a cut as unknown, named absent, wherever the records cannot say
// whether the write came before the cut.
package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// memberOf is the member of doc, a decoded answer, at the object keys and array indexes path
// names, and whether doc holds it.
func memberOf(doc any, path ...string) (any, bool) {
	value := doc
	for _, step := range path {
		switch held := value.(type) {
		case map[string]any:
			next, ok := held[step]
			if !ok {
				return nil, false
			}
			value = next
		case []any:
			index := 0
			for _, digit := range step {
				index = index*10 + int(digit-'0')
			}
			if index >= len(held) {
				return nil, false
			}
			value = held[index]
		default:
			return nil, false
		}
	}
	return value, true
}

// commentAnchorEvents are the comment.anchor_refreshed events of the comment id after the event
// afterID, each with its anchor's orphaned flag.
func commentAnchorEvents(t *testing.T, database *store.Store, id string, afterID int64) []bool {
	t.Helper()
	var orphaned []bool
	for _, event := range storedCommentEvents(t, database, id, afterID) {
		if event.eventType != "comment.anchor_refreshed" {
			continue
		}
		anchor, _ := event.payload["anchor"].(map[string]any)
		flag, _ := anchor["orphaned"].(bool)
		orphaned = append(orphaned, flag)
	}
	return orphaned
}

// Only a comment.anchor_refreshed dates the orphaning of a comment's anchor. The accept and the
// reject of a suggestion whose mark is gone answer 409 ANCHOR_ORPHANED and commit the orphaning
// with such an event, so a read at a cut before the 409 gives the anchor as not orphaned and one
// after it as orphaned, as each read then gave it; so does an anchor refresh that a document
// write runs. An orphaning such a 409 wrote with no event before it appended one (the row written
// here as that code wrote it) has no time in the record: a read at a cut after the comment's last
// event leaves the flag out and names it absent, and still does once the comment's delete, which
// carries the flag however it came to be set, is written after the cut.
func TestAnAnchorOrphanedWithNoEventThatDatesItIsNamedAbsentAtTheCut(t *testing.T) {
	t.Parallel()
	documentService, handler, database, served := browserDocumentServer(t)
	world := &asOfThreadWorld{handler: handler, served: served}
	takeCut := func() asof.Cut {
		t.Helper()
		world.settle(t)
		return databaseCut(t, database)
	}
	orphanedAt := func(t *testing.T, target string, cut asof.Cut, path ...string) (bool, []string) {
		t.Helper()
		doc, absent := world.readAt(t, target, cut)
		flag, ok := memberOf(doc, path...)
		if !ok {
			t.Fatalf("GET %s at the cut holds no %s: %v", target, strings.Join(path, "/"), doc)
		}
		return flag.(bool), absent
	}

	t.Run("an accept that finds the mark gone dates the orphaning with its event", func(t *testing.T) {
		const words = "zarquonaccept"
		issue := createInteractionIssue(t, handler, "AOAA", "Accepted at a 409", "The "+words+" brown fox")
		writeBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
			Kind:  docs.MarkSuggestion,
			ID:    "m-accept",
			Attrs: browserSuggestionAttrs("m-accept", "user:alice", "insert"),
		}, words+" ")
		suggestion := createThreadComment(t, handler, issue.Key, map[string]any{
			"body":       "Add this word.",
			"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-accept"},
			"suggestion": map[string]string{"replace_with": words + " "},
		}, "alice")
		// A browser edit takes the words out of the live document, and no refresh runs before
		// the accept.
		writeBrowserDocument(t, documentService, issue.PrimaryArtifactID, "The brown fox\n")
		before := takeCut()
		beforeAccept := lastEventID(t, database)
		accepted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+suggestion.ID+"/accept", map[string]any{}, "alice")
		if accepted.Code != http.StatusConflict || !strings.Contains(accepted.Body.String(), `"code":"ANCHOR_ORPHANED"`) {
			t.Fatalf("accept a suggestion whose mark is gone: status=%d body=%s, want 409 ANCHOR_ORPHANED", accepted.Code, accepted.Body.String())
		}
		if refreshed := commentAnchorEvents(t, database, suggestion.ID, beforeAccept); !slices.Equal(refreshed, []bool{true}) {
			t.Fatalf("the 409 committed the comment.anchor_refreshed events with orphaned %v, want one, orphaned", refreshed)
		}
		after := takeCut()
		target := "/api/v1/comments/" + suggestion.ID
		if flag, absent := orphanedAt(t, target, before, "comment", "anchor", "orphaned"); flag || namedAbsent(absent, "/comment/anchor/orphaned") {
			t.Errorf("at a cut before the 409 the anchor reads orphaned %v, with %v absent; want not orphaned, and given", flag, absent)
		}
		if flag, absent := orphanedAt(t, target, after, "comment", "anchor", "orphaned"); !flag || namedAbsent(absent, "/comment/anchor/orphaned") {
			t.Errorf("at a cut after the 409 the anchor reads orphaned %v, with %v absent; want orphaned, and given", flag, absent)
		}
	})

	t.Run("an anchor refresh dates the orphaning with its event", func(t *testing.T) {
		issue := createInteractionIssue(t, handler, "AOAB", "Orphaned by a refresh", "The quick brown fox")
		anchored := createThreadComment(t, handler, issue.Key, map[string]any{
			"body": "Look here.", "anchor": map[string]any{"artifact": "spec", "quote": "brown"},
		}, "alice")
		before := takeCut()
		beforeWrite := lastEventID(t, database)
		if _, err := replaceDocumentText(database, documentService, issue.PrimaryArtifactID, "The quick fox", model.Actor{Kind: "user", ID: "alice"}); err != nil {
			t.Fatalf("take the anchored words out of the document: %v", err)
		}
		if refreshed := commentAnchorEvents(t, database, anchored.ID, beforeWrite); !slices.Equal(refreshed, []bool{true}) {
			t.Fatalf("the document write committed the comment.anchor_refreshed events with orphaned %v, want one, orphaned", refreshed)
		}
		after := takeCut()
		target := "/api/v1/issues/" + issue.Key + "/comments"
		if flag, absent := orphanedAt(t, target, before, "0", "anchor", "orphaned"); flag || namedAbsent(absent, "/0/anchor/orphaned") {
			t.Errorf("at a cut before the refresh the anchor reads orphaned %v, with %v absent; want not orphaned, and given", flag, absent)
		}
		if flag, absent := orphanedAt(t, target, after, "0", "anchor", "orphaned"); !flag || namedAbsent(absent, "/0/anchor/orphaned") {
			t.Errorf("at a cut after the refresh the anchor reads orphaned %v, with %v absent; want orphaned, and given", flag, absent)
		}
	})

	t.Run("an orphaning with no event, then a delete, is named absent", func(t *testing.T) {
		issue := createInteractionIssue(t, handler, "AOAC", "Orphaned by an old 409", "The quick brown fox")
		anchored := createThreadComment(t, handler, issue.Key, map[string]any{
			"body": "Look here.", "anchor": map[string]any{"artifact": "spec", "quote": "brown"},
		}, "alice")
		// What an accept or a reject that found the mark gone wrote before its 409 appended a
		// comment.anchor_refreshed: the flag alone, with no event.
		if _, err := database.Pool.Exec(context.Background(), `
			update comments set anchor = jsonb_set(anchor, '{orphaned}', to_jsonb(true)) where id = $1
		`, anchored.ID); err != nil {
			t.Fatalf("orphan the anchor as an old 409 did: %v", err)
		}
		cut := takeCut()
		requireLeftOut := func(t *testing.T, when string) {
			t.Helper()
			for _, read := range []struct{ target, member string }{
				{"/api/v1/comments/" + anchored.ID, "/comment/anchor/orphaned"},
				{"/api/v1/issues/" + issue.Key + "/comments", "/0/anchor/orphaned"},
			} {
				doc, absent := world.readAt(t, read.target, cut)
				path := strings.Split(strings.TrimPrefix(read.member, "/"), "/")
				if !namedAbsent(absent, read.member) {
					t.Errorf("%s: GET %s at the cut names %v absent, want %s among them", when, read.target, absent, read.member)
				}
				if _, held := memberOf(doc, path...); held {
					t.Errorf("%s: GET %s at the cut gives %s, which no record dates", when, read.target, read.member)
				}
				if _, held := memberOf(doc, path[:len(path)-1]...); !held {
					t.Errorf("%s: GET %s at the cut gives no anchor at %s: %v", when, read.target, read.member, doc)
				}
			}
		}
		requireLeftOut(t, "before the delete")
		deleteThreadComment(t, handler, anchored.ID, "alice")
		world.settle(t)
		requireLeftOut(t, "after the delete")
	})
}

// appendAskEventAsAnEarlierRelease appends to issueKey's log an ask event of kind with payload,
// as events.Broker.QueueAppend does: the issue's next seq, and its last_seq and updated_at moved
// to the event.
func appendAskEventAsAnEarlierRelease(t *testing.T, database *store.Store, issueKey, kind string, payload any) {
	t.Helper()
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode the %s payload: %v", kind, err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		with appended as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			values ($1, (select last_seq from issues where key = $1) + 1, $2,
				'{"kind":"session","id":"session-0123456789abcdef"}', $3::jsonb, false)
			returning seq, created_at
		)
		update issues set last_seq = appended.seq, updated_at = greatest(issues.updated_at, appended.created_at)
		from appended where issues.key = $1
	`, issueKey, kind, encoded); err != nil {
		t.Fatalf("append the %s: %v", kind, err)
	}
}

// readTreesAt is readAt for a request that sends Dispatch-Trees: 1, whose answer carries the
// display tree of each text it gives.
func (w *asOfThreadWorld) readTreesAt(t *testing.T, target string, cut asof.Cut) (any, []string) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, withAsOf(t, target, cut), nil)
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set(displayTreesHeader, "1")
	response := httptest.NewRecorder()
	w.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s with trees as of the cut: status=%d body=%s", target, response.Code, response.Body.String())
	}
	if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
		t.Fatalf("GET %s with trees as of the cut: %s is %q, want the cut %s", target, contracts.DispatchAsOfHeader, named, cut)
	}
	return decodeAsOfAnswer(t, target, response), absentPointers(response.Header().Get(contracts.DispatchAsOfAbsentHeader))
}

// elementWhere is the index of the first element of the array list whose member key is value,
// and -1 where none is.
func elementWhere(list any, value string, key ...string) int {
	elements, _ := list.([]any)
	for index, element := range elements {
		if member, _ := memberOf(element, key...); member == value {
			return index
		}
	}
	return -1
}

// The restore of a decided ask's wording (docs.Service.RestoreDecidedWordings) writes the
// question, the options, multiple and the urgency back with no event, so the newest event at a
// cut after it holds the wording it undid, and no record dates it. The ask read at such a cut
// leaves the four out, with the ask's revision and its part ids, which the present tables hold for
// the restored wording, and names them absent; with display trees it leaves out the question's
// tree too, which it names only then. So does each other answer that gives that wording: an
// agent's answers leave out the question of the ask that the answer is on, and a search for a
// word only the undone wording holds finds the ask by it and leaves out the hit's snippet, and its
// tree with display trees. At a cut before the rewording the edit's previous wording is the
// wording then, which each read gives. An ask edited after the cut by the edit route, which
// records the wording it replaced, keeps that wording at the cut and names none of the four
// absent.
func TestAnAsksWordingARestoreChangedIsNamedAbsentAtTheCut(t *testing.T) {
	t.Parallel()
	documentService, handler, database, served := browserDocumentServer(t)
	world := &asOfThreadWorld{handler: handler, served: served}
	takeCut := func() asof.Cut {
		t.Helper()
		world.settle(t)
		return databaseCut(t, database)
	}
	wording := []string{"/ask/question", "/ask/options", "/ask/multiple", "/ask/urgency"}

	issue := createInteractionIssue(t, handler, "AOWR", "Restored wording", "A spec")
	ask := createPartAsk(t, handler, issue.Key, "Ship on Monday?",
		map[string]string{"label": "Yes", "description": "Monday."},
		map[string]string{"label": "No", "description": "Later."})
	answered := answerPartAsk(t, handler, ask, "alice", []string{"Yes"}, "")
	// An agent's answers are the ask.answered events whose published_destinations hold its topic,
	// which the outbox records as it publishes the answer to the ask's followers, the asking
	// session among them. This server runs no outbox, so the answer is marked delivered as the
	// outbox marks it.
	if tag, err := database.Pool.Exec(context.Background(), `
		update events set published_destinations = array[$2::text], published_at = now()
		where type = 'ask.answered' and payload->>'id' = $1
	`, ask.ID, contracts.LegacyAgentSubject(asOfAgentSession)); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("mark the answer delivered to the asking session: %s, %v", tag, err)
	}
	beforeRewording := takeCut()

	// What a task of the release before LEGION-651 left: the document's rewording in the decided
	// row, and an ask.edited that carries the reworded ask and the wording it replaced. Only the
	// reworded wording holds the word "Tuesday".
	reworded := answered
	reworded.Question = "Ship on Tuesday?"
	reworded.Options = []model.AskOption{{Label: "Tuesday", Description: "Ship it."}, {Label: "No", Description: "Later."}}
	options, err := json.Marshal(reworded.Options)
	if err != nil {
		t.Fatalf("encode the rewording's options: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update asks set question = $2, options = $3, edited_at = now() where id = $1::uuid
	`, ask.ID, reworded.Question, options); err != nil {
		t.Fatalf("reword the decided ask's row: %v", err)
	}
	appendAskEventAsAnEarlierRelease(t, database, issue.Key, "ask.edited", model.NewAskEditEventPayload(
		reworded, model.NewAskEditPrevious(answered), model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, model.ReferenceChanges{}, ""))
	if restored, _, err := documentService.RestoreDecidedWordings(context.Background()); err != nil || restored != 1 {
		t.Fatalf("the restoration restored %d asks (%v), want the one ask", restored, err)
	}
	afterRestore := takeCut()

	target := "/api/v1/asks/" + ask.ID
	doc, absent := world.readAt(t, target, afterRestore)
	for _, member := range append(slices.Clone(wording), "/ask/revision", "/ask/options/0/id", "/ask/answer/id") {
		if !namedAbsent(absent, member) {
			t.Errorf("at a cut after the restore the ask read names %v absent, want %s among them", absent, member)
		}
	}
	for _, member := range wording {
		if value, held := memberOf(doc, strings.Split(strings.TrimPrefix(member, "/"), "/")...); held {
			t.Errorf("at a cut after the restore the ask read gives %s = %v, which no record gives", member, value)
		}
	}
	if namedAbsent(absent, "/ask/question_tree") {
		t.Errorf("at a cut after the restore the ask read with no display trees names %v absent, the question's tree among them, which it does not hold", absent)
	}
	if question, _ := memberOf(world.readNow(t, target), "ask", "question"); question != "Ship on Monday?" {
		t.Errorf("the present ask reads the question %v, want the restored one", question)
	}

	doc, absent = world.readAt(t, target, beforeRewording)
	if question, _ := memberOf(doc, "ask", "question"); question != "Ship on Monday?" {
		t.Errorf("at a cut before the rewording the ask reads the question %v, want the decided one", question)
	}
	for _, member := range wording {
		if namedAbsent(absent, member) {
			t.Errorf("at a cut before the rewording the ask read names %s absent, which the edit's previous wording gives", member)
		}
	}

	t.Run("the ask read with display trees leaves out the question's tree", func(t *testing.T) {
		doc, absent := world.readTreesAt(t, target, afterRestore)
		if !namedAbsent(absent, "/ask/question_tree") {
			t.Errorf("at a cut after the restore the ask read with trees names %v absent, want /ask/question_tree among them", absent)
		}
		if tree, held := memberOf(doc, "ask", "question_tree"); held {
			t.Errorf("at a cut after the restore the ask read with trees gives the question's tree %v, which no record gives", tree)
		}
		doc, absent = world.readTreesAt(t, target, beforeRewording)
		if _, held := memberOf(doc, "ask", "question_tree"); !held || namedAbsent(absent, "/ask/question_tree") {
			t.Errorf("at a cut before the rewording the ask read with trees holds the question's tree %t, with %v absent; want it given", held, absent)
		}
	})

	t.Run("an agent's answers leave out the question of the answered ask", func(t *testing.T) {
		answers := "/api/v1/agents/" + asOfAgentSession + "/answers"
		// The question of the item on the ask and the tree beside it at one cut, with the place
		// of that item's ask in the answer and the members the read named absent. A read with
		// display trees carries the tree, so it is the read that holds the tree to the question.
		askAt := func(t *testing.T, cut asof.Cut, trees bool) (question any, held bool, tree any, treeHeld bool, at string, absent []string) {
			t.Helper()
			read := world.readAt
			if trees {
				read = world.readTreesAt
			}
			doc, absent := read(t, answers, cut)
			items, _ := memberOf(doc, "items")
			index := elementWhere(items, ask.ID, "ask", "id")
			if index < 0 {
				t.Fatalf("at the cut %s the asking session's answers (trees %t) hold no item on the ask: %v", cut, trees, doc)
			}
			item := strconv.Itoa(index)
			question, held = memberOf(doc, "items", item, "ask", "question")
			tree, treeHeld = memberOf(doc, "items", item, "ask", "question_tree")
			return question, held, tree, treeHeld, "/items/" + item + "/ask", absent
		}
		if question, held, _, _, at, absent := askAt(t, afterRestore, false); held || !namedAbsent(absent, at+"/question") {
			t.Errorf("at a cut after the restore the session's answers give the ask's question %v (%t), with %v absent; want it left out, and %s named",
				question, held, absent, at+"/question")
		} else if namedAbsent(absent, at+"/question_tree") {
			t.Errorf("at a cut after the restore the session's answers with no display trees name %v absent, the question's tree among them, which they do not hold", absent)
		}
		if question, _, _, _, at, absent := askAt(t, beforeRewording, false); question != "Ship on Monday?" || namedAbsent(absent, at+"/question") {
			t.Errorf("at a cut before the rewording the session's answers give the ask's question %v, with %v absent; want the decided one, given", question, absent)
		}
		if question, held, tree, treeHeld, at, absent := askAt(t, afterRestore, true); held || treeHeld ||
			!namedAbsent(absent, at+"/question") || !namedAbsent(absent, at+"/question_tree") {
			t.Errorf("at a cut after the restore the session's answers with trees give the ask's question %v (%t) and its tree %v (%t), with %v absent; "+
				"want both left out, and %s and %s named", question, held, tree, treeHeld, absent, at+"/question", at+"/question_tree")
		}
		if question, _, tree, treeHeld, at, absent := askAt(t, beforeRewording, true); question != "Ship on Monday?" || !treeHeld ||
			namedAbsent(absent, at+"/question") || namedAbsent(absent, at+"/question_tree") {
			t.Errorf("at a cut before the rewording the session's answers with trees give the ask's question %v and its tree %v (%t), with %v absent; "+
				"want the decided one and its tree, given", question, tree, treeHeld, absent)
		}
	})

	t.Run("a search for a word of the undone wording leaves out the ask hit's snippet", func(t *testing.T) {
		fillTextVersionsPast(t, database, afterRestore)
		search := "/api/v1/search/results?" + keywords("tuesday").Encode()
		for _, trees := range []bool{false, true} {
			read := world.readAt
			if trees {
				read = world.readTreesAt
			}
			doc, absent := read(t, search, afterRestore)
			results, _ := memberOf(doc, "results")
			index := elementWhere(results, ask.ID, "id")
			if index < 0 {
				t.Fatalf("the search at a cut after the restore (trees %t) does not find the ask by the wording of its newest event: %v", trees, doc)
			}
			hit := strconv.Itoa(index)
			if snippet, held := memberOf(doc, "results", hit, "snippet"); held || !namedAbsent(absent, "/results/"+hit+"/snippet") {
				t.Errorf("the search at a cut after the restore (trees %t) gives the ask hit's snippet %v (%t), with %v absent; want it left out, and named",
					trees, snippet, held, absent)
			}
			tree, held := memberOf(doc, "results", hit, "snippet_tree")
			switch named := namedAbsent(absent, "/results/"+hit+"/snippet_tree"); {
			case trees && (held || !named):
				t.Errorf("the search with trees at a cut after the restore gives the ask hit's snippet tree %v (%t), with %v absent; want it left out, and named",
					tree, held, absent)
			case !trees && named:
				t.Errorf("the search with no trees at a cut after the restore names %v absent, the snippet tree among them, which it does not hold", absent)
			}
		}
	})

	// An open ask edited after the cut by the edit route.
	open := createPartAsk(t, handler, issue.Key, "Ship on Wednesday?",
		map[string]string{"label": "Yes"}, map[string]string{"label": "No"})
	beforeEdit := takeCut()
	if edited := sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+open.ID, map[string]any{
		"actor": sessionActor(), "question": "Ship on Thursday?", "urgency": "high",
	}); edited.Code != http.StatusOK {
		t.Fatalf("edit the open ask: status=%d body=%s", edited.Code, edited.Body.String())
	}
	world.settle(t)
	doc, absent = world.readAt(t, "/api/v1/asks/"+open.ID, beforeEdit)
	if question, _ := memberOf(doc, "ask", "question"); question != "Ship on Wednesday?" {
		t.Errorf("at a cut before the edit the ask reads the question %v, want the one it had then", question)
	}
	if urgency, _ := memberOf(doc, "ask", "urgency"); urgency != "med" {
		t.Errorf("at a cut before the edit the ask reads the urgency %v, want the one it had then", urgency)
	}
	for _, member := range wording {
		if namedAbsent(absent, member) {
			t.Errorf("at a cut before the edit the ask read names %s absent, which the edit's previous wording gives", member)
		}
	}
	if !namedAbsent(absent, "/ask/revision") {
		t.Errorf("at a cut before the edit the ask read names %v absent, want its revision, which the edit changed", absent)
	}
}

// The backfill of anchor blocks (docs.Service.BackfillAnchorBlocks, the command
// backfill-anchor-blocks) writes the block id of a legacy anchor, one that names no block, into
// the comment's or the ask's row, and appends no event. Where the anchor of the item's newest
// event at a cut names no block, the record next after the cut decides: the item's first state
// event after the cut, or its row where none follows. Where that names a block, the backfill can
// have come before the cut: each read at the cut leaves the block id out and names it absent, and
// the read of the one comment or ask leaves out the place of the block (anchor_block) too, which
// depends on it. Every other member of the anchor is given as the event at the cut holds it. A cut
// whose own event names the block gives it, and a cut whose next event names none gives the null
// it read then, though the backfill wrote the row after that event.
func TestAnAnchorsBlockABackfillPinnedIsNamedAbsentAtTheCut(t *testing.T) {
	t.Parallel()
	documentService, handler, database, served := browserDocumentServer(t)
	world := &asOfThreadWorld{handler: handler, served: served}
	takeCut := func() asof.Cut {
		t.Helper()
		world.settle(t)
		return databaseCut(t, database)
	}
	issue := createInteractionIssue(t, handler, "AOBF", "Anchors a backfill pinned",
		"Alpha passage.\n\nBravo passage.\n\nCharlie passage.\n\nDelta passage.\n")
	spec := issue.PrimaryArtifactID

	// settleSpec runs the settlement the spec owes now, rather than at the end of the settle
	// window, and waits for its commit: the backfill settles a document it opens that owes one,
	// which would append that settlement's events.
	settleSpec := func(t *testing.T) {
		t.Helper()
		documentService.SettleNow(spec)
		awaitSettled(t, database, spec)
	}
	// anchored writes a comment and an ask anchored on quotes of their own, whose creates pin
	// each quote's block, and settles what they left.
	anchored := func(t *testing.T, commentQuote, askQuote string) (model.Comment, model.Ask) {
		t.Helper()
		comment := createThreadComment(t, handler, issue.Key, map[string]any{
			"body": "On this passage.", "anchor": map[string]any{"artifact": "spec", "quote": commentQuote},
		}, "alice")
		ask := decodeBody[model.Ask](t, asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Is this passage right?", "anchor": map[string]any{"artifact": "spec", "quote": askQuote},
		}))
		for _, anchor := range []*model.Anchor{comment.Anchor, ask.Anchor} {
			if anchor == nil || anchorNamesNoBlock(anchor) {
				t.Fatalf("a create pinned no block of the anchor %+v, so the backfill would have nothing to write", anchor)
			}
		}
		world.settle(t)
		settleSpec(t)
		return comment, ask
	}
	// makeLegacy takes the block id off each row and out of every event of the two: the anchors a
	// release before block ids wrote, which the backfill exists for. It is run after the last
	// write of the document that reads these rows, since every such write refreshes their anchors
	// and a refresh gives a row the block its mark lies in.
	makeLegacy := func(t *testing.T, commentID, askID string) {
		t.Helper()
		for _, item := range []struct{ table, id string }{{"comments", commentID}, {"asks", askID}} {
			if _, err := database.Pool.Exec(context.Background(),
				`update `+item.table+` set anchor = anchor - 'block_id' where id = $1`, item.id); err != nil {
				t.Fatalf("take the block id off the %s row: %v", item.table, err)
			}
			if _, err := database.Pool.Exec(context.Background(), `
				update events set payload = jsonb_set(payload, '{anchor}', (payload->'anchor') - 'block_id')
				where payload->>'id' = $1 and jsonb_typeof(payload->'anchor') = 'object'
			`, item.id); err != nil {
				t.Fatalf("take the block id out of the events of the %s row: %v", item.table, err)
			}
		}
	}
	// backfill runs the backfill of anchor blocks, which pins the one comment and the one ask
	// whose block ids the test took off, and holds it to appending no event. It settles no
	// document of its own: the caller settles the spec before it makes the rows legacy
	// (anchored, makeLegacy), and a settlement here would refresh those rows' anchors - a
	// settlement that writes no version refreshes them too (docs' commitVersion) - and pin them
	// itself, leaving the backfill nothing to pin. Nothing owes a settlement by now, so the
	// backfill opens no document that settles under it.
	backfill := func(t *testing.T) {
		t.Helper()
		world.settle(t)
		before := lastEventID(t, database)
		report, err := documentService.BackfillAnchorBlocks(context.Background())
		if err != nil || report.Comments != 1 || report.Asks != 1 {
			t.Fatalf("the backfill pinned %+v (%v), want the one comment and the one ask that name no block", report, err)
		}
		if after := lastEventID(t, database); after != before {
			t.Fatalf("the backfill appended the events %d to %d, want none", before+1, after)
		}
	}
	// presentAnchor is the anchor that the present read of one item at target gives in object.
	presentAnchor := func(t *testing.T, target, object string) map[string]any {
		t.Helper()
		anchor, _ := memberOf(world.readNow(t, target), object, "anchor")
		given, ok := anchor.(map[string]any)
		if !ok {
			t.Fatalf("the present read of %s gives the anchor %s", target, abbreviateValue(anchor))
		}
		return given
	}
	// eventBlockID holds the anchor of the newest event of kind of the item id to the block id
	// want, "" for none: a state event carries the item as its write read the row.
	eventBlockID := func(t *testing.T, id, kind, want string) {
		t.Helper()
		var blockID *string
		if err := database.Pool.QueryRow(context.Background(), `
			select payload->'anchor'->>'block_id' from events where payload->>'id' = $1 and type = $2 order by id desc limit 1
		`, id, kind).Scan(&blockID); err != nil {
			t.Fatalf("read the anchor of the %s of %s: %v", kind, id, err)
		}
		if got := deref(blockID); got != want {
			t.Fatalf("the %s of %s carries the block id %q, want %q", kind, id, got, want)
		}
	}
	// without and with are an anchor as an answer at a cut gives it, with no block_id member and
	// with the block_id blockID.
	without := func(anchor map[string]any) map[string]any {
		left := maps.Clone(anchor)
		delete(left, "block_id")
		return left
	}
	with := func(anchor map[string]any, blockID any) map[string]any {
		given := maps.Clone(anchor)
		given["block_id"] = blockID
		return given
	}

	// itemRead is a read that gives an item: the read of the one item, which holds it in object,
	// or a read of several, which holds it in the array at the path list.
	type itemRead struct {
		target string
		object string
		list   []string
	}
	commentReads := func(id string) []itemRead {
		return []itemRead{
			{target: "/api/v1/comments/" + id, object: "comment"},
			{target: "/api/v1/issues/" + issue.Key + "/comments"},
		}
	}
	// askReads are the reads of the ask id, and the issue's read while the ask is open at the cut.
	askReads := func(id string, open bool) []itemRead {
		reads := []itemRead{
			{target: "/api/v1/asks/" + id, object: "ask"},
			{target: "/api/v1/issues/" + issue.Key + "/asks"},
		}
		if open {
			reads = append(reads, itemRead{target: "/api/v1/issues/" + issue.Key, list: []string{"open_asks"}})
		}
		return reads
	}
	// blockAtTheCut is what an answer at a cut gives of an anchor's block id.
	type blockAtTheCut int
	const (
		// blockUnknown is a block id that no record gives: the answer leaves it out and names it,
		// and the read of the one item leaves out the place of the block with it.
		blockUnknown blockAtTheCut = iota
		// blockGiven is the block id that the item's newest event at the cut names: the read of
		// the one item leaves out only the place of the block, which it reads from no document.
		blockGiven
		// blockNone is no block id: the anchor named no block at the cut, and the answer gives
		// the null id and no place.
		blockNone
	)
	// requireAnchor reads read of the item id at cut and holds the item's anchor to want, member
	// for member, and the members of anchors that the answer names absent to those of block.
	requireAnchor := func(t *testing.T, cut asof.Cut, read itemRead, id string, want map[string]any, block blockAtTheCut) {
		t.Helper()
		doc, absent := world.readAt(t, read.target, cut)
		place := []string{read.object}
		headerPlace := "/" + read.object
		if read.object == "" {
			list, _ := memberOf(doc, read.list...)
			index := elementWhere(list, id, "id")
			if index < 0 {
				t.Fatalf("GET %s at the cut lists no item %s: %s", read.target, id, abbreviateValue(doc))
			}
			place = append(slices.Clone(read.list), strconv.Itoa(index))
			headerPlace = "/" + strings.Join(append(slices.Clone(read.list), "*"), "/")
		}
		pointer := "/" + strings.Join(place, "/")
		var named []string
		if block == blockUnknown {
			named = append(named, headerPlace+"/anchor/block_id")
		}
		if read.object != "" && block != blockNone {
			named = append(named, headerPlace+"/anchor_block")
		}
		var got []string
		for _, member := range absent {
			if strings.Contains(member, "/anchor") {
				got = append(got, member)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, named) {
			t.Errorf("GET %s at the cut names %v of its anchors absent, want %v", read.target, got, named)
		}
		if anchor, _ := memberOf(doc, append(slices.Clone(place), "anchor")...); !reflect.DeepEqual(anchor, want) {
			t.Errorf("GET %s at the cut gives %s/anchor %s, want %s", read.target, pointer, abbreviateValue(anchor), abbreviateValue(want))
		}
		if read.object == "" {
			return
		}
		if value, held := memberOf(doc, read.object, "anchor_block"); held {
			t.Errorf("GET %s at the cut gives %s/anchor_block %s, which only the live document gives", read.target, pointer, abbreviateValue(value))
		}
	}

	comment, ask := anchored(t, "Alpha passage", "Bravo passage")
	makeLegacy(t, comment.ID, ask.ID)
	beforeThePin := takeCut()
	backfill(t)
	commentAnchor := presentAnchor(t, "/api/v1/comments/"+comment.ID, "comment")
	askAnchor := presentAnchor(t, "/api/v1/asks/"+ask.ID, "ask")
	if commentAnchor["block_id"] != *comment.Anchor.BlockID || askAnchor["block_id"] != *ask.Anchor.BlockID {
		t.Fatalf("after the backfill the rows' anchors read %s and %s, want the blocks %s and %s that the creates pinned",
			abbreviateValue(commentAnchor), abbreviateValue(askAnchor), *comment.Anchor.BlockID, *ask.Anchor.BlockID)
	}
	for _, read := range []struct{ target, object string }{
		{"/api/v1/comments/" + comment.ID, "comment"},
		{"/api/v1/asks/" + ask.ID, "ask"},
	} {
		if place, _ := memberOf(world.readNow(t, read.target), read.object, "anchor_block"); place == nil {
			t.Fatalf("the present read of %s gives no place of the pinned block", read.target)
		}
	}

	t.Run("a pin after the cut with no event since", func(t *testing.T) {
		doc, absent := world.readAt(t, "/api/v1/comments/"+comment.ID, beforeThePin)
		slices.Sort(absent)
		if want := []string{"/comment/anchor/block_id", "/comment/anchor_block"}; !slices.Equal(absent, want) {
			t.Errorf("the comment's read at the cut names %v absent, want exactly %v", absent, want)
		}
		if body, _ := memberOf(doc, "comment", "body"); body != "On this passage." {
			t.Errorf("the comment's read at the cut gives the body %v, want the one it had then", body)
		}
		for _, read := range commentReads(comment.ID) {
			requireAnchor(t, beforeThePin, read, comment.ID, without(commentAnchor), blockUnknown)
		}
		for _, read := range askReads(ask.ID, true) {
			requireAnchor(t, beforeThePin, read, ask.ID, without(askAnchor), blockUnknown)
		}
	})

	afterThePin := takeCut()
	asOfWrite(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{}, "alice")
	asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/resolve", map[string]any{"kind": "resolved", "reason": "Settled elsewhere."})
	afterTheResolves := takeCut()
	eventBlockID(t, comment.ID, "comment.resolved", *comment.Anchor.BlockID)
	eventBlockID(t, ask.ID, "ask.resolved", *ask.Anchor.BlockID)

	t.Run("a pin before the cut with a resolve after it", func(t *testing.T) {
		for _, cut := range []asof.Cut{beforeThePin, afterThePin} {
			for _, read := range commentReads(comment.ID) {
				requireAnchor(t, cut, read, comment.ID, without(commentAnchor), blockUnknown)
			}
			for _, read := range askReads(ask.ID, true) {
				requireAnchor(t, cut, read, ask.ID, without(askAnchor), blockUnknown)
			}
		}
	})

	t.Run("a cut whose own event names the block", func(t *testing.T) {
		for _, read := range commentReads(comment.ID) {
			requireAnchor(t, afterTheResolves, read, comment.ID, commentAnchor, blockGiven)
		}
		for _, read := range askReads(ask.ID, false) {
			requireAnchor(t, afterTheResolves, read, ask.ID, askAnchor, blockGiven)
		}
	})

	second, secondAsk := anchored(t, "Charlie passage", "Delta passage")
	beforeTheResolves := takeCut()
	asOfWrite(t, handler, http.MethodPost, "/api/v1/comments/"+second.ID+"/resolve", map[string]any{}, "alice")
	asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/asks/"+secondAsk.ID+"/resolve", map[string]any{"kind": "resolved", "reason": "Settled elsewhere."})
	// The resolves are the last writes of the document that read these rows, so the two are left
	// as a release before block ids left them only now: each resolve refreshes the anchors of the
	// document it writes, and a refresh gives a row the block its mark lies in.
	settleSpec(t)
	world.settle(t)
	makeLegacy(t, second.ID, secondAsk.ID)
	eventBlockID(t, second.ID, "comment.resolved", "")
	eventBlockID(t, secondAsk.ID, "ask.resolved", "")
	backfill(t)
	secondAnchor := presentAnchor(t, "/api/v1/comments/"+second.ID, "comment")
	secondAskAnchor := presentAnchor(t, "/api/v1/asks/"+secondAsk.ID, "ask")
	if secondAnchor["block_id"] != *second.Anchor.BlockID || secondAskAnchor["block_id"] != *secondAsk.Anchor.BlockID {
		t.Fatalf("after the backfill the rows' anchors read %s and %s, want the blocks %s and %s that the creates pinned",
			abbreviateValue(secondAnchor), abbreviateValue(secondAskAnchor), *second.Anchor.BlockID, *secondAsk.Anchor.BlockID)
	}

	t.Run("a pin after the next event", func(t *testing.T) {
		for _, read := range commentReads(second.ID) {
			requireAnchor(t, beforeTheResolves, read, second.ID, with(secondAnchor, nil), blockNone)
		}
		for _, read := range askReads(secondAsk.ID, true) {
			requireAnchor(t, beforeTheResolves, read, secondAsk.ID, with(secondAskAnchor, nil), blockNone)
		}
	})
}

// clearedAnchorSpec is the document every case of the clear anchors in: the comment and the ask
// stand on words of the paragraph each case takes away.
const clearedAnchorSpec = "Intro.\n\nAlpha beta.\n\nOutro.\n"

// itemAtTheCut is one row as a read at a cut gives it: the single-record read, which carries
// anchor_block, and the member that read holds the item under.
type itemAtTheCut struct{ target, object string }

func commentAtTheCut(id string) itemAtTheCut {
	return itemAtTheCut{"/api/v1/comments/" + id, "comment"}
}

func askAtTheCut(id string) itemAtTheCut { return itemAtTheCut{"/api/v1/asks/" + id, "ask"} }

// clearedAnchorWorld is one case's server: the as-of world that reads at a cut, the document
// service a peer writes through, the database the case writes what no route writes into, and the
// issue whose spec it anchors in.
type clearedAnchorWorld struct {
	world     *asOfThreadWorld
	documents *docs.Service
	database  *store.Store
	handler   http.Handler
	key, spec string
}

func newClearedAnchorWorld(t *testing.T, project, title string) *clearedAnchorWorld {
	t.Helper()
	documents, handler, database, served := browserDocumentServer(t)
	issue := createInteractionIssue(t, handler, project, title, clearedAnchorSpec)
	return &clearedAnchorWorld{
		world: &asOfThreadWorld{handler: handler, served: served}, documents: documents,
		database: database, handler: handler, key: issue.Key, spec: issue.PrimaryArtifactID,
	}
}

// comment creates a comment anchored on quote, whose create pins the block the quote stands in.
func (w *clearedAnchorWorld) comment(t *testing.T, quote string) model.Comment {
	t.Helper()
	created := createThreadComment(t, w.handler, w.key, map[string]any{
		"body": "On " + quote + ".", "anchor": map[string]any{"artifact": "spec", "quote": quote},
	}, "alice")
	if anchorNamesNoBlock(created.Anchor) {
		t.Fatalf("the create of the comment on %q pinned no block: %+v", quote, created.Anchor)
	}
	return created
}

// ask opens an ask anchored on quote, whose create pins the block the quote stands in.
func (w *clearedAnchorWorld) ask(t *testing.T, quote string) model.Ask {
	t.Helper()
	created := decodeBody[model.Ask](t, asOfSessionWrite(t, w.handler, http.MethodPost,
		"/api/v1/issues/"+w.key+"/asks", map[string]any{
			"question": "Is " + quote + " right?", "anchor": map[string]any{"artifact": "spec", "quote": quote},
		}))
	if anchorNamesNoBlock(created.Anchor) {
		t.Fatalf("the create of the ask on %q pinned no block: %+v", quote, created.Anchor)
	}
	return created
}

// edit runs one batch of edit operations through the document's own route, whose transaction
// refreshes the anchors.
func (w *clearedAnchorWorld) edit(t *testing.T, what string, ops ...map[string]any) {
	t.Helper()
	response := editDocument(t, w.handler, w.spec, map[string]any{"ops": ops})
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
}

// deleteTheBlock takes the block id out of the document, which orphans the anchors that stood in
// it and clears the id they held.
func (w *clearedAnchorWorld) deleteTheBlock(t *testing.T, id string) {
	t.Helper()
	w.edit(t, "delete the anchored block", map[string]any{"op": "delete", "block": id})
}

// editBody rewrites the comment's body, a write that refreshes the document's anchors in its own
// transaction and builds its comment.edited from the comment it read before that refresh.
func (w *clearedAnchorWorld) editBody(t *testing.T, id, body string) {
	t.Helper()
	asOfWrite(t, w.handler, http.MethodPatch, "/api/v1/comments/"+id, map[string]any{"body": body}, "alice")
}

// settleSpec runs the settlement the spec owes now, rather than at the end of the settle window,
// and waits for its commit.
func (w *clearedAnchorWorld) settleSpec(t *testing.T) {
	t.Helper()
	w.documents.SettleNow(w.spec)
	awaitSettled(t, w.database, w.spec)
}

// cut finishes the server's detached work and takes a cut of the record as it stands.
func (w *clearedAnchorWorld) cut(t *testing.T) asof.Cut {
	t.Helper()
	w.world.settle(t)
	return databaseCut(t, w.database)
}

// peer connects alice's browser to the document's room for the rest of the case.
func (w *clearedAnchorWorld) peer(t *testing.T) *syncedPeer {
	t.Helper()
	peer := connectBrowserPeer(t, w.documents, w.spec)
	testcleanup.Add(t, peer.close)
	return peer
}

// peerEdit makes change in the peer's copy of the document and settles the burst it sent, which
// is the refresh that follows a peer's update. The wait before the settlement is for the
// document's pending settlement row, the durable record that the update is in the log.
func (w *clearedAnchorWorld) peerEdit(t *testing.T, peer *syncedPeer, change func(*pmdoc.Node) error) {
	t.Helper()
	peer.edit(t, change)
	peer.barrier(t)
	testwait.UntilPolling(t, 20*time.Millisecond,
		"the document to owe a settlement for the peer's update (its pending settlement rows)", func() (int, bool) {
			var pending int
			if err := w.database.Pool.QueryRow(context.Background(),
				`select count(*) from doc_settlements_pending where artifact_id = $1`, w.spec).Scan(&pending); err != nil {
				t.Fatalf("count the document's pending settlements: %v", err)
			}
			return pending, pending > 0
		})
	w.settleSpec(t)
}

// legacy takes the block id off the row and out of every event of it: the anchor a release before
// block ids wrote, which no record of this item then names a block in.
func (w *clearedAnchorWorld) legacy(t *testing.T, table, id string) {
	t.Helper()
	if _, err := w.database.Pool.Exec(context.Background(),
		`update `+table+` set anchor = anchor - 'block_id' where id = $1`, id); err != nil {
		t.Fatalf("take the block id off the %s row: %v", table, err)
	}
	if _, err := w.database.Pool.Exec(context.Background(), `
		update events set payload = jsonb_set(payload, '{anchor}', (payload->'anchor') - 'block_id')
		where payload->>'id' = $1 and jsonb_typeof(payload->'anchor') = 'object'
	`, id); err != nil {
		t.Fatalf("take the block id out of the events of the %s row: %v", table, err)
	}
}

// orphanWithNoEvent sets the row's orphaned flag as an accept or a reject that found the mark
// gone wrote it before its 409 appended an event: the flag alone, with no record that dates it.
func (w *clearedAnchorWorld) orphanWithNoEvent(t *testing.T, table, id string) {
	t.Helper()
	if _, err := w.database.Pool.Exec(context.Background(),
		`update `+table+` set anchor = jsonb_set(anchor, '{orphaned}', to_jsonb(true)) where id = $1`, id); err != nil {
		t.Fatalf("orphan the %s row as an old 409 did: %v", table, err)
	}
}

// pinWithNoEvent writes the block id into the row as the base's backfill wrote one, with no event:
// the head's backfill takes no orphaned row, so a test that needs such a pin writes it itself.
func (w *clearedAnchorWorld) pinWithNoEvent(t *testing.T, table, id, block string) {
	t.Helper()
	if _, err := w.database.Pool.Exec(context.Background(),
		`update `+table+` set anchor = jsonb_set(anchor, '{block_id}', to_jsonb($2::text), true) where id = $1`,
		id, block); err != nil {
		t.Fatalf("pin the %s row as the base's backfill did: %v", table, err)
	}
}

// backfill runs the anchor-block backfill, which writes the block id of a row that names none and
// appends no event, and holds it to the rows the case left it. It settles no document of its
// own: the case settles the spec before it leaves its rows legacy, and a settlement here would
// refresh those rows' anchors - a settlement that writes no version refreshes them too (docs'
// commitVersion) - and pin them itself, leaving the backfill nothing to pin.
func (w *clearedAnchorWorld) backfill(t *testing.T, comments, asks int) {
	t.Helper()
	w.world.settle(t)
	before := lastEventID(t, w.database)
	report, err := w.documents.BackfillAnchorBlocks(context.Background())
	if err != nil || report.Comments != comments || report.Asks != asks {
		t.Fatalf("the backfill pinned %+v (%v), want %d comments and %d asks", report, err, comments, asks)
	}
	if after := lastEventID(t, w.database); after != before {
		t.Fatalf("the backfill appended the events %d to %d, want none", before+1, after)
	}
}

// requireNoBlockAtTheCut holds a read at a cut to naming no block: the block id given as the null
// that names none, not left out, and no place of a block with it.
func (w *clearedAnchorWorld) requireNoBlockAtTheCut(t *testing.T, when string, item itemAtTheCut, cut asof.Cut) {
	t.Helper()
	doc, absent := w.world.readAt(t, item.target, cut)
	value, given := memberOf(doc, item.object, "anchor", "block_id")
	if !given || value != nil || namedAbsent(absent, "/"+item.object+"/anchor/block_id") {
		t.Errorf("%s: %s gives block_id %s (given=%t), with %v absent; want the null id, given",
			when, item.target, abbreviateValue(value), given, absent)
	}
	if place, held := memberOf(doc, item.object, "anchor_block"); held {
		t.Errorf("%s: %s names the block %s, want none", when, item.target, abbreviateValue(place))
	}
}

// requireBlockLeftOutAtTheCut holds a read at a cut to leaving the block id out and naming it
// absent: a write with no event changed it, and that write can be later than the cut.
func (w *clearedAnchorWorld) requireBlockLeftOutAtTheCut(t *testing.T, when string, item itemAtTheCut, cut asof.Cut) {
	t.Helper()
	doc, absent := w.world.readAt(t, item.target, cut)
	value, given := memberOf(doc, item.object, "anchor", "block_id")
	if given || !namedAbsent(absent, "/"+item.object+"/anchor/block_id") {
		t.Errorf("%s: %s gives block_id %s (given=%t), with %v absent; want it left out and named",
			when, item.target, abbreviateValue(value), given, absent)
	}
}

// requireHeldOrLeftOutAtTheCut holds a read at a cut to the block the row held then, or to
// leaving the block id out: never to another block.
func (w *clearedAnchorWorld) requireHeldOrLeftOutAtTheCut(t *testing.T, when string, item itemAtTheCut, cut asof.Cut, held string) {
	t.Helper()
	doc, absent := w.world.readAt(t, item.target, cut)
	value, given := memberOf(doc, item.object, "anchor", "block_id")
	leftOut := namedAbsent(absent, "/"+item.object+"/anchor/block_id")
	if (given && value == held) || (!given && leftOut) {
		return
	}
	t.Errorf("%s: %s gives block_id %s (given=%t), with %v absent; want the %q it held then, or the id left out",
		when, item.target, abbreviateValue(value), given, absent, held)
}

// requireOrphanedAtTheCut holds a read at a cut to giving the orphaned flag as want.
func (w *clearedAnchorWorld) requireOrphanedAtTheCut(t *testing.T, when string, item itemAtTheCut, cut asof.Cut, want bool) {
	t.Helper()
	doc, absent := w.world.readAt(t, item.target, cut)
	value, given := memberOf(doc, item.object, "anchor", "orphaned")
	if !given || value != want || namedAbsent(absent, "/"+item.object+"/anchor/orphaned") {
		t.Errorf("%s: %s gives orphaned %v (given=%t), with %v absent; want %t, given",
			when, item.target, value, given, absent, want)
	}
}

// requireOrphanedLeftOutAtTheCut holds a read at a cut to leaving the orphaned flag out and
// naming it absent: a write with no event set it, and that write can be later than the cut.
func (w *clearedAnchorWorld) requireOrphanedLeftOutAtTheCut(t *testing.T, when string, item itemAtTheCut, cut asof.Cut) {
	t.Helper()
	doc, absent := w.world.readAt(t, item.target, cut)
	value, given := memberOf(doc, item.object, "anchor", "orphaned")
	if given || !namedAbsent(absent, "/"+item.object+"/anchor/orphaned") {
		t.Errorf("%s: %s gives orphaned %v (given=%t), with %v absent; want it left out and named",
			when, item.target, value, given, absent)
	}
}

// markedParagraphs writes the comment's words back into the document under its own mark, in one
// paragraph or across two: the one edit that attaches an orphan again. Across two it is a mark
// that spans top-level blocks, which pmdoc.BlockIDForRange gives no block for.
func markedParagraphs(markID, words string, across bool) func(*pmdoc.Node) error {
	return func(tree *pmdoc.Node) error {
		marked := func(text string) *pmdoc.Node {
			return &pmdoc.Node{Type: "text", Text: text, Marks: []pmdoc.Mark{{
				Type: "proofComment", Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(markID)}},
			}}}
		}
		first := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
			{Type: "text", Text: "Restored "}, marked(words),
		}}
		tree.Children = append(tree.Children, first)
		if across {
			tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
				marked("Tail"), {Type: "text", Text: " of the restored words."},
			}})
		}
		return nil
	}
}

// An orphan's cleared block id reads at each cut as the record gives it. A refresh that finds no
// block holding an orphaned anchor's block id clears the row and records the id it cleared, so
// the as-of read can no longer take a block a later record names for the backfill's undated
// write: at a cut before the clear the answer gives the block the row held then, or leaves it
// out, and never another block; at a cut after it the answer names no block and no place.
func TestAnOrphansClearedBlockIDReadsAtEachCut(t *testing.T) {
	t.Parallel()

	t.Run("the clear, then a callout under the deleted block's id", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCA", "An orphan's cleared block")
		comment := world.comment(t, "beta")
		ask := world.ask(t, "beta")
		held := *comment.Anchor.BlockID
		world.settleSpec(t)
		beforeTheClear := world.cut(t)

		world.deleteTheBlock(t, held)
		afterTheClear := world.cut(t)
		world.edit(t, "write a callout under the deleted block's id",
			map[string]any{"op": "insert", "markdown": calloutHolding(held, "beta"), "after": "end"})
		afterTheInsert := world.cut(t)

		for _, item := range []itemAtTheCut{commentAtTheCut(comment.ID), askAtTheCut(ask.ID)} {
			world.requireHeldOrLeftOutAtTheCut(t, "at a cut before the clear", item, beforeTheClear, held)
			world.requireNoBlockAtTheCut(t, "at a cut after the clear", item, afterTheClear)
			world.requireNoBlockAtTheCut(t, "at a cut after the callout was written", item, afterTheInsert)
		}
	})

	t.Run("the clear, then the mark restored", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCB", "A mark restored after the clear")
		comment := world.comment(t, "beta")
		held := *comment.Anchor.BlockID
		world.settleSpec(t)
		world.deleteTheBlock(t, held)
		afterTheClear := world.cut(t)

		// A peer writes the comment's words back under its own mark, which attaches it again and
		// names a block in a refresh event: only the clear's record tells that write from the
		// backfill's undated one.
		world.peerEdit(t, world.peer(t), markedParagraphs(comment.Anchor.MarkID, "beta", false))

		world.requireNoBlockAtTheCut(t, "at a cut between the clear and the restoration",
			commentAtTheCut(comment.ID), afterTheClear)
	})

	t.Run("a backfill's pin, then the clear", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCC", "A pin a backfill wrote, then the clear")
		comment := world.comment(t, "beta")
		ask := world.ask(t, "beta")
		held := *comment.Anchor.BlockID
		world.settleSpec(t)
		world.legacy(t, "comments", comment.ID)
		world.legacy(t, "asks", ask.ID)
		world.backfill(t, 1, 1)
		afterThePin := world.cut(t)

		world.deleteTheBlock(t, held)

		for _, item := range []itemAtTheCut{commentAtTheCut(comment.ID), askAtTheCut(ask.ID)} {
			world.requireBlockLeftOutAtTheCut(t, "at a cut between the pin and the clear", item, afterThePin)
		}
	})

	t.Run("a legacy orphan pinned with no event, then the clear", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCD", "A legacy orphan pinned with no event")
		comment := world.comment(t, "beta")
		held := *comment.Anchor.BlockID
		world.settleSpec(t)
		world.legacy(t, "comments", comment.ID)
		world.orphanWithNoEvent(t, "comments", comment.ID)
		world.pinWithNoEvent(t, "comments", comment.ID, held)
		afterThePin := world.cut(t)

		world.deleteTheBlock(t, held)

		world.requireBlockLeftOutAtTheCut(t, "at a cut between the pin and the clear",
			commentAtTheCut(comment.ID), afterThePin)
	})

	t.Run("the clear, a body edit, then the mark restored", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCE", "A body edit after the clear")
		comment := world.comment(t, "beta")
		held := *comment.Anchor.BlockID
		world.settleSpec(t)
		world.deleteTheBlock(t, held)
		world.editBody(t, comment.ID, "On beta, rewritten.")
		afterTheEdit := world.cut(t)

		world.peerEdit(t, world.peer(t), markedParagraphs(comment.Anchor.MarkID, "beta", false))

		world.requireNoBlockAtTheCut(t, "at a cut after the body edit that names no block",
			commentAtTheCut(comment.ID), afterTheEdit)
	})

	t.Run("the clear, the mark restored across two paragraphs, then their merge", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCF", "A mark restored across two paragraphs")
		comment := world.comment(t, "beta")
		held := *comment.Anchor.BlockID
		world.settleSpec(t)
		world.deleteTheBlock(t, held)
		peer := world.peer(t)
		// A mark across top-level blocks holds no block id, so the refresh that finds it writes
		// none: the clear stays the newest record of a block.
		world.peerEdit(t, peer, markedParagraphs(comment.Anchor.MarkID, "beta", true))
		afterTheRestoration := world.cut(t)

		world.peerEdit(t, peer, func(tree *pmdoc.Node) error { return joinPeerBlock(tree, "Tail", "Restored ") })

		world.requireNoBlockAtTheCut(t, "at a cut after a restoration that wrote no block id",
			commentAtTheCut(comment.ID), afterTheRestoration)
	})

	t.Run("an accept that writes a callout under another id", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCG", "An accept that clears the block")
		created := sessionRequest(t, world.handler, http.MethodPost, "/api/v1/issues/"+world.key+"/comments", map[string]any{
			"body": "Suggested.", "anchor": map[string]any{"artifact": "spec", "quote": "Alpha beta."},
			"actor": sessionActor(), "suggestion": map[string]string{"replace_with": calloutHolding("written-callout", "Replaced.")},
		})
		if created.Code != http.StatusCreated {
			t.Fatalf("create the suggestion over the whole block: status=%d body=%s", created.Code, created.Body.String())
		}
		suggestion := decodeBody[model.Comment](t, created)
		world.settleSpec(t)

		asOfWrite(t, world.handler, http.MethodPost, "/api/v1/comments/"+suggestion.ID+"/accept", map[string]any{}, "alice")
		afterTheAccept := world.cut(t)

		world.requireNoBlockAtTheCut(t, "at a cut after the accept that replaced the suggestion's block",
			commentAtTheCut(suggestion.ID), afterTheAccept)
	})

	t.Run("a backfill's pin, then the clear of an attached row", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCH", "A clear of an attached row")
		comment := world.comment(t, "Alpha beta")
		ask := world.ask(t, "Alpha beta")
		world.settleSpec(t)
		world.legacy(t, "comments", comment.ID)
		world.legacy(t, "asks", ask.ID)
		world.backfill(t, 1, 1)
		afterThePin := world.cut(t)

		// A peer's split puts the marks across two top-level blocks, each under an id of its own,
		// so no block holds the id the rows were pinned to and the clear takes them while their
		// marks stand: the rows stay attached.
		world.peerEdit(t, world.peer(t), func(tree *pmdoc.Node) error {
			if err := splitPeerBlock(tree, "beta", "later-half"); err != nil {
				return err
			}
			return repeatPeerBlockID(tree, "Alpha", "first-half")
		})

		for _, item := range []itemAtTheCut{commentAtTheCut(comment.ID), askAtTheCut(ask.ID)} {
			world.requireBlockLeftOutAtTheCut(t, "at a cut between the pin and the clear", item, afterThePin)
			world.requireOrphanedAtTheCut(t, "at a cut between the pin and the clear", item, afterThePin, false)
		}
	})

	t.Run("a peer's deletion, then a body edit before the settlement", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCI", "A body edit before the settlement")
		comment := world.comment(t, "beta")
		world.settleSpec(t)
		peer := world.peer(t)
		peer.edit(t, func(tree *pmdoc.Node) error { return dropPeerBlock(tree, "Alpha ") })
		peer.barrier(t)

		// The edit's own transaction refreshes the anchors, so its comment.edited is the newest
		// state event and must not name the block the clear took.
		world.editBody(t, comment.ID, "On beta, rewritten.")
		afterTheEdit := world.cut(t)

		world.requireNoBlockAtTheCut(t, "at a cut after the body edit whose refresh cleared the block",
			commentAtTheCut(comment.ID), afterTheEdit)
	})

	t.Run("a legacy orphaning with no event, then a restoration that pins the block", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCJ", "A restoration that pins the block")
		comment := world.comment(t, "beta")
		world.settleSpec(t)
		world.legacy(t, "comments", comment.ID)
		world.orphanWithNoEvent(t, "comments", comment.ID)
		afterTheOrphaning := world.cut(t)

		// The mark never left the document, so the next refresh attaches the row again and writes
		// the block id it lacked: a restoration, whose event leaves the flag out at the cut.
		world.edit(t, "edit the document elsewhere",
			map[string]any{"op": "replace", "find": "Outro.", "with": "Outro, revised."})

		world.requireOrphanedLeftOutAtTheCut(t, "at a cut between the orphaning and the restoration",
			commentAtTheCut(comment.ID), afterTheOrphaning)
	})

	t.Run("an undated orphaning, then the mark restored in another block", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCK", "A mark restored in another block")
		comment := world.comment(t, "beta")
		world.settleSpec(t)
		world.orphanWithNoEvent(t, "comments", comment.ID)
		afterTheOrphaning := world.cut(t)

		world.peerEdit(t, world.peer(t), func(tree *pmdoc.Node) error { return movePeerMark(tree, "Alpha", "Outro.") })

		world.requireOrphanedLeftOutAtTheCut(t, "at a cut between the orphaning and the restoration",
			commentAtTheCut(comment.ID), afterTheOrphaning)
	})

	t.Run("an undated orphaning, then the block deleted", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCL", "A clear of an already orphaned row")
		comment := world.comment(t, "beta")
		held := *comment.Anchor.BlockID
		world.settleSpec(t)
		world.orphanWithNoEvent(t, "comments", comment.ID)
		afterTheOrphaning := world.cut(t)

		// The clear keeps the row orphaned and says the flag it read, so the read at the cut
		// still leaves the flag out: the undated write orphaned it before the cut or after it.
		world.deleteTheBlock(t, held)

		world.requireOrphanedLeftOutAtTheCut(t, "at a cut between the orphaning and the clear",
			commentAtTheCut(comment.ID), afterTheOrphaning)
	})

	t.Run("an attached anchor, then its block deleted", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCM", "A first orphaning")
		comment := world.comment(t, "beta")
		ask := world.ask(t, "beta")
		held := *comment.Anchor.BlockID
		world.settleSpec(t)
		beforeTheOrphaning := world.cut(t)

		world.deleteTheBlock(t, held)

		for _, item := range []itemAtTheCut{commentAtTheCut(comment.ID), askAtTheCut(ask.ID)} {
			world.requireOrphanedAtTheCut(t, "at a cut before the first orphaning", item, beforeTheOrphaning, false)
		}
	})
}

// A refresh that moves an attached anchor's block id is no restoration. The orphaned flag it
// records is the one it read, so a cut before the split that moved the id gives the flag as
// false: a read that took the refresh for a restoration would leave it out, and the dashboard
// would show the comment at that cut with no flag at all.
func TestAnAnchorsBlockMoveIsNotReadAsARestorationAtTheCut(t *testing.T) {
	t.Parallel()
	world := newClearedAnchorWorld(t, "AOBM", "A block id a split moved")
	comment := world.comment(t, "beta")
	world.settleSpec(t)
	beforeTheSplit := world.cut(t)

	world.peerEdit(t, world.peer(t), func(tree *pmdoc.Node) error { return splitPeerBlock(tree, "beta", "later-half") })

	if read := readThreadComment(t, world.handler, comment.ID); read.Anchor == nil || read.Anchor.Orphaned {
		t.Fatalf("the comment reads %+v after the split, want it attached on the later half", read.Anchor)
	}
	world.requireOrphanedAtTheCut(t, "at a cut before the split that moved the block id",
		commentAtTheCut(comment.ID), beforeTheSplit, false)
}
