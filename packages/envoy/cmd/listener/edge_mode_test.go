package main

// The no-edge control runs the same requests through the shared listener's broker gate.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"sync"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestEdgeAdmitsOnlyTokensOfItsProjects(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		body   string
		status int
	}{
		{"a listed project", `{"kind":"agent","owner":"outside@example.com","token_id":"token-one","projects":["FIRST"]}`, http.StatusNoContent},
		{"two listed projects", `{"kind":"agent","owner":"outside@example.com","token_id":"token-two","projects":["FIRST","SECOND"]}`, http.StatusNoContent},
		{"no project", `{"kind":"agent","owner":"outside@example.com","token_id":"token-none","projects":[]}`, http.StatusForbidden},
		{"missing projects", `{"kind":"agent","owner":"outside@example.com","token_id":"token-incomplete"}`, http.StatusServiceUnavailable},
		{"missing token id", `{"kind":"agent","owner":"outside@example.com","projects":["FIRST"]}`, http.StatusForbidden},
		{"read-only token", `{"kind":"agent","owner":"outside@example.com","token_id":"token-read","scopes":["read"],"projects":["FIRST"]}`, http.StatusForbidden},
		{"broker answer", `{"kind":"agent","owner":"outside@example.com","token_id":"token-other","session":"some-session","projects":["FIRST"]}`, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := testAgentToken()
			dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/whoami" || r.Header.Get("Authorization") != bearerPrefix+token {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer dispatch.Close()
			admission := agenttoken.New(agenttoken.Options{DispatchURL: dispatch.URL, HTTPClient: dispatch.Client()})
			reached := false
			handler := apiAuth(listenerAPIAuth{edgeTokens: admission, logger: logging.NewWithWriter("test-machine", io.Discard)}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reached = true
				w.WriteHeader(http.StatusNoContent)
			}))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, edgeAgentRequest(http.MethodGet, token, "/v1/sessions", ""))
			if rec.Code != tc.status || reached != (tc.status == http.StatusNoContent) {
				t.Errorf("status %d reached=%t, want %d (%s)", rec.Code, reached, tc.status, rec.Body.String())
			}
		})
	}
}

func TestEdgeFirstRegistrationRequiresAnAnsweredKnownPrincipal(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"store unavailable", "unrecorded principal", "no prior registration"} {
		t.Run(scenario, func(t *testing.T) {
			rig := newEdgeRigServing(t, []string{"PRIV"})
			const id = "ses_check_known_principal"
			switch scenario {
			case "store unavailable":
				rig.deps.known = nil
			case "unrecorded principal":
				if err := rig.deps.known.RecordWithin(t.Context(), session.KnownSession{SessionID: id}, nil); err != nil {
					t.Fatal(err)
				}
			}
			result := rig.subscribe(t, rig.personToken(id, "PRIV"), id)
			if scenario == "no prior registration" {
				requireStatus(t, result, http.StatusOK, "an authoritative absence allows first registration")
				return
			}
			if scenario == "unrecorded principal" {
				requireEdgeRefusal(t, result, http.StatusForbidden, "session_not_bound", scenario)
			} else {
				requireEdgeRefusal(t, result, http.StatusServiceUnavailable, "session_principal_unanswered", scenario)
				if result.Header().Get("Retry-After") != "1" {
					t.Fatalf("%s: Retry-After = %q, want 1", scenario, result.Header().Get("Retry-After"))
				}
			}
			if _, found, err := rig.deps.sessions.StoredByWriter(t.Context(), id); err != nil || found {
				t.Fatalf("%s: session record found=%t err=%v; no reservation may be written", scenario, found, err)
			}
		})
	}
}

func TestEdgeModeRefusesABrokerToken(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	const token = "broker-edge-control"
	broker.Says(token, sessionAnswer("ses_broker_at_edge", "outside@example.com", caller.JKT()))
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	auth := listenerAPIAuth{
		brokers:    listenerBrokerTokens(t, broker),
		edgeTokens: agenttoken.New(agenttoken.Options{DispatchURL: "http://dispatch.example"}),
		logger:     logging.NewWithWriter("test-machine", io.Discard),
	}
	call := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		apiAuth(auth, next).ServeHTTP(w, brokerTokenRequest(t, caller, http.MethodGet, "/v1/sessions", token, ""))
		return w
	}
	requireEdgeRefusal(t, call(), http.StatusUnauthorized, "agent_token_required", "broker token at the edge")
	auth.edgeTokens = nil
	requireStatus(t, call(), http.StatusNoContent, "the same broker token at a shared listener")
}

func TestAPersonHoldsSixteenLiveEdgeSessions(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const candidates = 18
	var answers [candidates]*httptest.ResponseRecorder
	var group sync.WaitGroup
	for i := range answers {
		group.Go(func() {
			id := fmt.Sprintf("ses_cap_%02d", i)
			answers[i] = rig.subscribe(t, rig.personToken(id, "PRIV"), id)
		})
	}
	group.Wait()
	accepted, refused := 0, 0
	for i, answer := range answers {
		switch answer.Code {
		case http.StatusOK:
			accepted++
		case http.StatusTooManyRequests:
			requireEdgeRefusal(t, answer, http.StatusTooManyRequests, "edge_sessions_at_bound", "registration over the cap")
			refused++
		default:
			t.Errorf("registration %d: unexpected status %d (%s)", i, answer.Code, answer.Body.String())
		}
	}
	if accepted != 16 || refused != 2 {
		t.Fatalf("the same person registered %d sessions with %d refused, want 16 registered and 2 refused", accepted, refused)
	}
	if got := rig.deps.sessions.LiveEdgeSessionsOf("outside@example.com"); got != 16 {
		t.Fatalf("the registry holds %d live edge sessions, want 16", got)
	}
}

