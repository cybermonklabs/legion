package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// agentCommentsPage is a page of GET /agents/{session_id}/comments as a test reads it: each
// conversation's root id, the ids of its replies, its unread verdict and the author's send key.
type agentCommentsPage struct {
	Items []struct {
		ID              string  `json:"id"`
		Body            string  `json:"body"`
		DirectSessionID *string `json:"direct_session_id"`
		SendRequestKey  *string `json:"send_request_key"`
		Unread          bool    `json:"unread"`
		Replies         []struct {
			ID   string `json:"id"`
			Body string `json:"body"`
		} `json:"replies"`
	} `json:"items"`
	Total int `json:"total"`
}

// roots is the ids of the page's conversations, in its order.
func (page agentCommentsPage) roots() []string {
	ids := make([]string, len(page.Items))
	for index, item := range page.Items {
		ids[index] = item.ID
	}
	return ids
}

func readAgentComments(t *testing.T, response *httptest.ResponseRecorder) agentCommentsPage {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("the agent list: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	var page agentCommentsPage
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode the agent list %s: %v", response.Body.String(), err)
	}
	return page
}

// TestTheAgentListFollowsTheSessionRule: GET /agents/{session_id}/comments, at both versions, lists
// the session's posts and no other session's to a person, and refuses the session's own token and
// a credential that proves no session 403 OAUTH_SCOPE_REQUIRED, with no text of a post.
func TestTheAgentListFollowsTheSessionRule(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	text := directText("S's direct post")
	post := rig.post(t, "v1", directSession, text)
	rig.post(t, "v1", strangerSession, directText("T's direct post"))
	for _, version := range []string{"v1", "v2"} {
		list := "/api/" + version + "/agents/" + directSession + "/comments"
		requireDirectRefusal(t, version+": S's own token", rig.asSession(t, rig.sessionToken(directSession, true), http.MethodGet, list, nil),
			http.StatusForbidden, "OAUTH_SCOPE_REQUIRED", text)
		requireDirectRefusal(t, version+": a credential that proves no session", bearerRequest(t, rig.handler, http.MethodGet, list+"?session="+directSession, nil),
			http.StatusForbidden, "OAUTH_SCOPE_REQUIRED", text)
		if roots := readAgentComments(t, dispatchRequest(t, rig.handler, http.MethodGet, list, nil, "alice")).roots(); !slices.Equal(roots, []string{post}) {
			t.Errorf("%s: a person lists %v, want S's post %s alone", version, roots, post)
		}
	}
}

// TestTheAgentListShowsNoCommentTheCallerCannotRead: an issue's or a document's comment that
// mentions the session is listed under its own project's read rule: a token of another project
// and a person whose project list leaves the private project out list the public project's
// comment and none of the private project's, while its owner lists both. The comment-backed GET
// /agents/{session_id}/messages applies the same rule. A list that checked the person scope alone,
// as the message list does today, lists the private comments to the restricted reader.
func TestTheAgentListShowsNoCommentTheCallerCannotRead(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	const private = "PRIV"
	if created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": private, "name": private}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create %s: status=%d body=%s", private, created.Code, created.Body.String())
	}
	privateIssue := createdIssue(t, "a private issue", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": private, "title": "A private issue", "force": true}, "alice")).Key
	privateDocument := createProjectDocument(t, rig.handler, private, "Private notes", "# Private notes\n").ID
	ctx := context.Background()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the visibility write: %v", err)
	}
	by := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, rig.served.deps.Events, private, "alice", by); err != nil {
		t.Fatalf("give %s to alice: %v", private, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, rig.served.deps.Events, private, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", private, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the visibility write: %v", err)
	}
	mention := func(path, what string) (string, string) {
		text := directText(what)
		id := decodeBody[struct {
			ID string `json:"id"`
		}](t, rig.answeredComment(t, path, mentioning(text, "session:"+directSession))).ID
		return id, text
	}
	public, publicText := mention("/api/v1/issues/"+rig.issue+"/comments", "A public issue's comment to S")
	_, privateText := mention("/api/v1/issues/"+privateIssue+"/comments", "A private issue's comment to S")
	_, documentText := mention("/api/v1/artifacts/"+privateDocument+"/comments", "A private document's comment to S")
	hidden := []string{privateText, documentText}
	minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/me/agent-tokens",
		map[string]any{"name": "REL reader", "projects": []string{"REL"}, "scopes": []string{model.ScopePerson}}, "alice")
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint alice's token of REL: status=%d body=%s", minted.Code, minted.Body.String())
	}
	token := decodeBody[agentTokenResponse](t, minted).Token
	readers := []struct {
		name string
		read func(path string) *httptest.ResponseRecorder
	}{
		{"a token of another project", func(path string) *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, token)
		}},
		{"a person the private project's list leaves out", func(path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
		}},
	}
	for _, version := range []string{"v1", "v2"} {
		for _, reader := range readers {
			list := reader.read("/api/" + version + "/agents/" + directSession + "/comments")
			if roots := readAgentComments(t, list).roots(); !slices.Contains(roots, public) {
				t.Errorf("%s: %s: the list %v lacks the public issue's comment %s", version, reader.name, roots, public)
			}
			for _, text := range hidden {
				if strings.Contains(list.Body.String(), text) {
					t.Errorf("%s: %s: the list holds a private comment: %s", version, reader.name, text)
				}
			}
		}
		owned := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/agents/"+directSession+"/comments", nil, "alice").Body.String()
		for _, text := range append(hidden, publicText) {
			if !strings.Contains(owned, text) {
				t.Errorf("%s: the private project's owner's list lacks %q", version, text)
			}
		}
		messages := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/agents/"+directSession+"/messages", nil, "bob")
		if messages.Code != http.StatusOK || !strings.Contains(messages.Body.String(), publicText) {
			t.Errorf("%s: the restricted person's message list: status=%d body=%s, want 200 with the public issue's comment", version, messages.Code, messages.Body.String())
		}
		for _, text := range hidden {
			if strings.Contains(messages.Body.String(), text) {
				t.Errorf("%s: the restricted person's message list holds a private comment: %s", version, text)
			}
		}
	}
}

