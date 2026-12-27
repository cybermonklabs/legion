package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestALimitedMemberReadsARowOfNoProjectOnlyAsItsParty(t *testing.T) {
	listener := newRoleRouteListener(t)
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.server.URL})
	const session = "session-of-no-project"
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	seedMember(t, rig.database, rig.deps, "dave", "full", "")
	seedExec(t, rig.database, "a session of no project and no person", `insert into agent_sessions (id) values ($1)`, session)
	type message struct{ id, person, words string }
	var messages []message
	for _, person := range []string{"alice", "bob"} {
		words := person + "'s own direct words."
		id := createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/agents/"+session+"/messages",
			map[string]any{"body": words, "delivery": "btw"}, person))
		messages = append(messages, message{id: id, person: person, words: words})
	}
	for _, person := range []string{"alice", "bob"} {
		seedMember(t, rig.database, rig.deps, person, "restricted", "")
	}
	for index, stored := range messages {
		var project *string
		var owner string
		var parties []string
		if err := rig.database.Pool.QueryRow(t.Context(), `select project_key, owner, parties from messages where id = $1`, stored.id).Scan(&project, &owner, &parties); err != nil {
			t.Fatal(err)
		}
		if project != nil || owner != "person:"+stored.person || !slices.Equal(parties, []string{"person:" + stored.person}) {
			t.Fatalf("%s's message: project=%v owner=%q parties=%v; want its writer as its only person party", stored.person, project, owner, parties)
		}
		other := messages[1-index].person
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/messages/" + stored.id
			for _, reader := range []string{stored.person, "dave"} {
				read := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, reader)
				requireTaken(t, reader+" reads "+stored.person+"'s message", read, http.StatusOK)
				if !strings.Contains(read.Body.String(), stored.words) {
					t.Errorf("%s's message as %s lacks its words: %s", stored.person, reader, read.Body)
				}
			}
			hidden := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, other)
			if hidden.Code != http.StatusNotFound || strings.Contains(hidden.Body.String(), stored.words) {
				t.Errorf("%s reads %s's message: %d %s", other, stored.person, hidden.Code, hidden.Body)
			}
		}
	}
}

func TestASessionNameDoesNotGrantAnotherPersonsDirectWords(t *testing.T) {
	listener := newRoleRouteListener(t)
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.server.URL})
	const session = "shared-direct-session"
	const words = "Alice's own direct words."
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	seedExec(t, rig.database, "the session used by different people", `insert into agent_sessions (id, person) values ($1, null)`, session)
	id := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/agents/"+session+"/messages", map[string]any{"body": words, "delivery": "btw"}))
	seedMember(t, rig.database, rig.deps, "alice", "restricted", "")
	seedMember(t, rig.database, rig.deps, "bob", "restricted", "")
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/messages/" + id + "?session=" + session
		inside := rig.asPerson(t, http.MethodGet, path, nil)
		requireTaken(t, "the person party reads their direct words", inside, http.StatusOK)
		if !strings.Contains(inside.Body.String(), words) {
			t.Fatalf("the writer's direct read lacks its words: %s", inside.Body)
		}
		hidden := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
		if hidden.Code != http.StatusNotFound || strings.Contains(hidden.Body.String(), words) {
			t.Errorf("another person naming the same session: %d %s", hidden.Code, hidden.Body)
		}
	}
	answer := personScopedTokenAnswer(rig.caller.jkt)
	answer.Session, answer.Person = session, "bob"
	const token = "another-person-of-the-same-session"
	rig.broker.Says(token, answer)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/messages/" + id + "?session=" + session
		hidden := rig.send(t, token, http.MethodGet, path, nil)
		if hidden.Code != http.StatusNotFound || strings.Contains(hidden.Body.String(), words) {
			t.Errorf("another credential proving the same session: %d %s", hidden.Code, hidden.Body)
		}
	}
}

func TestConversationBroadcastsUseTheirWritersProtection(t *testing.T) {
	const session = "broadcast-recipient"
	const words = "A broadcast held to the private project."
	const writerPerson = "writer@example.com"
	listener := newQueueingListener(t, map[string]fakeSession{
		session: {title: session, capabilities: []string{"btw"}},
	})
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.url})
	seedMember(t, rig.database, rig.deps, writerPerson, "restricted", privateTestProject)
	storetest.CompleteSessionHistory(t, rig.database)
	seedExec(t, rig.database, "the broadcast recipient", `insert into agent_sessions (id, person) values ($1, $2)`, session, writerPerson)
	minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "private broadcast", "scopes": []string{model.ScopePerson}, "projects": []string{privateTestProject},
	}, writerPerson)
	requireTaken(t, "mint the broadcast writer", minted, http.StatusCreated)
	writer := decodeBody[agentTokenResponse](t, minted).Token
	created := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/broadcasts", map[string]any{
		"body": words, "delivery": "btw", "session_ids": []string{session},
	}, writer)
	id := createdID(t, created)
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/broadcasts/" + id
		inside := rig.asPerson(t, http.MethodGet, path, nil)
		requireTaken(t, "member reads the private broadcast", inside, http.StatusOK)
		if !strings.Contains(inside.Body.String(), words) {
			t.Fatalf("private broadcast read lacks its words: %s", inside.Body)
		}
		hidden := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
		if hidden.Code != http.StatusNotFound || strings.Contains(hidden.Body.String(), words) {
			t.Errorf("outsider reads private broadcast: %d %s", hidden.Code, hidden.Body)
		}
		listed := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/broadcasts", nil, "bob")
		requireTaken(t, "outsider lists visible broadcasts", listed, http.StatusOK)
		if strings.Contains(listed.Body.String(), words) || strings.Contains(listed.Body.String(), id) {
			t.Errorf("broadcast list disclosed private content: %s", listed.Body)
		}
	}
}
