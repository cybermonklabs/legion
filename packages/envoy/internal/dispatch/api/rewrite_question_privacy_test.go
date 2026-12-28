package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAQuestionForARewriteIsReadByThoseWhoReadItsAskAndItsSession: Dispatch's question to the writer of an ask repeats
// the ask's words in the writer's conversation. While both projects are public every full member reads it, and once
// either one is private only its readers do.
func TestAQuestionForARewriteIsReadByThoseWhoReadItsAskAndItsSession(t *testing.T) {
	t.Parallel()
	const askProject, sessionProject = "RWD", "TALK"
	for _, test := range []struct {
		name, private string
		storedBefore  bool
	}{
		{name: "the ask is private", private: askProject},
		{name: "the session is private", private: sessionProject},
		{name: "the ask of a question from before this release is private", private: askProject, storedBefore: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newRewriteRig(t, []string{"btw"})
			for _, person := range []string{"alice", "bob"} {
				seedMember(t, rig.database, rig.served.deps, person, "full", "")
			}
			requireTaken(t, "create the session's project", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects",
				map[string]any{"key": sessionProject, "name": sessionProject}, "alice"), http.StatusCreated)
			seedExec(t, rig.database, "the writer's session", `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, $2, true)`,
				askWriter, sessionProject)
			ask := rig.ask("Does the heliotrope build ship before its test passes?")
			rig.rewrite(ask)
			question := rig.sideQuestionOf(ask)
			if test.storedBefore {
				storetest.AsReleased(t, rig.database)
				storetest.AsFilled(t, rig.database)
			}

			for _, login := range []string{"alice", "bob"} {
				requireSideQuestionRead(t, rig, login, question, true)
			}
			accessWrite(t, rig.database, "make "+test.private+" private", func(tx pgx.Tx) error {
				by := model.BrowserActor("alice")
				if _, _, err := access.SetOwner(t.Context(), tx, rig.served.deps.Events, test.private, "alice", by); err != nil {
					return err
				}
				_, _, err := access.SetVisibility(t.Context(), tx, rig.served.deps.Events, test.private, model.ProjectPrivate, by, noWaitRestriction)
				return err
			})
			requireSideQuestionRead(t, rig, "alice", question, true)
			requireSideQuestionRead(t, rig, "bob", question, false)
		})
	}
}

// requireSideQuestionRead reads the message, its conversation and the stored copies of it as login.
func requireSideQuestionRead(t *testing.T, rig *rewriteRig, login, question string, reads bool) {
	t.Helper()
	get := func(path string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		answer, missing := get(version+"/messages/"+question), get(version+"/messages/"+missingComment)
		if reads {
			if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), "heliotrope") {
				t.Errorf("%s: GET %s/messages answers %d %s, want the question", login, version, answer.Code, answer.Body)
			}
		} else if want := strings.ReplaceAll(missing.Body.String(), missingComment, question); answer.Code != missing.Code || answer.Body.String() != want {
			t.Errorf("%s: GET %s/messages answers %d %s, want the answer for a message that does not exist, %d %s",
				login, version, answer.Code, answer.Body, missing.Code, want)
		}
	}
	for _, path := range []string{"/api/v1/agents/" + askWriter + "/messages", "/api/v2/agents/" + askWriter + "/messages"} {
		if answer := get(path); strings.Contains(answer.Body.String(), question) != reads {
			t.Errorf("%s: GET %s answers %d %s, want the question in it: %t", login, path, answer.Code, answer.Body, reads)
		}
	}
	ctx, _ := storetest.WithOwnRequestStatements(rig.served.requestContext(withRequestViewer(t.Context(), model.BrowserActor(login))))
	for _, stored := range []struct{ copies, statement string }{
		{"events", `select exists (select from events where type like 'message.%' and coalesce(payload->>'message_id', payload->>'id') = $1)`},
		{"deliveries", `select exists (select from message_deliveries where message_id::text = $1)`},
	} {
		var found bool
		if err := rig.served.deps.Store.Pool.QueryRow(ctx, stored.statement, question).Scan(&found); err != nil || found != reads {
			t.Errorf("%s finds the question's %s: %t, %v; want %t", login, stored.copies, found, err, reads)
		}
	}
}
