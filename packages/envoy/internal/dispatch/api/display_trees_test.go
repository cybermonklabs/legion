package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// treesRequest is a GET as the dashboard makes it when trees is true (`Dispatch-Trees: 1`) and as
// every other client makes it when it is false.
func treesRequest(t *testing.T, handler http.Handler, target string, trees bool) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	if trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s (trees=%v): status=%d body=%s", target, trees, response.Code, response.Body.String())
	}
	return response
}

// valueAt is the JSON value standing at a dotted path of the response body, and whether the body
// holds it at all. A number in the path indexes a list.
func valueAt(t *testing.T, response *httptest.ResponseRecorder, path string) (json.RawMessage, bool) {
	t.Helper()
	var value any
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode the answer %s: %v", response.Body.String(), err)
	}
	for _, step := range strings.Split(path, ".") {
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
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode the value at %s: %v", path, err)
	}
	return encoded, true
}

// requireDisplayTree fails unless the answer holds no tree at treePath without the header, and
// the tree ReadForDisplay makes of the text standing at textPath with it. The text is read from
// the answer itself, so the check is against what Dispatch stored rather than what the test sent.
func requireDisplayTree(t *testing.T, handler http.Handler, target, textPath, treePath string) {
	t.Helper()
	bare := treesRequest(t, handler, target, false)
	if _, held := valueAt(t, bare, treePath); held {
		t.Errorf("GET %s without the header carries %s", target, treePath)
	}
	raw, held := valueAt(t, bare, textPath)
	if !held {
		t.Fatalf("GET %s carries no %s", target, textPath)
	}
	var markdown string
	if err := json.Unmarshal(raw, &markdown); err != nil {
		t.Fatalf("GET %s: %s is %s, not a text", target, textPath, raw)
	}
	got, held := valueAt(t, treesRequest(t, handler, target, true), treePath)
	if !held {
		t.Fatalf("GET %s with the header carries no %s", target, treePath)
	}
	want := sameShape(t, pmdoc.DisplayJSON(markdown, pmdoc.DisplayLatest))
	if !bytes.Equal(got, want) {
		t.Errorf("GET %s: %s is\n\t%s\nwant ReadForDisplay's tree of %q\n\t%s", target, treePath, got, markdown, want)
	}
}

