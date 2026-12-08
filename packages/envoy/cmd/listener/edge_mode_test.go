package main

// edge_mode_test.go holds the request rules of a session a listener holds to some projects (a
// limited member's, withLimitedHold, and an edge-forwarded agent token's, withAgentHold) on a real
// bus: the topics a session follows and the stored topics a plan brings in, the roles a session
// claims, the sends and publishes, the reads, and the record of the registering token's projects
// on each session; and the edge listener's start. The rows of the roles a session brings to a hold
// and of a role read naming an outside holder are in edge_roles_test.go, and the rig every one of
// them runs on is in edge_rig_test.go: a listener that holds each limited member's session to its
// token's projects (newEdgeRig). The control of a row is the same row on a rig that holds no
// session (newEdgeRigHolding with held false), which answers as every listener does, and each row
// fails there naming the call it expected refused.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// Every subject of no project but GitHub's is refused 403 topic_not_in_project: the
// intakes, the shared wake, the listener's own lanes.
func TestAnEdgeRefusesEverySubjectOfNoProjectButGitHub(t *testing.T) {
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

// A token that lists two projects is held to both, as a token of one project is held to it: its
// session follows the topics of each and claims a role of each, and is refused another project's
// topic and role. Control: on a listener that holds no session the INFRA topic and the INFRA role
// are taken.
func TestAnEdgeHoldsATokenOfTwoServedProjectsToBoth(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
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

// The publish rule: a held session publishes only a role subject of its project in the form that
// names the project, for a role that works for that project (contracts.ClaimProject): a Legion
// role of the project, or a free-form role under it. Anything else is 403 topic_not_published, a
// Legion role of another project named under this one among it. A publish the rule takes reaches
// the role's holder.
func TestEdgePublishesOnlyRoleSubjectsOfItsProjects(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID, holder = "ses_edge_publisher", "ses_edge_publisher_holder"
	token := rig.personToken(sessionID, "PRIV")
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
	standIn := startSessionStandIn(t, rig.url, holder, answerDone)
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
		if _, err := rig.deps.registry.SetRole(holder, "test-machine", role, false); err != nil {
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
	requireEdgeRefusal(t, rig.call(t, http.MethodGet, token, "/v1/interests/ses_infra_agent", ""), http.StatusForbidden, "session_not_in_project", "GET /v1/interests/ses_infra_agent")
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
// listener's, and GET /v1/registry/<session_id> answers it.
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
	if !strings.Contains(listed.Body.String(), `"projects":["PRIV"]`) {
		t.Fatalf("GET /v1/registry/%s answers %s, want the entry's projects [PRIV]", sessionID, listed.Body.String())
	}
}

// The start rule of edge mode: an edge listener (ENVOY_EDGE_UPSTREAM_URL) refuses to start beside
// any setting it does not read that would admit a caller by something other than a Dispatch agent
// token, hold a project list, reach the secrets broker, connect to NATS as a stored seed or serve a
// route it does not, each refusal naming the variable; and every listener, an edge or not, refuses
// the retired ENVOY_EDGE_PROJECTS, naming it and that the edge reads each token's projects from
// Dispatch. A setting set blank is unset. The last row starts the built binary that way.
func TestEdgeRefusesToStartBesideSharedCredentials(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		extra []string
		names string
	}{
		{extra: []string{"ENVOY_API_TOKEN=shared"}, names: "ENVOY_API_TOKEN"},
		{extra: []string{"ENVOY_OIDC_ISSUER=https://issuer.example", "ENVOY_OIDC_AUDIENCE=envoy"}, names: "ENVOY_OIDC_AUDIENCE, ENVOY_OIDC_ISSUER"},
		{extra: []string{"ENVOY_OIDC_ACCOUNTS=system:serviceaccount:a:b"}, names: "ENVOY_OIDC_ACCOUNTS"},
		{extra: []string{"ENVOY_OIDC_GOOGLE_AUDIENCE=envoy"}, names: "ENVOY_OIDC_GOOGLE_AUDIENCE"},
		{extra: []string{"ENVOY_EDGE_HOP_OIDC_ISSUER=https://issuer.example"}, names: "ENVOY_EDGE_HOP_OIDC_ISSUER"},
		{extra: []string{"ENVOY_EDGE_ACCOUNTS=system:serviceaccount:a:edge"}, names: "ENVOY_EDGE_ACCOUNTS"},
		{extra: []string{"ENVOY_WEBHOOKS=github"}, names: "ENVOY_WEBHOOKS"},
		{extra: []string{"ENVOY_GITHUB_WEBHOOK_SECRET=s"}, names: "ENVOY_GITHUB_WEBHOOK_SECRET"},
		{extra: []string{"ENVOY_SLACK_SIGNING_SECRET=s"}, names: "ENVOY_SLACK_SIGNING_SECRET"},
		{extra: []string{"ENVOY_AGENT_SECRETS_URL=http://broker.example"}, names: "ENVOY_AGENT_SECRETS_URL"},
		{extra: []string{"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=/var/run/secrets/broker/token"}, names: "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"},
		{extra: []string{"ENVOY_PUBLIC_URL=https://edge.example"}, names: "ENVOY_PUBLIC_URL"},
		{extra: []string{"NATS_NKEY_SEED=SUAEXAMPLE"}, names: "NATS_NKEY_SEED"},
		{extra: []string{"NATS_NKEY_SEED_FILE=/var/run/secrets/nats/seed"}, names: "NATS_NKEY_SEED_FILE"},
	} {
		err := validateEdgeMode(true, tc.extra)
		if err == nil || !strings.HasPrefix(err.Error(), tc.names+" set beside ENVOY_EDGE_UPSTREAM_URL") {
			t.Errorf("an edge listener with %v: %v, want a refusal naming %s beside ENVOY_EDGE_UPSTREAM_URL", tc.extra, err, tc.names)
		}
		if err := validateEdgeMode(false, tc.extra); err != nil {
			t.Errorf("a listener that is no edge with %v: %v, want it to start", tc.extra, err)
		}
	}
	if err := validateEdgeMode(true, []string{"ENVOY_API_TOKEN= ", "ENVOY_OIDC_ISSUER="}); err != nil {
		t.Fatalf("an edge listener whose refused settings are blank: %v, want it to start", err)
	}
	for _, edge := range []bool{true, false} {
		err := validateEdgeMode(edge, []string{"ENVOY_EDGE_PROJECTS=PRIV"})
		if err == nil || !strings.Contains(err.Error(), "ENVOY_EDGE_PROJECTS is retired") || !strings.Contains(err.Error(), "Dispatch") {
			t.Errorf("a listener (edge %t) with ENVOY_EDGE_PROJECTS=PRIV: %v, want a refusal naming the retired setting and that the edge reads each token's projects from Dispatch", edge, err)
		}
	}

	binary := cmdtest.Build(t, "envoy-listener")
	listener := startListenerProcess(t, binary, testnats.URL(t), "edge-refused", "ENVOY_EDGE_UPSTREAM_URL=http://127.0.0.1:9")
	listener.WaitExit(t, "it was started with ENVOY_EDGE_UPSTREAM_URL beside ENVOY_API_TOKEN, which it must refuse")
	if out := listener.Output.String(); listener.Cmd.ProcessState.Success() || !strings.Contains(out, "ENVOY_API_TOKEN") || !strings.Contains(out, "ENVOY_EDGE_UPSTREAM_URL") {
		t.Fatalf("the listener with ENVOY_EDGE_UPSTREAM_URL beside ENVOY_API_TOKEN exited %v, want a refusal naming both:\n%s", listener.Cmd.ProcessState, out)
	}
}

// An edge listener refuses to start beside ENVOY_DISPATCH_PRINCIPAL, in either of its shapes,
// naming the variable: Dispatch sends its role-marked messages through a shared listener, and no
// session of the edge sends as Dispatch, so the edge names no principal whose send may carry a
// role mark. A value of white space alone names no principal, and the edge starts.
func TestAnEdgeRefusesToStartBesideDispatchsPrincipal(t *testing.T) {
	t.Parallel()
	for _, principal := range []string{"system:serviceaccount:dispatch:example-dispatch", "dispatch@example.iam.gserviceaccount.com"} {
		err := validateEdgeMode(true, []string{"ENVOY_DISPATCH_PRINCIPAL=" + principal})
		if err == nil || !strings.Contains(err.Error(), "ENVOY_DISPATCH_PRINCIPAL") || !strings.Contains(err.Error(), "ENVOY_EDGE_UPSTREAM_URL") {
			t.Errorf("an edge listener with ENVOY_DISPATCH_PRINCIPAL=%s: %v, want a refusal naming ENVOY_DISPATCH_PRINCIPAL and ENVOY_EDGE_UPSTREAM_URL", principal, err)
		}
	}
	if err := validateEdgeMode(true, []string{"ENVOY_DISPATCH_PRINCIPAL= "}); err != nil {
		t.Fatalf("an edge listener whose ENVOY_DISPATCH_PRINCIPAL is white space alone: %v, want it to start", err)
	}
}

// An edge listener refuses to start beside ENVOY_LEGION_DAEMON_PRINCIPALS, in either principal
// shape, naming the variable and not a principal's own refusal: the edge admits a Dispatch agent
// token alone, so no daemon's identity token reaches its delete route. A value of white space
// alone names no daemon, and the edge starts.
func TestAnEdgeRefusesToStartBesideALegionDaemonsPrincipal(t *testing.T) {
	t.Parallel()
	for _, entry := range []string{"system:serviceaccount:legion:example-daemon=PRIV", "daemon@example.iam.gserviceaccount.com=PRIV"} {
		err := validateEdgeMode(true, []string{"ENVOY_LEGION_DAEMON_PRINCIPALS=" + entry})
		want := "ENVOY_LEGION_DAEMON_PRINCIPALS set beside ENVOY_EDGE_UPSTREAM_URL"
		if err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("an edge listener with ENVOY_LEGION_DAEMON_PRINCIPALS=%s: %v, want the edge's refusal beginning %q", entry, err, want)
		}
	}
	if err := validateEdgeMode(true, []string{"ENVOY_LEGION_DAEMON_PRINCIPALS= "}); err != nil {
		t.Fatalf("an edge listener whose ENVOY_LEGION_DAEMON_PRINCIPALS is white space alone: %v, want it to start", err)
	}
}

// A registration the hold refuses names exactly the topics it refuses, as the registration carried
// them, so the client drops those and registers the rest again; the allowed topic beside them is
// named nowhere, and nothing of the registration is stored.
func TestAnEdgeRefusalNamesOnlyTheRefusedTopics(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_mixed"
	token := rig.personToken(sessionID, "PRIV")
	const refused, allowed = "notifications.dispatch.issue.INFRA.>", "notifications.dispatch.issue.PRIV.>"
	requireTopicRefusal(t, rig.subscribe(t, token, sessionID, refused, allowed), "topic_not_in_project", refused)
	if _, err := rig.deps.registry.Get(t.Context(), sessionID); err == nil {
		t.Fatalf("a refused registration stored %s's interest record", sessionID)
	}
	// A refusal of several topics names every topic it refuses, in the request's order.
	requireTopicRefusal(t, rig.subscribe(t, token, sessionID, "notifications.slack.>", allowed, refused), "topic_not_in_project",
		"notifications.slack.>", refused)
	requireStatus(t, rig.subscribe(t, token, sessionID, allowed), http.StatusOK, "the registration of the allowed topic alone")
}

// The listener links no package of Dispatch's store and no PostgreSQL driver: a held session's
// projects are its token's, as the view of envoy_private_projects or Dispatch's answer for an
// agent token (internal/agenttoken, over HTTP) gives them, and the listener asks nothing of
// internal/dispatch/access. A listing that names no package, the listener among them, has read
// nothing and fails as UNKNOWN.
func TestEdgeListenerLinksNoDispatchStore(t *testing.T) {
	t.Parallel()
	const self = "github.com/sjawhar/envoy/cmd/listener"
	out, err := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", ".").Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	listed, found := 0, false
	for line := range strings.Lines(string(out)) {
		path := strings.TrimSpace(line)
		listed++
		switch {
		case path == self:
			found = true
		case path == "github.com/sjawhar/envoy/internal/dispatch/store", strings.HasPrefix(path, "github.com/jackc/pgx"):
			t.Errorf("the listener links %s", path)
		}
	}
	if listed == 0 || !found {
		t.Fatalf("UNKNOWN: go list -deps listed %d packages and %s among them: %t", listed, self, found)
	}
}

// The topics a session's interest row already holds, which another listener stored for it under
// a token of other projects, are held to the hold's rule as the topics a registration names are:
// the session registers held to PRIV naming a topic of PRIV alone, and its row's subject of no
// project (notifications.slack.>) and its INFRA issue topic are dropped from the row and from its
// consumer's filter, each named in the answer's warnings, while its GitHub topic stays. No event
// of a dropped topic reaches the session, and another PRIV session's GET /v1/sessions and GET
// /v1/registry/<id> show none of them.
func TestAnEdgeDropsTheStoredTopicsOfOtherProjects(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const moved, reader = "ses_edge_moved", "ses_edge_moved_reader"
	const (
		slack      = "notifications.slack.>"
		infra      = "notifications.dispatch.issue.INFRA.INFRA-7.>"
		privRepo   = "notifications.github.acme.pub.>"
		privIssues = "notifications.dispatch.issue.PRIV.>"
	)
	rig.placeElsewhereFollowing(t, moved, []string{}, slack, infra, privRepo)
	standIn := startSessionStandIn(t, rig.url, moved, answerDone)
	answer := rig.subscribe(t, rig.personToken(moved, "PRIV"), moved, privIssues)
	requireStatus(t, answer, http.StatusOK, "the moved session's registration held to PRIV")
	warnings := registrationWarnings(t, answer)
	for _, dropped := range []string{slack, infra} {
		requireWarning(t, warnings, dropped+" was removed")
	}
	row := bucketInterestRow(t, rig.harness.client, moved)
	for _, dropped := range []string{slack, infra} {
		if slices.Contains(row.Topics, dropped) {
			t.Errorf("after the registration at the edge %s's row still holds %s: %v", moved, dropped, row.Topics)
		}
	}
	if !slices.Contains(row.Topics, privRepo) || !slices.Contains(row.Topics, privIssues) {
		t.Errorf("after the registration at the edge %s's row is %v, want it to keep %s and %s", moved, row.Topics, privRepo, privIssues)
	}

	rig.storeEvent(t, "notifications.slack.T1.C1.message")
	rig.storeEvent(t, "notifications.dispatch.issue.INFRA.INFRA-7.comment.created")
	priv, _ := rig.storeEvent(t, "notifications.dispatch.issue.PRIV.PRIV-1.comment.created")
	// The frames go in stream order, so PRIV's event arriving first is the proof that neither of
	// the two before it was relayed.
	frames := standIn.collect(t, 1, 10*time.Second)
	if frames[0].item.EventID != priv.EventID {
		t.Fatalf("the moved session's first frame is %s on %s, want PRIV's event: an event of a stored topic of another project reached it",
			frames[0].item.EventID, frames[0].item.Topic)
	}
	requireFrames(t, frames, priv)

	token := rig.namedToken(reader, "PRIV")
	requireStatus(t, rig.subscribe(t, token, reader), http.StatusOK, "the reader's registration")
	shown := requireTopicsHidden(t, rig, token, moved, slack, infra)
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

	answer := rig.subscribe(t, token, sessionID, privIssues)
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

// A held read shows a session's topics of the reader's projects alone, also before the session
// registers under the hold: a session another listener registered under a PRIV token, whose row
// holds a subject of no project and an INFRA issue topic beside its GitHub topic and its PRIV
// topic, is listed to a PRIV reader without the first two, by GET /v1/sessions and by GET
// /v1/registry/<id>, and the session's own GET /v1/interests/<id> held to PRIV shows its own
// record the same way.
func TestAnEdgeReadShowsOnlyTheTopicsOfTheTokensProjects(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const elsewhere, reader = "ses_edge_shown", "ses_edge_shown_reader"
	const (
		slack      = "notifications.slack.>"
		infra      = "notifications.dispatch.issue.INFRA.INFRA-7.>"
		privRepo   = "notifications.github.acme.pub.>"
		privIssues = "notifications.dispatch.issue.PRIV.>"
	)
	rig.placeElsewhereFollowing(t, elsewhere, []string{"PRIV"}, slack, infra, privRepo, privIssues)
	token := rig.namedToken(reader, "PRIV")
	requireStatus(t, rig.subscribe(t, token, reader), http.StatusOK, "the reader's registration")
	shown := requireTopicsHidden(t, rig, token, elsewhere, slack, infra)
	for _, kept := range []string{privRepo, privIssues, contracts.LegacyAgentSubject(elsewhere)} {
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
	for _, hidden := range []string{slack, infra} {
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
	standIn := startSessionStandIn(t, rig.url, peer, answerDone)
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
	standIn := startSessionStandIn(t, rig.url, holder, answerDone)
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

	if err := known.RecordWithin(t.Context(), session.KnownSession{SessionID: stopped, Title: "elsewhere", LastSeen: time.Now().UnixMilli()}); err != nil {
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