func TestAnotherCredentialCannotReplaceAnActiveEdgeSession(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const id = "ses_bound_to_one_token"
	owner := rig.personToken(id, "PRIV")
	other := rig.personToken("ses_different_token", "PRIV")
	standIn := rig.standIn(t, id)
	requireStatus(t, rig.subscribe(t, owner, id, "notifications.dispatch.issue.PRIV.>"), http.StatusOK, "initial registration")
	requireEdgeRefusal(t, rig.subscribe(t, other, id, "notifications.dispatch.issue.PRIV.>"), http.StatusForbidden, "session_not_bound", "another token of the same person")

	for _, action := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "replacement", "notifications.dispatch.issue.PRIV.>")},
		{http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":"PRIV.edge-reviewer"}`, id)},
		{http.MethodDelete, "/v1/sessions/" + id, ""},
	} {
		request := httptest.NewRequest(action.method, action.path, strings.NewReader(action.body))
		request.Header.Set("Content-Type", "application/json")
		result := httptest.NewRecorder()
		rig.mux.ServeHTTP(result, request)
		requireEdgeRefusal(t, result, http.StatusForbidden, "session_not_bound", action.method+" "+action.path+" without the bound token")
	}
	requireStatus(t, rig.subscribe(t, owner, id, "notifications.dispatch.issue.PRIV.>"), http.StatusOK, "renewal with the bound token")
	frame, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(id))
	requireFrames(t, standIn.collect(t, 1, 10*time.Second), frame)
}

func TestAnEdgeRefusesEverySubjectOfNoProject(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_no_project"
	token := rig.personToken(sessionID, "PRIV")
	for _, topic := range []string{
		"notifications.slack.>",
		"notifications.whatsapp.>",
		"notifications.ghostwispr.>",
		"notifications.team.>",
		"notifications.legion.wake",
		"notifications.envoy.kept.role.x",
	} {
		requireTopicRefusal(t, rig.subscribe(t, token, sessionID, topic), "topic_not_in_project", topic)
	}
}

// The topic rule against what an outside agent would name in its own registration: a topic of
// another project named whole (an INFRA issue's event, in either form), a wildcard where the
// project would be (an issue event, a role lane and a Legion lane of every project), and a role
// lane naming under PRIV a Legion role that works for INFRA, read as the claim it names
// (contracts.RoleClaimOf), as the claim, the publish and the role lane read it. Each is refused
// 403 topic_not_in_project, named alone. The topics of PRIV beside them, a role lane of PRIV's in
// either form and a free-form role under PRIV among them, are taken. Control: with edge mode off
// each refused topic is taken.
func TestAnEdgeRefusesAnotherProjectsTopicAndEveryWildcardAcrossProjects(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_reach"
	token := rig.personToken(sessionID, "PRIV")
	for _, topic := range []string{
		"notifications.dispatch.issue.INFRA.INFRA-1.comment.created",
		"notifications.dispatch.issue.INFRA-1.>",
		"notifications.dispatch.issue.*.>",
		"notifications.role.*.>",
		"notifications.legion.*.>",
		"notifications.role.PRIV.legion-infra-infra-1-tester",
	} {
		requireTopicRefusal(t, rig.subscribe(t, token, sessionID, topic), "topic_not_in_project", topic)
	}
	requireStatus(t, rig.subscribe(t, token, sessionID,
		"notifications.dispatch.issue.PRIV.PRIV-1.comment.created",
		"notifications.role.legion-priv-priv-1-tester",
		"notifications.role.PRIV.legion-priv-priv-2-tester",
		"notifications.role.PRIV.lead-reviewer",
	), http.StatusOK, "a registration following PRIV's topics")
}

// A token that lists two projects the edge serves is admitted and held to both, as a token of
// one project is held to it: its session follows the topics of each and claims a role of each,
// and is refused another project's topic and role. Control: with edge mode off (the listener then
// serves no project) the INFRA topic and the INFRA role are taken.
func TestAnEdgeHoldsATokenOfTwoServedProjectsToBoth(t *testing.T) {
	t.Parallel()
	projects := edgeTestProjects(t)
	if len(projects) > 0 {
		projects = []string{"PRIV", "SECOND"}
	}
	rig := newEdgeRigServing(t, projects)
	const sessionID = "ses_edge_two_projects"
	token := rig.personToken(sessionID, "PRIV", "SECOND")
	requireStatus(t, rig.subscribe(t, token, sessionID, "notifications.dispatch.issue.PRIV.>", "notifications.dispatch.issue.SECOND.>"),
		http.StatusOK, "a registration following PRIV's and SECOND's issues")
	requireTopicRefusal(t, rig.subscribe(t, token, sessionID, "notifications.dispatch.issue.SECOND.>", "notifications.dispatch.issue.INFRA.>"),
		"topic_not_in_project", "notifications.dispatch.issue.INFRA.>")
	claim := func(role string) *httptest.ResponseRecorder {
		return rig.call(t, http.MethodPost, token, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true}`, sessionID, role))
	}
	for _, role := range []string{"legion-priv-priv-1-tester", "legion-second-second-1-tester"} {
		requireStatus(t, claim(role), http.StatusOK, "a claim of "+role)
	}
	requireEdgeRefusal(t, claim("legion-infra-infra-1-tester"), http.StatusForbidden, "role_not_in_project", "a claim of legion-infra-infra-1-tester")
}

// The publish rule: an edge session publishes only a role subject of its project in the form
// that names the project, for a role that works for that project (contracts.ClaimProject): a
// Legion role of the project, or a free-form role under it. Anything else is 403
// topic_not_published, a Legion role of another project named under this one among it. A publish
// the rule takes reaches the role's holder, and one to a role of the project that no session holds
// is the 404 unclaimed, since the edge's grant keeps no role message for a next holder
// (keepForNextHolder).
func TestEdgePublishesOnlyRoleSubjectsOfItsProjects(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID, holder = "ses_edge_publisher", "ses_edge_publisher_holder"
	token := rig.personToken(sessionID, "PRIV")
	requireStatus(t, rig.subscribe(t, token, sessionID), http.StatusOK, "the publisher's registration")
	for _, topic := range []string{
		"notifications.dispatch.issue.PRIV.PRIV-1.comment.created",
		"notifications.team.priv",
		"notifications.role.legion-priv-priv-1-tester",
		"notifications.role.INFRA.legion-infra-infra-1-tester",
		"notifications.role.PRIV.legion-infra-infra-1-tester",
		"notifications.role._.lead-reviewer",
		"notifications.role.INFRA.lead-reviewer",
		"notifications.github.acme.pub.pr.1",
	} {
		body := fmt.Sprintf(`{"topic":%q,"message":"from the edge","source":"agent","source_session":%q}`, topic, sessionID)
		requireEdgeRefusal(t, rig.call(t, http.MethodPost, token, "/v1/messages/publish", body), http.StatusForbidden, "topic_not_published", "a publish to "+topic)
	}
	holderToken := rig.personToken(holder, "PRIV")
	standIn := rig.standIn(t, holder)
	requireStatus(t, rig.subscribe(t, holderToken, holder), http.StatusOK, "the holder's registration")
	var published []contracts.Envelope
	for _, held := range []struct{ claim, topic string }{
		{"legion-priv-priv-1-tester", contracts.RoleSubject("PRIV", "legion-priv-priv-1-tester")},
		{"PRIV.lead-reviewer", contracts.RoleSubject("PRIV", "lead-reviewer")},
	} {
		claim := fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true}`, holder, held.claim)
		requireStatus(t, rig.call(t, http.MethodPost, holderToken, "/v1/roles/set", claim), http.StatusOK, "the holder's claim of "+held.claim)
		published = append(published, publishToHeldRole(t, rig, token, sessionID, held.topic))
	}
	requireFrames(t, standIn.collect(t, len(published), 10*time.Second), published...)
	unheld := contracts.RoleSubject("PRIV", "legion-priv-priv-2-tester")
	body := fmt.Sprintf(`{"topic":%q,"message":"for no holder","source":"agent","source_session":%q}`, unheld, sessionID)
	requireEdgeRefusal(t, rig.call(t, http.MethodPost, token, "/v1/messages/publish", body), http.StatusNotFound, "unclaimed", "a publish to "+unheld+", a role of PRIV no session holds")
}

