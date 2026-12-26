package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	unplacedTitle = "PRIV launch plan"
	unplacedDir   = "/work/PRIV"
	infraTopic    = "notifications.dispatch.issue.INFRA.>"
	infraRole     = "legion-infra-infra-3-architect"
)

func unplacedPrivacyRig(t *testing.T) (rig *privateRig, answer *privacyAnswer, intruder string) {
	t.Helper()
	rig = newPrivateRig(t)
	answer = listenerPrivacyAnswer(t, rig.harness.client, bus.PrivacyAnswerOpen)
	attachPrivacyAnswer(rig, answer)
	var owner string
	owner, intruder = rig.ownedPrivRole(t)
	requireStatus(t, rig.subscribe(t, owner, privOwner, privTopic), http.StatusOK, "the PRIV session's registration of its topic")
	if err := rig.deps.sessions.Put(privOwner, session.SessionEntry{MachineID: "shared-listener", SelfSubscribed: true,
		Title: unplacedTitle, Dir: unplacedDir, Projects: []string{"PRIV"}}); err != nil {
		t.Fatalf("give the PRIV session a title and a directory: %v", err)
	}
	requireStatus(t, rig.subscribe(t, intruder, privIntruder, infraEvent), http.StatusOK, "the INFRA session's registration of its topic")
	requireStatus(t, rig.claimAs(t, intruder, privIntruder, "lead-reviewer"), http.StatusOK, "the INFRA session's claim of a role of no project")
	losePrivacyAnswer(t, answer)
	return rig, answer, intruder
}

func requireUnplacedRefusal(t *testing.T, answer *httptest.ResponseRecorder, asked string) {
	t.Helper()
	requireEdgeRefusal(t, answer, http.StatusServiceUnavailable, privateProjectsUnknown, asked)
	if after := answer.Header().Get("Retry-After"); after != "1" {
		t.Errorf("%s: Retry-After %q, want 1", asked, after)
	}
}

func TestAnUnknownPrivacyAnswerRefusesWhatActsForAPersonOrProjectItCannotPlace(t *testing.T) {
	t.Parallel()
	rig, answer, intruder := unplacedPrivacyRig(t)
	for asked, refused := range map[string]*httptest.ResponseRecorder{
		"a registration": rig.subscribe(t, intruder, privIntruder, infraTopic),
		"an unsubscribe": rig.call(t, http.MethodPost, intruder, "/v1/interests/unsubscribe",
			fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, privIntruder, infraEvent)),
		"a removal of its interests": rig.call(t, http.MethodDelete, intruder, "/v1/interests/"+privIntruder, ""),
		"a clean stop":               rig.call(t, http.MethodDelete, intruder, "/v1/sessions/"+privIntruder, ""),
		"a send":                     rig.sendTo(t, intruder, privIntruder),
		"a publish": rig.call(t, http.MethodPost, intruder, "/v1/messages/publish",
			fmt.Sprintf(`{"topic":"notifications.team.review","source":"agent","source_session":%q,"message":"for the team"}`, privIntruder)),
		"a role claim": rig.claimAs(t, intruder, privIntruder, infraRole),
	} {
		requireUnplacedRefusal(t, refused, asked+" by a token that names a person")
	}
	row, err := rig.deps.registry.Get(t.Context(), privIntruder)
	if err != nil {
		t.Fatalf("read the refused session's interests: %v", err)
	}
	if !slices.Contains(row.Topics, infraEvent) || slices.Contains(row.Topics, infraTopic) {
		t.Errorf("the refused requests left the topics %v, want only the ones registered before them", row.Topics)
	}
	if _, err := rig.deps.sessions.Get(privIntruder); err != nil {
		t.Errorf("the refused clean stop removed the session: %v", err)
	}
	if holder := rig.holder(t, "lead-reviewer"); holder != privIntruder {
		t.Errorf("the refused requests left lead-reviewer to %q, want %s", holder, privIntruder)
	}

	const fleet, fleetToken = "ses_fleet_writer", "access-token-of-the-fleet"
	personless := jobAnswer(fleet, ciphertoken.ProjectScopeNamed, rig.caller.JKT(), "INFRA")
	rig.broker.Says(fleetToken, personless)
	requireStatus(t, rig.subscribe(t, fleetToken, fleet, infraTopic), http.StatusOK, "a personless token's registration for its own project")
	requireStatus(t, rig.claimAs(t, fleetToken, fleet, infraRole), http.StatusOK, "a personless token's claim of its own project's role")
	requireUnplacedRefusal(t, rig.subscribe(t, fleetToken, fleet, privTopic), "a personless token's registration of PRIV's topic")
	requireUnplacedRefusal(t, rig.claimAs(t, fleetToken, fleet, privRole), "a personless token's claim of PRIV's role")

	for name, call := range rig.services(t) {
		sessionID := "ses_" + strings.ReplaceAll(strings.ToLower(name), " ", "_")
		requireStatus(t, call(http.MethodPost, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", privTopic)),
			http.StatusOK, "a registration on "+name)
		if row := listed(t, call(http.MethodGet, "/v1/sessions", ""))[privOwner]; row.Title != unplacedTitle || row.Dir != unplacedDir {
			t.Errorf("%s lists PRIV's session with title %q and directory %q, want both as while the answer is known", name, row.Title, row.Dir)
		}
	}

	answer.read = bus.ReadPrivacyAnswer
	answer.refresh(t.Context())
	requireStatus(t, rig.subscribe(t, intruder, privIntruder, infraTopic), http.StatusOK, "the same registration once the answer returns")
	requireStatus(t, rig.sendTo(t, intruder, privIntruder), http.StatusOK, "the same send once the answer returns")
}

