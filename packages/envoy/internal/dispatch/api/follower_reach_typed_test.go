package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func TestTypedAskBlockFollowsOnlyWithTheOriginalWritersReach(t *testing.T) {
	const proved = "ses_ae1200000001"
	const absent = "ses_ae1200000002"
	const unread = "ses_ae1200000003"
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, "/v1/legion/agents/sessions/"); r.Method == http.MethodGet && ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "unknown legion agent " + id})
			return
		}
		if r.Method != http.MethodGet || r.URL.Query().Get("view") != "dispatch_reach" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/registry/" + proved:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"session_id": proved, "projects": []string{}, "roles": []string{},
				"revision": "proof-a", "topics": []string{}, "interest_revision": 17,
			})
		case "/v1/registry/" + absent:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"code": "dispatch_reach_not_found", "error": "no session registration found",
			})
		case "/v1/registry/" + unread:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(listener.Close)
	rig := newBrokerTokenRigOn(t, testServerOptions{envoyURL: listener.URL, settle: time.Hour})
	documents := rig.deps.Docs.(*docs.Service)
	project := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": brokerTestProject, "name": "Typed ask follower controls",
	})
	if project.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", project.Code, project.Body.String())
	}
	caller := newBrokerCaller(t)
	for _, registration := range []struct {
		name      string
		session   string
		bodyClaim bool
		want      int
	}{
		{name: "proved", session: proved, want: 1},
		{name: "absent", session: absent, want: 0},
		{name: "unread", session: unread, want: 0},
		{name: "body_claim_to_proved_session", session: proved, bodyClaim: true, want: 0},
	} {
		t.Run(registration.name, func(t *testing.T) {
			issue := seedAutomaticFollowIssue(t, rig, "typed block "+registration.name)
			blockID := "written-decision-" + strings.ReplaceAll(registration.name, "_", "-")
			const question = "Which route will carry the release?"
			path := "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/edits"
			insert := func(markdown string) map[string]any {
				return map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}}}
			}
			body := insert(":::ask{#" + blockID + " urgency=\"high\" multiple=\"false\"}\n" + question + "\n:::\n")
			var opened *httptest.ResponseRecorder
			if registration.bodyClaim {
				body["actor"] = map[string]any{"kind": "session", "id": registration.session, "proven": true}
				opened = sessionRequest(t, rig.handler, http.MethodPost, path, body)
			} else {
				editor := liveNamedToken(caller.jkt)
				editor.Session = registration.session
				token := "typed-block-" + registration.name
				rig.broker.Says(token, editor)
				opened = rig.serve(caller.presenting(t, http.MethodPost, path, token, body))
			}
			if opened.Code != http.StatusOK {
				t.Fatalf("insert typed ask: status=%d body=%s", opened.Code, opened.Body.String())
			}
			later := rig.asPerson(t, http.MethodPost, path, insert("The release notes mention this decision.\n"))
			if later.Code != http.StatusOK {
				t.Fatalf("later edit as the signed-in person: status=%d body=%s", later.Code, later.Body.String())
			}
			var before int
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select count(*) from asks where block_artifact_id = $1::uuid and block_id = $2`,
				issue.PrimaryArtifactID, blockID).Scan(&before); err != nil || before != 0 {
				t.Fatalf("typed ask rows before settlement = %d (%v), want zero", before, err)
			}

			documents.SettleNow(issue.PrimaryArtifactID)
			awaitIndexedAskBlock(t, rig.handler, issue.PrimaryArtifactID, blockID, question)
			askID := blockAskID(t, rig.handler, issue.Key, blockID)
			eventID := automaticFollowEvent(t, rig.database, "ask.opened", askID, registration.session)
			var provedWriter bool
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select coalesce((actor->>'proven')::boolean, false) from events where id = $1`,
				eventID).Scan(&provedWriter); err != nil || provedWriter == registration.bodyClaim {
				t.Fatalf("committed ask writer proof = %t (%v), want %t", provedWriter, err, !registration.bodyClaim)
			}
			assertAutomaticFollow(t, rig.database, askID, registration.session, eventID, registration.want)
		})
	}
}
