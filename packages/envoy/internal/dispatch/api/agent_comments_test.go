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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

// TestTheAgentListFollowsTheSessionRule: GET /agents/{session_id}/comments is read under the
// session rule of a direct post, at both versions. The person scope reads any session's list, and
// a session reads its own. The session is the one the credential proves: a session parameter that
// names another is refused 403 ACTOR_SESSION_MISMATCH, as a write that names another actor is; a
// credential without the person scope that proves another session than the path's is refused 403
// THREAD_FORBIDDEN, listing nothing; and one that proves no session, 400 SESSION_REQUIRED. A list
// that took the session parameter at its word, or judged only the path's session, lists S's posts
// to T.
func TestTheAgentListFollowsTheSessionRule(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	texts := []string{directText("S's first direct post"), directText("S's second direct post")}
	posts := []string{rig.post(t, "v1", directSession, texts[0]), rig.post(t, "v2", directSession, texts[1])}
	theirs := rig.post(t, "v1", outsideSession, directText("T's direct post"))
	tToken, sToken := rig.sessionToken(outsideSession, true), rig.sessionToken(directSession, true)
	for _, version := range []string{"v1", "v2"} {
		list := "/api/" + version + "/agents/" + directSession + "/comments"
		for _, refused := range []struct {
			name     string
			response *httptest.ResponseRecorder
			status   int
			code     string
		}{
			{"T's token naming S as its session", rig.asSession(t, tToken, http.MethodGet, list+"?session="+directSession, nil), http.StatusForbidden, "ACTOR_SESSION_MISMATCH"},
			{"T's token", rig.asSession(t, tToken, http.MethodGet, list, nil), http.StatusForbidden, "THREAD_FORBIDDEN"},
			{"a credential that proves no session", bearerRequest(t, rig.handler, http.MethodGet, list+"?session="+directSession, nil), http.StatusBadRequest, "SESSION_REQUIRED"},
		} {
			requireDirectRefusal(t, version+": "+refused.name, refused.response, refused.status, refused.code, texts[0])
			if strings.Contains(refused.response.Body.String(), texts[1]) {
				t.Errorf("%s: %s: the refusal holds S's post: %s", version, refused.name, refused.response.Body.String())
			}
		}
		for _, allowed := range []struct {
			name     string
			response *httptest.ResponseRecorder
		}{
			{"S's token", rig.asSession(t, sToken, http.MethodGet, list, nil)},
			{"a person", dispatchRequest(t, rig.handler, http.MethodGet, list, nil, "alice")},
		} {
			if roots := readAgentComments(t, allowed.response).roots(); !slices.Contains(roots, posts[0]) || !slices.Contains(roots, posts[1]) || slices.Contains(roots, theirs) {
				t.Errorf("%s: %s lists %v, want S's posts %v and not T's %s", version, allowed.name, roots, posts, theirs)
			}
		}
		if roots := readAgentComments(t, rig.asSession(t, tToken, http.MethodGet, "/api/"+version+"/agents/"+outsideSession+"/comments", nil)).roots(); !slices.Equal(roots, []string{theirs}) {
			t.Errorf("%s: T's own list holds %v, want its post %s alone", version, roots, theirs)
		}
	}
}

// TestTheAgentListShowsNoRolePostThatAnotherSessionOwns: for a caller without the person scope, a
// listed post of no issue and no document passes its own by-id session rule for the session the
// credential proves. A role post P that S owns, whose later attempt reached T, the role's next
// holder, is not in T's list under T's token at either version, and v2's total counts none of it;
// S's list holds it, and so does T's list read by a person. More than a page of T's own
// conversations, older than P, stands beside it, so a rule judged after the page's window leaves
// P's place on the page empty. T's token is refused at GET /agents/{session_id}/messages, as today.
func TestTheAgentListShowsNoRolePostThatAnotherSessionOwns(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	ctx := context.Background()
	const own = 55
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into comments (id, direct_session_id, author, body, created_at, send_key_form)
		select gen_random_uuid(), $1, '{"kind":"user","id":"alice"}', 'T''s conversation ' || g, now() - make_interval(mins => g), 'message'
		from generate_series(1, $2::int) g`, outsideSession, own); err != nil {
		t.Fatalf("write T's conversations: %v", err)
	}
	text := directText("A post to the role that S owns")
	var post string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', $1, $2) returning id::text`,
		text, "role:"+directRole).Scan(&post); err != nil {
		t.Fatalf("write the role post: %v", err)
	}
	if _, err := storetest.ExecAttempts(ctx, rig.database.Pool, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1, 1, 'steer', $2, 'sent'), ($1, 2, 'steer', $3, 'sent')`, post, directSession, outsideSession); err != nil {
		t.Fatalf("write the role post's attempts: %v", err)
	}
	var owner *string
	if err := rig.database.Pool.QueryRow(ctx, `select direct_session_id from comments where id = $1`, post).Scan(&owner); err != nil || owner == nil || *owner != directSession {
		t.Fatalf("the role post's comment is owned by %v (%v), want %s, whose attempt it reached first", owner, err, directSession)
	}
	tToken := rig.sessionToken(outsideSession, true)
	for _, version := range []string{"v1", "v2"} {
		page := readAgentComments(t, rig.asSession(t, tToken, http.MethodGet, "/api/"+version+"/agents/"+outsideSession+"/comments", nil))
		if slices.Contains(page.roots(), post) || strings.Contains(page.Items2Text(), text) {
			t.Errorf("%s: T's list under T's token holds the role post S owns", version)
		}
		if version == "v2" && (page.Total != own || len(page.Items) != 50) {
			t.Errorf("v2: T's list under T's token counts %d conversations on a page of %d, want %d on a page of 50", page.Total, len(page.Items), own)
		}
		if version == "v1" && len(page.Items) != 50 {
			t.Errorf("v1: T's list under T's token holds %d conversations, want the 50 latest", len(page.Items))
		}
		if roots := readAgentComments(t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/agents/"+outsideSession+"/comments", nil, "alice")).roots(); !slices.Contains(roots, post) {
			t.Errorf("%s: T's list read by a person does not hold the role post", version)
		}
		if roots := readAgentComments(t, rig.asSession(t, rig.sessionToken(directSession, true), http.MethodGet, "/api/"+version+"/agents/"+directSession+"/comments", nil)).roots(); !slices.Contains(roots, post) {
			t.Errorf("%s: S's list under S's token does not hold the role post S owns", version)
		}
		requireDirectRefusal(t, version+": T's token at /messages", rig.asSession(t, tToken, http.MethodGet, "/api/"+version+"/agents/"+outsideSession+"/messages", nil),
			http.StatusForbidden, "OAUTH_SCOPE_REQUIRED", text)
	}
}

// Items2Text is every body of the page, its replies' among them, as one text.
func (page agentCommentsPage) Items2Text() string {
	var texts []string
	for _, item := range page.Items {
		texts = append(texts, item.Body)
		for _, reply := range item.Replies {
			texts = append(texts, reply.Body)
		}
	}
	return strings.Join(texts, "\n")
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
	readers := []struct {
		name string
		read func(path string) *httptest.ResponseRecorder
	}{
		{"a token of another project", func(path string) *httptest.ResponseRecorder {
			return rig.asSession(t, rig.sessionToken(directSession, false), http.MethodGet, path, nil)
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