func TestATokenThatNamesNoProjectReadsOnlyTheIdentifiersOfSessionsNobodyCanPlace(t *testing.T) {
	t.Parallel()
	rig, answer, intruder := unplacedPrivacyRig(t)
	agent := legionAgentEntry(privOwner, "PRIV-7", "architect")
	agent.LegionProject, agent.RoleToken = "priv", legionclaim.RoleToken("priv", "PRIV-7", "architect")
	putLegionAgent(t, rig.agents, agent)
	token := rig.personToken("ses_names_no_project")

	for _, path := range []string{
		"/v1/sessions",
		"/v1/registry/" + privOwner,
		"/v1/interests/",
		"/v1/interests/" + privOwner,
		"/v1/roles/" + privRole,
		"/v1/legion/agents?issue=PRIV-7",
		"/v1/legion/agents/sessions/" + privOwner,
		"/v1/legion/agents/roles/" + agent.RoleToken,
	} {
		read := rig.call(t, http.MethodGet, token, path, "")
		requireStatus(t, read, http.StatusOK, "GET "+path)
		body := read.Body.String()
		if !strings.Contains(body, privOwner) {
			t.Errorf("GET %s answers %s, want the session's identifier %s", path, body, privOwner)
		}
		for _, text := range []string{unplacedTitle, unplacedDir, "shared-listener", privTopic, agent.Title, agent.Issue} {
			if strings.Contains(body, text) {
				t.Errorf("GET %s answers %s, which holds %q of a session nobody can place", path, body, text)
			}
		}
	}

	for _, query := range []string{"?title=PRIV&dir=/work", "?title=matches-nothing&dir=/nowhere"} {
		rows := listed(t, rig.call(t, http.MethodGet, token, "/v1/sessions"+query, ""))
		for _, sessionID := range []string{privOwner, privIntruder} {
			want := listenerwire.SessionInfo{SessionID: sessionID, Capabilities: []string{}, Topics: []string{}, Roles: []string{}}
			if row, found := rows[sessionID]; !found || !reflect.DeepEqual(row, want) {
				t.Errorf("GET /v1/sessions%s lists %s as %+v (listed: %t), want its identifier alone whatever the filter", query, sessionID, row, found)
			}
		}
	}

	requireUnplacedRefusal(t, rig.call(t, http.MethodGet, token, "/v1/roles/legion-priv-priv-8-architect", ""), "a read of PRIV's role that no session holds")
	requireUnplacedRefusal(t, rig.call(t, http.MethodGet, intruder, "/v1/registry/"+privOwner, ""), "a read of PRIV's session by a token that names INFRA")
	own := rig.call(t, http.MethodGet, intruder, "/v1/registry/"+privIntruder, "")
	requireStatus(t, own, http.StatusOK, "a read of INFRA's session by a token that names INFRA")
	if !strings.Contains(own.Body.String(), infraEvent) {
		t.Errorf("INFRA's own session reads %s, want its topics as while the answer is known", own.Body.String())
	}
	for _, path := range []string{
		"/v1/sessions/" + privOwner + "/successors",
		"/v1/registry/" + privOwner + "?view=registration",
	} {
		requireUnplacedRefusal(t, rig.call(t, http.MethodGet, token, path, ""), "GET "+path+" with no named project")
	}
	answer.read = bus.ReadPrivacyAnswer
	answer.refresh(t.Context())
	successors := rig.call(t, http.MethodGet, token, "/v1/sessions/"+privOwner+"/successors", "")
	requireStatus(t, successors, http.StatusOK, "the successors once the answer is known")
	var chain listenerwire.SessionSuccessors
	if err := json.Unmarshal(successors.Body.Bytes(), &chain); err != nil || chain.SessionID != privOwner || len(chain.Successors) != 0 {
		t.Fatalf("known successors = %s, error %v, want the named session with no successors", successors.Body.String(), err)
	}
	registration := rig.call(t, http.MethodGet, token, "/v1/registry/"+privOwner+"?view=registration", "")
	requireStatus(t, registration, http.StatusOK, "the registration once the answer is known")
	var registered listenerwire.SessionRegistration
	if err := json.Unmarshal(registration.Body.Bytes(), &registered); err != nil || registered.SessionID != privOwner || registered.State != session.Live || registered.UpdatedAt == 0 {
		t.Fatalf("known registration = %s, error %v, want the live session's state and update time", registration.Body.String(), err)
	}
}

func TestAnEdgeListenerRefusesAPersonWhileThePrivacyAnswerIsUnknown(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	answer := listenerPrivacyAnswer(t, rig.harness.client, bus.PrivacyAnswerOpen)
	rig.deps.privacy, rig.deps.delivery.privacy, rig.relays.cfg.privacy = answer, answer, answer
	const sessionID = "ses_edge_person"
	token := rig.personToken(sessionID, "PRIV")
	losePrivacyAnswer(t, answer)
	requireUnplacedRefusal(t, rig.subscribe(t, token, sessionID), "a registration at the edge")
	answer.read = bus.ReadPrivacyAnswer
	answer.refresh(t.Context())
	requireStatus(t, rig.subscribe(t, token, sessionID), http.StatusOK, "the same registration once the answer returns")
}
