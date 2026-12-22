package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	documentwire "github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A text a caller writes with a lone carriage return into a free-text field no reader reads as
// markdown is stored with a line feed there, as a markdown field's is
// (TestMarkdownFieldWritesStoreLineFeeds): an upload's summary; a named version's and an edit's
// summary; an agent token's name; a body actor's origin, whether the credential proves a session or
// not; a search's words, in its record; and a handoff's body, whose carriage returns, JSON
// whitespace, are stored as line feeds and leave the JSON value it holds as sent. Each is written
// through /api/v1, and through /api/v2 where both serve it, whose routes hand the text to one
// handler body, and read back from the row it is stored in. An identifier's lone carriage return
// keeps its existing handling and warns instead (TestDocumentAndDeliveryIdentifierWritesWarnOfALoneCR,
// TestABodyActorIDWithALoneCRWarnsAndKeepsExactIdentity).
func TestMetadataWritesStoreLineFeeds(t *testing.T) {
	t.Parallel()
	live := true
	sends := []map[string]any{}
	listener := sessionListener(t, &live, &sends)
	testcleanup.Add(t, listener.Close)
	options := architectureAppOptions(t, &fakeGitHubApp{installations: map[string]string{"acme/widgets": "read"}})
	options.envoyURL = listener.URL
	rig := newBrokerTokenRigOn(t, options)
	handler, database := rig.handler, rig.database
	const sent = "One\rtwo"
	projects := 0
	issue := func(t *testing.T) string {
		t.Helper()
		projects++
		return createInteractionIssue(t, handler, fmt.Sprintf("CR%c%c", 'A'+projects/26, 'A'+projects%26), "Line feeds of a text", "A spec\n").Key
	}
	answered := func(t *testing.T, response *httptest.ResponseRecorder, status int, what string) *httptest.ResponseRecorder {
		t.Helper()
		return wantStatus(t, what, response, status)
	}
	request := func(t *testing.T, method, path string, body any, status int, what string) *httptest.ResponseRecorder {
		t.Helper()
		return answered(t, dispatchRequest(t, handler, method, path, body, "alice"), status, what)
	}
	idOf := func(t *testing.T, response *httptest.ResponseRecorder) string {
		t.Helper()
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	stored := func(t *testing.T, what, query string, args ...any) string {
		t.Helper()
		return storedText(t, database, what, query, args...)
	}
	// origin is an actor's origin with a lone carriage return in each member, and requireOrigin
	// fails unless held, the origin a row stores, holds each with a line feed there.
	origin := map[string]string{
		"host": "host " + sent, "machine": "machine " + sent, "cwd": "/work " + sent,
		"tmux": "tmux " + sent, "pane": "pane " + sent, "session_title": "title " + sent,
	}
	requireOrigin := func(t *testing.T, what string, held *model.ActorOrigin) {
		t.Helper()
		if held == nil {
			t.Fatalf("%s stores no origin, want the one the body named", what)
		}
		for _, member := range []struct{ name, stored string }{
			{"host", held.Host}, {"machine", held.Machine}, {"cwd", held.Cwd},
			{"tmux", held.Tmux}, {"pane", held.Pane}, {"session_title", held.SessionTitle},
		} {
			requireLineFeeds(t, what+"'s origin."+member.name, member.stored, origin[member.name])
		}
	}

	upload := func(t *testing.T, prefix string) {
		key := issue(t)
		const name = "Plain notes"
		slug := documentwire.ArtifactSlug(name)
		request(t, http.MethodPost, prefix+"/issues/"+key+"/artifacts", map[string]any{
			"name": name, "content": "# Notes\n", "summary": sent,
		}, http.StatusCreated, "upload the notes")
		requireLineFeeds(t, "the upload's summary", stored(t, "the notes' first version's summary", `
			select v.summary from artifact_versions v join artifacts a on a.id = v.artifact_id
			where a.issue_key = $1 and a.slug = $2 and v.number = 1`, key, slug), sent)
	}
	latestSummary := func(t *testing.T, artifactID string) string {
		t.Helper()
		return stored(t, "the newest summary", `
			select summary from artifact_versions where artifact_id = $1::uuid and summary is not null
			order by number desc limit 1`, artifactID)
	}
	namedVersion := func(t *testing.T, prefix string) {
		document := uploadDocument(t, handler, "/api/v1/issues/"+issue(t), "named.md", "# Named\n").Artifact
		request(t, http.MethodPost, prefix+"/artifacts/"+document.ID+"/versions", map[string]any{"summary": sent}, http.StatusCreated, "name the version")
		requireLineFeeds(t, "the named version's summary", latestSummary(t, document.ID), sent)
	}
	editSummary := func(t *testing.T, prefix string) {
		document := uploadDocument(t, handler, "/api/v1/issues/"+issue(t), "edited.md", "# Edited\n\nOne paragraph.\n").Artifact
		request(t, http.MethodPost, prefix+"/artifacts/"+document.ID+"/edits", map[string]any{
			"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "Another paragraph."}}, "summary": sent,
		}, http.StatusOK, "edit the document")
		requireLineFeeds(t, "the edit's summary", latestSummary(t, document.ID), sent)
	}
	agentToken := func(t *testing.T, prefix string) {
		id := idOf(t, request(t, http.MethodPost, prefix+"/me/agent-tokens", map[string]any{
			"name": sent, "scopes": []string{},
		}, http.StatusCreated, "mint the token"))
		requireLineFeeds(t, "the token's name", stored(t, "the token's name", `select name from agent_tokens where id = $1::uuid`, id), sent)
	}
	readActor := func(t *testing.T, what, query, id string) model.Actor {
		t.Helper()
		var actor model.Actor
		if err := json.Unmarshal([]byte(stored(t, what, query, id)), &actor); err != nil {
			t.Fatalf("decode %s: %v", what, err)
		}
		return actor
	}
	actorUnproven := func(t *testing.T, _ string) {
		id := idOf(t, answered(t, sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue(t)+"/handoffs/plan", map[string]any{
			"actor": map[string]any{"kind": "session", "id": "session-plain", "origin": origin}, "body": `{"note":"handed off"}`,
		}), http.StatusCreated, "write the handoff under the shared token"))
		author := readActor(t, "the handoff's author", `select author::text from handoffs where id = $1::uuid`, id)
		requireOrigin(t, "the handoff's author", author.Origin)
	}
	actorProven := func(t *testing.T, _ string) {
		key := createInteractionIssue(t, handler, brokerTestProject, "Written under a broker token", "A spec\n").Key
		caller := newBrokerCaller(t)
		const token = "a-token-whose-session-names-its-origin"
		rig.broker.Says(token, liveNamedToken(caller.jkt))
		id := idOf(t, answered(t, rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", token, map[string]any{
			"body": "Written by the session the token proves.", "actor": map[string]any{"kind": "session", "id": brokerTestSession, "origin": origin},
		})), http.StatusCreated, "comment under the broker's token"))
		requireOrigin(t, "the comment's author", storedAuthor(t, database, id).Origin)
	}
	search := func(t *testing.T, route string) {
		words := "pelican " + sent
		id := searchIDOf(t, route, serveSearch(handler, searchAs(route+"?q="+url.QueryEscape(words), "alice", "")))
		rig.served.detached.Wait()
		requireLineFeeds(t, "the search record's words", stored(t, "the search record's words",
			`select words from search_records where id = $1::uuid`, id), words)
	}
	handoff := func(t *testing.T, prefix string) {
		const body = "{\r\n  \"note\": \"handed off\",\r  \"step\": 1\r}"
		key := issue(t)
		path, input := prefix+"/issues/"+key+"/handoffs/implement", map[string]any{"actor": sessionActor(), "body": body}
		if prefix == "/api/v2" {
			path, input["phase"] = prefix+"/issues/"+key+"/handoffs", "implement"
		}
		id := idOf(t, answered(t, sessionRequest(t, handler, http.MethodPost, path, input), http.StatusCreated, "write the handoff"))
		kept := stored(t, "the handoff's body", `select body from handoffs where id = $1::uuid`, id)
		if strings.Contains(kept, "\r") {
			t.Errorf("the handoff's body is stored as %q, which holds a carriage return", kept)
		}
		var sentValue, keptValue any
		if err := json.Unmarshal([]byte(body), &sentValue); err != nil {
			t.Fatalf("decode the body sent: %v", err)
		}
		if err := json.Unmarshal([]byte(kept), &keptValue); err != nil {
			t.Fatalf("decode the stored body %q: %v", kept, err)
		}
		if !reflect.DeepEqual(keptValue, sentValue) {
			t.Errorf("the handoff's stored body %q holds %v, want the value sent, %v", kept, keptValue, sentValue)
		}
	}

	for _, entry := range []struct {
		name, at string
		write    func(t *testing.T, at string)
	}{
		{"POST /api/v1/issues/{key}/artifacts: summary", "/api/v1", upload},
		{"POST /api/v2/issues/{key}/artifacts: summary", "/api/v2", upload},
		{"POST /api/v1/artifacts/{id}/versions: summary", "/api/v1", namedVersion},
		{"POST /api/v2/artifacts/{id}/versions: summary", "/api/v2", namedVersion},
		{"POST /api/v1/artifacts/{id}/edits: summary", "/api/v1", editSummary},
		{"POST /api/v2/artifacts/{id}/edits: summary", "/api/v2", editSummary},
		{"POST /api/v1/me/agent-tokens: name", "/api/v1", agentToken},
		{"POST /api/v2/me/agent-tokens: name", "/api/v2", agentToken},
		{"a bearer that proves no session: actor.origin", "", actorUnproven},
		{"a broker token that proves its session: actor.origin", "", actorProven},
		{"GET /api/v1/search: the record's words", "/api/v1/search", search},
		{"GET /api/v2/search-results: the record's words", "/api/v2/search-results", search},
		{"POST /api/v1/issues/{key}/handoffs/{phase}: body", "/api/v1", handoff},
		{"POST /api/v2/issues/{key}/handoffs: body", "/api/v2", handoff},
	} {
		t.Run(entry.name, func(t *testing.T) { entry.write(t, entry.at) })
	}
}
