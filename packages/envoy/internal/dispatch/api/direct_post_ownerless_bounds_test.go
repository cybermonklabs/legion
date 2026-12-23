package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestADirectPostNamesNoOwnedItem: a direct post names no item an issue or a document owns. At
// POST /agents/{session_id}/comments, at each version, a reply_to naming an issue's comment, a
// document's comment or a post of another session's direct conversation is refused 400
// INVALID_COMMENT, and a body that carries ask_id, naming an ask of the issue, stores a post whose
// ask_id is null; at POST /comments/{id}/direct-replies an issue's comment and a document's comment
// are refused 400 COMMENT_NOT_DIRECT. Each refusal stores no row. A create that took a reply_to of
// any comment stores the post the issue comment's row names; one that stored the body's ask_id
// fails the ask_id row.
func TestADirectPostNamesNoOwnedItem(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	issueComment := postID(t, rig.answeredComment(t, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{"body": directText("An issue's comment")}))
	document := createProjectDocument(t, rig.handler, "REL", "Owned notes", "# Owned notes\n").ID
	documentComment := postID(t, rig.answeredComment(t, "/api/v1/artifacts/"+document+"/comments", map[string]any{"body": directText("A document's comment")}))
	otherConversation := rig.post(t, "v1", outsideSession, directText("A post of T's direct conversation"))
	ask := createAnswerListAsk(t, rig.handler, rig.issue, "Which store keeps the drafts?").ID
	for _, version := range []string{"v1", "v2"} {
		for _, row := range []struct{ what, replyTo string }{
			{"an issue's comment", issueComment},
			{"a document's comment", documentComment},
			{"a post of another session's direct conversation", otherConversation},
		} {
			t.Run(version+" reply_to "+row.what, func(t *testing.T) {
				text := directText("A direct post answering " + row.what)
				before := directPostCount(t, rig)
				response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/agents/"+directSession+"/comments",
					map[string]any{"body": text, "delivery": "steer", "reply_to": row.replyTo}, "alice")
				requireDirectRefusal(t, "a direct post whose reply_to names "+row.what, response, http.StatusBadRequest, "INVALID_COMMENT", text)
				if after := directPostCount(t, rig); after != before {
					t.Errorf("the refused direct post stored rows: %s, then %s", before, after)
				}
			})
		}
		t.Run(version+" ask_id", func(t *testing.T) {
			response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/agents/"+directSession+"/comments",
				map[string]any{"body": directText("A direct post carrying an ask's id"), "delivery": "steer", "ask_id": ask}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("a direct post carrying ask_id: status=%d body=%s, want 201", response.Code, response.Body.String())
			}
			post := postID(t, response)
			awaitIntentsSettled(t, rig.database, post)
			var stored *string
			if err := rig.database.Pool.QueryRow(context.Background(), `select ask_id::text from comments where id = $1`, post).Scan(&stored); err != nil {
				t.Fatalf("read the stored ask_id of %s: %v", post, err)
			}
			if stored != nil {
				t.Errorf("the direct post %s is stored with ask_id %s, the body's ask; want none", post, *stored)
			}
		})
		for _, row := range []struct{ what, id string }{
			{"an issue's comment", issueComment},
			{"a document's comment", documentComment},
		} {
			t.Run(version+" direct-replies to "+row.what, func(t *testing.T) {
				before := directPostCount(t, rig)
				response := bearerRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/comments/"+row.id+"/direct-replies",
					map[string]any{"actor": sessionActorOf(directSession), "attempt": 1, "body": "An answer."})
				requireDirectRefusal(t, "an answer at direct-replies to "+row.what, response, http.StatusBadRequest, "COMMENT_NOT_DIRECT", "")
				if after := directPostCount(t, rig); after != before {
					t.Errorf("the refused answer stored rows: %s, then %s", before, after)
				}
			})
		}
	}
}