// sameShape is tree's encoding with its keys in the order valueAt's own round trip leaves them,
// so two encodings of one tree compare as the one value they are.
func sameShape(t *testing.T, tree json.RawMessage) json.RawMessage {
	t.Helper()
	var value any
	if err := json.Unmarshal(tree, &value); err != nil {
		t.Fatalf("decode the tree %s: %v", tree, err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode the tree: %v", err)
	}
	return encoded
}

// Every route class the dashboard reads stored text from carries that text's display tree beside
// it when, and only when, the request holds `Dispatch-Trees: 1`, and the tree is the one
// pmdoc.ReadForDisplay makes of exactly that text, and the document the route table emits
// declares that tree where the answer carries it. The routes covered here are the issue's
// comment list and one comment's thread, the issue's ask list and one ask, the answer of an ask
// the issue's Decisions read lists, the issue's message list, the issue's event log, the whole
// event log (GET /api/v1/events/log) and its /api/v2 page (GET /api/v2/events), a document's
// text, the caller's own answers, the caller's own replies (each row's subject line),
// a project's architecture, one node's references and the excerpt of each of its backlinks; the
// search snippet, whose tree is cut and marked rather than read whole, has its own test below.
func TestEveryReadCarriesItsDisplayTreesOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	const (
		commentBody  = "Please check **this** before the deploy."
		messageBody  = "The *staging* run is green."
		askQuestion  = "Ship the ~~draft~~ **release** today?"
		optionLabel  = "Yes, `ship it`"
		answerText   = "Shipping **now**."
		documentText = "# Spec\n\nThe **plan** is written here.\n"
	)
	issue := createInteractionIssue(t, handler, "TREE", "Display trees", documentText)

	comment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": commentBody}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	commentID := decodeBody[model.Comment](t, comment).ID

	message := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
		map[string]any{"body": messageBody}, "alice")
	if message.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", message.Code, message.Body.String())
	}
	messageID := decodeBody[model.Message](t, message).ID

	ask := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": askQuestion,
		"options":  []map[string]string{{"label": optionLabel}},
	}, "alice")
	if ask.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", ask.Code, ask.Body.String())
	}
	askID := decodeBody[model.Ask](t, ask).ID
	answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer",
		map[string]any{"selected": []string{optionLabel}, "text": answerText}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer ask: status=%d body=%s", answered.Code, answered.Body.String())
	}
	// A thread of alice's that somebody else wrote in, so the replies read below has a row of its
	// own. Its subject is the first line of the comment above, which the Inbox draws through the
	// one renderer every body is drawn with (web/src/features/inbox/ThreadTitle.tsx). The reply
	// says what the comment above says, because the event-log row below holds every
	// comment.created event to one expected reading: a second body there would be a second
	// expectation, and this row needs a reply rather than a different text.
	sessionComment(t, handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": commentBody, "reply_to": commentID,
	})

	// Each row is read twice: the live answer carries the tree, and the OpenAPI document's own
	// 200 schema for the route declares it there. The second reading is what holds a route row
	// to the shaped read its handler writes (routes_shapes.go), since a row naming the model
	// inside that read declares no tree at all. The architecture tree and one node's own text
	// are rows of the schema reading alone - the trees they carry need an architecture source
	// and a block reference this issue has neither of - and they are the two rows that were
	// found naming the model. A backlink's excerpt is read live: the reply above
	// is a replies_to edge of the comment it answers, whose excerpt is the head of the reply's
	// body. A decision's text is a row of the schema reading too: its live reading is the old
	// decisions member's own test, which reads a decision node
	// (TestTheOldDecisionsMembersAnswerFromTheStore, decisions_test.go).
	node, _ := readOpenAPITree(t)
	document, _ := node.(map[string]any)
	for _, test := range []struct{ name, pattern, target, textPath, treePath string }{
		{"the issue's comment list", "/api/v1/issues/{key}/comments",
			"/api/v1/issues/" + issue.Key + "/comments", "0.body", "0.body_tree"},
		{"the issue's comment thread page", "/api/v1/issues/{key}/comments",
			"/api/v1/issues/" + issue.Key + "/comments?order=activity", "threads.0.comment.body", "threads.0.comment.body_tree"},
		{"one comment's thread", "/api/v1/comments/{id}",
			"/api/v1/comments/" + commentID, "comment.body", "comment.body_tree"},
		{"the issue's message list", "/api/v1/issues/{key}/messages",
			"/api/v1/issues/" + issue.Key + "/messages", "0.message.body", "0.message.body_tree"},
		{"the issue's message thread page", "/api/v1/issues/{key}/messages",
			"/api/v1/issues/" + issue.Key + "/messages?order=activity", "threads.0.message.body", "threads.0.message.body_tree"},
		{"one message's thread", "/api/v1/messages/{id}",
			"/api/v1/messages/" + messageID, "message.body", "message.body_tree"},
		{"the issue's ask list", "/api/v1/issues/{key}/asks",
			"/api/v1/issues/" + issue.Key + "/asks", "0.question", "0.question_tree"},
		{"the issue's ask thread page", "/api/v1/issues/{key}/asks",
			"/api/v1/issues/" + issue.Key + "/asks?order=activity", "threads.0.question", "threads.0.question_tree"},
		{"an ask option in the list", "/api/v1/issues/{key}/asks",
			"/api/v1/issues/" + issue.Key + "/asks", "0.options.0.label", "0.options.0.label_tree"},
		{"one ask", "/api/v1/asks/{id}", "/api/v1/asks/" + askID, "ask.question", "ask.question_tree"},
		{"one ask's answer", "/api/v1/asks/{id}", "/api/v1/asks/" + askID, "ask.answer.text", "ask.answer.text_tree"},
		{"the caller's answer history", "/api/v1/me/answers",
			"/api/v1/me/answers", "rows.0.question", "rows.0.question_tree"},
		{"a thread row's subject", "/api/v1/me/replies",
			"/api/v1/me/replies", "rows.0.subject", "rows.0.subject_tree"},
		{"a document's text", "/api/v1/artifacts/{id}/text",
			"/api/v1/artifacts/" + issue.PrimaryArtifactID + "/text", "markdown", "markdown_tree"},
		{"a project's architecture", "/api/v1/projects/{key}/architecture", "", "", "components.0.prose_tree"},
		{"a node's own text", "/api/v1/references", "", "", "node.text_tree"},
		{"the text a reference pinned", "/api/v1/references", "", "", "node.pin.text_tree"},
		{"a backlink's excerpt", "/api/v1/references",
			"/api/v1/references?to=dispatch://" + issue.Key + "/comment/" + commentID + "&kind=replies_to",
			"edges.0.excerpt.text", "edges.0.excerpt.text_tree"},
		{"a decision's text", "/api/v1/issues/{key}/decisions", "", "", "decisions.0.text_tree"},
		{"an answered ask's entry in the Decisions read", "/api/v1/issues/{key}/decisions",
			"/api/v1/issues/" + issue.Key + "/decisions", "entries.0.answer", "entries.0.answer_tree"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.target != "" {
				requireDisplayTree(t, handler, test.target, test.textPath, test.treePath)
			}
			requireTreeInAnswerSchema(t, document, test.pattern, test.treePath)
		})
	}

	// The event logs' trees ride in the envelope's own map, keyed by the payload field's path: the
	// issue's log, the whole log by id (GET /api/v1/events/log) and its /api/v2 page, whose events
	// stand under items.
	for _, log := range []struct {
		name, target string
		paged        bool
	}{
		{"the issue's event log", "/api/v1/issues/" + issue.Key + "/events", false},
		{"the whole event log", "/api/v1/events/log", false},
		{"the whole event log's /api/v2 page", "/api/v2/events?limit=100", true},
	} {
		t.Run(log.name, func(t *testing.T) {
			// Without the header no event carries a trees map at all, so no text has a tree there:
			// an ask.answered event's answer text no more than a comment's body.
			bare := treesRequest(t, handler, log.target, false)
			if strings.Contains(bare.Body.String(), `"trees"`) {
				t.Errorf("GET %s without the header carries trees: %s", log.target, bare.Body.String())
			}
			type event struct {
				Type  string                     `json:"type"`
				Trees map[string]json.RawMessage `json:"trees"`
			}
			var events []event
			answer := treesRequest(t, handler, log.target, true)
			if answer.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", log.target, answer.Code, answer.Body.String())
			}
			if log.paged {
				var page struct {
					Items []event `json:"items"`
				}
				if err := json.Unmarshal(answer.Body.Bytes(), &page); err != nil {
					t.Fatalf("decode %s: %v", log.target, err)
				}
				events = page.Items
			} else if err := json.Unmarshal(answer.Body.Bytes(), &events); err != nil {
				t.Fatalf("decode %s: %v", log.target, err)
			}
			want := map[string]json.RawMessage{
				"comment.created": pmdoc.DisplayJSON(commentBody, pmdoc.DisplayLatest),
				"message.created": pmdoc.DisplayJSON(messageBody, pmdoc.DisplayLatest),
			}
			seen := map[string]bool{}
			for _, event := range events {
				if tree, carried := want[event.Type]; carried {
					seen[event.Type] = true
					if !bytes.Equal(event.Trees["payload.body"], tree) {
						t.Errorf("%s trees[payload.body] = %s, want %s", event.Type, event.Trees["payload.body"], tree)
					}
				}
				if event.Type == "ask.opened" || event.Type == "ask.answered" {
					if !bytes.Equal(event.Trees["payload.question"], pmdoc.DisplayJSON(askQuestion, pmdoc.DisplayLatest)) {
						t.Errorf("%s trees[payload.question] = %s", event.Type, event.Trees["payload.question"])
					}
					if !bytes.Equal(event.Trees["payload.options.0.label"], pmdoc.DisplayJSON(optionLabel, pmdoc.DisplayLatest)) {
						t.Errorf("%s trees[payload.options.0.label] = %s", event.Type, event.Trees["payload.options.0.label"])
					}
					seen[event.Type] = true
				}
				// The answer an ask.answered event carries draws in the Activity tab beside the
				// question it answers, from its own tree.
				if event.Type == "ask.answered" {
					if want := pmdoc.DisplayJSON(answerText, pmdoc.DisplayLatest); !bytes.Equal(event.Trees["payload.answer.text"], want) {
						t.Errorf("ask.answered trees[payload.answer.text] = %s, want %s", event.Trees["payload.answer.text"], want)
					}
				}
			}
			for _, kind := range []string{"comment.created", "message.created", "ask.opened", "ask.answered"} {
				if !seen[kind] {
					t.Errorf("%s carried no %s", log.target, kind)
				}
			}
		})
	}
}

