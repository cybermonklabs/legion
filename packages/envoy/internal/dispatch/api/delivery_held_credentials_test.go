package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// heldDirectSend writes a person's fresh direct Send to session, its one attempt sent as alice
// asked for it, which the accept route takes as the session's turn within its minute, and
// answers the message's id.
func heldDirectSend(t *testing.T, rig *brokerTokenRig, session string) string {
	t.Helper()
	id := uuid.NewString()
	seedExec(t, rig.database, "a person's direct Send", `
		insert into messages (id, issue_key, author, body, target)
		values ($1, null, '{"kind":"user","id":"alice"}', 'A held Send', $2)`, id, "session:"+session)
	seedExec(t, rig.database, "its attempt, sent as alice asked", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
		values ($1, 1, 'steer', $2, 'sent', '{"kind":"user","id":"alice"}')`, id, session)
	return id
}

// heldStateOf is what a held report may change and a refused one must not: message's attempts
// whole, session's session_holds row and the number of events.
func heldStateOf(t *testing.T, rig *brokerTokenRig, message, session string) string {
	t.Helper()
	var state string
	if err := rig.database.Pool.QueryRow(t.Context(), `select jsonb_build_object(
		'attempts', (select jsonb_agg(to_jsonb(d) order by attempt) from message_deliveries d where message_id = $1),
		'hold', (select to_jsonb(h) from session_holds h where session_id = $2),
		'events', (select count(*) from events))::text`, message, session).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

// heldCredential presents one credential on a request: what a held report or an accept carries.
type heldCredential struct {
	name    string
	present func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder
}

// heldCredentials is each credential a held report can come under, beside the session it names in
// its body: the deployment's shared agent token (a tmux pane's DISPATCH_TOKEN_FILE), a person's
// own token, a Kubernetes service-account token, and a broker token that proves session itself.
func heldCredentials(t *testing.T, rig *brokerTokenRig, issuer *serviceTokenIssuer, session string) []heldCredential {
	t.Helper()
	personal := personalTokenOwnedBy(t, rig.database, "alice", model.ScopePerson)
	service := issuer.mint(t, serviceTokenAudience)
	caller := newBrokerCaller(t)
	proving := "held-proving-" + session
	answer := liveNamedToken(caller.jkt)
	answer.Session = session
	rig.broker.Says(proving, answer)
	return []heldCredential{
		{"shared agent token", func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return bearerRequest(t, rig.handler, method, path, body)
		}},
		{"personal token", func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, method, path, body, personal)
		}},
		{"service-account token", func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, method, path, body, service)
		}},
		{"broker token proving the session", func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return rig.serve(caller.presenting(t, method, path, proving, body))
		}},
	}
}

func heldRefusal(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	if response.Code/100 == 2 {
		return ""
	}
	return decodeBody[refusalAnswer](t, response).Code
}

// In a pod the broker's token proves the session; a token the broker no longer holds live, as it
// answers for an expired one ({"active": false}), and a live token of another session change
// nothing. The other session's token is refused 403 ACTOR_SESSION_MISMATCH under the bridge's
// own body, which names the attempt's session, and 403 HELD_FORBIDDEN under a body that names its
// own session. The project records no proven sessions, so only the token decides; the live token of
// the session is taken first, so the refusals are the token's.
func TestAnExpiredOrAnotherSessionsBrokerTokenChangesNoHold(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	createAdviceProject(t, rig.handler, brokerTestProject)
	seedExec(t, rig.database, "the session's project", `insert into session_projects (session_id, project_key) values ($1, $2)`, brokerTestSession, brokerTestProject)
	message := heldDirectSend(t, rig, brokerTestSession)
	attemptRoute := fmt.Sprintf("/api/v2/messages/%s/deliveries/1/held-reports", message)
	sessionRoute := "/api/v2/agents/" + brokerTestSession + "/held-reports"
	caller := newBrokerCaller(t)
	rig.broker.Says("held-live", liveNamedToken(caller.jkt))
	bridge := map[string]any{"kind": "session", "id": brokerTestSession}
	if taken := rig.serve(caller.presenting(t, http.MethodPost, attemptRoute, "held-live", map[string]any{"actor": bridge, "held": true, "reason": "record_unsaved"})); taken.Code != http.StatusOK {
		t.Fatalf("the session's live broker token: %d %s", taken.Code, taken.Body.String())
	}
	rig.broker.Says("held-expired", ciphertoken.Introspection{Active: false})
	other := liveNamedToken(caller.jkt)
	other.Session = "ses_another_one"
	rig.broker.Says("held-other-session", other)
	otherActor := map[string]any{"kind": "session", "id": other.Session}
	for _, row := range []struct {
		name, token, route string
		body               map[string]any
		status             int
		code               string
	}{
		{"expired token, attempt clear", "held-expired", attemptRoute, map[string]any{"actor": bridge, "held": false}, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE"},
		{"expired token, session count", "held-expired", sessionRoute, map[string]any{"actor": bridge, "count": 2, "reason": "behind_undecided"}, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE"},
		{"another session's token under the bridge's body, attempt clear", "held-other-session", attemptRoute, map[string]any{"actor": bridge, "held": false}, http.StatusForbidden, "ACTOR_SESSION_MISMATCH"},
		{"another session's token under the bridge's body, session count", "held-other-session", sessionRoute, map[string]any{"actor": bridge, "count": 2, "reason": "behind_undecided"}, http.StatusForbidden, "ACTOR_SESSION_MISMATCH"},
		{"another session's token naming itself, attempt clear", "held-other-session", attemptRoute, map[string]any{"actor": otherActor, "held": false}, http.StatusForbidden, "HELD_FORBIDDEN"},
		{"another session's token naming itself, session count", "held-other-session", sessionRoute, map[string]any{"actor": otherActor, "count": 2, "reason": "behind_undecided"}, http.StatusForbidden, "HELD_FORBIDDEN"},
	} {
		before := heldStateOf(t, rig, message, brokerTestSession)
		response := rig.serve(caller.presenting(t, http.MethodPost, row.route, row.token, row.body))
		if response.Code != row.status || heldRefusal(t, response) != row.code {
			t.Errorf("%s: %d %s, want %d %s", row.name, response.Code, response.Body.String(), row.status, row.code)
		}
		if after := heldStateOf(t, rig, message, brokerTestSession); after != before {
			t.Errorf("%s changed the attempt, the session's hold or the events:\nbefore: %s\nafter:  %s", row.name, before, after)
		}
	}
}

// With proven sessions off, the held-report route takes an attempt's report under exactly the
// credentials and session ties under which the accept route takes the plugin's accept of that
// attempt, as a tmux pane's bridge reports under the credential its plugin accepts under: each
// credential naming the attempt's session, the session tied to the project by each way Dispatch's
// held rule reads (refuseUnprovenHeldReport) and by none, is taken by both; a credential naming
// another session, another session's broker token and a person's browser sign-in are refused by
// both. The report is posted first, so the accept that follows is made beside a hold, which
// changes no accept's answer (TestAnUnprovenHeldReportChangesNoDeliveryOrResume).
func TestTheHeldRouteTakesACredentialWhereTheAcceptRouteDoes(t *testing.T) {
	t.Parallel()
	for _, tie := range []string{"session history", "listener registration", "published role", "none"} {
		t.Run(tie, func(t *testing.T) {
			t.Parallel()
			issuer := newServiceTokenIssuer(t)
			rig := newBrokerTokenRigOn(t, testServerOptions{oidc: issuer.verifier(t)})
			issue := createInteractionIssue(t, rig.handler, brokerTestProject, "Held report and accept", "before")
			switch tie {
			case "session history":
				seedExec(t, rig.database, "the session's project", `insert into session_projects (session_id, project_key) values ($1, $2)`, brokerTestSession, brokerTestProject)
			case "listener registration":
				seedExec(t, rig.database, "the newly registered session's project", `insert into route_roster (answered, sessions, sent_at, expires_at)
					values (true, jsonb_build_array(jsonb_build_object('session_id', $1::text, 'projects', jsonb_build_array($2::text))), now(), now() + interval '1 hour')`, brokerTestSession, brokerTestProject)
			case "published role":
				seedExec(t, rig.database, "the daemon's session binding", `insert into issue_role_session_holders (issue_key, role, session) values ($1, 'implementer', $2)`, issue.Key, brokerTestSession)
			}
			own := map[string]any{"kind": "session", "id": brokerTestSession}
			another := map[string]any{"kind": "session", "id": "ses_another_one"}
			type attempt struct {
				credential heldCredential
				actor      map[string]any
			}
			var cases []attempt
			credentials := heldCredentials(t, rig, issuer, brokerTestSession)
			for _, credential := range credentials {
				cases = append(cases, attempt{credential, own})
			}
			cases = append(cases, attempt{heldCredential{"shared agent token naming another session", credentials[0].present}, another})
			otherCaller := newBrokerCaller(t)
			otherToken := liveNamedToken(otherCaller.jkt)
			otherToken.Session = "ses_another_one"
			rig.broker.Says("held-accept-other", otherToken)
			cases = append(cases, attempt{heldCredential{"another session's broker token", func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
				return rig.serve(otherCaller.presenting(t, method, path, "held-accept-other", body))
			}}, own})
			cases = append(cases, attempt{heldCredential{"a person's browser sign-in", func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, method, path, body, "alice")
			}}, own})
			for _, c := range cases {
				message := heldDirectSend(t, rig, brokerTestSession)
				held := c.credential.present(t, http.MethodPost, fmt.Sprintf("/api/v2/messages/%s/deliveries/1/held-reports", message),
					map[string]any{"actor": c.actor, "held": true, "reason": "undecided_input"})
				accept := c.credential.present(t, http.MethodPost, fmt.Sprintf("/api/v1/messages/%s/deliveries/1/accept?write_receipt=required", message),
					map[string]any{"actor": c.actor})
				if heldTaken, acceptTaken := held.Code/100 == 2, accept.Code/100 == 2; heldTaken != acceptTaken {
					t.Errorf("%s: the held report answered %d %s and the accept %d %s; want both taken or both refused",
						c.credential.name, held.Code, held.Body.String(), accept.Code, accept.Body.String())
				}
			}
		})
	}
}

// In a project that records proven sessions, a held report under a credential that proves no
// session - a person's own token and a Kubernetes service-account token, beside the shared agent
// token TestHeldReportsRequireProofWhereTheProjectRecordsProvenSessions reads - is refused 403
// HELD_NOT_PROVEN and changes nothing: no attempt hold, no session count and no event, and the
// session's read of the message shows no held line. With the rule off the same credential is
// taken, so the refusal is the rule's.
func TestAPersonalOrServiceAccountTokenProvesNoSessionToHeldReports(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"message issue", "session history", "listener registration", "published role"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			issuer := newServiceTokenIssuer(t)
			rig := newBrokerTokenRigOn(t, testServerOptions{oidc: issuer.verifier(t)})
			issue := createInteractionIssue(t, rig.handler, brokerTestProject, "Held report authority", "before")
			message := heldDirectSend(t, rig, brokerTestSession)
			switch source {
			case "message issue":
				seedExec(t, rig.database, "the Send on the project's issue", `update messages set issue_key = $2 where id = $1`, message, issue.Key)
			case "session history":
				seedExec(t, rig.database, "the session's project", `insert into session_projects (session_id, project_key) values ($1, $2)`, brokerTestSession, brokerTestProject)
			case "listener registration":
				seedExec(t, rig.database, "the newly registered session's project", `insert into route_roster (answered, sessions, sent_at, expires_at)
					values (true, jsonb_build_array(jsonb_build_object('session_id', $1::text, 'projects', jsonb_build_array($2::text))), now(), now() + interval '1 hour')`, brokerTestSession, brokerTestProject)
			case "published role":
				seedExec(t, rig.database, "the daemon's session binding", `insert into issue_role_session_holders (issue_key, role, session) values ($1, 'implementer', $2)`, issue.Key, brokerTestSession)
			}
			credentials := heldCredentials(t, rig, issuer, brokerTestSession)[1:3]
			actor := map[string]any{"kind": "session", "id": brokerTestSession}
			for _, credential := range credentials {
				for _, report := range []struct {
					name, path string
					body       map[string]any
				}{
					{"attempt held", fmt.Sprintf("/api/v2/messages/%s/deliveries/1/held-reports", message), map[string]any{"held": true, "reason": "record_unsaved"}},
					{"attempt clear", fmt.Sprintf("/api/v1/messages/%s/deliveries/1/held-reports", message), map[string]any{"held": false}},
					{"session count", "/api/v2/agents/" + brokerTestSession + "/held-reports", map[string]any{"count": 4, "reason": "behind_undecided"}},
					{"session output", "/api/v1/agents/" + brokerTestSession + "/held-reports", map[string]any{"count": 4, "reason": "output_unsaved"}},
					{"session clear", "/api/v2/agents/" + brokerTestSession + "/held-reports", map[string]any{"count": 0}},
				} {
					if source == "message issue" && report.name != "attempt held" && report.name != "attempt clear" {
						continue
					}
					name := credential.name + ", " + report.name
					report.body["actor"] = actor
					seedExec(t, rig.database, "the project's proof rule on", `update projects set proven_sessions = true where key = $1`, brokerTestProject)
					seedExec(t, rig.database, "a hold the session reported earlier with proof", `update message_deliveries set held_reason = 'behind_undecided', held_at = now() where message_id = $1`, message)
					before := heldStateOf(t, rig, message, brokerTestSession)
					refused := credential.present(t, http.MethodPost, report.path, report.body)
					if refused.Code != http.StatusForbidden || heldRefusal(t, refused) != "HELD_NOT_PROVEN" {
						t.Errorf("%s under the proof rule: %d %s, want 403 HELD_NOT_PROVEN", name, refused.Code, refused.Body.String())
					}
					if after := heldStateOf(t, rig, message, brokerTestSession); after != before {
						t.Errorf("%s: a refused held report changed the attempt, the session count or the events:\nbefore: %s\nafter:  %s", name, before, after)
					}
					read := bearerRequest(t, rig.handler, http.MethodGet, "/api/v1/messages/"+message+"?session="+brokerTestSession, nil)
					if read.Code != http.StatusOK {
						t.Fatalf("%s: the session's read of the message: %d %s", name, read.Code, read.Body.String())
					}
					if shown := decodeBody[messageRead](t, read).Message.Deliveries[0]; deref(shown.HeldReason) != "behind_undecided" {
						t.Errorf("%s: the session's read shows held_reason %v, want the hold reported with proof alone", name, shown.HeldReason)
					}
					seedExec(t, rig.database, "the project's proof rule off", `update projects set proven_sessions = false where key = $1`, brokerTestProject)
					if taken := credential.present(t, http.MethodPost, report.path, report.body); taken.Code != http.StatusOK {
						t.Errorf("%s with the proof rule off: %d %s, want 200", name, taken.Code, taken.Body.String())
					}
				}
			}
		})
	}
}
