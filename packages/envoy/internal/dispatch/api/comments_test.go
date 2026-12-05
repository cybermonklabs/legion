package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func createThreadComment(t testing.TB, handler http.Handler, issueKey string, input map[string]any, login string) model.Comment {
	t.Helper()
	var response *httptest.ResponseRecorder
	if login == "" {
		response = sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", input)
	} else {
		response = dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", input, login)
	}
	if response.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[model.Comment](t, response)
}
func TestMentionedCommentDeliversAndProjectsResolvedMention(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	sent := []map[string]any{}
	const planner = `"session_id":"s1","title":"planner","capabilities":["aside","btw","steer"]`
	const sessions = `[{` + planner + `}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			// last_seen is read on the server's clock, which is held, where writeSessionRecord's
			// default reads the wall clock; the two agree until the test moves that clock.
			writeSessionRecord(t, w, fmt.Sprintf(`[{%s,"last_seen":%d}]`, planner, clock.Now().UnixMilli()), "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var input map[string]any
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Errorf("decode listener delivery: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sent = append(sent, input)
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database := newTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := createInteractionIssue(t, handler, "TEST", "Comment mentions", "before")

	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Please inspect this.", "mentions": []map[string]any{{"target": "session:s1"}},
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create mentioned comment: status=%d body=%s", response.Code, response.Body.String())
	}
	var created struct {
		ID       string `json:"id"`
		Mentions []struct {
			Target    string  `json:"target"`
			Delivery  string  `json:"delivery"`
			SessionID *string `json:"session_id"`
		} `json:"mentions"`
		Deliveries []struct {
			Target string `json:"target"`
			State  string `json:"state"`
		} `json:"deliveries"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created comment: %v", err)
	}
	if len(created.Mentions) != 1 || created.Mentions[0].Target != "session:s1" ||
		created.Mentions[0].Delivery != "steer" || created.Mentions[0].SessionID == nil ||
		*created.Mentions[0].SessionID != "s1" {
		t.Fatalf("created mentions = %#v, want the resolved default-steer session mention", created.Mentions)
	}
	if len(created.Deliveries) != 1 || created.Deliveries[0].Target != "session:s1" ||
		created.Deliveries[0].State != "pending" {
		t.Fatalf("created deliveries = %#v, want one pending session:s1 attempt", created.Deliveries)
	}
	if settled := settledCommentDeliveries(t, database, created.ID); len(settled) != 1 ||
		settled[0].Target != "session:s1" || settled[0].State != "sent" {
		t.Fatalf("settled deliveries = %#v, want one sent session:s1 attempt", settled)
	}
	if len(sent) != 1 {
		t.Fatalf("listener sends = %#v, want exactly one mention delivery", sent)
	}
	frame, ok := sent[0]["payload"].(string)
	if !ok {
		t.Fatalf("listener payload = %#v, want JSON frame", sent[0])
	}
	var delivered struct {
		Event struct {
			Type    string `json:"type"`
			Payload struct {
				ID       string `json:"id"`
				Mentions []struct {
					Target    string  `json:"target"`
					Delivery  string  `json:"delivery"`
					SessionID *string `json:"session_id"`
				} `json:"mentions"`
			} `json:"payload"`
		} `json:"event"`
		Delivery struct {
			Attempt int    `json:"attempt"`
			Mode    string `json:"mode"`
			Comment string `json:"comment_id"`
			Target  string `json:"target"`
		} `json:"delivery"`
	}
	if err := json.Unmarshal([]byte(frame), &delivered); err != nil {
		t.Fatalf("decode mention delivery frame: %v", err)
	}
	if delivered.Event.Type != "comment.created" || delivered.Event.Payload.ID != created.ID ||
		len(delivered.Event.Payload.Mentions) != 1 || delivered.Event.Payload.Mentions[0].SessionID == nil ||
		*delivered.Event.Payload.Mentions[0].SessionID != "s1" || delivered.Delivery.Attempt != 1 ||
		delivered.Delivery.Mode != "steer" || delivered.Delivery.Comment != created.ID ||
		delivered.Delivery.Target != "session:s1" {
		t.Fatalf("mention delivery frame = %#v", delivered)
	}

	reloaded := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/comments", nil, "alice")
	if reloaded.Code != http.StatusOK {
		t.Fatalf("reload comments: status=%d body=%s", reloaded.Code, reloaded.Body.String())
	}
	var comments []struct {
		ID       string `json:"id"`
		Mentions []struct {
			Target string `json:"target"`
		} `json:"mentions"`
		Deliveries []struct {
			State string `json:"state"`
		} `json:"deliveries"`
	}
	if err := json.Unmarshal(reloaded.Body.Bytes(), &comments); err != nil {
		t.Fatalf("decode reloaded comments: %v", err)
	}
	if len(comments) != 1 || comments[0].ID != created.ID || len(comments[0].Mentions) != 1 ||
		comments[0].Mentions[0].Target != "session:s1" || len(comments[0].Deliveries) != 1 ||
		comments[0].Deliveries[0].State != "sent" {
		t.Fatalf("reloaded comments = %#v, want projected mention and sent delivery", comments)
	}
	events := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK || !strings.Contains(events.Body.String(), `"type":"comment.delivery"`) {
		t.Fatalf("mention delivery event: status=%d body=%s", events.Code, events.Body.String())
	}
}

func readThreadComment(t *testing.T, handler http.Handler, id string) model.Comment {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+id, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read comment: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[struct {
		Comment model.Comment `json:"comment"`
	}](t, response).Comment
}

func commentEventTypes(t *testing.T, handler http.Handler, issueKey string) []string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/events", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list events: status=%d body=%s", response.Code, response.Body.String())
	}
	var events []struct {
		Type string `json:"type"`
	}
	if err := json.NewDecoder(response.Body).Decode(&events); err != nil {
		t.Fatalf("decode events: %v", err)
	}
	types := make([]string, 0, len(events))
	for _, event := range events {
		types = append(types, event.Type)
	}
	return types
}

