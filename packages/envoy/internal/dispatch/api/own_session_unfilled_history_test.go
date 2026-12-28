package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	ownSessionOfAlice = "00000000-0000-4000-8000-0000000a11ce"
	ownSessionOfDave  = "00000000-0000-4000-8000-0000000da7e0"
	ownSessionOfNoOne = "00000000-0000-4000-8000-00000000dead"
	ownSessionProject = "OWN"
)

type ownSessionWorld struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	file     string
}

// newOwnSessionWorld is a deployment whose projects are all public, with a session of no project
// for each of alice and dave: each used theirs with a personal token, wrote to it and gave it a
// file, and the listener lists both.
func newOwnSessionWorld(t *testing.T) ownSessionWorld {
	t.Helper()
	transcripts := agentstream.NewMemory()
	listener, _ := newBroadcastListener(t, `[{"session_id":"`+ownSessionOfAlice+`","title":"Alice's session","state":"live","last_seen":2},`+
		`{"session_id":"`+ownSessionOfDave+`","title":"Dave's session","state":"live","last_seen":1}]`)
	handler, database, deps := newTestServer(t, testServerOptions{envoyURL: listener.URL, agentStream: transcripts})
	issue := createPlainIssue(t, handler, ownSessionProject)
	var file string
	for _, own := range []struct{ person, session string }{{"alice", ownSessionOfAlice}, {"dave", ownSessionOfDave}} {
		token := mintPersonalToken(t, handler, own.person, "own session", nil).Token
		requireTaken(t, own.person+" uses the session", agentRequest(t, handler, http.MethodPut,
			"/api/v1/me/issues/"+issue+"/state?session="+own.session, map[string]any{"pinned": true}, token), http.StatusOK)
		requireTaken(t, own.person+" writes to the session", postAgentMessage(t, handler, own.session,
			map[string]any{"body": "Direct words to the session.", "delivery": "btw"}, own.person), http.StatusCreated)
		uploaded := multipartRequest(t, handler, "/api/v1/agents/"+own.session+"/artifacts",
			map[string]string{"name": "note.txt"}, "note.txt", "text/plain", []byte("The words of the file."), own.person)
		requireTaken(t, own.person+" gives the session a file", uploaded, http.StatusCreated)
		file = decodeBody[artifactUploadResponse](t, uploaded).Artifact.Slug
		transcripts.SetResponder(own.session, true)
		transcripts.SetHistory(own.session, "cursor", agentstream.Frame(
			`{"v":1,"kind":"history","session_id":"`+own.session+`","frames":[{"text":"The words of the transcript."}]}`))
	}
	return ownSessionWorld{handler: handler, database: database, deps: deps, file: file}
}

type ownSessionRead struct{ path, shows string }

// reads are the GET routes that list session or open it, each with text that its answer holds only
// where the caller reads the session.
func (world ownSessionWorld) reads(session string) []ownSessionRead {
	var reads []ownSessionRead
	for _, version := range []string{"/api/v1", "/api/v2"} {
		one := version + "/agents/" + session
		reads = append(reads,
			ownSessionRead{version + "/agents", session},
			ownSessionRead{one + "/messages", "Direct words to the session."},
			ownSessionRead{one + "/artifacts", "note.txt"},
			ownSessionRead{one + "/stream/history?before=cursor", "The words of the transcript."},
		)
	}
	return append(reads,
		ownSessionRead{"/api/v1/agents/known?id=" + session, session},
		ownSessionRead{"/api/v2/known-sessions?id=" + session, session},
		ownSessionRead{"/api/v2/agents/states?id=" + session, session},
		ownSessionRead{"/api/v1/agents/" + session + "/artifacts/" + world.file, "note.txt"},
		ownSessionRead{"/api/v1/agents/" + session + "/artifacts/" + world.file + "/versions/1", "The words of the file."},
	)
}

// TestAFullMemberReadsASessionOfNoProjectWhileNoSessionHistoryIsComplete covers the state that the
// migrations leave: no session's person counts as its reader. A full member reads a session of no
// project as with no policy, their own and another's, whether or not somebody is limited. A
// limited member does not read even their own, and reads it once the history is complete, which
// shows that the empty record is what hides it.
func TestAFullMemberReadsASessionOfNoProjectWhileNoSessionHistoryIsComplete(t *testing.T) {
	t.Parallel()
	world := newOwnSessionWorld(t)
	wantSessionUse(t, world.database, ownSessionOfAlice, "", "", "alice")
	wantSessionUse(t, world.database, ownSessionOfDave, "", "", "dave")
	var complete int
	if err := world.database.Pool.QueryRow(t.Context(), `select count(*) from session_history_complete`).Scan(&complete); err != nil || complete != 0 {
		t.Fatalf("the history of the sessions is complete in %d rows (%v), want none", complete, err)
	}
	pair := newAllPublicPairOn(t, world.deps, world.database)
	tx, err := pair.request.served.deps.Store.Pool.Begin(store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true}))
	if err != nil {
		t.Fatal(err)
	}
	var role string
	if err := tx.QueryRow(t.Context(), `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("a request reads as %q (%v), want %q", role, err, store.RequestRole)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}

	requireFullMembersRead := func(when string) {
		t.Helper()
		for _, reader := range []string{"alice", "bob"} {
			for _, read := range world.reads(ownSessionOfAlice) {
				answer := pair.request.serve(t, newDispatchRequest(t, http.MethodGet, read.path, nil, reader))
				if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), read.shows) {
					t.Errorf("%s: %s reads %s: %d %s, want %q in it", when, reader, read.path, answer.Code, cutBody(answer.Body.String()), read.shows)
				}
				without := pair.owner.serve(t, newDispatchRequest(t, http.MethodGet, read.path, nil, reader))
				if difference := allPublicDifference(answer, without, nil); difference != "" {
					t.Errorf("%s: %s reads %s: %s", when, reader, read.path, difference)
				}
			}
		}
	}
	requireFullMembersRead("nobody is limited")

	seedMember(t, world.database, world.deps, "dave", "restricted", ownSessionProject)
	requireFullMembersRead("dave is limited")
	missing := world.reads(ownSessionOfNoOne)
	for index, read := range world.reads(ownSessionOfDave) {
		hidden := pair.request.serve(t, newDispatchRequest(t, http.MethodGet, read.path, nil, "dave"))
		absent := pair.request.serve(t, newDispatchRequest(t, http.MethodGet, missing[index].path, nil, "dave"))
		if want := strings.ReplaceAll(absent.Body.String(), ownSessionOfNoOne, ownSessionOfDave); hidden.Code != absent.Code || hidden.Body.String() != want {
			t.Errorf("limited dave reads %s of his own session: %d %s, want the answer of a session that does not exist, %d %s",
				read.path, hidden.Code, cutBody(hidden.Body.String()), absent.Code, cutBody(want))
		}
	}

	storetest.CompleteSessionHistory(t, world.database)
	for _, read := range world.reads(ownSessionOfDave) {
		answer := pair.request.serve(t, newDispatchRequest(t, http.MethodGet, read.path, nil, "dave"))
		if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), read.shows) {
			t.Errorf("limited dave reads %s once the history is complete: %d %s, want %q in it", read.path, answer.Code, cutBody(answer.Body.String()), read.shows)
		}
	}
}
