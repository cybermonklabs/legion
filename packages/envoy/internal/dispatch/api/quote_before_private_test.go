package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAQuoteTakenWhileItsSourceWasPublicIsHiddenWithIt: a reply keeps the project of the message that it quotes by its
// name. So once that project turns private, an outsider reads neither, though no row of the two messages changes.
func TestAQuoteTakenWhileItsSourceWasPublicIsHiddenWithIt(t *testing.T) {
	t.Parallel()
	listener := newRoleRouteListener(t)
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.server.URL})
	const recipient, writerPerson = "recipient-of-an-early-quote", "writer@example.com"
	seedExec(t, rig.database, "the recipient's public home", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, 'alice')`, recipient, brokerTestProject)
	seedMember(t, rig.database, rig.deps, writerPerson, "restricted", privateTestProject)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "early quote writer", "scopes": []string{model.ScopePerson}, "projects": []string{privateTestProject},
	}, writerPerson)
	requireTaken(t, "mint the writer's credential", minted, http.StatusCreated)
	path := "/api/v1/agents/" + recipient + "/messages"
	source := createdID(t, agentRequest(t, rig.handler, http.MethodPost, path,
		map[string]any{"body": "The launch password is violet.", "delivery": "btw"}, decodeBody[agentTokenResponse](t, minted).Token))
	reply := createdID(t, rig.asPerson(t, http.MethodPost, path, map[string]any{
		"body": "Keep the quoted plan.", "delivery": "btw", "in_reply_to": source, "in_reply_to_block": "b1", "quote": "violet",
	}))
	awaitBackgroundWrites(t, rig.served)

	reads := func(when string, message string, check func(what string, inside *httptest.ResponseRecorder, outside func(string) *httptest.ResponseRecorder)) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			get := func(id, login string) *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/messages/"+id, nil, login)
			}
			check(when+" on "+version+", "+message, get(message, brokerTestPerson),
				func(id string) *httptest.ResponseRecorder { return get(id, "bob") })
		}
	}
	stored := func() string {
		t.Helper()
		var rows string
		if err := rig.database.Pool.QueryRow(t.Context(), `select jsonb_agg(to_jsonb(m) order by m.id)::text from messages m
			where m.id::text = any($1)`, []string{source, reply}).Scan(&rows); err != nil {
			t.Fatalf("read the two messages as they are stored: %v", err)
		}
		return rows
	}

	for _, message := range []string{source, reply} {
		reads("while the project is public", message, func(what string, inside *httptest.ResponseRecorder, outside func(string) *httptest.ResponseRecorder) {
			requireTaken(t, what+" for its member", inside, http.StatusOK)
			requireTaken(t, what+" for an outsider", outside(message), http.StatusOK)
		})
	}
	before := stored()
	rig.makePrivate(t)
	awaitBackgroundWrites(t, rig.served)
	if after := stored(); after != before {
		t.Errorf("the project's change wrote the messages: %s\nand before %s", after, before)
	}
	for _, message := range []string{source, reply} {
		reads("once the project is private", message, func(what string, inside *httptest.ResponseRecorder, outside func(string) *httptest.ResponseRecorder) {
			requireTaken(t, what+" for its member", inside, http.StatusOK)
			requireAnsweredAsMissing(t, what+" for an outsider", message, outside)
		})
	}
}
