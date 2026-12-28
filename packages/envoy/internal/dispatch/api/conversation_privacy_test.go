package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAReplyThatQuotesAPrivateMessageIsHiddenOutsideItsProject(t *testing.T) {
	listener := newRoleRouteListener(t)
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.server.URL})
	const recipient = "quote-recipient"
	listener.holdTo(recipient, privateTestProject)
	const sourceWords = "The private launch password is violet."
	const answerWords = "Keep the quoted launch plan private."
	seedExec(t, rig.database, "the recipient's public home", `insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, $2, true, 'alice')`, recipient, brokerTestProject)
	const writerPerson = "writer@example.com"
	seedMember(t, rig.database, rig.deps, writerPerson, "restricted", privateTestProject)
	minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "private quote writer", "scopes": []string{model.ScopePerson}, "projects": []string{privateTestProject},
	}, writerPerson)
	requireTaken(t, "mint the private writer credential", minted, http.StatusCreated)
	writer := decodeBody[agentTokenResponse](t, minted).Token
	path := "/api/v1/agents/" + recipient + "/messages"
	source := createdID(t, agentRequest(t, rig.handler, http.MethodPost, path, map[string]any{
		"body": sourceWords, "delivery": "btw",
	}, writer))
	seedMember(t, rig.database, rig.deps, "alice", "full", "")
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	reply := createdID(t, rig.asPerson(t, http.MethodPost, path, map[string]any{
		"body": answerWords, "delivery": "btw", "in_reply_to": source,
		"in_reply_to_block": "b1", "quote": "violet",
	}))
	for _, reader := range []struct {
		person   string
		projects []string
		visible  bool
	}{
		{"alice", []string{brokerTestProject, privateTestProject}, true},
		{"bob", []string{brokerTestProject}, false},
	} {
		ctx := store.WithViewer(t.Context(), store.Viewer{Person: reader.person, Open: true, Sees: reader.projects})
		var role string
		var messages, deliveries, events int
		if err := rig.served.deps.Store.Pool.QueryRow(ctx, `
			select current_user::text,
			       (select count(*) from messages where id = $1::text::uuid),
			       (select count(*) from message_deliveries where message_id = $1::text::uuid),
			       (select count(*) from events where payload->>'id' = $1::text)
		`, reply).Scan(&role, &messages, &deliveries, &events); err != nil {
			t.Fatalf("read quoted rows under the request role: %v", err)
		}
		if role != store.RequestRole || (messages > 0) != reader.visible ||
			(deliveries > 0) != reader.visible || (events > 0) != reader.visible {
			t.Errorf("%s's raw quoted rows: role=%s messages=%d deliveries=%d events=%d, want visible=%t",
				reader.person, role, messages, deliveries, events, reader.visible)
		}
	}
	outside := func(method, path string, body any) *httptest.ResponseRecorder {
		return rig.serve(withPerson(brokerRequest(t, method, path, body, "", ""), "bob"))
	}
	for _, version := range []string{"v1", "v2"} {
		readPath := "/api/" + version + "/messages/" + reply
		inside := rig.asPerson(t, http.MethodGet, readPath, nil)
		requireTaken(t, "member reading the quoted reply", inside, http.StatusOK)
		if !strings.Contains(inside.Body.String(), answerWords) {
			t.Fatalf("member reply read lacks its body: %s", inside.Body)
		}
		requireQuoted(t, "member reading the quoted reply", inside.Body.Bytes(), reply, quoting("violet", 0))
		hidden := outside(http.MethodGet, readPath, nil)
		missing := outside(http.MethodGet, "/api/"+version+"/messages/"+missingResult, nil)
		if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != strings.ReplaceAll(missing.Body.String(), missingResult, reply) || strings.Contains(hidden.Body.String(), source) {
			t.Errorf("hidden reply = %d %s; missing = %d %s", hidden.Code, hidden.Body, missing.Code, missing.Body)
		}
		feedPath := "/api/v1/events/log"
		if version == "v2" {
			feedPath = "/api/v2/events"
		}
		inside = rig.asPerson(t, http.MethodGet, feedPath, nil)
		requireTaken(t, "member reading the quoted reply's event", inside, http.StatusOK)
		if !strings.Contains(inside.Body.String(), reply) || !strings.Contains(inside.Body.String(), answerWords) || !strings.Contains(inside.Body.String(), sourceWords) {
			t.Fatalf("member event log lacks the quoted conversation: %s", inside.Body)
		}
		hidden = outside(http.MethodGet, feedPath, nil)
		requireTaken(t, "outsider reading the event log", hidden, http.StatusOK)
		for _, secret := range []string{source, reply, sourceWords, answerWords, "violet"} {
			if strings.Contains(hidden.Body.String(), secret) {
				t.Errorf("outsider event log disclosed %q: %s", secret, hidden.Body)
			}
		}
		deliveryPath := "/api/" + version + "/messages/" + reply + "/deliveries"
		body := map[string]any{"delivery": "btw"}
		requireTaken(t, "member retrying the quoted reply's delivery", rig.asPerson(t, http.MethodPost, deliveryPath, body), http.StatusCreated)
		hidden = outside(http.MethodPost, deliveryPath, body)
		missing = outside(http.MethodPost, "/api/"+version+"/messages/"+missingResult+"/deliveries", body)
		if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != strings.ReplaceAll(missing.Body.String(), missingResult, reply) || strings.Contains(hidden.Body.String(), source) {
			t.Errorf("hidden delivery = %d %s; missing = %d %s", hidden.Code, hidden.Body, missing.Code, missing.Body)
		}
	}
}