// privateProject makes the project key, owned by alice and private, holding an issue with one
// comment, whose id it answers: with it in the deployment every caller that does not see every row
// is held to main's sight gate (viewerSeesEveryRow).
func (rig *directPostRig) privateProject(t *testing.T, key string) string {
	t.Helper()
	if created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": key}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create %s: status=%d body=%s", key, created.Code, created.Body.String())
	}
	issue := createdIssue(t, "an issue of "+key, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": key, "title": "A private issue", "force": true}, "alice")).Key
	comment := postID(t, rig.answeredComment(t, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": directText("A private issue's comment")}))
	ctx := context.Background()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the visibility write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	by := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, rig.served.deps.Events, key, "alice", by); err != nil {
		t.Fatalf("give %s to alice: %v", key, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, rig.served.deps.Events, key, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", key, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the visibility write: %v", err)
	}
	return comment
}

// sightReader is one caller a read of a direct post is made as.
type sightReader struct {
	name string
	read func(t *testing.T, path string) *httptest.ResponseRecorder
}

// TestTheSessionRuleReadsADirectPostPastTheSightGate: with a private project in the deployment,
// main's sight gate (sight.go) reads each read below for every caller that does not see every row,
// as its 404 of the private project's comment to a person it leaves out and to the shared agent
// token shows, and leaves a comment of no issue and no document to the session rule. A direct post
// to S read by id (v1 GET /comments/{id}, its blocks and its history; v2 GET /comments/{id}, its
// body, its corrections and its followers) and by an id prefix (GET /comments/{prefix} at each
// version) is read by S, by W, a session that wrote in the conversation, and by the successor of S
// that the listener confirms, each by its own token, S and the successor also as the shared agent
// token names them; T is refused 403 THREAD_FORBIDDEN and a credential without the person scope
// that names no session 400 SESSION_REQUIRED, each refusal holding none of the post's text. Read by
// reference (v1 and v2 GET /references, and v2 GET /reference-reads naming the v1 read), it
// resolves for S, W and the confirmed successor, each by its own token, all of whom are in its
// conversation, and for neither T nor the shared agent token; GET /reference-targets at each
// version names it gone to each of them and to a person. A gate that ran main's clause on a row
// with no project before the session rule answers S 404 COMMENT_NOT_FOUND; a reference rule that
// admitted no confirmed successor refuses the successor.
func TestTheSessionRuleReadsADirectPostPastTheSightGate(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	const writer = "s-delta"
	text := directText("A direct post past the sight gate")
	post := rig.post(t, "v1", directSession, text)
	rig.listener.nameSuccessors(directSession, readAsBeforeSuccessors{successors: []string{writer}})
	if answered := bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+post+"/direct-replies",
		map[string]any{"actor": sessionActorOf(writer), "attempt": 1, "body": directText("W answers while the listener names it S's successor")}); answered.Code != http.StatusCreated {
		t.Fatalf("W's answer in the conversation: status=%d body=%s, want 201", answered.Code, answered.Body.String())
	}
	// W stays in the conversation by its post alone: the listener now names another successor,
	// under the principal the successor's token acts for.
	named := ciphertoken.Caller{Person: brokerTestPerson, ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{brokerTestProject}}.Principal()
	rig.listener.nameSuccessors(directSession, readAsBeforeSuccessors{successors: []string{successorSession}, principal: named})
	private := rig.privateProject(t, "PRSG")

	byToken := func(session string) func(t *testing.T, path string) *httptest.ResponseRecorder {
		return func(t *testing.T, path string) *httptest.ResponseRecorder {
			return rig.asSession(t, rig.sessionToken(session, false), http.MethodGet, path, nil)
		}
	}
	bySharedToken := func(session string) func(t *testing.T, path string) *httptest.ResponseRecorder {
		return func(t *testing.T, path string) *httptest.ResponseRecorder {
			if session != "" {
				path += "?session=" + session
			}
			return bearerRequest(t, rig.handler, http.MethodGet, path, nil)
		}
	}
	person := sightReader{"the person scope of a person the private project leaves out", func(t *testing.T, path string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
	}}
	s := sightReader{"S by its own token", byToken(directSession)}
	w := sightReader{"W, a session that wrote in the conversation, by its own token", byToken(writer)}
	successor := sightReader{"S's successor the listener confirms by its own token", byToken(successorSession)}
	outside := sightReader{"T by its own token", byToken(outsideSession)}
	shared := sightReader{"a credential without the person scope that names no session", bySharedToken("")}

	t.Run("the gate holds the private project's comment", func(t *testing.T) {
		for _, reader := range []sightReader{person, shared} {
			requireDirectRefusal(t, reader.name+" reading the private project's comment", reader.read(t, "/api/v2/comments/"+private), http.StatusNotFound, "COMMENT_NOT_FOUND", "")
		}
	})

	reads := []struct {
		path string
		text bool
	}{
		{"/api/v1/comments/" + post, true},
		{"/api/v1/comments/" + post + "/blocks", false},
		{"/api/v1/comments/" + post + "/history", false},
		{"/api/v2/comments/" + post, true},
		{"/api/v2/comments/" + post + "/body", true},
		{"/api/v2/comments/" + post + "/corrections", false},
		{"/api/v2/comments/" + post + "/followers", false},
		{"/api/v1/comments/" + post[:13], true},
		{"/api/v2/comments/" + post[:13], true},
	}
	for _, row := range []struct {
		reader sightReader
		want   directAnswer
	}{
		{s, directAnswer{http.StatusOK, ""}},
		{sightReader{"S as the shared agent token names it", bySharedToken(directSession)}, directAnswer{http.StatusOK, ""}},
		{w, directAnswer{http.StatusOK, ""}},
		{successor, directAnswer{http.StatusOK, ""}},
		{sightReader{"S's successor the listener confirms as the shared agent token names it", bySharedToken(successorSession)}, directAnswer{http.StatusOK, ""}},
		{outside, directAnswer{http.StatusForbidden, "THREAD_FORBIDDEN"}},
		{sightReader{"T as the shared agent token names it", bySharedToken(outsideSession)}, directAnswer{http.StatusForbidden, "THREAD_FORBIDDEN"}},
		{shared, directAnswer{http.StatusBadRequest, "SESSION_REQUIRED"}},
	} {
		t.Run("by id/"+row.reader.name, func(t *testing.T) {
			for _, read := range reads {
				response := row.reader.read(t, read.path)
				if !row.want.holds(response) {
					t.Errorf("GET %s: status=%d body=%s, want %d %s", read.path, response.Code, response.Body.String(), row.want.status, row.want.code)
				}
				if response.Code >= 400 && strings.Contains(response.Body.String(), text) {
					t.Errorf("GET %s: the refusal holds the post's text: %s", read.path, response.Body.String())
				}
				if response.Code == http.StatusOK && read.text && !strings.Contains(response.Body.String(), text) {
					t.Errorf("GET %s: the read answers 200 without the post's text: %s", read.path, response.Body.String())
				}
			}
		})
	}

	reference := "dispatch://" + rig.issue + "/comment/" + post
	for _, row := range []struct {
		reader   sightReader
		resolves bool
	}{
		{s, true},
		{w, true},
		{sightReader{"S's successor the listener confirms, which is in its conversation, by its own token", byToken(successorSession)}, true},
		{outside, false},
		{shared, false},
	} {
		t.Run("by reference/"+row.reader.name, func(t *testing.T) {
			want := http.StatusNotFound
			if row.resolves {
				want = http.StatusOK
			}
			for _, version := range []string{"v1", "v2"} {
				path := "/api/" + version + "/references?" + url.Values{"to": {reference}}.Encode()
				if response := row.reader.read(t, path); response.Code != want {
					t.Errorf("GET %s: status=%d body=%s, want %d", path, response.Code, response.Body.String(), want)
				}
			}
			member := "/api/v1/references?" + url.Values{"to": {reference}}.Encode()
			path := "/api/v2/reference-reads?" + url.Values{"read": {member}}.Encode()
			response := row.reader.read(t, path)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s, want 200", path, response.Code, response.Body.String())
			}
			var page struct {
				Items []referenceRead `json:"items"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
				t.Fatalf("decode the read of several records: %v: %s", err, response.Body.String())
			}
			if len(page.Items) != 1 || page.Items[0].Status != want {
				t.Errorf("GET %s answers the member %+v, want one member of status %d", path, page.Items, want)
			}
		})
	}
	// The prefix is read by the batched read's own prefix reader (refs.ResolvePrefixes).
	targeted := url.Values{"ref": {reference, "dispatch://" + rig.issue + "/comment/" + post[:13]}}.Encode()
	for _, reader := range []sightReader{person, s, w, successor, outside, shared} {
		t.Run("reference-targets/"+reader.name, func(t *testing.T) {
			for _, version := range []string{"v1", "v2"} {
				path := "/api/" + version + "/reference-targets?" + targeted
				response := reader.read(t, path)
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s: status=%d body=%s, want 200", path, response.Code, response.Body.String())
				}
				var answer struct {
					Targets []struct {
						Gone bool   `json:"gone"`
						Name string `json:"name"`
					} `json:"targets"`
					Items []struct {
						Gone bool   `json:"gone"`
						Name string `json:"name"`
					} `json:"items"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
					t.Fatalf("decode GET %s: %v", path, err)
				}
				targets := answer.Targets
				if version == "v2" {
					targets = answer.Items
				}
				if len(targets) != 2 {
					t.Fatalf("GET %s answers %d targets, want one for each ref: %+v", path, len(targets), targets)
				}
				for _, target := range targets {
					if !target.Gone || strings.TrimSpace(target.Name) != "" {
						t.Errorf("GET %s names the direct post %+v, want it gone", path, targets)
					}
				}
			}
		})
	}
}
