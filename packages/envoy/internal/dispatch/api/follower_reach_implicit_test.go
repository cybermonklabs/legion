package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAutomaticFollowUsesAProvedActingSession(t *testing.T) {
	const (
		proved = "ses_ae1100000001"
		absent = "ses_ae1100000002"
		unread = "ses_ae1100000003"
	)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, "/v1/legion/agents/sessions/"); ok && r.Method == http.MethodGet {
			WriteJSON(w, http.StatusNotFound, map[string]string{"error": "unknown legion agent " + id})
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
	rig := newBrokerTokenRigOn(t, testServerOptions{envoyURL: listener.URL})
	project := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": brokerTestProject, "name": "Automatic follower controls",
	})
	if project.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", project.Code, project.Body.String())
	}
	caller := newBrokerCaller(t)
	for _, registration := range []struct {
		name    string
		session string
		want    int
	}{
		{name: "proved_public", session: proved, want: 1},
		{name: "absent", session: absent, want: 0},
		{name: "unread", session: unread, want: 0},
	} {
		t.Run(registration.name, func(t *testing.T) {
			token := liveNamedToken(caller.jkt)
			token.Session = registration.session
			tokenName := "implicit-follow-" + registration.name
			rig.broker.Says(tokenName, token)
			post := func(t *testing.T, path string, body any) *httptest.ResponseRecorder {
				t.Helper()
				return rig.serve(caller.presenting(t, http.MethodPost, path, tokenName, body))
			}
			issue := seedAutomaticFollowIssue(t, rig, registration.name)
			issuePath := "/api/v1/issues/" + issue.Key

			t.Run("ordinary_ask", func(t *testing.T) {
				answer := post(t, issuePath+"/asks", map[string]string{"question": "Which database should hold the queue?"})
				if answer.Code != http.StatusCreated {
					t.Fatalf("open ask: status=%d body=%s", answer.Code, answer.Body.String())
				}
				ask := decodeBody[model.Ask](t, answer)
				if ask.ID == "" || ask.State != "open" || ask.Author.ID != registration.session || !ask.Author.Proven {
					t.Fatalf("open ask as the authenticated session: %+v", ask)
				}
				eventID := automaticFollowEvent(t, rig.database, "ask.opened", ask.ID, registration.session)
				assertAutomaticFollow(t, rig.database, ask.ID, registration.session, eventID, registration.want)
			})

			t.Run("reply_normalized_to_ask", func(t *testing.T) {
				askID := seededID(t, rig, "ask", issuePath+"/asks", map[string]string{"question": "What version do we deploy?"})
				parent := seededID(t, rig, "comment", issuePath+"/comments", map[string]string{
					"body": "The deploy has two candidate versions.", "ask_id": askID,
				})
				answer := post(t, issuePath+"/comments", map[string]string{
					"body": "Deploy the first candidate.", "reply_to": parent,
				})
				reply := automaticFollowComment(t, answer, askID, registration.session)
				if reply.Answers == nil || *reply.Answers != parent {
					t.Fatalf("reply answers %v, want comment %s", reply.Answers, parent)
				}
				eventID := automaticFollowEvent(t, rig.database, "comment.created", reply.ID, registration.session)
				assertAutomaticFollow(t, rig.database, askID, registration.session, eventID, registration.want)
				var named bool
				if err := rig.database.Pool.QueryRow(t.Context(), `
					select jsonb_exists(coalesce(payload->'ask_sessions', '[]'::jsonb), $2)
					from events where id = $1`, eventID, registration.session).Scan(&named); err != nil {
					t.Fatal(err)
				}
				if named != (registration.want == 1) {
					t.Errorf("comment.created ask_sessions names %s: %t, want %t", registration.session, named, registration.want == 1)
				}
			})

			t.Run("approval_open", func(t *testing.T) {
				path := "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/approval-requests"
				ask := automaticFollowApproval(t, post(t, path, map[string]string{}), http.StatusCreated)
				if ask.Author.ID != registration.session || !ask.Author.Proven {
					t.Fatalf("approval author = %+v, want the authenticated session %s", ask.Author, registration.session)
				}
				eventID := automaticFollowEvent(t, rig.database, "ask.opened", ask.ID, registration.session)
				assertAutomaticFollow(t, rig.database, ask.ID, registration.session, eventID, registration.want)
			})

			t.Run("approval_renewal", func(t *testing.T) {
				renewed := seedAutomaticFollowIssue(t, rig, registration.name+" renewal")
				path := "/api/v1/artifacts/" + renewed.PrimaryArtifactID + "/approval-requests"
				prior := automaticFollowApproval(t, rig.asPerson(t, http.MethodPost, path, map[string]string{}), http.StatusCreated)
				ask := automaticFollowApproval(t, post(t, path, map[string]string{}), http.StatusOK)
				if ask.ID != prior.ID {
					t.Fatalf("renewed approval = %s, want existing ask %s", ask.ID, prior.ID)
				}
				var events int
				var eventID int64
				if err := rig.database.Pool.QueryRow(t.Context(), `
					select count(*), coalesce(min(id), 0)
					from events where type = 'ask.follower_added'
					and payload->>'ask_id' = $1 and payload->>'session_id' = $2`, ask.ID, registration.session).Scan(&events, &eventID); err != nil {
					t.Fatal(err)
				}
				if events != registration.want {
					t.Errorf("follow-only approval renewal appended %d follower events, want %d", events, registration.want)
				}
				assertAutomaticFollow(t, rig.database, ask.ID, registration.session, eventID, registration.want)
			})

			t.Run("delivered_mention_reply", func(t *testing.T) {
				askID := seededID(t, rig, "ask", issuePath+"/asks", map[string]string{"question": "How long is the release window?"})
				commentID := seededID(t, rig, "comment", issuePath+"/comments", map[string]string{
					"body": "Please confirm the release window.", "ask_id": askID,
				})
				target := "session:" + registration.session
				// The original mention has already been delivered. The listener's registration
				// answer at the time of the reply is independent of that delivery receipt.
				seedExec(t, rig.database, "a previously delivered mention", `
					with mentioned as (
						insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
						values ($1::uuid, $2, 'btw', $3) returning comment_id, target
					)
					insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
					select comment_id, target, 1, 'btw', $3, 'sent' from mentioned`, commentID, target, registration.session)
				answer := post(t, "/api/v1/comments/"+commentID+"/reply", map[string]any{
					"attempt": 1, "target": target, "body": "The window is one hour.",
				})
				reply := automaticFollowComment(t, answer, askID, registration.session)
				var savedReply string
				if err := rig.database.Pool.QueryRow(t.Context(), `
					select reply_id::text from comment_deliveries
					where comment_id = $1::uuid and target = $2 and attempt = 1 and state = 'sent'`,
					commentID, target).Scan(&savedReply); err != nil || savedReply != reply.ID {
					t.Fatalf("saved delivery reply = %s (%v), want %s", savedReply, err, reply.ID)
				}
				eventID := automaticFollowEvent(t, rig.database, "comment.answered", reply.ID, registration.session)
				assertAutomaticFollow(t, rig.database, askID, registration.session, eventID, registration.want)
			})
		})
	}
}

