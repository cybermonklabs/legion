package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestConversationPostsBelongToTheirOwnWritingPerson(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{files: filestest.NewMemory()})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	file := uploadConversationFile(t, rig, "alice", "party-notes.txt", "A file that is not a project's.")
	type post struct {
		kind, id, person, words string
	}
	var posts []post
	for _, person := range []string{"alice", "bob"} {
		for _, kind := range []string{"comments", "asks"} {
			words := person + "'s own conversation " + kind
			body := map[string]any{"body": words}
			if kind == "asks" {
				body = map[string]any{"question": words + "?"}
			}
			created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+file.Artifact.ID+"/"+kind, body, person)
			posts = append(posts, post{kind: kind, id: createdID(t, created), person: person, words: words})
		}
	}
	for _, person := range []string{"alice", "bob"} {
		seedMember(t, rig.database, rig.deps, person, "restricted", "")
	}
	for _, stored := range posts {
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/" + stored.kind + "/" + stored.id
			inside := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, stored.person)
			requireTaken(t, "the writing person reads their post", inside, http.StatusOK)
			if !strings.Contains(inside.Body.String(), stored.words) {
				t.Errorf("%s's own post lacks its words: %s", stored.person, inside.Body)
			}
			other := "alice"
			if stored.person == other {
				other = "bob"
			}
			hidden := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, other)
			if hidden.Code != http.StatusNotFound || strings.Contains(hidden.Body.String(), stored.words) {
				t.Errorf("%s reads %s's post: %d %s", other, stored.person, hidden.Code, hidden.Body)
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
	listener := newRoleRouteListener(t)
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.server.URL})
	const session = "broadcast-recipient"
	const words = "A broadcast held to the private project."
	seedExec(t, rig.database, "the broadcast recipient", `insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, $2, true, 'alice')`, session, brokerTestProject)
	seedMember(t, rig.database, rig.deps, "alice", "restricted", privateTestProject)
	minted := rig.asPerson(t, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "private broadcast", "scopes": []string{model.ScopePerson}, "projects": []string{privateTestProject},
	})
	requireTaken(t, "mint the broadcast writer", minted, http.StatusCreated)
	writer := decodeBody[agentTokenResponse](t, minted).Token
	created := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/broadcasts", map[string]any{
		"body": words, "delivery": "btw", "session_ids": []string{session},
	}, writer)
	id := createdID(t, created)
	seedMember(t, rig.database, rig.deps, "alice", "full", "")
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