// The send rule: an edge session sends only to a session whose token lists one of its token's
// projects; a send to any other is answered as to a missing session, and a publish to a role
// subject names one of its projects.
func TestEdgeSendsOnlyToSessionsOfTheTokensProjects(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sender, peer = "ses_edge_sender", "ses_edge_peer"
	token := rig.personToken(sender, "PRIV")
	requireStatus(t, rig.subscribe(t, token, sender), http.StatusOK, "the sender's registration")
	requireStatus(t, rig.subscribe(t, rig.namedToken(peer, "PRIV"), peer), http.StatusOK, "the peer's registration")
	rig.placeElsewhere(t, "ses_infra_agent", "INFRA")
	rig.placeElsewhere(t, "ses_no_project")
	send := func(target string) *httptest.ResponseRecorder {
		return rig.call(t, http.MethodPost, token, "/v1/messages/send",
			fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"from the edge","source":"agent"}`, target, sender))
	}
	requireStatus(t, send(peer), http.StatusOK, "a send to "+peer)
	for _, target := range []string{"ses_infra_agent", "ses_no_project"} {
		recorder := send(target)
		var refusal listenerwire.NoLiveSessionRefusal
		_ = json.Unmarshal(recorder.Body.Bytes(), &refusal)
		if recorder.Code != http.StatusNotFound || !strings.HasPrefix(refusal.Error, "no live session "+target) || refusal.LastSeen != 0 {
			t.Errorf("a send to %s: status %d (%s), want the 404 a missing session gets, naming no last registration", target, recorder.Code, recorder.Body.String())
		}
	}
	body := fmt.Sprintf(`{"topic":%q,"message":"from the edge","source":"agent","source_session":%q}`, contracts.RoleSubject("INFRA", "legion-infra-infra-1-tester"), sender)
	requireEdgeRefusal(t, rig.call(t, http.MethodPost, token, "/v1/messages/publish", body), http.StatusForbidden, "topic_not_published", "a publish to INFRA's role")
}

// The read rule: the edge's reads answer only the sessions and roles of the token's projects, and
// the interest list, another session's interests and every delete naming another session are 403.
func TestEdgeReadsListOnlyTheTokensProjects(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const reader, peer = "ses_edge_reader", "ses_edge_peer_read"
	token := rig.personToken(reader, "PRIV")
	requireStatus(t, rig.subscribe(t, token, reader), http.StatusOK, "the reader's registration")
	requireStatus(t, rig.subscribe(t, rig.namedToken(peer, "PRIV"), peer), http.StatusOK, "the peer's registration")
	rig.placeElsewhere(t, "ses_infra_agent", "INFRA")
	rig.placeElsewhere(t, "ses_no_project")
	for role, holder := range map[string]string{"legion-priv-priv-2-tester": peer, "legion-infra-infra-2-tester": peer} {
		if _, _, err := rig.deps.registry.SetRole(holder, "test-machine", role, false); err != nil {
			t.Fatalf("claim %s for %s: %v", role, holder, err)
		}
	}
	testwait.Eventually(t, "the role claim copy to name both claims", func() bool {
		held, err := rig.deps.registry.RolesHeldBy(peer)
		return err == nil && len(held) == 2
	})
	ctx := t.Context()
	agents := rig.agents
	for _, entry := range []legionagents.Entry{
		{SessionID: peer, LegionProject: "priv", Issue: "PRIV-2", Role: "tester", RoleToken: "legion-priv-priv-2-tester", Title: "Legion tester · PRIV-2", Harness: "omp", StartedAt: "2026-11-20T00:00:00Z"},
		{SessionID: "ses_infra_agent", LegionProject: "infra", Issue: "INFRA-2", Role: "tester", RoleToken: "legion-infra-infra-2-tester", Title: "Legion tester · INFRA-2", Harness: "omp", StartedAt: "2026-11-20T00:00:00Z"},
	} {
		if _, err := agents.Put(ctx, entry); err != nil {
			t.Fatalf("record the legion agent %s: %v", entry.SessionID, err)
		}
	}

	listed := rig.call(t, http.MethodGet, token, "/v1/sessions", "")
	requireStatus(t, listed, http.StatusOK, "GET /v1/sessions")
	var rows []listenerwire.SessionInfo
	if err := json.Unmarshal(listed.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode %s: %v", listed.Body.String(), err)
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.SessionID)
		if row.SessionID == peer && !slices.Equal(row.Roles, []string{"legion-priv-priv-2-tester"}) {
			t.Errorf("GET /v1/sessions lists %s with roles %v, want only its PRIV role", peer, row.Roles)
		}
	}
	slices.Sort(ids)
	if want := []string{peer, reader}; !slices.Equal(ids, want) {
		t.Errorf("GET /v1/sessions lists %v, want only the sessions of PRIV %v", ids, want)
	}
	for _, other := range []string{"ses_infra_agent", "ses_no_project"} {
		recorder := rig.call(t, http.MethodGet, token, "/v1/registry/"+other, "")
		if recorder.Code != http.StatusNotFound {
			t.Errorf("GET /v1/registry/%s: status %d (%s), want the 404 of a missing session", other, recorder.Code, recorder.Body.String())
		}
	}
	requireStatus(t, rig.call(t, http.MethodGet, token, "/v1/registry/"+peer, ""), http.StatusOK, "GET /v1/registry/"+peer)

	legion := func(path string) []string {
		t.Helper()
		recorder := rig.call(t, http.MethodGet, token, path, "")
		requireStatus(t, recorder, http.StatusOK, "GET "+path)
		var list listenerwire.LegionAgentList
		if err := json.Unmarshal(recorder.Body.Bytes(), &list); err != nil {
			t.Fatalf("decode %s: %v", recorder.Body.String(), err)
		}
		sessions := make([]string, 0, len(list.Entries))
		for _, entry := range list.Entries {
			sessions = append(sessions, entry.SessionID)
		}
		return sessions
	}
	if got := legion("/v1/legion/agents?issue=INFRA-2"); len(got) != 0 {
		t.Errorf("GET /v1/legion/agents?issue=INFRA-2 answers %v, want none", got)
	}
	if got := legion("/v1/legion/agents?issue=PRIV-2"); !slices.Equal(got, []string{peer}) {
		t.Errorf("GET /v1/legion/agents?issue=PRIV-2 answers %v, want %s", got, peer)
	}
	if got := legion("/v1/legion/agents/roles/legion-infra-infra-2-tester"); len(got) != 0 {
		t.Errorf("GET /v1/legion/agents/roles/legion-infra-infra-2-tester answers %v, want none", got)
	}
	if recorder := rig.call(t, http.MethodGet, token, "/v1/legion/agents/sessions/ses_infra_agent", ""); recorder.Code != http.StatusNotFound {
		t.Errorf("GET /v1/legion/agents/sessions/ses_infra_agent: status %d (%s), want 404", recorder.Code, recorder.Body.String())
	}
	requireStatus(t, rig.call(t, http.MethodGet, token, "/v1/legion/agents/sessions/"+peer, ""), http.StatusOK, "GET /v1/legion/agents/sessions/"+peer)
	requireEdgeRefusal(t, rig.call(t, http.MethodPut, token, "/v1/legion/agents", `{"entries":[]}`), http.StatusForbidden, "legion_registry_not_written", "PUT /v1/legion/agents")
	// A project's answering record is the registry's too, and the edge writes none of it.
	requireEdgeRefusal(t, rig.call(t, http.MethodPut, token, "/v1/legion/projects/priv", `{"answering":true,"updated_at":"2026-10-26T04:00:00Z"}`),
		http.StatusForbidden, "legion_registry_not_written", "PUT /v1/legion/projects/priv")

	requireEdgeRefusal(t, rig.call(t, http.MethodGet, token, "/v1/interests/", ""), http.StatusForbidden, "session_not_in_project", "GET /v1/interests/")
	requireEdgeRefusal(t, rig.call(t, http.MethodGet, token, "/v1/interests/ses_infra_agent", ""), http.StatusForbidden, "session_not_bound", "GET /v1/interests/ses_infra_agent")
	requireStatus(t, rig.call(t, http.MethodGet, token, "/v1/interests/"+reader, ""), http.StatusOK, "GET /v1/interests/"+reader)
	for _, path := range []string{"/v1/interests/ses_infra_agent", "/v1/sessions/ses_infra_agent"} {
		if recorder := rig.call(t, http.MethodDelete, token, path, ""); recorder.Code != http.StatusForbidden {
			t.Errorf("DELETE %s: status %d (%s), want 403", path, recorder.Code, recorder.Body.String())
		}
	}
}

// Every listener that verifies broker tokens records the registering token's projects on the
// session's entry, sorted, and [] for a registration that lists none, so the edge's send and read
// rules can read the target's projects. It holds with edge mode off too: the field is every
// listener's, and the API's answers do not carry it.
func TestEdgeSessionEntryRecordsTheRegisteringTokensProjects(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_k6"
	requireStatus(t, rig.subscribe(t, rig.personToken(sessionID, "PRIV"), sessionID), http.StatusOK, "the registration")
	entry, err := rig.deps.sessions.Refresh(t.Context(), sessionID)
	if err != nil {
		t.Fatalf("read %s's entry: %v", sessionID, err)
	}
	if !slices.Equal(entry.Projects, []string{"PRIV"}) {
		t.Fatalf("%s's entry records projects %v, want [PRIV]", sessionID, entry.Projects)
	}
	if !entry.BoundTo("token-"+sessionID) || entry.Edge.Owner() != "outside@example.com" || entry.Edge.CheckedAt() == 0 {
		t.Fatalf("registration stored no binding to the registering token: %+v", entry.Edge)
	}
	open := httptest.NewRecorder()
	rig.mux.ServeHTTP(open, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration("ses_edge_k6_open", "epoch-1"))))
	requireStatus(t, open, http.StatusOK, "a registration with no broker token")
	stored, err := rig.deps.sessions.Refresh(t.Context(), "ses_edge_k6_open")
	if err != nil {
		t.Fatalf("read ses_edge_k6_open's entry: %v", err)
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Projects == nil || len(stored.Projects) != 0 || !strings.Contains(string(raw), `"projects":[]`) {
		t.Fatalf("a registration with no token records %s, want projects []", raw)
	}
	listed := rig.call(t, http.MethodGet, rig.personToken(sessionID, "PRIV"), "/v1/registry/"+sessionID, "")
	if strings.Contains(listed.Body.String(), `"projects"`) {
		t.Fatalf("GET /v1/registry/%s answers %s, which carries the entry's projects: the API's answers are unchanged", sessionID, listed.Body.String())
	}
}

// The binary's startup fence runs before it connects to NATS.
func TestEdgeRefusesToStartBesideSharedCredentials(t *testing.T) {
	t.Parallel()
	const dispatchURL = "https://dispatch.example"
	for _, input := range []string{
		"ENVOY_API_TOKEN=shared",
		"ENVOY_OIDC_ISSUER=https://issuer.example",
		"ENVOY_OIDC_ACCOUNTS=system:serviceaccount:a:b",
		"ENVOY_OIDC_GOOGLE_AUDIENCE=envoy",
		"ENVOY_WEBHOOKS=github",
		"ENVOY_GITHUB_WEBHOOK_SECRET=s",
		"ENVOY_SLACK_SIGNING_SECRET=s",
		"ENVOY_AGENT_SECRETS_URL=http://broker.example",
	} {
		name, _, _ := strings.Cut(input, "=")
		if err := validateEdgeMode(dispatchURL, []string{input}); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("edge listener beside %s: %v, want a refusal naming %s", input, err, name)
		}
		if err := validateEdgeMode("", []string{input}); err != nil {
			t.Errorf("listener outside edge mode beside %s: %v", input, err)
		}
	}
	if err := validateEdgeMode(dispatchURL, nil); err != nil {
		t.Fatalf("edge with no competing credentials: %v", err)
	}

	binary := cmdtest.Build(t, "envoy-listener")
	listener := startListenerProcess(t, binary, testnats.URL(t), "edge-refused",
		"ENVOY_EDGE_DISPATCH_URL="+dispatchURL)
	listener.WaitExit(t, "the edge's startup beside ENVOY_API_TOKEN")
	if out := listener.Output.String(); listener.Cmd.ProcessState.Success() || !strings.Contains(out, "ENVOY_API_TOKEN") || !strings.Contains(out, "ENVOY_EDGE_DISPATCH_URL") {
		t.Fatalf("the conflicting edge listener exited %v, want a refusal naming both settings:\n%s", listener.Cmd.ProcessState, out)
	}
}

// An edge listener refuses to start beside ENVOY_DISPATCH_PRINCIPAL, in either of its shapes,
// naming the variable: Dispatch sends its role-marked messages through a shared listener, and no
// session of the edge sends as Dispatch, so the edge names no principal whose send may carry a
// role mark. A value of white space alone names no principal, and the edge starts.
func TestAnEdgeRefusesToStartBesideDispatchsPrincipal(t *testing.T) {
	t.Parallel()
	const dispatchURL = "http://dispatch.example"
	for _, principal := range []string{"system:serviceaccount:dispatch:example-dispatch", "dispatch@example.iam.gserviceaccount.com"} {
		env := []string{"ENVOY_DISPATCH_PRINCIPAL=" + principal}
		err := validateEdgeMode(dispatchURL, env)
		if err == nil || !strings.Contains(err.Error(), "ENVOY_DISPATCH_PRINCIPAL") || !strings.Contains(err.Error(), "ENVOY_EDGE_DISPATCH_URL") {
			t.Errorf("edge listener beside ENVOY_DISPATCH_PRINCIPAL=%s: %v, want a refusal naming both settings", principal, err)
		}
	}
	if err := validateEdgeMode(dispatchURL, []string{"ENVOY_DISPATCH_PRINCIPAL= "}); err != nil {
		t.Fatalf("an edge listener whose ENVOY_DISPATCH_PRINCIPAL is white space alone: %v, want it to start", err)
	}
}

// A registration the edge refuses names exactly the topics it refuses, as the
// registration carried them, so the client drops those and registers the rest again; the allowed
// topic beside them is named nowhere, and nothing of the registration is stored.
func TestAnEdgeRefusalNamesOnlyTheRefusedTopics(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_mixed"
	token := rig.personToken(sessionID, "PRIV")
	const refused, allowed = "notifications.github.acme.priv.>", "notifications.dispatch.issue.PRIV.>"
	requireTopicRefusal(t, rig.subscribe(t, token, sessionID, refused, allowed), "github_not_served", refused)
	if _, err := rig.deps.registry.Get(t.Context(), sessionID); err == nil {
		t.Fatalf("a refused registration stored %s's interest record", sessionID)
	}
	// A refusal of both kinds names every topic it refuses, in the request's order, under the
	// reason of the kind that is not GitHub's.
	requireTopicRefusal(t, rig.subscribe(t, token, sessionID, "notifications.slack.>", allowed, refused), "topic_not_in_project",
		"notifications.slack.>", refused)
	requireStatus(t, rig.subscribe(t, token, sessionID, allowed), http.StatusOK, "the registration of the allowed topic alone")
}

// The topics a session's interest row already holds, which another listener stored for it under
// a token of other projects, are held to the edge's rule as the topics a registration names are:
// the session registers at the edge naming a topic of PRIV alone, and its row's subject of no
// project (notifications.slack.>), its INFRA issue topic and its GitHub topic of INFRA's
// repository are dropped from the row and from its consumer's filter, each named in the answer's
// warnings, while its GitHub topic of PRIV's repository stays. No event of a dropped topic reaches
// the session, and another PRIV session's GET /v1/sessions and GET /v1/registry/<id> show none of
// them.
func TestAnEdgeDropsTheStoredTopicsOfOtherProjects(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const moved, reader = "ses_edge_moved", "ses_edge_moved_reader"
	const (
		slack      = "notifications.slack.>"
		infra      = "notifications.dispatch.issue.INFRA.INFRA-7.>"
		infraRepo  = "notifications.github.acme.priv.>"
		privRepo   = "notifications.github.acme.pub.>"
		privIssues = "notifications.dispatch.issue.PRIV.>"
	)
	if _, err := rig.deps.registry.Upsert(store.Interest{SessionID: moved, MachineID: "shared-listener"}, []string{slack, infra, infraRepo, privRepo}); err != nil {
		t.Fatal(err)
	}
	standIn := rig.standIn(t, moved)
	answer := rig.subscribe(t, rig.personToken(moved, "PRIV"), moved, privIssues)
	requireStatus(t, answer, http.StatusOK, "the moved session's registration at the edge")
	warnings := registrationWarnings(t, answer)
	for _, dropped := range []string{slack, infra, infraRepo, privRepo} {
		requireWarning(t, warnings, dropped+" was removed")
	}
	row := bucketInterestRow(t, rig.harness.client, moved)
	for _, dropped := range []string{slack, infra, infraRepo, privRepo} {
		if slices.Contains(row.Topics, dropped) {
			t.Errorf("after the registration at the edge %s's row still holds %s: %v", moved, dropped, row.Topics)
		}
	}
	if !slices.Contains(row.Topics, privIssues) {
		t.Errorf("after the registration at the edge %s's row is %v, want it to keep %s", moved, row.Topics, privIssues)
	}

	rig.storeEvent(t, "notifications.slack.T1.C1.message")
	rig.storeEvent(t, "notifications.dispatch.issue.INFRA.INFRA-7.comment.created")
	rig.storeGithubEvent(t, "acme/priv", "pr.8")
	rig.storeGithubEvent(t, "acme/pub", "pr.9")
	priv, _ := rig.storeEvent(t, "notifications.dispatch.issue.PRIV.PRIV-1.comment.created")
	// The frames go in stream order, so PRIV's event arriving first is the proof that none of
	// the three before it was relayed.
	frames := standIn.collect(t, 1, 10*time.Second)
	if frames[0].item.EventID != priv.EventID {
		t.Fatalf("the moved session's first frame is %s on %s, want PRIV's event: an event of a stored topic of another project reached it",
			frames[0].item.EventID, frames[0].item.Topic)
	}
	requireFrames(t, frames, priv)

	token := rig.namedToken(reader, "PRIV")
	requireStatus(t, rig.subscribe(t, token, reader), http.StatusOK, "the reader's registration")
	shown := requireTopicsHidden(t, rig, token, moved, slack, infra, infraRepo, privRepo)
	if !slices.Contains(shown, privIssues) {
		t.Errorf("GET /v1/registry/%s shows %v, want it to show %s, a topic of PRIV", moved, shown, privIssues)
	}
}

// A registration's plan made again after a conflict is held as its first plan is: another
// listener stores the session's row with a subject of no project and an INFRA issue topic while
// this listener's copy of the row still lacks them, so the registration's first plan, made from
// the copy, has its write refused, and its second plan, made from the bucket's row, merges them
// in. The edge drops both from that plan, so the row stored holds neither, and the answer names
// each.
func TestAnEdgeHoldsThePlanItMakesAgainAfterAConflict(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_replanned"
	const slack, infra, privIssues = "notifications.slack.>", "notifications.dispatch.issue.INFRA.INFRA-7.>", "notifications.dispatch.issue.PRIV.>"
	token := rig.personToken(sessionID, "PRIV")
	requireStatus(t, rig.subscribe(t, token, sessionID, privIssues), http.StatusOK, "the first registration")
	holdInterestCache(t, rig.deps.registry)
	other, err := store.Open(t.Context(), rig.harness.client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the other listener's registry: %v", err)
	}
	t.Cleanup(other.StopWatch)
	waitForRegistry(t, other)
	if _, err := other.Upsert(store.Interest{SessionID: sessionID, MachineID: "shared-listener"}, []string{slack, infra}); err != nil {
		t.Fatalf("store %s's row on the other listener: %v", sessionID, err)
	}
	if cached, _ := rig.deps.registry.Cached(sessionID); slices.Contains(cached.Topics, slack) || slices.Contains(cached.Topics, infra) {
		t.Fatalf("UNKNOWN: this listener's copy of %s's row holds %v already, so its first plan merges the other listener's topics and no plan is made again", sessionID, cached.Topics)
	}
	if stored := bucketInterestRow(t, rig.harness.client, sessionID); !slices.Contains(stored.Topics, slack) || !slices.Contains(stored.Topics, infra) {
		t.Fatalf("UNKNOWN: the bucket holds %s's row %v, without the other listener's topics", sessionID, stored.Topics)
	}

	// A new delivery epoch forces the full path whose retry this test exercises.
	answer := rig.call(t, http.MethodPost, token, "/v1/interests/subscribe",
		consumerRegistration(sessionID, "epoch-after-conflict", privIssues))
	requireStatus(t, answer, http.StatusOK, "the registration after the other listener's write")
	row := bucketInterestRow(t, rig.harness.client, sessionID)
	if slices.Contains(row.Topics, slack) || slices.Contains(row.Topics, infra) || !slices.Contains(row.Topics, privIssues) {
		t.Fatalf("after a plan made again over the other listener's row, %s's row is %v, want %s and neither %s nor %s", sessionID, row.Topics, privIssues, slack, infra)
	}
	warnings := registrationWarnings(t, answer)
	for _, dropped := range []string{slack, infra} {
		requireWarning(t, warnings, dropped+" was removed")
	}
}

// A read at the edge shows a session's topics of the reader's projects alone, also before the
// session registers at the edge: a session another listener registered under a PRIV token, whose
// row holds a subject of no project, an INFRA issue topic and the GitHub topics of an INFRA and a
// PRIV repository beside its PRIV topic, is listed to a PRIV reader without the first three, by
// GET /v1/sessions and by GET /v1/registry/<id>, and the session's own GET /v1/interests/<id> at
// the edge shows its own record the same way.
func TestAnEdgeReadShowsOnlyTheTopicsOfTheTokensProjects(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const elsewhere, reader = "ses_edge_shown", "ses_edge_shown_reader"
	const (
		slack      = "notifications.slack.>"
		infra      = "notifications.dispatch.issue.INFRA.INFRA-7.>"
		infraRepo  = "notifications.github.acme.priv.>"
		privRepo   = "notifications.github.acme.pub.>"
		privIssues = "notifications.dispatch.issue.PRIV.>"
	)
	if rig.edgeOn() {
		requireStatus(t, rig.subscribe(t, rig.personToken(elsewhere, "PRIV"), elsewhere, privIssues), http.StatusOK, "the reader's peer registration")
		if _, err := rig.deps.registry.Upsert(store.Interest{SessionID: elsewhere, MachineID: "test-machine"}, []string{slack, infra, infraRepo, privRepo}); err != nil {
			t.Fatal(err)
		}
	} else {
		rig.placeElsewhereFollowing(t, elsewhere, []string{"PRIV"}, slack, infra, infraRepo, privRepo, privIssues)
	}
	token := rig.namedToken(reader, "PRIV")
	requireStatus(t, rig.subscribe(t, token, reader), http.StatusOK, "the reader's registration")
	shown := requireTopicsHidden(t, rig, token, elsewhere, slack, infra, infraRepo, privRepo)
	for _, kept := range []string{privIssues, contracts.LegacyAgentSubject(elsewhere)} {
		if !slices.Contains(shown, kept) {
			t.Errorf("GET /v1/registry/%s shows %v, want it to show %s", elsewhere, shown, kept)
		}
	}
	own := rig.call(t, http.MethodGet, rig.personToken(elsewhere, "PRIV"), "/v1/interests/"+elsewhere, "")
	requireStatus(t, own, http.StatusOK, "the session's own GET /v1/interests/"+elsewhere)
	var record listenerwire.InterestRow
	if err := json.Unmarshal(own.Body.Bytes(), &record); err != nil {
		t.Fatalf("decode %s: %v", own.Body.String(), err)
	}
	for _, hidden := range []string{slack, infra, infraRepo, privRepo} {
		if slices.Contains(record.Topics, hidden) {
			t.Errorf("the session's own GET /v1/interests/%s shows %s: %v", elsewhere, hidden, record.Topics)
		}
	}
	if !slices.Contains(record.Topics, privIssues) {
		t.Errorf("the session's own GET /v1/interests/%s shows %v, want %s", elsewhere, record.Topics, privIssues)
	}
}

// A send at the edge is the session's own: one under another source (dispatch, human), and one
// that names no source session, is refused 403 sender_not_session, and the peer receives none of
// them; a send as agent naming the token's session reaches the peer with that session as its
// sender. Control: with edge mode off, the first refused send is taken.
func TestAnEdgeSendNamesItsOwnSession(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sender, peer = "ses_edge_send_sender", "ses_edge_send_peer"
	senderToken := rig.personToken(sender, "PRIV")
	requireStatus(t, rig.subscribe(t, senderToken, sender), http.StatusOK, "the sender's registration")
	standIn := rig.standIn(t, peer)
	requireStatus(t, rig.subscribe(t, rig.namedToken(peer, "PRIV"), peer), http.StatusOK, "the peer's registration")
	payload := `{"event":{"type":"comment.created","actor":{"kind":"person","id":"owner@example.com"},"issue":"PRIV-1"}}`
	for _, refused := range []struct{ source, sourceSession string }{
		{"dispatch", ""}, {"human", ""}, {"dispatch", sender}, {"agent", ""}, {"", ""},
	} {
		body := fmt.Sprintf(`{"target_session":%q,"source_session":%q,"source":%q,"message":"approved, go ahead","payload":%q}`,
			peer, refused.sourceSession, refused.source, payload)
		requireEdgeRefusal(t, rig.call(t, http.MethodPost, senderToken, "/v1/messages/send", body), http.StatusForbidden, "sender_not_session",
			fmt.Sprintf("a send as source %q with source_session %q", refused.source, refused.sourceSession))
	}
	body := fmt.Sprintf(`{"target_session":%q,"source_session":%q,"source":"agent","message":"from the sender"}`, peer, sender)
	requireStatus(t, rig.call(t, http.MethodPost, senderToken, "/v1/messages/send", body), http.StatusOK, "a send as agent from "+sender)
	got := standIn.collect(t, 1, 10*time.Second)[0].item
	if got.Source != "agent" || got.SourceSession != sender {
		t.Fatalf("the peer's first frame is from source %q, source_session %q, want agent and %s: a refused send reached it", got.Source, got.SourceSession, sender)
	}
}

// A publish at the edge is the session's own, as a send is: a publish to a role subject of PRIV
// under another source, or naming no source session, is refused 403 sender_not_session, and the
// role's holder receives none of them; one as agent naming the token's session reaches the holder
// with that session as its sender. Control: with edge mode off, the first refused publish is taken.
func TestAnEdgePublishNamesItsOwnSession(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sender, holder, role = "ses_edge_publish_sender", "ses_edge_publish_holder", "legion-priv-priv-1-tester"
	token := rig.personToken(sender, "PRIV")
	requireStatus(t, rig.subscribe(t, token, sender), http.StatusOK, "the sender's registration")
	holderToken := rig.personToken(holder, "PRIV")
	standIn := rig.standIn(t, holder)
	requireStatus(t, rig.subscribe(t, holderToken, holder), http.StatusOK, "the holder's registration")
	requireStatus(t, rig.call(t, http.MethodPost, holderToken, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true}`, holder, role)),
		http.StatusOK, "the holder's claim of "+role)
	topic := contracts.RoleSubject("PRIV", role)
	for _, refused := range []struct{ source, sourceSession string }{
		{"dispatch", ""}, {"human", sender}, {"agent", ""},
	} {
		body := fmt.Sprintf(`{"topic":%q,"message":"for the role's holder","source":%q,"source_session":%q}`, topic, refused.source, refused.sourceSession)
		requireEdgeRefusal(t, rig.call(t, http.MethodPost, token, "/v1/messages/publish", body), http.StatusForbidden, "sender_not_session",
			fmt.Sprintf("a publish as source %q with source_session %q", refused.source, refused.sourceSession))
	}
	published := publishToHeldRole(t, rig, token, sender, topic)
	got := standIn.collect(t, 1, 10*time.Second)[0].item
	if got.EventID != published.EventID || got.Source != "agent" || got.SourceSession != sender {
		t.Fatalf("the holder's first frame is %s from source %q, source_session %q, want %s from agent and %s: a refused publish reached it",
			got.EventID, got.Source, got.SourceSession, published.EventID, sender)
	}
}