func countCommentRows(t *testing.T, handler http.Handler, issueKey string) int {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/comments", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list comments: status=%d body=%s", response.Code, response.Body.String())
	}
	var comments []model.Comment
	if err := json.NewDecoder(response.Body).Decode(&comments); err != nil {
		t.Fatalf("decode comments: %v", err)
	}
	return len(comments)
}

func TestReopenCommentClearsResolutionAndReprojects(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Reopen comment", "before")
	root := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "resolve this", "anchor": map[string]any{"artifact": "spec", "quote": "before"}, "actor": sessionActor(),
	}, "")

	resolved := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+root.ID+"/resolve", nil, "alice")
	if resolved.Code != http.StatusOK {
		t.Fatalf("resolve comment: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	if projection := loadMarkProjection(t, database, issue.PrimaryArtifactID, root.ID); projection["resolved"] != true {
		t.Fatalf("resolved mark projection = %#v, want resolved", projection)
	}

	forbidden := sessionRequest(t, handler, http.MethodPost, "/api/v1/comments/"+root.ID+"/reopen", map[string]any{"actor": sessionActor()})
	if forbidden.Code != http.StatusForbidden || !strings.Contains(forbidden.Body.String(), `"code":"`+apicode.OAuthScopeRequired.V1Name()+`"`) {
		t.Fatalf("the shared token's reopen: status=%d body=%s, want 403 %s", forbidden.Code, forbidden.Body.String(), apicode.OAuthScopeRequired.V1Name())
	}
	reopened := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+root.ID+"/reopen", nil, "bob")
	if reopened.Code != http.StatusOK {
		t.Fatalf("reopen comment: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	stored := readThreadComment(t, handler, root.ID)
	if stored.Resolved || stored.ResolvedBy != nil || stored.ResolvedAt != nil {
		t.Fatalf("reopened comment = %#v, want unresolved without resolution metadata", stored)
	}
	if projection := loadMarkProjection(t, database, issue.PrimaryArtifactID, root.ID); projection["resolved"] != false {
		t.Fatalf("reopened mark projection = %#v, want unresolved", projection)
	}
	if !strings.Contains(strings.Join(commentEventTypes(t, handler, issue.Key), ","), "comment.reopened") {
		t.Fatalf("event log is missing comment.reopened")
	}

	reply := createThreadComment(t, handler, issue.Key, map[string]any{"body": "reply", "reply_to": root.ID}, "alice")
	invalid := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+reply.ID+"/reopen", nil, "bob")
	if invalid.Code != http.StatusBadRequest || !strings.Contains(invalid.Body.String(), `"code":"INVALID_COMMENT"`) || !strings.Contains(invalid.Body.String(), "reopen the thread root") {
		t.Fatalf("reopen reply: status=%d body=%s", invalid.Code, invalid.Body.String())
	}
}

func TestReplyToResolvedRootReopensIt(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Reply reopens root", "before")
	root := createThreadComment(t, handler, issue.Key, map[string]any{"body": "root"}, "alice")
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+root.ID+"/resolve", nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("resolve root: status=%d body=%s", response.Code, response.Body.String())
	}

	reply := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "new reply", "reply_to": root.ID,
	}, "bob")
	if reply.Code != http.StatusCreated {
		t.Fatalf("reply to resolved root: status=%d body=%s", reply.Code, reply.Body.String())
	}
	stored := readThreadComment(t, handler, root.ID)
	if stored.Resolved || stored.ResolvedBy != nil || stored.ResolvedAt != nil {
		t.Fatalf("root after reply = %#v, want unresolved without resolution metadata", stored)
	}
	types := strings.Join(commentEventTypes(t, handler, issue.Key), ",")
	if !strings.Contains(types, "comment.created") || !strings.Contains(types, "comment.reopened") {
		t.Fatalf("reply event log = %s, want comment.created and comment.reopened", types)
	}
}

// Accepting or rejecting a suggestion takes its mark out of the document. A reply still joins
// that thread, and it leaves the decision as it was: who decided it and when, with no reopen.
func TestReplyToADecidedSuggestionLandsAndKeepsTheDecision(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"accept", "reject"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			handler := newTestHandler(t)
			issue := createInteractionIssue(t, handler, "TEST", "Reply after "+action, "The quick brown fox")
			root := createThreadComment(t, handler, issue.Key, map[string]any{
				"body": "Use red.", "anchor": map[string]any{"artifact": "spec", "quote": "brown"},
				"suggestion": map[string]string{"replace_with": "red"}, "actor": sessionActor(),
			}, "")
			decided := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+root.ID+"/"+action, map[string]any{}, "alice")
			if decided.Code != http.StatusOK {
				t.Fatalf("%s suggestion: status=%d body=%s", action, decided.Code, decided.Body.String())
			}

			reply := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "After the decision", "reply_to": root.ID,
			}, "bob")
			if reply.Code != http.StatusCreated {
				t.Fatalf("reply after %s: status=%d body=%s", action, reply.Code, reply.Body.String())
			}
			stored := readThreadComment(t, handler, root.ID)
			if !stored.Resolved || stored.ResolvedBy == nil || stored.ResolvedBy.ID != "alice" || stored.ResolvedAt == nil {
				t.Fatalf("root after the reply = %#v, want still resolved by alice", stored)
			}
			if stored.Suggestion == nil || stored.Suggestion.Accepted == nil || *stored.Suggestion.Accepted != (action == "accept") {
				t.Fatalf("root's suggestion after the reply = %#v, want the %s kept", stored.Suggestion, action)
			}
			if types := strings.Join(commentEventTypes(t, handler, issue.Key), ","); strings.Contains(types, "comment.reopened") {
				t.Fatalf("event log after the reply = %s, want no comment.reopened", types)
			}
		})
	}
}

