package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestALimitedMemberReadsARowOfNoProjectOnlyAsItsParty(t *testing.T) {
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
	legacy := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/artifacts/"+file.Artifact.ID+"/comments", map[string]any{"body": "An unfilled legacy comment."}))
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `alter table comments disable trigger zz_row_security_stamp`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `update comments set project_key = null, owner = null, parties = null,
		target_project_keys = null, target_owner_required = null, target_parties = null where id = $1`, legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `alter table comments enable trigger zz_row_security_stamp`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	seedMember(t, rig.database, rig.deps, "dave", "full", "")
	for _, person := range []string{"alice", "bob"} {
		seedMember(t, rig.database, rig.deps, person, "restricted", "")
	}
	for _, stored := range posts {
		var project *string
		var owner string
		var parties []string
		query := `select project_key, owner, parties from comments where id = $1`
		if stored.kind == "asks" {
			query = `select project_key, owner, parties from asks where id = $1`
		}
		if err := rig.database.Pool.QueryRow(t.Context(), query, stored.id).Scan(&project, &owner, &parties); err != nil {
			t.Fatal(err)
		}
		if project != nil || owner != "person:"+stored.person || len(parties) != 1 || parties[0] != "person:"+stored.person {
			t.Fatalf("%s %s project=%v owner=%q parties=%v; want its writer as its only person party", stored.kind, stored.id, project, owner, parties)
		}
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
	for _, person := range []string{"alice", "bob", "dave"} {
		ctx := store.WithViewer(t.Context(), store.Viewer{Person: person, Open: person == "dave"})
		var role string
		var count int
		if err := rig.served.deps.Store.Pool.QueryRow(ctx, `select current_user::text, (select count(*) from comments where id = $1)`, legacy).Scan(&role, &count); err != nil {
			t.Fatal(err)
		}
		want := 0
		status := http.StatusNotFound
		if person == "dave" {
			want, status = 1, http.StatusOK
		}
		if role != store.RequestRole || count != want {
			t.Errorf("comments unfilled-key arm for %s: role=%q rows=%d; want dispatch_app rows=%d", person, role, count, want)
		}
		for _, version := range []string{"v1", "v2"} {
			response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/comments/"+legacy, nil, person)
			requireTaken(t, "only a full member reads the unfilled legacy row", response, status)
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