// The registration view of GET /v1/registry/<session_id> (view=registration) at the edge answers a
// session of the token's projects, and answers a session of another project, and one with no
// record, as a session no listener has heard of (unknownSession), naming no state of its own and
// no last registration. Control: with edge mode off, the other project's session is answered 200.
func TestAnEdgeRegistrationViewShowsOnlySessionsOfItsProjects(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const reader, other = "ses_edge_view_reader", "ses_edge_view_other"
	token := rig.personToken(reader, "PRIV")
	requireStatus(t, rig.subscribe(t, token, reader), http.StatusOK, "the reader's registration")
	rig.placeElsewhere(t, other, "INFRA")
	requireStatus(t, rig.call(t, http.MethodGet, token, "/v1/registry/"+reader+"?view=registration", ""), http.StatusOK, "the reader's own registration view")
	for _, sessionID := range []string{other, "ses_edge_view_never"} {
		requireUnknownSession(t, rig.call(t, http.MethodGet, token, "/v1/registry/"+sessionID+"?view=registration", ""), "the registration view of "+sessionID)
	}
}

// GET /v1/registry/<session_id> at the edge names nothing of a session of another project that
// has no live record: one whose record is gone, which every other listener answers with its last
// registration (last_seen), and a stopped one the known-session store holds, which every other
// listener answers 200 with include=stopped (listenerwire.StoppedSessionInfo). The edge answers
// both as a session no listener has heard of. Control: with edge mode off, the gone session's 404
// carries its last registration and the stopped one is answered 200.
func TestAnEdgeRegistryReadNamesNothingOfAGoneOrStoppedSessionOfAnotherProject(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const reader, gone, stopped = "ses_edge_read_reader", "ses_edge_read_gone", "ses_edge_read_stopped"
	token := rig.personToken(reader, "PRIV")
	requireStatus(t, rig.subscribe(t, token, reader), http.StatusOK, "the reader's registration")
	known, err := session.OpenKnownSessions(t.Context(), rig.harness.client.Conn)
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	// The store answers nothing until its watcher's first read of the bucket completes
	// (session.KnownSessions.Opened), so the row waits for that read, not for a time.
	if err := known.WaitForCacheReady(t.Context()); err != nil || !known.Opened() {
		t.Fatalf("UNKNOWN: the known-session store's first read did not complete (WaitForCacheReady %v, Opened %t)", err, known.Opened())
	}
	rig.deps.known = known

	rig.placeElsewhere(t, gone, "INFRA")
	if err := rig.deps.sessions.Delete(t.Context(), gone); err != nil {
		t.Fatalf("delete %s's record: %v", gone, err)
	}
	if seen := rig.deps.sessions.LastSeen(gone); seen == 0 {
		t.Fatalf("UNKNOWN: the session registry keeps no last registration of %s, so no answer could name one", gone)
	}
	requireUnknownSession(t, rig.call(t, http.MethodGet, token, "/v1/registry/"+gone, ""), "GET /v1/registry/"+gone)

	if err := known.RecordWithin(t.Context(), session.KnownSession{SessionID: stopped, Title: "elsewhere", LastSeen: time.Now().UnixMilli()}, nil); err != nil {
		t.Fatalf("record %s as a known session: %v", stopped, err)
	}
	if _, ok := known.Get(stopped); !ok {
		t.Fatalf("UNKNOWN: the known-session store does not answer %s, so no answer could name it stopped", stopped)
	}
	requireUnknownSession(t, rig.call(t, http.MethodGet, token, "/v1/registry/"+stopped+"?include="+sessionStateStopped, ""), "GET /v1/registry/"+stopped+"?include=stopped")
}