func TestReplyToNestedCommentUsesThreadRoot(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Thread root replies", "before")
	root := createThreadComment(t, handler, issue.Key, map[string]any{"body": "root"}, "alice")
	reply := createThreadComment(t, handler, issue.Key, map[string]any{"body": "first reply", "reply_to": root.ID}, "bob")

	nested := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "nested reply", "reply_to": reply.ID,
	}, "alice")
	if nested.Code != http.StatusCreated {
		t.Fatalf("reply to nested comment: status=%d body=%s", nested.Code, nested.Body.String())
	}
	created := decodeBody[model.Comment](t, nested)
	if created.ReplyTo == nil || *created.ReplyTo != root.ID {
		t.Fatalf("nested reply reply_to = %#v, want root %q", created.ReplyTo, root.ID)
	}
	if created.AskID != nil {
		t.Fatalf("nested reply ask_id = %#v, want nil", created.AskID)
	}
	if rows := countCommentRows(t, handler, issue.Key); rows != 3 {
		t.Fatalf("comments after nested reply = %d, want 3", rows)
	}
}

func TestReplyToAskClarificationContinuesAskThread(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Ask clarification", "before")
	askResponse := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which approach?", "actor": sessionActor(),
	})
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	ask := decodeBody[model.Ask](t, askResponse)
	clarification := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "What does that change?", "ask_id": ask.ID,
	}, "alice")

	reply := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "It changes the delivery contract.", "reply_to": clarification.ID, "actor": sessionActor(),
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("reply to clarification: status=%d body=%s", reply.Code, reply.Body.String())
	}
	created := decodeBody[model.Comment](t, reply)
	if created.AskID == nil || *created.AskID != ask.ID {
		t.Fatalf("clarification reply ask_id = %#v, want %q", created.AskID, ask.ID)
	}
	if created.ReplyTo != nil {
		t.Fatalf("clarification reply reply_to = %#v, want nil", created.ReplyTo)
	}

	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+ask.ID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read ask thread: status=%d body=%s", read.Code, read.Body.String())
	}
	thread := decodeBody[struct {
		Replies []model.Comment `json:"replies"`
	}](t, read)
	if len(thread.Replies) != 2 || thread.Replies[0].ID != clarification.ID || thread.Replies[1].ID != created.ID {
		t.Fatalf("ask replies = %#v, want clarification then reply", thread.Replies)
	}
}

// resolveAskAs closes an open ask through the resolve route as an agent does, with the kind given.
func resolveAskAs(kind string) func(t *testing.T, handler http.Handler, issueKey, askID string) {
	return func(t *testing.T, handler http.Handler, _, askID string) {
		t.Helper()
		if response := sessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/resolve", map[string]any{
			"kind": kind, "reason": "Settled elsewhere.", "actor": sessionActor(),
		}); response.Code != http.StatusOK {
			t.Fatalf("resolve the ask as %s: status=%d body=%s", kind, response.Code, response.Body.String())
		}
	}
}

// The conversation under a question goes on however the question closed: answered, resolved,
// retracted, declined by a person, or withdrawn by its issue's close. A reply naming the ask joins
// its thread, a person's and an agent's alike, and records no turn even when the request asks for
// one, since only an open ask has a turn to hand over (commentThreadTarget.replyTurn): the reply
// carries none, its comment.created names the ask's state and no ask_waiting_on, and the ask's
// WaitingOn stays empty. The ask stays closed as it was.
func TestAReplyUnderAClosedAskJoinsItsThreadAndRecordsNoTurn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// close takes the open ask askID on issueKey to the state and resolution kind below.
		close func(t *testing.T, handler http.Handler, issueKey, askID string)
		state string
		// kind is the resolution's kind, "" for an ask that closed with no resolution.
		kind string
	}{
		{
			name: "answered",
			close: func(t *testing.T, handler http.Handler, _, askID string) {
				t.Helper()
				if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
					"text": "Yes.",
				}, "alice"); response.Code != http.StatusOK {
					t.Fatalf("answer the ask: status=%d body=%s", response.Code, response.Body.String())
				}
			},
			state: "answered",
		},
		{name: "resolved", close: resolveAskAs("resolved"), state: "resolved", kind: "resolved"},
		{name: "retracted", close: resolveAskAs("retracted"), state: "resolved", kind: "retracted"},
		{
			name: "declined",
			close: func(t *testing.T, handler http.Handler, _, askID string) {
				t.Helper()
				if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/decline", map[string]any{
					"note": "Not mine to say.",
				}, "alice"); response.Code != http.StatusOK {
					t.Fatalf("decline the ask: status=%d body=%s", response.Code, response.Body.String())
				}
			},
			state: "resolved",
			kind:  "declined",
		},
		{
			name: "withdrawn by the issue's close",
			close: func(t *testing.T, handler http.Handler, issueKey, _ string) {
				t.Helper()
				closeIssue(t, handler, issueKey)
			},
			state: "resolved",
			kind:  "withdrawn",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler := newTestHandler(t)
			issue := createInteractionIssue(t, handler, "TEST", "Closed asks", "before")
			askID := openTurnAsk(t, handler, issue.Key, "Which transport?")
			row.close(t, handler, issue.Key, askID)

			comments := "/api/v1/issues/" + issue.Key + "/comments"
			replies := []struct {
				who  string
				send func() *httptest.ResponseRecorder
			}{
				{"a person's", func() *httptest.ResponseRecorder {
					return dispatchRequest(t, handler, http.MethodPost, comments, map[string]any{
						"body": "One more thing.", "ask_id": askID, "turn": "agent",
					}, "alice")
				}},
				{"an agent's", func() *httptest.ResponseRecorder {
					return sessionRequest(t, handler, http.MethodPost, comments, map[string]any{
						"body": "Noted, and the transport stays.", "ask_id": askID, "turn": "agent", "actor": sessionActor(),
					})
				}},
			}
			var replyIDs []string
			for _, reply := range replies {
				response := reply.send()
				if response.Code != http.StatusCreated {
					t.Fatalf("%s reply: status=%d body=%s", reply.who, response.Code, response.Body.String())
				}
				created := decodeBody[model.Comment](t, response)
				if created.AskID == nil || *created.AskID != askID {
					t.Fatalf("%s reply ask_id = %#v, want %q", reply.who, created.AskID, askID)
				}
				if created.Turn != nil {
					t.Fatalf("%s reply turn = %q, want none under a closed ask", reply.who, *created.Turn)
				}
				payload := latestCommentCreatedPayload(t, handler, issue.Key)
				if _, present := payload["ask_waiting_on"]; present || payload["ask_state"] != row.state || payload["turn"] != nil {
					t.Fatalf("%s reply's comment.created = %#v, want ask_state %s with no turn and no ask_waiting_on",
						reply.who, payload, row.state)
				}
				replyIDs = append(replyIDs, created.ID)
			}

			read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, "alice")
			if read.Code != http.StatusOK {
				t.Fatalf("read the ask: status=%d body=%s", read.Code, read.Body.String())
			}
			thread := decodeBody[struct {
				Ask     model.Ask       `json:"ask"`
				Replies []model.Comment `json:"replies"`
			}](t, read)
			kind := ""
			if thread.Ask.Resolution != nil {
				kind = thread.Ask.Resolution.Kind
			}
			if thread.Ask.State != row.state || kind != row.kind || thread.Ask.WaitingOn != "" {
				t.Fatalf("the ask after its replies = state %q resolution kind %q waiting_on %q, want state %q kind %q waiting_on empty",
					thread.Ask.State, kind, thread.Ask.WaitingOn, row.state, row.kind)
			}
			if len(thread.Replies) != len(replyIDs) {
				t.Fatalf("the ask's replies = %#v, want %v", thread.Replies, replyIDs)
			}
			for index, stored := range thread.Replies {
				if stored.ID != replyIDs[index] || stored.AskID == nil || *stored.AskID != askID || stored.Turn != nil {
					t.Fatalf("the ask's reply %d = %#v, want %s under ask %s with no turn", index, stored, replyIDs[index], askID)
				}
			}
		})
	}
}