// A comment that replies to an ask carries that ask's question in its event (ask_question), which
// the Activity line "replied to …" draws, so the event log carries the question's tree beside the
// body's, under the header alone: a question is a stored text of any length, which no page
// parses. The live frame reads the payload the write built rather than the one the database
// stored, and answers the same key.
func TestACommentEventCarriesTheTreeOfTheQuestionItReplies(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	const (
		question = "Ship the **release** on [Friday](https://example.com/friday)?"
		reply    = "Friday *works*."
	)
	issue := createInteractionIssue(t, handler, "TREE", "Reply trees", "A spec")
	ask := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": question, "options": []map[string]string{{"label": "Yes"}},
	}, "alice")
	if ask.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", ask.Code, ask.Body.String())
	}
	askID := decodeBody[model.Ask](t, ask).ID
	replied := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": reply, "ask_id": askID}, "alice")
	if replied.Code != http.StatusCreated {
		t.Fatalf("reply to the ask: status=%d body=%s", replied.Code, replied.Body.String())
	}

	target := "/api/v1/issues/" + issue.Key + "/events"
	if bare := treesRequest(t, handler, target, false); strings.Contains(bare.Body.String(), `"trees"`) {
		t.Errorf("GET %s without the header carries trees: %s", target, bare.Body.String())
	}
	var events []struct {
		Type    string `json:"type"`
		Payload struct {
			AskQuestion string `json:"ask_question"`
		} `json:"payload"`
		Trees map[string]json.RawMessage `json:"trees"`
	}
	if err := json.Unmarshal(treesRequest(t, handler, target, true).Body.Bytes(), &events); err != nil {
		t.Fatalf("decode the event log: %v", err)
	}
	found := false
	for _, event := range events {
		if event.Type != "comment.created" {
			continue
		}
		found = true
		if event.Payload.AskQuestion != question {
			t.Fatalf("comment.created ask_question = %q, want the ask's question", event.Payload.AskQuestion)
		}
		if want := pmdoc.DisplayJSON(question, pmdoc.DisplayLatest); !bytes.Equal(event.Trees["payload.ask_question"], want) {
			t.Errorf("comment.created trees[payload.ask_question] = %s, want %s", event.Trees["payload.ask_question"], want)
		}
		if want := pmdoc.DisplayJSON(reply, pmdoc.DisplayLatest); !bytes.Equal(event.Trees["payload.body"], want) {
			t.Errorf("comment.created trees[payload.body] = %s, want %s", event.Trees["payload.body"], want)
		}
	}
	if !found {
		t.Fatalf("the event log carried no comment.created: %+v", events)
	}

	frame := eventDisplayTrees(model.Event{Type: "comment.created", Payload: model.CommentEventPayload{
		Comment: model.Comment{Body: reply}, AskQuestion: question,
	}})
	if want := pmdoc.DisplayJSON(question, pmdoc.DisplayLatest); !bytes.Equal(frame["payload.ask_question"], want) {
		t.Errorf("a live frame's trees[payload.ask_question] = %s, want %s", frame["payload.ask_question"], want)
	}
}