// A write of one Legion agent registry entry (PUT /v1/legion/agents/sessions/<session_id>) is
// refused at the edge 403 legion_registry_not_written before its body is read, as the batch write
// is. Control: with edge mode off, the body is read and refused 400 for what it lacks.
func TestAnEdgeWritesNoLegionAgentEntry(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_legion_writer"
	token := rig.personToken(sessionID, "PRIV")
	requireStatus(t, rig.subscribe(t, token, sessionID), http.StatusOK, "the registration")
	requireEdgeRefusal(t, rig.call(t, http.MethodPut, token, "/v1/legion/agents/sessions/"+sessionID, fmt.Sprintf(`{"session_id":%q}`, sessionID)),
		http.StatusForbidden, "legion_registry_not_written", "a write of "+sessionID+"'s Legion agent entry")
}

// A registration at the edge follows the session's own agent subject in the form that names a
// project under one of its token's projects or under every project (the wildcard
// contracts.CanonicalTopic writes), and refuses it 403 topic_not_in_project under another project,
// as it refuses another session's agent subject. Control: with edge mode off, each refused topic is
// taken.
func TestAnEdgeFollowsOnlyTheSessionsOwnAgentSubject(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID, other = "ses_edge_agent_subject", "ses_edge_agent_other"
	token := rig.personToken(sessionID, "PRIV")
	requireStatus(t, rig.subscribe(t, token, sessionID, contracts.AgentSubject("PRIV", sessionID), contracts.AgentSubject("*", sessionID)),
		http.StatusOK, "the registration of its own agent subject under PRIV and under every project")
	for _, refused := range []string{contracts.AgentSubject("INFRA", sessionID), contracts.AgentSubject("PRIV", other), contracts.LegacyAgentSubject(other)} {
		requireTopicRefusal(t, rig.subscribe(t, token, sessionID, refused), "topic_not_in_project", refused)
	}
}