func TestCreateCommentSeparatesMalformedAndWrongOwnerThreadIDs(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Thread IDs", "before")
	otherResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Other owner", "spec": "before",
	}, "alice")
	if otherResponse.Code != http.StatusCreated {
		t.Fatalf("create other issue: status=%d body=%s", otherResponse.Code, otherResponse.Body.String())
	}
	other := decodeBody[struct {
		Key string `json:"key"`
	}](t, otherResponse)
	foreignComment := createThreadComment(t, handler, other.Key, map[string]any{"body": "other"}, "alice")
	foreignAskResponse := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+other.Key+"/asks", map[string]any{
		"question": "Other ask?", "actor": sessionActor(),
	})
	if foreignAskResponse.Code != http.StatusCreated {
		t.Fatalf("create foreign ask: status=%d body=%s", foreignAskResponse.Code, foreignAskResponse.Body.String())
	}
	foreignAsk := decodeBody[model.Ask](t, foreignAskResponse)

	cases := []struct {
		name    string
		input   map[string]any
		code    string
		message string
	}{
		{
			name:    "short reply_to",
			input:   map[string]any{"body": "reply", "reply_to": "aabbccdd"},
			code:    "INVALID_COMMENT",
			message: "reply_to must be a full comment id",
		},
		{
			name:    "wrong-owner reply_to",
			input:   map[string]any{"body": "reply", "reply_to": foreignComment.ID},
			code:    "INVALID_COMMENT",
			message: "reply_to must identify a comment on this owner",
		},
		{
			name:    "short ask_id",
			input:   map[string]any{"body": "reply", "ask_id": "aabbccdd"},
			code:    "ASK_ID_INPUT",
			message: "ask IDs are UUIDs; use the full ask ID; this issue's open asks: none",
		},
		{
			name:    "wrong-owner ask_id",
			input:   map[string]any{"body": "reply", "ask_id": foreignAsk.ID},
			code:    "INVALID_COMMENT",
			message: "ask_id must identify an ask on this owner",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", testCase.input, "alice")
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+testCase.code+`"`) || !strings.Contains(response.Body.String(), testCase.message) {
				t.Fatalf("invalid thread id: status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}
	if rows := countCommentRows(t, handler, issue.Key); rows != 0 {
		t.Fatalf("comments after rejected thread ids = %d, want 0", rows)
	}
}

func TestCommentReplyToNumberedAskListsOpenAsks(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Reply target", "A spec")
	first := createEditableAsk(t, handler, issue.Key)
	second := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which rollout?", "actor": sessionActor(),
	})
	if second.Code != http.StatusCreated {
		t.Fatalf("create second ask: status=%d body=%s", second.Code, second.Body.String())
	}
	secondAsk := decodeBody[model.Ask](t, second)

	response := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "I recommend the first option.", "ask_id": "12", "actor": sessionActor(),
	})
	want := "ask IDs are UUIDs; use the full ask ID; this issue's open asks: " + first.ID[:8] + "… Which implementation?, " + secondAsk.ID[:8] + "… Which rollout?"
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"ASK_ID_INPUT"`) || !strings.Contains(response.Body.String(), want) {
		t.Fatalf("reply to numbered ask: status=%d body=%s, want 400 ASK_ID_INPUT %q", response.Code, response.Body.String(), want)
	}
}

func TestCreateCommentRejectsReplySuggestions(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Reply suggestions", "before")
	root := createThreadComment(t, handler, issue.Key, map[string]any{"body": "root"}, "alice")
	askResponse := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which approach?", "actor": sessionActor(),
	})
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	ask := decodeBody[model.Ask](t, askResponse)

	for _, testCase := range []struct {
		name  string
		input map[string]any
	}{
		{
			name: "comment reply",
			input: map[string]any{
				"body": "suggestion", "reply_to": root.ID, "suggestion": map[string]any{"replace_with": "replacement"},
			},
		},
		{
			name: "ask reply",
			input: map[string]any{
				"body": "suggestion", "ask_id": ask.ID, "suggestion": map[string]any{"replace_with": "replacement"},
			},
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", testCase.input, "alice")
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_COMMENT"`) || !strings.Contains(response.Body.String(), "replies cannot carry suggestions") {
				t.Fatalf("reply suggestion: status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}
}

func TestEditCommentIsAuthorOnly(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Edit comment", "before")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "before edit", "anchor": map[string]any{"artifact": "spec", "quote": "before"},
	}, "alice")

	edited := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+comment.ID, map[string]string{"body": "after edit"}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("edit comment: status=%d body=%s", edited.Code, edited.Body.String())
	}
	updated := decodeBody[model.Comment](t, edited)
	if updated.Body != "after edit" || updated.EditedAt == nil {
		t.Fatalf("edited comment = %#v, want updated body and edited_at", updated)
	}
	if projection := loadMarkProjection(t, database, issue.PrimaryArtifactID, comment.ID); projection["text"] != "after edit" {
		t.Fatalf("edited mark projection = %#v, want updated text", projection)
	}
	if !strings.Contains(strings.Join(commentEventTypes(t, handler, issue.Key), ","), "comment.edited") {
		t.Fatalf("event log is missing comment.edited")
	}

	other := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+comment.ID, map[string]string{"body": "bob edit"}, "bob")
	if other.Code != http.StatusForbidden || !strings.Contains(other.Body.String(), `"code":"NOT_AUTHOR"`) {
		t.Fatalf("edit by another user: status=%d body=%s", other.Code, other.Body.String())
	}
	// The route names no person scope since INFRA-1523, so a session reaches it: one that is
	// not the author is refused for that, and not for what its credential is.
	bearer := sessionRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+comment.ID, map[string]any{
		"body": "agent edit", "actor": sessionActor(),
	})
	if bearer.Code != http.StatusForbidden || !strings.Contains(bearer.Body.String(), `"code":"`+apicode.NotAuthor.V1Name()+`"`) {
		t.Fatalf("a session edits a person's comment: status=%d body=%s, want 403 %s", bearer.Code, bearer.Body.String(), apicode.NotAuthor.V1Name())
	}
	stored := readThreadComment(t, handler, comment.ID)
	if stored.Body != "after edit" {
		t.Fatalf("comment after rejected edits = %q, want %q", stored.Body, "after edit")
	}

	// The session arms: the authoring session edits its own comment, and a second session of
	// the one shared credential is refused it.
	agents := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "the session's first body", "actor": sessionActor(),
	}, "")
	author := sessionRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+agents.ID, map[string]any{
		"body": "the session's second body", "actor": sessionActor(),
	})
	if author.Code != http.StatusOK {
		t.Fatalf("the authoring session edits its own comment: status=%d body=%s", author.Code, author.Body.String())
	}
	if own := decodeBody[model.Comment](t, author); own.Body != "the session's second body" || own.EditedAt == nil {
		t.Fatalf("the session's edit = %#v, want the new body and edited_at", own)
	}
	second := sessionRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+agents.ID, map[string]any{
		"body": "another session's edit", "actor": map[string]any{"kind": "session", "id": "session-fedcba9876543210"},
	})
	if second.Code != http.StatusForbidden || !strings.Contains(second.Body.String(), `"code":"NOT_AUTHOR"`) {
		t.Fatalf("a second session edits it: status=%d body=%s, want 403 NOT_AUTHOR", second.Code, second.Body.String())
	}
	if held := readThreadComment(t, handler, agents.ID); held.Body != "the session's second body" {
		t.Fatalf("the session's comment after the refused edit = %q, want its own second body", held.Body)
	}
}