// answeredComment is alice's comment create at path, which must answer 201.
func (rig *directPostRig) answeredComment(t *testing.T, path string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodPost, path, body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("a comment at %s: status=%d body=%s, want 201", path, response.Code, response.Body.String())
	}
	return response
}

// TestTheAgentListAnswersTodaysRowShape: a row of the agent list is a conversation as today's
// agent list answers one: the root post's own fields, the conversation's session among them, its
// replies, oldest first, whether the conversation holds a reply its reader has not read, and, to
// its author alone, the request key of the Send that stored it, which the live view matches a kept
// Send to its post by. Each version answers it.
func TestTheAgentListAnswersTodaysRowShape(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	key := uuid.NewString()
	text := directText("A keyed direct post")
	sent := keyedRequest(t, rig.handler, http.MethodPost, "/api/v1/agents/"+directSession+"/comments",
		map[string]any{"body": text, "delivery": "steer"}, "alice", key)
	if sent.Code != http.StatusCreated {
		t.Fatalf("alice's keyed direct post: status=%d body=%s, want 201", sent.Code, sent.Body.String())
	}
	post := decodeBody[struct {
		ID string `json:"id"`
	}](t, sent).ID
	awaitIntentsSettled(t, rig.database, post)
	answer := "S answers the keyed post."
	if answered := bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+post+"/direct-replies",
		map[string]any{"actor": sessionActorOf(directSession), "attempt": 1, "body": answer}); answered.Code != http.StatusCreated {
		t.Fatalf("S's answer: status=%d body=%s, want 201", answered.Code, answered.Body.String())
	}
	for _, version := range []string{"v1", "v2"} {
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/agents/"+directSession+"/comments", nil, "alice")
		page := readAgentComments(t, response)
		if len(page.Items) != 1 {
			t.Fatalf("%s: the list holds %d conversations, want the one: %s", version, len(page.Items), response.Body.String())
		}
		row := page.Items[0]
		if row.ID != post || row.Body != text || row.DirectSessionID == nil || *row.DirectSessionID != directSession {
			t.Errorf("%s: the row is %s (%q) of %v, want %s (%q) of %s", version, row.ID, row.Body, row.DirectSessionID, post, text, directSession)
		}
		if row.SendRequestKey == nil || *row.SendRequestKey != key {
			t.Errorf("%s: the row's send_request_key is %v, want the key %s alice sent it under", version, row.SendRequestKey, key)
		}
		if len(row.Replies) != 1 || row.Replies[0].Body != answer || !row.Unread {
			t.Errorf("%s: the row's replies are %+v, unread %t, want S's answer, unread", version, row.Replies, row.Unread)
		}
		var raw struct {
			Items []map[string]json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil {
			t.Fatalf("%s: decode the list: %v", version, err)
		}
		for _, member := range []string{"id", "issue_key", "artifact_id", "direct_session_id", "broadcast_id", "author", "body", "reply_to", "answers", "created_at", "mentions", "deliveries", "replies", "unread", "send_request_key"} {
			if _, held := raw.Items[0][member]; !held {
				t.Errorf("%s: the row holds no %s: %v", version, member, slices.Sorted(maps.Keys(raw.Items[0])))
			}
		}
		other := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/agents/"+directSession+"/comments", nil, "bob")
		if page := readAgentComments(t, other); len(page.Items) != 1 || page.Items[0].SendRequestKey != nil {
			t.Errorf("%s: another person's read of the list answers the send key: %s", version, other.Body.String())
		}
	}
}