type automaticFollowIssue struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

func seedAutomaticFollowIssue(t *testing.T, rig *brokerTokenRig, label string) automaticFollowIssue {
	t.Helper()
	answer := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": brokerTestProject, "title": "Automatic follow " + strings.ReplaceAll(label, "_", " "),
		"spec": "# Release\n\nAn ordinary spec.", "force": true,
	})
	if answer.Code != http.StatusCreated {
		t.Fatalf("seed issue: status=%d body=%s", answer.Code, answer.Body.String())
	}
	issue := decodeBody[automaticFollowIssue](t, answer)
	if issue.Key == "" || issue.PrimaryArtifactID == "" {
		t.Fatalf("seed issue with a document: %+v", issue)
	}
	return issue
}

func automaticFollowComment(t *testing.T, answer *httptest.ResponseRecorder, askID, session string) model.Comment {
	t.Helper()
	if answer.Code != http.StatusCreated {
		t.Fatalf("write reply: status=%d body=%s", answer.Code, answer.Body.String())
	}
	reply := decodeBody[model.Comment](t, answer)
	if reply.ID == "" || reply.AskID == nil || *reply.AskID != askID || reply.Author.ID != session || !reply.Author.Proven {
		t.Fatalf("reply in ask %s by authenticated session %s: %+v", askID, session, reply)
	}
	return reply
}

func automaticFollowApproval(t *testing.T, answer *httptest.ResponseRecorder, status int) model.Ask {
	t.Helper()
	if answer.Code != status {
		t.Fatalf("request approval: status=%d want=%d body=%s", answer.Code, status, answer.Body.String())
	}
	approval := decodeBody[struct {
		Ask *model.Ask `json:"ask"`
	}](t, answer)
	if approval.Ask == nil || approval.Ask.ID == "" || approval.Ask.Kind != "approval" || approval.Ask.State != "open" {
		t.Fatalf("request did not return an open approval ask: %s", answer.Body.String())
	}
	return *approval.Ask
}

func automaticFollowEvent(t *testing.T, database *store.Store, kind, item, session string) int64 {
	t.Helper()
	var count int
	var eventID int64
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*), coalesce(min(id), 0) from events
		where type = $1 and payload->>'id' = $2 and actor->>'id' = $3`, kind, item, session).Scan(&count, &eventID); err != nil {
		t.Fatal(err)
	}
	if count != 1 || eventID == 0 {
		t.Fatalf("%s for %s by %s: got %d events and id %d, want one committed event", kind, item, session, count, eventID)
	}
	return eventID
}

func assertAutomaticFollow(t *testing.T, database *store.Store, askID, session string, eventID int64, want int) {
	t.Helper()
	var followers, tuples, linked int
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from ask_followers where ask_id = $1::uuid and session_id = $2),
		       count(*), count(*) filter (where source_event = $3)
		from graph_tuples
		where from_kind = 'ask' and from_id = $1::uuid::text and kind = 'followed_by'
		  and to_kind = 'session' and to_id = $2 and asserted`, askID, session, eventID).Scan(&followers, &tuples, &linked); err != nil {
		t.Fatal(err)
	}
	if followers != want || tuples != want || linked != want {
		t.Errorf("ask %s session %s: got %d follower rows, %d assertions, and %d assertions under event %d, want %d each",
			askID, session, followers, tuples, linked, eventID, want)
	}
}