// commentEditRoutes are the two routes of a comment's edit, PATCH /api/v1/comments/{id} and its
// /api/v2 successor, each with the name it gives a refusal's code.
var commentEditRoutes = []struct {
	path string
	name func(apicode.Code) string
}{
	{"/api/v1/comments/", apicode.Code.V1Name},
	{"/api/v2/comments/", apicode.Code.Name},
}

// commentRevisionRead is the revision GET /api/v2/comments/{id}?include=blocks gives comment id:
// what an editor reads before it edits, and sends back as base_revision.
func commentRevisionRead(t *testing.T, handler http.Handler, id string) int {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+id+"?include=blocks", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read comment %s with its blocks: status=%d body=%s", id, response.Code, response.Body.String())
	}
	read := decodeBody[struct {
		Blocks *model.ItemBlocks `json:"blocks"`
	}](t, response)
	if read.Blocks == nil || read.Blocks.Revision == nil {
		t.Fatalf("comment %s read with include=blocks gives no revision: %s", id, response.Body.String())
	}
	return *read.Blocks.Revision
}

// requireCommentChanged fails unless response is the 409 COMMENT_CHANGED a route answers under
// name, naming current, the revision the comment holds.
func requireCommentChanged(t *testing.T, step string, response *httptest.ResponseRecorder, name func(apicode.Code) string, current int) {
	t.Helper()
	code, text := refusalOf(t, response)
	if response.Code != http.StatusConflict || code != name(apicode.CommentChanged) {
		t.Fatalf("%s: status=%d code=%s error=%q, want 409 %s", step, response.Code, code, text, name(apicode.CommentChanged))
	}
	if !strings.Contains(text, fmt.Sprintf("revision %d", current)) {
		t.Fatalf("%s: the refusal says %q, want it to name revision %d, the one the comment holds", step, text, current)
	}
}

// An edit whose base_revision is the comment's current revision, the one the read gave, is taken
// on either route, with blocks carried or without: the body changes, the carried ids stand where
// they were sent, and the revision moves past the one sent.
func TestEditCommentAtItsCurrentBaseRevisionIsTaken(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Edit at the current revision", "before")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "First.\n\nSecond."}, "alice")
	for _, edit := range []struct {
		route  string
		body   string
		blocks []map[string]any
		layout string
	}{
		{"/api/v1/comments/", "First, edited.\n\nSecond.", nil, "b1@2 b2@1"},
		{"/api/v2/comments/", "Second.\n\nFirst, edited.", carriedBlocks("b2", 0, "b1", 9), "b2@1 b1@2"},
	} {
		read := commentRevisionRead(t, handler, comment.ID)
		input := map[string]any{"body": edit.body, "base_revision": read}
		if edit.blocks != nil {
			input["blocks"] = edit.blocks
		}
		response := dispatchRequest(t, handler, http.MethodPatch, edit.route+comment.ID, input, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("PATCH %s at revision %d, the one read: status=%d body=%s", edit.route, read, response.Code, response.Body.String())
		}
		if answered := decodeBody[model.Comment](t, response).Body; answered != edit.body {
			t.Fatalf("PATCH %s at revision %d answers the body %q, want %q", edit.route, read, answered, edit.body)
		}
		if stored := readThreadComment(t, handler, comment.ID); stored.Body != edit.body {
			t.Fatalf("after PATCH %s at revision %d the comment reads %q, want %q", edit.route, read, stored.Body, edit.body)
		}
		requireCommentBlocks(t, database, comment.ID, "PATCH "+edit.route, edit.layout, read+1)
	}
}

