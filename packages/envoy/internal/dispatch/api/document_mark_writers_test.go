package api

import (
	"bytes"
	"net/http"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestAnOpenDocumentNamesNoAgentWhoWroteBesideIt reads what every open editor receives, the marks in the text and the
// record beside each comment. All readers get the same bytes, so nothing in them can be hidden from one of them.
func TestAnOpenDocumentNamesNoAgentWhoWroteBesideIt(t *testing.T) {
	t.Parallel()
	handler, _, deps := newTestServer(t, testServerOptions{browserPeers: true})
	issue := createInteractionIssue(t, handler, "TEST", "Two kinds of writers", "The quick brown fox")
	path := "/api/v1/issues/" + issue.Key
	const person, agent = "user:alice", "unknown"
	byPerson := func(route string, body map[string]any) string {
		t.Helper()
		return createdID(t, dispatchRequest(t, handler, http.MethodPost, path+route, body, "alice"))
	}
	byAgent := func(route string, body map[string]any) string {
		t.Helper()
		body["actor"] = sessionActor()
		return createdID(t, sessionRequest(t, handler, http.MethodPost, path+route, body))
	}
	quote := func(word string) map[string]any { return map[string]any{"artifact": "spec", "quote": word} }

	agentsComment := byAgent("/comments", map[string]any{"body": "Which brown?", "anchor": quote("brown")})
	byPerson("/comments", map[string]any{"body": "This one.", "reply_to": agentsComment})
	personsComment := byPerson("/comments", map[string]any{"body": "How quick?", "anchor": quote("quick")})
	byAgent("/comments", map[string]any{"body": "Very.", "reply_to": personsComment})
	agentsSuggestion := byAgent("/comments", map[string]any{
		"body": "Another animal.", "anchor": quote("fox"), "suggestion": map[string]string{"replace_with": "cat"},
	})
	agentsAsk := byAgent("/asks", map[string]any{"question": "Which one?", "anchor": quote("The")})

	peer := connectBrowserPeer(t, deps.Docs.(*docs.Service), issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.close)
	tree, err := pmdoc.Read(peer.doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatal(err)
	}
	for _, mark := range []struct {
		name   string
		kind   docs.MarkKind
		id, by string
		// replies is nil where no record stands beside the mark.
		replies []string
	}{
		{"an agent's comment", docs.MarkComment, agentsComment, agent, []string{person}},
		{"a person's comment", docs.MarkComment, personsComment, person, []string{agent}},
		{"an agent's suggestion", docs.MarkSuggestion, agentsSuggestion, agent, []string{}},
		{"an agent's question", docs.MarkAsk, agentsAsk, agent, nil},
	} {
		attrs, found := pmdoc.FindMarkAttrs(tree, string(mark.kind), mark.id)
		if !found || attrs.By().Value() != mark.by {
			t.Errorf("the mark of %s: found %t, by %q, want by %q", mark.name, found, attrs.By().Value(), mark.by)
		}
		if mark.replies == nil {
			continue
		}
		value, _ := peer.doc.GetMap("marks").Get(mark.id)
		record, _ := value.(map[string]any)
		replies, _ := record["replies"].([]any)
		if record["by"] != mark.by || len(replies) != len(mark.replies) {
			t.Errorf("the record of %s = %#v, want it by %q with %d replies", mark.name, record, mark.by, len(mark.replies))
			continue
		}
		for index, by := range mark.replies {
			if reply, _ := replies[index].(map[string]any); reply["by"] != by {
				t.Errorf("reply %d to %s = %#v, want it by %q", index, mark.name, reply, by)
			}
		}
	}

	// The page of an old version marks one comment itself and takes its writer from this answer.
	listed := dispatchRequest(t, handler, http.MethodGet, path+"/comments?artifact="+issue.PrimaryArtifactID, nil, "alice")
	requireTaken(t, "list the document's comments", listed, http.StatusOK)
	comments := decodeBody[[]model.Comment](t, listed)
	id := sessionActor()["id"].(string)
	for _, comment := range []string{agentsComment, agentsSuggestion} {
		if !slices.ContainsFunc(comments, func(listed model.Comment) bool {
			return listed.ID == comment && listed.Author.Kind == "session" && listed.Author.ID == id
		}) {
			t.Errorf("the comment %s does not name its writer %s to a reader who sees the agent: %s", comment, id, listed.Body)
		}
	}

	sent := crdt.EncodeStateAsUpdateV1(peer.doc, nil)
	if !bytes.Contains(sent, []byte(person)) {
		t.Error("the document's bytes do not hold the person's id, so the search in them proves nothing")
	}
	if bytes.Contains(sent, []byte(id)) {
		t.Errorf("the document's bytes hold the agent's id %s", id)
	}
}