// A handoff's card draws each string of its body through the renderer: every top-level field
// that holds one, and each entry of a `proof` list that is one (handoffFields). So a read of one
// handoff with its body carries, under the header alone, the tree of each such string keyed by
// its JSON Pointer into the body (`/summary`, `/proof/0`), each the tree pmdoc.DisplayJSON makes
// of exactly that string, and no tree of a value the card draws as JSON - a number, a boolean, an
// object, a proof entry that is an object - or of an empty string. A field named `proof.0` and
// the first proof entry each keep their own tree under their own pointer, and a field whose name
// holds a `/` or a `~` is keyed with them escaped (`~1`, `~0`). A body that is no JSON object,
// which only a row written before the API refused one can hold, is drawn whole, and its tree
// stands under the root's pointer "". Every route that answers a body answers the trees - the
// read of one handoff, the latest of a phase, and each entry of the bodies of an issue's
// handoffs - and the document declares them.
func TestAHandoffReadCarriesTheTreeOfEachTextItsCardDraws(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TREE", "Handoff trees", "A spec")
	const (
		summary = "Shipped the **parser**."
		notes   = "See [the run](https://example.com/run)."
		first   = "`go test ./...` passes."
		third   = "The *second* proof."
		legacy  = "A legacy **plain** handoff."
		dotted  = "A field *named* like an entry."
		entry   = "The **only** proof entry."
		escaped = "A field whose name holds a _slash_ and a tilde."
	)
	body, err := json.Marshal(map[string]any{
		"summary": summary, "notes": notes, "count": 3, "done": true, "blank": "",
		"detail": map[string]string{"step": "parse"},
		"proof":  []any{first, map[string]string{"command": "go test"}, third},
	})
	if err != nil {
		t.Fatalf("encode the handoff body: %v", err)
	}
	written := recordedHandoff(t, handler, issue.Key, "implement", string(body))
	colliding, err := json.Marshal(map[string]any{"proof.0": dotted, "proof": []string{entry}, "a/b~c": escaped})
	if err != nil {
		t.Fatalf("encode the handoff body whose keys would collide as dotted paths: %v", err)
	}
	pointed := recordedHandoff(t, handler, issue.Key, "review", string(colliding))
	var legacyID string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into handoffs (issue_key, phase, version, body, author) values ($1, 'plan', 1, $2, $3::jsonb)
		returning id::text
	`, issue.Key, legacy, `{"kind":"session","id":"s1"}`).Scan(&legacyID); err != nil {
		t.Fatalf("seed a handoff whose body is no JSON object: %v", err)
	}

	trees := func(text string) json.RawMessage {
		return sameShape(t, pmdoc.DisplayJSON(text, pmdoc.DisplayLatest))
	}
	node, _ := readOpenAPITree(t)
	document, _ := node.(map[string]any)
	byID := map[string]json.RawMessage{
		"/summary": trees(summary), "/notes": trees(notes), "/proof/0": trees(first), "/proof/2": trees(third),
	}
	pointedTrees := map[string]json.RawMessage{"/proof.0": trees(dotted), "/proof/0": trees(entry), "/a~1b~0c": trees(escaped)}
	legacyTrees := map[string]json.RawMessage{"": trees(legacy)}
	bodies := "/api/v1/issues/" + issue.Key + "/handoffs/bodies?ids=" + written.ID + "," + pointed.ID + "," + legacyID
	for _, read := range []struct {
		name, pattern, target string
		// trees is where the answer holds the field trees: the answer itself for a read of one
		// handoff, and one entry of the bodies for a read of several.
		trees string
		want  map[string]json.RawMessage
	}{
		{"a handoff by id", "/api/v1/handoffs/{id}", "/api/v1/handoffs/" + written.ID, "field_trees", byID},
		{"a phase's latest handoff", "/api/v1/issues/{key}/handoffs/{phase}/latest",
			"/api/v1/issues/" + issue.Key + "/handoffs/implement/latest", "field_trees", byID},
		{"a field named like a proof entry, and one whose name holds a slash and a tilde", "/api/v1/handoffs/{id}",
			"/api/v1/handoffs/" + pointed.ID, "field_trees", pointedTrees},
		{"a body that is no JSON object", "/api/v1/handoffs/{id}", "/api/v1/handoffs/" + legacyID, "field_trees", legacyTrees},
		{"the bodies of an issue's handoffs", "/api/v1/issues/{key}/handoffs/bodies", bodies, "bodies.0.field_trees", byID},
		{"the bodies of an issue's handoffs, a field named like a proof entry", "/api/v1/issues/{key}/handoffs/bodies",
			bodies, "bodies.1.field_trees", pointedTrees},
		{"the bodies of an issue's handoffs, a body that is no JSON object", "/api/v1/issues/{key}/handoffs/bodies",
			bodies, "bodies.2.field_trees", legacyTrees},
	} {
		t.Run(read.name, func(t *testing.T) {
			if bare := treesRequest(t, handler, read.target, false); strings.Contains(bare.Body.String(), "field_trees") {
				t.Errorf("GET %s without the header carries field trees: %s", read.target, bare.Body.String())
			}
			raw, held := valueAt(t, treesRequest(t, handler, read.target, true), read.trees)
			if !held {
				t.Fatalf("GET %s with the header carries no %s", read.target, read.trees)
			}
			var answer map[string]json.RawMessage
			if err := json.Unmarshal(raw, &answer); err != nil {
				t.Fatalf("decode %s of GET %s: %v", read.trees, read.target, err)
			}
			got := make(map[string]json.RawMessage, len(answer))
			for path, tree := range answer {
				got[path] = sameShape(t, tree)
			}
			if !reflect.DeepEqual(got, read.want) {
				t.Errorf("GET %s %s =\n\t%s\nwant the tree of each string the card draws\n\t%s", read.target, read.trees, got, read.want)
			}
			// The map's keys are the body's own, so the document declares the one schema every
			// value has (additionalProperties), which any key reaches.
			requireTreeInAnswerSchema(t, document, read.pattern, read.trees+".summary")
		})
	}
}

// requireTreeInAnswerSchema fails unless the emitted document declares the display tree at
// treePath of the 200 answer the GET of pattern gives. Every path a reader walks here is one a
// live answer carries, so the two readings of a row hold the document to what the handler
// writes.
func requireTreeInAnswerSchema(t *testing.T, document map[string]any, pattern, treePath string) {
	t.Helper()
	schema := openAPIAnswerSchema(t, document, pattern)
	for _, step := range strings.Split(treePath, ".") {
		child := openAPISchemaChild(document, schema, step)
		if child == nil {
			t.Fatalf("the 200 schema of GET %s reaches no %q on the way to %s", pattern, step, treePath)
		}
		schema = child
	}
	want := displayTreeSchema(t)
	if !reflect.DeepEqual(schema, want) {
		t.Errorf("GET %s declares %s as %v, and the display tree is %v", pattern, treePath, schema, want)
	}
}

// openAPIAnswerSchema is the JSON body the document says the GET of pattern answers 200 with.
func openAPIAnswerSchema(t *testing.T, document map[string]any, pattern string) map[string]any {
	t.Helper()
	paths, _ := document["paths"].(map[string]any)
	item, _ := paths[pattern].(map[string]any)
	get, _ := item["get"].(map[string]any)
	responses, _ := get["responses"].(map[string]any)
	answer, _ := responses["200"].(map[string]any)
	content, _ := answer["content"].(map[string]any)
	body, _ := content["application/json"].(map[string]any)
	schema, declared := body["schema"].(map[string]any)
	if !declared {
		t.Fatalf("the document declares no JSON 200 answer for GET %s", pattern)
	}
	return schema
}

// openAPISchemaChild is the schema one step of an answer path stands at: a name is a property of
// an object, or a key of a map (its additionalProperties), a number an item of a list. A
// reference is followed to what it names, and a schema written as a choice of several - a
// nilable field is its own shape or null - is searched through, since the path stands on
// whichever arm declares it.
func openAPISchemaChild(document, schema map[string]any, step string) map[string]any {
	if reference, names := schema["$ref"].(string); names {
		components, _ := document["components"].(map[string]any)
		schemas, _ := components["schemas"].(map[string]any)
		declared, found := schemas[strings.TrimPrefix(reference, "#/components/schemas/")].(map[string]any)
		if !found {
			return nil
		}
		return openAPISchemaChild(document, declared, step)
	}
	if _, isIndex := strconv.Atoi(step); isIndex == nil {
		if items, holds := schema["items"].(map[string]any); holds {
			return items
		}
	} else if properties, holds := schema["properties"].(map[string]any); holds {
		if child, declared := properties[step].(map[string]any); declared {
			return child
		}
	} else if values, holds := schema["additionalProperties"].(map[string]any); holds {
		return values
	}
	for _, choice := range []string{"anyOf", "allOf", "oneOf"} {
		arms, _ := schema[choice].([]any)
		for _, arm := range arms {
			armSchema, isObject := arm.(map[string]any)
			if !isObject {
				continue
			}
			if child := openAPISchemaChild(document, armSchema, step); child != nil {
				return child
			}
		}
	}
	return nil
}

// displayTreeSchema is what displaymodel.DisplayTree tells the emitter its bytes are, which is the
// schema every tree field of the document carries.
func displayTreeSchema(t *testing.T) map[string]any {
	t.Helper()
	raw, err := displaymodel.DisplayTree{}.JSONSchemaBytes()
	if err != nil {
		t.Fatalf("the display tree's own schema: %v", err)
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("read the display tree's own schema: %v", err)
	}
	return schema
}

// displayTreeFields names every field of row, and of every row it holds, whose JSON name ends
// in `_tree`, each under the path it stands at. A type is walked once, which is enough to say
// whether any tree stands on it.
func displayTreeFields(row reflect.Type, path string, seen map[reflect.Type]bool) []string {
	for row.Kind() == reflect.Pointer || row.Kind() == reflect.Slice || row.Kind() == reflect.Array {
		row = row.Elem()
	}
	if row.Kind() != reflect.Struct || seen[row] {
		return nil
	}
	seen[row] = true
	var found []string
	for index := range row.NumField() {
		field := row.Field(index)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		switch name {
		case "-":
			continue
		case "":
			name = field.Name
		}
		at := name
		if path != "" {
			at = path + "." + name
		}
		if strings.HasSuffix(name, "_tree") {
			found = append(found, at)
		}
		found = append(found, displayTreeFields(field.Type, at, seen)...)
	}
	return found
}

// A display tree stands on the shape a read answers and never on the row the whole deployment
// shares, because an event payload carries that row (the spec's R6: the trees "are not part of
// the message-bus schemas"). A document's approval is the case that was got wrong: the
// `artifact.created` payload is the document row itself (docs.ArtifactCreatedEventPayload), so a
// `reason_tree` on model.ArtifactApproval would be a response field published on the bus. Here
// one document is reviewed, its read answers the tree of the reason, and the payload of its own
// creation - and of every other event of its issue - carries none.
func TestAnArtifactPayloadCarriesNoApprovalTreeThoughItsReadDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []any{
		model.Artifact{}, model.ArtifactApproval{},
		model.GraphNode{}, model.BlockPin{}, model.ArchitectureTreeComponent{},
	} {
		shared := reflect.TypeOf(row)
		if fields := displayTreeFields(shared, "", map[reflect.Type]bool{}); len(fields) > 0 {
			t.Errorf("model.%s carries the display tree %v; a read's own shape holds it (display_trees.go)",
				shared.Name(), fields)
		}
	}

	handler := newTestHandler(t)
	const reason = "The **rollback** step is missing."
	issue := createInteractionIssue(t, handler, "PAYL", "Payload trees", "# Spec\n\nThe plan.\n")
	document := uploadIssueDocument(t, handler, issue.Key, "Rollout plan.md", "# Rollout\n\nFirst.\n")
	review := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/reviews",
		map[string]any{"state": "changes_requested", "reason": reason}, "alice")
	if review.Code != http.StatusCreated && review.Code != http.StatusOK {
		t.Fatalf("request changes: status=%d body=%s", review.Code, review.Body.String())
	}

	requireDisplayTree(t, handler, "/api/v1/artifacts/"+document.ID,
		"approval.reason", "approval.reason_tree")

	target := "/api/v1/issues/" + issue.Key + "/events"
	var events []struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(treesRequest(t, handler, target, true).Body.Bytes(), &events); err != nil {
		t.Fatalf("decode the event log: %v", err)
	}
	carried := false
	for _, event := range events {
		payload := string(event.Payload)
		if event.Type == "artifact.created" && strings.Contains(payload, document.ID) {
			carried = true
		}
		if strings.Contains(payload, "_tree") {
			t.Errorf("the %s payload carries a display tree: %s", event.Type, payload)
		}
	}
	if !carried {
		t.Error("the issue's event log carried no artifact.created of the reviewed document, whose payload is its row")
	}
}

// Every answer says its body depends on the trees header and on the encoding the caller takes, so
// no cache between a browser and Dispatch hands a reader with trees an answer written for a reader
// without them, or a caller that takes no gzip one that was compressed.
func TestEveryAnswerVariesOnTheTreesHeaderAndTheEncoding(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "VARY", "Vary", "A spec")
	for _, target := range []string{"/api/v1/issues/" + issue.Key, "/api/v1/issues/" + issue.Key + "/comments", "/api/v1/projects"} {
		response := treesRequest(t, handler, target, false)
		got := slices.Sorted(slices.Values(response.Header().Values("Vary")))
		if !slices.Equal(got, []string{"Accept-Encoding", "Dispatch-Trees"}) {
			t.Errorf("GET %s: Vary = %v, want Dispatch-Trees and Accept-Encoding", target, got)
		}
	}
}

// A write's answer varies on what a read's does, and on Prefer where Prefer changes it: an array
// or bodiless answer, which Prefer turns into an object that names the write's recipients. The
// layers outside the write (compressAnswers, varyOnDisplayTrees) name Accept-Encoding and
// Dispatch-Trees on the client's header; the answer the write's attempt and its key hold names
// Prefer on a header of its own, which delivery adds to the client's (copyAnswerHeaders). The
// array is the sync of every architecture source, unkeyed, keyed and replayed under its key. The
// bodiless answer is a session's follow of an ask, unkeyed (/api/v1 keys no PUT), and its unfollow
// under /api/v2, keyed and replayed. Each is asked for in gzip, and each keyed answer names its key
// back, so the keyed layer judged it.
func TestEveryWriteAnswerVariesOnTheEncodingTheTreesHeaderAndPrefer(t *testing.T) {
	t.Parallel()
	handler, _ := newArchitectureSourceServer(t, twoSourceFake())
	createTestProject(t, handler, "CORE")
	putSource(t, handler, "CORE", "legion/arch", "main")
	putSource(t, handler, "CORE", "acme/infra", "main")
	issue := createInteractionIssue(t, handler, "VARY", "Vary", "A spec")
	askID := openAskAs(t, handler, issue.Key, "s1", "Ship it?")
	follow, unfollow := "/api/v1/asks/"+askID+"/followers/s3", "/api/v2/asks/"+askID+"/followers/s3"
	follower := func(session string) map[string]any {
		return map[string]any{"actor": map[string]any{"kind": "session", "id": session}}
	}
	every := "/api/v1/projects/CORE/architecture-sources/sync"
	for _, step := range []struct {
		name, method, target, key string
		body                      any
		status                    int
		replayed                  bool
	}{
		{"an unkeyed array", http.MethodPost, every, "", nil, http.StatusOK, false},
		{"a keyed array", http.MethodPost, every, "vary-array", nil, http.StatusOK, false},
		{"a keyed array replayed", http.MethodPost, every, "vary-array", nil, http.StatusOK, true},
		{"an unkeyed 204", http.MethodPut, follow, "", follower("s3"), http.StatusNoContent, false},
		{"a keyed 204", http.MethodDelete, unfollow, "vary-unfollow", follower("s3"), http.StatusNoContent, false},
		{"a keyed 204 replayed", http.MethodDelete, unfollow, "vary-unfollow", follower("s3"), http.StatusNoContent, true},
	} {
		t.Run(step.name, func(t *testing.T) {
			request := newDispatchRequest(t, step.method, step.target, step.body, "alice")
			if step.body != nil {
				// The follow and the unfollow are the session's own, under the agent credential.
				request.Header.Del("X-Dispatch-User")
				request.Header.Set("Authorization", "Bearer agent-token")
			}
			request.Header.Set("Accept-Encoding", "gzip")
			if step.key != "" {
				request.Header.Set(contracts.IdempotencyKeyHeader, step.key)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != step.status {
				t.Fatalf("%s %s: status=%d, want %d", step.method, step.target, response.Code, step.status)
			}
			if named := response.Header().Get(contracts.IdempotencyKeyHeader); named != step.key {
				t.Fatalf("%s %s: the answer names the key %q, want %q; headers %v", step.method, step.target, named, step.key, response.Header())
			}
			if replayed := response.Header().Get(contracts.IdempotencyReplayedHeader) == "?1"; replayed != step.replayed {
				t.Fatalf("%s %s: replayed=%v, want %v; headers %v", step.method, step.target, replayed, step.replayed, response.Header())
			}
			got := response.Header().Values("Vary")
			var lost []string
			for _, value := range []string{"Accept-Encoding", displayTreesHeader, "Prefer"} {
				if !slices.Contains(got, value) {
					lost = append(lost, value)
				}
			}
			if len(lost) > 0 || len(got) != 3 {
				t.Errorf("%s %s: Vary = %q, which lost %q: want Accept-Encoding, Dispatch-Trees and Prefer, each once", step.method, step.target, got, lost)
			}
		})
	}
}

// A search hit's snippet carries the tree of the headline itself, balanced as the cut left it and
// with the match marked, and carries it only under the header.
func TestASearchHitCarriesTheTreeOfItsSnippet(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createInteractionIssue(t, handler, "SNIP", "Astrolabe", "The **astrolabe** measures altitude.")
	const target = "/api/v1/search?q=astrolabe"

	var bare displaymodel.SearchResponse
	if err := json.Unmarshal(treesRequest(t, handler, target, false).Body.Bytes(), &bare); err != nil {
		t.Fatalf("decode the search answer: %v", err)
	}
	if len(bare.Results) == 0 {
		t.Fatalf("the search found nothing: %s", treesRequest(t, handler, target, false).Body.String())
	}
	for _, result := range bare.Results {
		if result.SnippetTree != nil {
			t.Errorf("a hit carries snippet_tree without the header: %s", result.SnippetTree)
		}
	}

	var marked displaymodel.SearchResponse
	if err := json.Unmarshal(treesRequest(t, handler, target, true).Body.Bytes(), &marked); err != nil {
		t.Fatalf("decode the search answer: %v", err)
	}
	for _, result := range marked.Results {
		if result.SnippetTree == nil {
			t.Fatalf("hit %s carries no snippet_tree", result.ID)
		}
		highlighted := strings.Join(highlightedText(t, json.RawMessage(result.SnippetTree)), " ")
		if !strings.Contains(strings.ToLower(highlighted), "astrolabe") {
			t.Errorf("hit %s highlights %q, want the matched word", result.ID, highlighted)
		}
		if strings.Contains(treeText(t, json.RawMessage(result.SnippetTree)), markStart) {
			t.Errorf("hit %s keeps a sentinel in its tree: %s", result.ID, result.SnippetTree)
		}
	}
}

// snippetNode is a display tree as a test reads it: enough of a ProseMirror node to walk its text,
// and the attrs an HTML node keeps its markup in.
type snippetNode struct {
	Type    string         `json:"type"`
	Text    string         `json:"text"`
	Attrs   map[string]any `json:"attrs"`
	Marks   []snippetMark  `json:"marks"`
	Content []snippetNode  `json:"content"`
}

type snippetMark struct {
	Type string `json:"type"`
}

// treeText is every character of text the tree holds, in document order.
func treeText(t *testing.T, tree json.RawMessage) string {
	t.Helper()
	var root snippetNode
	if err := json.Unmarshal(tree, &root); err != nil {
		t.Fatalf("decode the snippet tree %s: %v", tree, err)
	}
	var out strings.Builder
	var walk func(snippetNode)
	walk = func(node snippetNode) {
		out.WriteString(node.Text)
		for _, child := range node.Content {
			walk(child)
		}
	}
	walk(root)
	return out.String()
}

// highlightedText is the text of every node the snippet tree marks as what the query matched.
func highlightedText(t *testing.T, tree json.RawMessage) []string {
	t.Helper()
	var root snippetNode
	if err := json.Unmarshal(tree, &root); err != nil {
		t.Fatalf("decode the snippet tree %s: %v", tree, err)
	}
	var found []string
	var walk func(snippetNode)
	walk = func(node snippetNode) {
		for _, mark := range node.Marks {
			if mark.Type == pmdoc.DisplayHighlightMark {
				found = append(found, node.Text)
				break
			}
		}
		for _, child := range node.Content {
			walk(child)
		}
	}
	walk(root)
	return found
}

// What the trees cost a reader, measured as a proxy sees it: one issue's comment list gzipped
// with and without the header. The numbers are logged rather than bounded - a tree's size is the
// text's - and the check is only that the trees are what grew the answer.
func TestTheTreesCostOfACommentList(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "SIZE", "Comment list size", "A spec")
	for index := range 20 {
		body := "Comment " + strconv.Itoa(index) + ": the **deploy** is `green`, see [the run](https://example.com/run) " +
			"and the *staging* check.\n\n- one item\n- another item\n"
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": body}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create comment %d: status=%d body=%s", index, response.Code, response.Body.String())
		}
	}
	target := "/api/v1/issues/" + issue.Key + "/comments"
	gzipped := func(trees bool) int {
		body := treesRequest(t, handler, target, trees).Body.Bytes()
		var squeezed bytes.Buffer
		writer := gzip.NewWriter(&squeezed)
		if _, err := writer.Write(body); err != nil {
			t.Fatalf("gzip the answer: %v", err)
		}
		if err := writer.Close(); err != nil {
			t.Fatalf("close the gzip writer: %v", err)
		}
		t.Logf("%s trees=%v: %d bytes, %d gzipped", target, trees, len(body), squeezed.Len())
		return squeezed.Len()
	}
	without, with := gzipped(false), gzipped(true)
	if with <= without {
		t.Errorf("the answer with trees gzips to %d bytes, not over the %d without them", with, without)
	}
}

// commentsToFill is a list long enough that buildDisplayTrees reads it on every processor, each
// body its own text so every tree is a build of its own.
func commentsToFill() []model.Comment {
	comments := make([]model.Comment, 64)
	for index := range comments {
		number := strconv.Itoa(index)
		comments[index] = model.Comment{
			ID:   "comment-" + number,
			Body: "Comment **" + number + "** of the list.\n\n- an item\n\n> a quoted line\n",
		}
	}
	return comments
}

// builtShapedComments is a comment list shaped over a reader that reads every text where it
// stands, which is the list route's shaping with no table behind it.
func builtShapedComments(comments []model.Comment, trees bool) []shapedComment {
	reader := builtDisplayTrees(trees)
	reads := shapedComments(comments, reader)
	reader.resolve()
	return reads
}

// The parallel reading answers exactly what reading each text where it stands answered: the same
// trees, each against its own row, in the order the rows came in (buildDisplayTrees).
func TestTheParallelFillAnswersTheTreeOfEveryRowInOrder(t *testing.T) {
	t.Parallel()
	comments := commentsToFill()
	reads := builtShapedComments(comments, true)
	if len(reads) != len(comments) {
		t.Fatalf("the read list holds %d rows, want %d", len(reads), len(comments))
	}
	for index, read := range reads {
		if read.ID != comments[index].ID {
			t.Fatalf("row %d is %s, want %s", index, read.ID, comments[index].ID)
		}
		want := pmdoc.DisplayJSON(comments[index].Body, pmdoc.DisplayLatest)
		if !bytes.Equal(read.BodyTree, want) {
			t.Errorf("row %d reads %s, want %s", index, read.BodyTree, want)
		}
	}
}

// A list with no trees asked for has no reader at all and carries none.
func TestAListWithoutTheHeaderCarriesNoTree(t *testing.T) {
	t.Parallel()
	for index, read := range builtShapedComments(commentsToFill(), false) {
		if read.BodyTree != nil {
			t.Fatalf("row %d carries a tree without the header: %s", index, read.BodyTree)
		}
	}
}

// Several readers of one list at once are answered the same trees: each reader's goroutines
// write only their own text's slot, and one text is built once however many readers want it
// (displayTreeBuilds). Run under -race, this is the check that the reading is safe.
func TestReadersOfOneListAtOnceAreAnsweredTheSameTrees(t *testing.T) {
	t.Parallel()
	comments := commentsToFill()
	want := builtShapedComments(comments, true)
	answers := make([][]shapedComment, 8)
	var readers sync.WaitGroup
	for reader := range answers {
		readers.Add(1)
		go func() {
			defer readers.Done()
			answers[reader] = builtShapedComments(comments, true)
		}()
	}
	readers.Wait()
	for reader, answer := range answers {
		for index, read := range answer {
			if !bytes.Equal(read.BodyTree, want[index].BodyTree) {
				t.Fatalf("reader %d reads row %d as %s, want %s", reader, index, read.BodyTree, want[index].BodyTree)
			}
		}
	}
}

// The read shapes that declare a row's members themselves, rather than embed the row, hold every
// member of it in its order, each tree beside its text: a member the row gains that a shape does
// not would vanish from every answer the shape writes, with or without the header.
func TestTheReadShapesThatCopyARowHoldEveryMemberOfIt(t *testing.T) {
	t.Parallel()
	// withTrees is the members of row with each tree named in after inserted after its text.
	withTrees := func(row reflect.Type, after map[string]string) []string {
		var members []string
		for _, member := range jsonFieldNames(row) {
			members = append(members, member)
			if tree, beside := after[member]; beside {
				members = append(members, tree)
			}
		}
		return members
	}
	for _, mirror := range []struct {
		shape, row any
		trees      map[string]string
	}{
		{artifactReferencesRead{}, model.ArtifactReferences{}, nil},
		{displaymodel.SessionAnswerWithTrees{}, model.SessionAnswer{}, map[string]string{"text": "text_tree", "selected": "selected_trees"}},
		{askRewriteRead{}, model.TextRewrite{}, nil},
		{rewriteWordingRead{}, model.TextWording{}, map[string]string{"body": "body_tree"}},
	} {
		shape, row := reflect.TypeOf(mirror.shape), reflect.TypeOf(mirror.row)
		if got, want := jsonFieldNames(shape), withTrees(row, mirror.trees); !slices.Equal(got, want) {
			t.Errorf("%s declares %q, want %s's members in its order with their trees, %q", shape, got, row, want)
		}
	}
}