// An editor reads the comment at a revision, and before it saves, another save - the author's
// other tab - changes the comment. The editor's save at the revision it read is refused 409
// COMMENT_CHANGED on either route, naming the revision the comment holds now, and writes nothing:
// the comment reads the other save's body, edited when that save edited it, at that save's
// revision, with one comment.edited and one replaced body in its history.
func TestEditCommentAtAnOlderBaseRevisionIsRefusedAndTheOtherSaveStands(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Edit at an older revision", "before")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The first words."}, "alice")
	read := commentRevisionRead(t, handler, comment.ID)

	const others = "The other tab's words."
	requireEdit(t, "the other tab's save", dispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+comment.ID,
		map[string]any{"body": others, "base_revision": read}, "alice"))
	current := commentRevisionRead(t, handler, comment.ID)
	if current == read {
		t.Fatalf("the other tab's save left the comment at revision %d, the one read, want it moved", read)
	}
	saved := readThreadComment(t, handler, comment.ID)

	for _, route := range commentEditRoutes {
		step := "PATCH " + route.path + " at revision " + fmt.Sprint(read) + " after another save"
		response := dispatchRequest(t, handler, http.MethodPatch, route.path+comment.ID,
			map[string]any{"body": "This tab's words.", "base_revision": read}, "alice")
		requireCommentChanged(t, step, response, route.name, current)

		stored := readThreadComment(t, handler, comment.ID)
		if stored.Body != others || !stringPointersEqual(stored.EditedAt, saved.EditedAt) {
			t.Fatalf("%s: the comment reads %q edited at %s, want the other save's %q edited at %s",
				step, stored.Body, deref(stored.EditedAt), others, deref(saved.EditedAt))
		}
		if revision := commentRevisionRead(t, handler, comment.ID); revision != current {
			t.Fatalf("%s: the comment is at revision %d, want %d, the other save's", step, revision, current)
		}
		edits := 0
		for _, event := range commentEventTypes(t, handler, issue.Key) {
			if event == "comment.edited" {
				edits++
			}
		}
		if edits != 1 {
			t.Fatalf("%s: the issue's log holds %d comment.edited, want the other save's one", step, edits)
		}
		var replaced int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from post_body_history where comment_id = $1`, comment.ID).Scan(&replaced); err != nil || replaced != 1 {
			t.Fatalf("%s: the comment's history keeps %d replaced bodies (%v), want the other save's one", step, replaced, err)
		}
	}
}

// An edit that sends no base_revision, and so no blocks - the dispatch command's, an older page's
// - is taken on either route as it always was, whatever revision the comment holds: the second
// edit here comes after the first moved the revision.
func TestEditCommentWithNoBaseRevisionIsTakenWhateverTheRevision(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Edit with no revision", "before")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The first words."}, "alice")
	for _, route := range commentEditRoutes {
		before := commentRevisionRead(t, handler, comment.ID)
		body := "Edited on " + route.path + "."
		response := dispatchRequest(t, handler, http.MethodPatch, route.path+comment.ID, map[string]any{"body": body}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("PATCH %s with no base_revision at revision %d: status=%d body=%s", route.path, before, response.Code, response.Body.String())
		}
		if stored := readThreadComment(t, handler, comment.ID); stored.Body != body {
			t.Fatalf("after PATCH %s with no base_revision the comment reads %q, want %q", route.path, stored.Body, body)
		}
		if after := commentRevisionRead(t, handler, comment.ID); after <= before {
			t.Fatalf("PATCH %s with no base_revision left the comment at revision %d, want it past %d", route.path, after, before)
		}
	}
}

// Blocks carried at a base_revision another save has moved the comment past are refused 409
// COMMENT_CHANGED on either route, rather than taken with ids that follow the text: the comment
// keeps the other save's body and blocks at the other save's revision.
func TestEditCommentBlocksAtAnOlderBaseRevisionAreRefused(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Blocks at an older revision", "before")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Alpha.\n\nBeta."}, "alice")
	read := commentRevisionRead(t, handler, comment.ID)

	const others = "Alpha.\n\nBeta, reworded."
	requireEdit(t, "the other tab's save", editCommentAs(t, handler, comment.ID, others, &read, carriedBlocks("b1", 0, "b2", 8)))
	current := commentRevisionRead(t, handler, comment.ID)
	requireCommentBlocks(t, database, comment.ID, "the other tab's save", "b1@1 b2@2", current)

	for _, route := range commentEditRoutes {
		step := "PATCH " + route.path + " with blocks at revision " + fmt.Sprint(read) + " after another save"
		response := dispatchRequest(t, handler, http.MethodPatch, route.path+comment.ID, map[string]any{
			"body": "Beta.\n\nAlpha.", "base_revision": read, "blocks": carriedBlocks("b2", 0, "b1", 7),
		}, "alice")
		requireCommentChanged(t, step, response, route.name, current)
		if stored := readThreadComment(t, handler, comment.ID); stored.Body != others {
			t.Fatalf("%s: the comment reads %q, want the other save's %q", step, stored.Body, others)
		}
		requireCommentBlocks(t, database, comment.ID, step, "b1@1 b2@2", current)
	}
}

// Two saves read at one revision - two tabs of the author saving at once - are not both written.
// The test holds the comment's owner lock until both saves wait on it, so whichever takes it
// first, neither has read the comment's revision since the other's write. The edit reads the
// revision after it takes that lock, so the save that takes it second reads the revision the
// first one wrote and is refused 409 COMMENT_CHANGED, and the comment reads the first one's body.
func TestEditCommentTwoSavesAtOneBaseRevisionWriteOnlyOne(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Two saves at one revision", "before")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The first words."}, "alice")
	read := commentRevisionRead(t, handler, comment.ID)

	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("hold the comment's owner lock: %v", err)
	}
	bodies := []string{"The first tab's words.", "The second tab's words."}
	responses := make(chan *httptest.ResponseRecorder, len(bodies))
	for _, body := range bodies {
		request := newDispatchRequest(t, http.MethodPatch, "/api/v1/comments/"+comment.ID,
			map[string]any{"body": body, "base_revision": read}, "alice")
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			responses <- response
		}()
	}
	var early *httptest.ResponseRecorder
	testwait.Until(t, "both saves to wait on the comment's owner lock, or one to answer (the owner-lock waiters last read)", func() (int, bool) {
		select {
		case early = <-responses:
			return 0, true
		default:
		}
		waiting, _ := storetest.OwnerLockWaiters(t, database)
		return waiting, waiting >= len(bodies)
	})
	if early != nil {
		t.Fatalf("a save answered %d %s while this test held the comment's owner lock", early.Code, early.Body.String())
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the owner lock: %v", err)
	}

	written := ""
	for range bodies {
		response := awaitResponse(t, responses)
		switch response.Code {
		case http.StatusOK:
			if written != "" {
				t.Fatalf("both saves at revision %d were written: %q, then %q", read, written, decodeBody[model.Comment](t, response).Body)
			}
			written = decodeBody[model.Comment](t, response).Body
		case http.StatusConflict:
			if code, text := refusalOf(t, response); code != apicode.CommentChanged.V1Name() {
				t.Fatalf("a save at revision %d answered 409 %s %q, want %s", read, code, text, apicode.CommentChanged.V1Name())
			}
		default:
			t.Fatalf("a save at revision %d answered %d %s, want 200 or 409", read, response.Code, response.Body.String())
		}
	}
	if written == "" {
		t.Fatalf("neither save at revision %d was written", read)
	}
	if stored := readThreadComment(t, handler, comment.ID); stored.Body != written {
		t.Fatalf("the comment reads %q, want %q, the save that was written", stored.Body, written)
	}
}

// A read with include=blocks answers the comment's body, its revision and its blocks from one
// snapshot, so the revision an editor sends back as base_revision is the revision of the body it
// edited. The test holds a save open across the read: a transaction that takes the comment's owner
// lock, as every writer of a comment does, locks comment_block_state, and writes what an edit
// writes of the body - the row at the new body, edited now, and the block index of that body
// (refs.IndexItem), which moves the revision. The read is sent while the save is open: it reads
// the comment as it stood, then waits on the lock at its blocks statement, and the save commits
// while it waits (lockwaittest), so no clock decides where the save falls. Read on two snapshots,
// the answer paired the body from before the save with the revision the save wrote, and the
// editor's save at that revision was taken over the saved body it never read. Read on one, the
// answer is the comment as a read before the save answers it, and the editor's save is refused
// 409 COMMENT_CHANGED, the saved body standing.
func TestCommentReadSnapshotPairsTheBodyWithItsOwnRevisionWhileASaveCommits(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "A read beside a save", "before")
	const saved = "The saved words."
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The first words.\n\nThe second words."}, "alice")
	path := "/api/v2/comments/" + comment.ID + "?include=blocks"
	// describe is one answer of the read as one line, with the revision it gives.
	describe := func(step string, response *httptest.ResponseRecorder) (string, int) {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", step, response.Code, response.Body.String())
		}
		read := decodeBody[struct {
			Body     string            `json:"body"`
			EditedAt *string           `json:"edited_at"`
			Blocks   *model.ItemBlocks `json:"blocks"`
		}](t, response)
		if read.Blocks == nil || read.Blocks.Revision == nil {
			t.Fatalf("%s: no blocks or no revision: %s", step, response.Body.String())
		}
		return fmt.Sprintf("body %q edited at %q; revision %d, indexed %v, item edited at %v; blocks %s",
			read.Body, deref(read.EditedAt), *read.Blocks.Revision, read.Blocks.Indexed, read.Blocks.Item.EditedAt,
			describeItemBlocks(read.Blocks.Blocks)), *read.Blocks.Revision
	}
	before, read := describe("the read before the save", dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"))

	ctx := context.Background()
	save, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the save: %v", err)
	}
	defer func() { _ = save.Rollback(ctx) }()
	if err := store.LockOwner(ctx, save, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("take the comment's owner lock: %v", err)
	}
	if _, err := save.Exec(ctx, `lock table comment_block_state in access exclusive mode`); err != nil {
		t.Fatalf("lock comment_block_state: %v", err)
	}
	var editedAt time.Time
	if err := save.QueryRow(ctx, `update comments set body = $2, edited_at = now() where id = $1 returning edited_at`,
		comment.ID, saved).Scan(&editedAt); err != nil {
		t.Fatalf("write the saved body: %v", err)
	}
	if _, err := refs.IndexItem(ctx, save, refs.ItemComment, comment.ID, saved, testOrigins, editedAt, nil, nil); err != nil {
		t.Fatalf("index the saved body: %v", err)
	}

	answered := startRead(t, handler, path)
	var early *httptest.ResponseRecorder
	testwait.Until(t, "the read's blocks statement to wait on comment_block_state, or the read to answer (the count waiting)", func() (int, bool) {
		select {
		case early = <-answered:
			return 0, true
		default:
		}
		var waiting int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+` and query = $1
		`, itemBlockRowsQueries[refs.ItemComment]).Scan(&waiting); err != nil {
			t.Fatalf("read pg_stat_activity and pg_locks: %v", err)
		}
		return waiting, waiting > 0
	})
	if early != nil {
		t.Fatalf("the read answered %d %s while the save held comment_block_state", early.Code, early.Body.String())
	}
	if err := save.Commit(ctx); err != nil {
		t.Fatalf("commit the save: %v", err)
	}
	raced, racedRevision := describe("the read the save committed under", awaitAnswer(t, answered, "the read the save committed under"))
	if raced != before {
		t.Errorf("the read the save committed under answers\n\t%s\nwant the comment as the read before the save answered it, from one snapshot:\n\t%s", raced, before)
	}

	_, current := describe("the read after the save", dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"))
	if current == read {
		t.Fatalf("the save left the comment at revision %d, the one read before it, want it moved", read)
	}
	response := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+comment.ID,
		map[string]any{"body": "This tab's words.", "base_revision": racedRevision}, "alice")
	requireCommentChanged(t, fmt.Sprintf("the editor's save at revision %d, the one the read answered", racedRevision),
		response, apicode.Code.Name, current)
	if stored := readThreadComment(t, handler, comment.ID); stored.Body != saved {
		t.Fatalf("after the editor's save the comment reads %q, want the saved %q", stored.Body, saved)
	}
}

// A comment an earlier build stored keeps its author's login in the case that build wrote it, and
// no backfill rewrites it. The edit compares the stored author with the caller through
// model.Actor.SameAs, which reads a person's id in its canonical form on both sides, so alice
// edits the comment stored under "Alice" as her own. The comment is written by the route and its
// author then restated under "Alice", in case only, as such a build stored it.
func TestACommentStoredUnderAnotherCaseIsEditableByItsAuthor(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Edit a comment stored in another case", "before")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "before edit"}, "alice")
	if moved, err := database.Pool.Exec(context.Background(),
		`update comments set author = jsonb_set(author, '{id}', '"Alice"') where id = $1`, comment.ID); err != nil {
		t.Fatalf("store the comment under \"Alice\": %v", err)
	} else if moved.RowsAffected() != 1 {
		t.Fatalf("restated %d comment(s) with id %s, want the comment", moved.RowsAffected(), comment.ID)
	}

	edited := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+comment.ID, map[string]string{"body": "after edit"}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("alice's edit of the comment stored under \"Alice\" answers %d, want 200: the author is compared in its canonical form", edited.Code)
	}
	if stored := readThreadComment(t, handler, comment.ID); stored.Body != "after edit" {
		t.Fatalf("the comment stored under \"Alice\" reads %q after alice's edit, want %q", stored.Body, "after edit")
	}
}

func TestResolveRecordsWhoAndWhen(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Resolution metadata", "before")
	// resolved_at is the resolving transaction's now() (ledger.Now), so it is bracketed by two
	// readings of the database's clock: one before the first resolve, one after each.
	started := databaseNow(t, database.Pool)

	assertResolution := func(name string, comment model.Comment, actor model.Actor) {
		t.Helper()
		if !comment.Resolved || comment.ResolvedBy == nil || *comment.ResolvedBy != actor || comment.ResolvedAt == nil {
			t.Fatalf("%s result = %#v, want resolved by %#v with a timestamp", name, comment, actor)
		}
		resolvedAt, err := time.Parse(time.RFC3339Nano, *comment.ResolvedAt)
		if after := databaseNow(t, database.Pool); err != nil || resolvedAt.Before(started) || resolvedAt.After(after) {
			t.Fatalf("%s resolved_at = %q (%v), want the resolve's moment on the database's clock, between %s and %s",
				name, *comment.ResolvedAt, err, started, after)
		}
	}

	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "resolve", "actor": sessionActor()}, "")
	resolved := sessionRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{"actor": sessionActor()})
	if resolved.Code != http.StatusOK {
		t.Fatalf("resolve comment: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	assertResolution("resolve", decodeBody[model.Comment](t, resolved), model.Actor{Kind: "session", ID: "session-0123456789abcdef"})

	acceptedSuggestion := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "accept", "anchor": map[string]any{"artifact": "spec", "quote": "before"}, "suggestion": map[string]string{"replace_with": "after"}, "actor": sessionActor(),
	}, "")
	accepted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+acceptedSuggestion.ID+"/accept", nil, "alice")
	if accepted.Code != http.StatusOK {
		t.Fatalf("accept suggestion: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	assertResolution("accept", decodeBody[model.Comment](t, accepted), model.Actor{Kind: "user", ID: "alice", Proven: true})

	rejectedSuggestion := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "reject", "suggestion": map[string]string{"replace_with": "ignored"}, "actor": sessionActor(),
	}, "")
	rejected := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+rejectedSuggestion.ID+"/reject", nil, "bob")
	if rejected.Code != http.StatusOK {
		t.Fatalf("reject suggestion: status=%d body=%s", rejected.Code, rejected.Body.String())
	}
	assertResolution("reject", decodeBody[model.Comment](t, rejected), model.Actor{Kind: "user", ID: "bob", Proven: true})
}

// What the API writes for a stored instant is the same text whatever zone the host runs in. The
// dashboard and the browser tests compare these as strings - two replies written in one second
// are ordered by their text, and opening an agent row marks read through a reply's own
// created_at - so a host in another zone answering "2026-10-01T17:00:01.12-07:00" where this one
// answers "2026-10-02T00:00:01.12Z" is a different server to every one of those readers.
func TestAPIWritesStoredTimestampsInUTC(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Timestamps", "The quick brown fox")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "written first"}, "alice")
	const written = "2026-10-02T00:00:01.12Z"
	if _, err := database.Pool.Exec(context.Background(),
		`update comments set created_at = $2::timestamptz where id = $1`, comment.ID, written,
	); err != nil {
		t.Fatalf("stamp the comment: %v", err)
	}

	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+comment.ID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the comment: status=%d body=%s", read.Code, read.Body.String())
	}
	if !strings.Contains(read.Body.String(), `"created_at":"`+written+`"`) {
		t.Fatalf("the comment reads back as %s, want created_at %q", read.Body.String(), written)
	}
	// The zone the value carries, which is what decides the text above on a host in any zone.
	if got := decodeBody[model.Comment](t, read).CreatedAt.Location(); got != time.UTC {
		t.Fatalf("created_at carries %s, want %s", got, time.UTC)
	}
}
