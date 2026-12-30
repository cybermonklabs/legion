package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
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

	answer.read = bus.ReadPrivacyAnswer
	answer.refresh(t.Context())
	requireStatus(t, rig.subscribe(t, intruder, privIntruder, infraTopic), http.StatusOK, "the same registration once the answer returns")
	requireStatus(t, rig.sendTo(t, intruder, privIntruder), http.StatusOK, "the same send once the answer returns")
}

func TestAnUnknownPrivacyAnswerRefusesACallerWithoutATokenOnlyWhatNamesAProjectItCannotPlace(t *testing.T) {
	t.Parallel()
	const teamTopic = "notifications.team.review"
	rig, answer, _ := unplacedPrivacyRig(t)
	services := rig.services(t)
	sessionOf := func(name string) string { return "ses_" + strings.ReplaceAll(strings.ToLower(name), " ", "_") }
	namesPRIV := func(name string) map[string]*httptest.ResponseRecorder {
		t.Helper()
		call, sessionID := services[name], sessionOf(name)
		return map[string]*httptest.ResponseRecorder{
			"a registration of PRIV's topic": call(http.MethodPost, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", privTopic)),
			"a claim of PRIV's role":         call(http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, privRole)),
			"a publish to PRIV's role": call(http.MethodPost, "/v1/messages/publish",
				fmt.Sprintf(`{"topic":%q,"source_session":%q,"message":"for PRIV"}`, contracts.RoleTopicPrefix+privRole, sessionID)),
			"a send to PRIV's session": call(http.MethodPost, sendRoute,
				fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for PRIV"}`, privOwner, sessionID)),
		}
	}
	for name, call := range services {
		sessionID := sessionOf(name)
		requireStatus(t, call(http.MethodPost, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", teamTopic)),
			http.StatusOK, name+"'s registration of a topic of no project")
		requireStatus(t, call(http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, strings.ReplaceAll(strings.ToLower(name), " ", "-")+"-lead")),
			http.StatusOK, name+"'s claim of a role of no project")
		requireStatus(t, call(http.MethodPost, "/v1/messages/publish", fmt.Sprintf(`{"topic":%q,"source_session":%q,"message":"for the team"}`, teamTopic, sessionID)),
			http.StatusOK, name+"'s publish to a topic of no project")
		requireStatus(t, call(http.MethodPost, sendRoute, fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for itself"}`, sessionID, sessionID)),
			http.StatusOK, name+"'s send to a session of no project")
		for asked, refused := range namesPRIV(name) {
			requireUnplacedRefusal(t, refused, asked+" by "+name)
		}
		identifier := listenerwire.SessionInfo{SessionID: privOwner, Capabilities: []string{}, Topics: []string{}, Roles: []string{}}
		if row := listed(t, call(http.MethodGet, "/v1/sessions", ""))[privOwner]; !reflect.DeepEqual(row, identifier) {
			t.Errorf("%s lists PRIV's session as %+v, want its identifier alone", name, row)
		}
	}
	const dispatches = "ses_registered_by_dispatch"
	requireStatus(t, rig.callDispatch(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(dispatches, "epoch-1", privTopic)),
		http.StatusOK, "Dispatch's registration of PRIV's topic")
	if row := listed(t, rig.callDispatch(t, http.MethodGet, "/v1/sessions", ""))[privOwner]; row.Title != unplacedTitle || row.Dir != unplacedDir {
		t.Errorf("Dispatch lists PRIV's session with title %q and directory %q, want both", row.Title, row.Dir)
	}

	rig.makePrivate(t, "PRIV")
	for name, call := range services {
		refused := namesPRIV(name)
		for asked, reason := range map[string]string{
			"a registration of PRIV's topic": edgeTopicNotInProject,
			"a claim of PRIV's role":         edgeRoleNotInProject,
			"a publish to PRIV's role":       edgeTopicNotInProject,
		} {
			requireEdgeRefusal(t, refused[asked], http.StatusForbidden, reason, asked+", which the list holds, by "+name)
		}
		requireStatus(t, refused["a send to PRIV's session"], http.StatusNotFound, "a send to the session of PRIV, which the list holds, by "+name)
		if row, shown := listed(t, call(http.MethodGet, "/v1/sessions", ""))[privOwner]; shown {
			t.Errorf("%s lists the session of PRIV, which the list holds, as %+v", name, row)
		}
	}

	rig.makePublic(t, "PRIV")
	answer.read = bus.ReadPrivacyAnswer
	answer.refresh(t.Context())
	for name, call := range services {
		if row := listed(t, call(http.MethodGet, "/v1/sessions", ""))[privOwner]; row.Title != unplacedTitle || row.Dir != unplacedDir {
			t.Errorf("once the answer returns, %s lists PRIV's session with title %q and directory %q, want both", name, row.Title, row.Dir)
		}
		answered := namesPRIV(name)
		for _, asked := range []string{"a registration of PRIV's topic", "a publish to PRIV's role", "a send to PRIV's session"} {
			requireStatus(t, answered[asked], http.StatusOK, "once the answer returns, "+asked+" by "+name)
		}
	}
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
	unlisted := rig.call(t, http.MethodGet, intruder, "/v1/registry/"+privOwner, "")
	requireStatus(t, unlisted, http.StatusOK, "a read by a token that names INFRA of a session whose project the list does not hold")
	if !strings.Contains(unlisted.Body.String(), unplacedTitle) {
		t.Errorf("the session of a project the list does not hold reads %s, want its title as while the answer is known", unlisted.Body.String())
	}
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

func requireAsMissing(t *testing.T, asked string, status int, hidden, missing string, ask func(id string) *httptest.ResponseRecorder) {
	t.Helper()
	got, unknown := ask(hidden), ask(missing)
	want := strings.ReplaceAll(unknown.Body.String(), missing, hidden)
	if got.Code != status || unknown.Code != status || got.Body.String() != want {
		t.Errorf("%s: %s is answered %d %s and %s %d %s, want %d and one body for both", asked,
			hidden, got.Code, strings.TrimSpace(got.Body.String()), missing, unknown.Code, strings.TrimSpace(unknown.Body.String()), status)
	}
}

func (p *privateRig) reads(t *testing.T, token, path string) func(id string) *httptest.ResponseRecorder {
	return func(id string) *httptest.ResponseRecorder {
		t.Helper()
		return p.call(t, http.MethodGet, token, fmt.Sprintf(path, id), "")
	}
}

func TestAListedProjectsSessionIsAnsweredAsAMissingOneWhileThePrivacyAnswerIsUnknown(t *testing.T) {
	t.Parallel()
	const missing, stopped, public = "ses_no_such_session", "ses_priv_stopped", "ses_pub_worker"
	const heldRole, vacantRole = "lead-reviewer", "nobody-holds-this"
	const heldPubRole, vacantPubRole = "legion-pub-pub-3-architect", "legion-pub-pub-4-architect"
	const vacantPrivRole = "legion-priv-priv-8-architect"
	const fleet, fleetToken = "ses_fleet_writer", "access-token-of-the-fleet"
	rig := newPrivateRig(t)
	answer := listenerPrivacyAnswer(t, rig.harness.client, bus.PrivacyAnswerRestricted)
	attachPrivacyAnswer(rig, answer)
	owner, intruder := rig.ownedPrivRole(t)
	for _, role := range []string{heldRole, heldPubRole} {
		requireStatus(t, rig.claimAs(t, owner, privOwner, role), http.StatusOK, "the PRIV session's claim of "+role)
	}
	requireStatus(t, rig.subscribe(t, rig.namedToken(stopped, "PRIV"), stopped, privTopic), http.StatusOK, "the registration of PRIV's session that stops")
	stopSession(t, rig.mux, stopped, "")
	testwait.Eventually(t, "the known-session record of PRIV's stopped session", func() bool {
		record, recorded := rig.deps.known.Get(stopped)
		return recorded && slices.Equal(record.ScopeProjects(), []string{"PRIV"})
	})
	for _, entry := range []session.SessionEntry{
		{SessionID: privOwner, Title: unplacedTitle, Dir: unplacedDir, Projects: []string{"PRIV"}},
		{SessionID: public, Title: "PUB launch plan", Dir: "/work/PUB", Projects: []string{"PUB"}},
	} {
		entry.MachineID, entry.SelfSubscribed = "shared-listener", true
		if err := rig.deps.sessions.Put(entry.SessionID, entry); err != nil {
			t.Fatalf("register %s with a title and a directory: %v", entry.SessionID, err)
		}
	}
	agent := legionAgentEntry(privOwner, "PRIV-7", "architect")
	agent.LegionProject, agent.RoleToken = "priv", legionclaim.RoleToken("priv", "PRIV-7", "architect")
	putLegionAgent(t, rig.agents, agent)
	rig.broker.Says(fleetToken, jobAnswer(fleet, ciphertoken.ProjectScopeNamed, rig.caller.JKT(), "INFRA"))
	rig.makePrivate(t, "PRIV")
	known := rig.call(t, http.MethodGet, intruder, "/v1/registry/"+public, "")
	requireStatus(t, known, http.StatusOK, "the INFRA token's read of PUB's session while the answer is known")
	losePrivacyAnswer(t, answer)

	nameless := rig.personToken("ses_names_no_project")
	for _, token := range []string{intruder, nameless} {
		for _, row := range []struct {
			path, hidden, missing string
			status                int
		}{
			{"/v1/registry/%s", privOwner, missing, http.StatusNotFound},
			{"/v1/registry/%s?include=stopped", stopped, missing, http.StatusNotFound},
			{"/v1/registry/%s?view=registration", privOwner, missing, http.StatusNotFound},
			{"/v1/sessions?ids=%s", privOwner, missing, http.StatusOK},
			{"/v1/sessions?ids=%s&title=PRIV&dir=/work", privOwner, missing, http.StatusOK},
			{"/v1/sessions?ids=%s&title=matches-nothing", privOwner, missing, http.StatusOK},
			{"/v1/sessions?ids=%s&dir=/nowhere", privOwner, missing, http.StatusOK},
			{"/v1/sessions/%s/successors", privOwner, missing, http.StatusOK},
			{"/v1/interests/%s", privOwner, missing, http.StatusNotFound},
			{"/v1/legion/agents/sessions/%s", privOwner, missing, http.StatusNotFound},
			{"/v1/legion/agents?issue=%s", "PRIV-7", "PRIV-8", http.StatusOK},
			{"/v1/legion/agents/roles/%s", agent.RoleToken, vacantPrivRole, http.StatusOK},
			{"/v1/roles/%s", heldRole, vacantRole, http.StatusNotFound},
			{"/v1/roles/%s", privRole, vacantPrivRole, http.StatusForbidden},
		} {
			requireAsMissing(t, "GET "+row.path+" with "+token, row.status, row.hidden, row.missing, rig.reads(t, token, row.path))
		}
	}
	requireAsMissing(t, "the INFRA token's read of a PUB role", http.StatusNotFound,
		heldPubRole, vacantPubRole, rig.reads(t, intruder, "/v1/roles/%s"))
	requireAsMissing(t, "the read of a PUB role by a token that names no project", http.StatusServiceUnavailable,
		heldPubRole, vacantPubRole, rig.reads(t, nameless, "/v1/roles/%s"))

	if read := rig.call(t, http.MethodGet, intruder, "/v1/registry/"+public, ""); read.Code != http.StatusOK || read.Body.String() != known.Body.String() {
		t.Errorf("the INFRA token reads PUB's session as %d %s, want it as while the answer is known, %s", read.Code, read.Body.String(), known.Body.String())
	}
	rows := listed(t, rig.call(t, http.MethodGet, nameless, "/v1/sessions?title=matches-nothing", ""))
	identifier := listenerwire.SessionInfo{SessionID: public, Capabilities: []string{}, Topics: []string{}, Roles: []string{}}
	if row := rows[public]; !reflect.DeepEqual(row, identifier) {
		t.Errorf("a token that names no project lists PUB's session as %+v, want its identifier alone whatever the title", row)
	}
	if row, shown := rows[privOwner]; shown {
		t.Errorf("a token that names no project lists PRIV's session as %+v, want it absent", row)
	}

	send := func(target string) *httptest.ResponseRecorder {
		return rig.call(t, http.MethodPost, fleetToken, sendRoute,
			fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"from the fleet"}`, target, fleet))
	}
	requireAsMissing(t, "a personless token's send", http.StatusNotFound, privOwner, missing, send)
	requireEdgeRefusal(t, rig.claimAs(t, fleetToken, fleet, privRole), http.StatusForbidden, edgeRoleNotInProject, "a personless token's claim of PRIV's role")
	requireEdgeRefusal(t, rig.subscribe(t, fleetToken, fleet, privTopic), http.StatusForbidden, edgeTopicNotInProject, "a personless token's registration of PRIV's topic")
	requireUnplacedRefusal(t, send(public), "a personless token's send to PUB's session")
	requireUnplacedRefusal(t, rig.claimAs(t, fleetToken, fleet, vacantPubRole), "a personless token's claim of PUB's role")
	requireUnplacedRefusal(t, rig.subscribe(t, fleetToken, fleet, "notifications.dispatch.issue.PUB.>"), "a personless token's registration of PUB's topic")

	reader := rig.personToken("ses_priv_reader", "INFRA", "PRIV")
	for _, row := range []struct{ path, want string }{
		{"/v1/registry/" + privOwner, unplacedTitle},
		{"/v1/registry/" + stopped + "?include=stopped", stopped},
		{"/v1/registry/" + privOwner + "?view=registration", privOwner},
		{"/v1/sessions?ids=" + privOwner + "&title=PRIV&dir=/work", unplacedTitle},
		{"/v1/interests/" + privOwner, privOwner},
		{"/v1/legion/agents/sessions/" + privOwner, agent.Title},
		{"/v1/legion/agents?issue=PRIV-7", agent.Title},
		{"/v1/legion/agents/roles/" + agent.RoleToken, agent.Title},
		{"/v1/roles/" + heldRole, unplacedTitle},
		{"/v1/roles/" + privRole, unplacedTitle},
	} {
		read := rig.call(t, http.MethodGet, reader, row.path, "")
		requireStatus(t, read, http.StatusOK, "GET "+row.path+" with a token that names PRIV")
		if !strings.Contains(read.Body.String(), row.want) {
			t.Errorf("GET %s with a token that names PRIV answers %s, want %q in it", row.path, read.Body.String(), row.want)
		}
	}
}

func TestTheListOfPrivateProjectsDecidesBeforeTheUnknownPrivacyAnswer(t *testing.T) {
	t.Parallel()
	holdOn := func(copied *privateProjects, method string, projects ...string) *privateHold {
		copied.privacy = newPrivacyAnswer(nil, logging.New("test"))
		request := httptest.NewRequest(method, "/", nil)
		return copied.holdOf(request.WithContext(context.WithValue(request.Context(), brokerCallerKey{}, ciphertoken.Caller{Projects: projects})))
	}
	list := listedCopy("PRIV")
	nameless, infra, acting := holdOn(list, http.MethodGet), holdOn(list, http.MethodGet, "INFRA"), holdOn(list, http.MethodPost, "INFRA")
	pub, priv := sessionScope{projects: []string{"PUB"}, known: true}, sessionScope{projects: []string{"PRIV"}, known: true}
	for _, row := range []struct {
		name     string
		hold     *privateHold
		scopes   []sessionScope
		hidden   bool
		unplaced bool
	}{
		{"a nameless read of PUB's session", nameless, []sessionScope{pub}, false, true},
		{"a nameless read of a session whose entry names PUB and record PRIV", nameless, []sessionScope{pub, priv}, true, false},
		{"a nameless read of a session no write placed", nameless, []sessionScope{{}}, true, false},
		{"an INFRA read of PUB's session", infra, []sessionScope{pub}, false, false},
		{"an INFRA read of PRIV's session", infra, []sessionScope{priv}, true, false},
		{"an INFRA act on PUB's session", acting, []sessionScope{pub}, false, true},
		{"an INFRA act on a session whose entry names PUB and record PRIV", acting, []sessionScope{pub, priv}, true, false},
	} {
		hidden, err := row.hold.hidesScope(row.scopes...)
		if hidden != row.hidden || errors.Is(err, errPrivateProjectsUnknown) != row.unplaced || (err != nil) != row.unplaced {
			t.Errorf("%s: hidden %t, %v; want hidden %t, unplaced %t", row.name, hidden, err, row.hidden, row.unplaced)
		}
	}
	for _, row := range []struct {
		topic    string
		hold     *privateHold
		refused  bool
		unplaced bool
	}{
		{"notifications.role.PUB." + privRole, acting, true, false},
		{"notifications.dispatch.issue.>", acting, false, false},
		{"notifications.dispatch.issue.PUB.>", acting, false, true},
		{"notifications.dispatch.issue.PUB.>", infra, false, false},
		{"notifications.dispatch.issue.PUB.>", nameless, false, true},
	} {
		refused, err := row.hold.topicRefused(privIntruder, row.topic)
		if refused != row.refused || errors.Is(err, errPrivateProjectsUnknown) != row.unplaced || (err != nil) != row.unplaced {
			t.Errorf("topicRefused(%s) for %v = %t, %v; want refused %t, unplaced %t", row.topic, row.hold.allowed, refused, err, row.refused, row.unplaced)
		}
	}
	unread := holdOn(newPrivateProjects(nil, logging.New("test")), http.MethodGet)
	if hidden, err := unread.hidesScope(pub); hidden || !errors.Is(err, errPrivateProjectsUnknown) || unread.identifiersOnly(err) {
		t.Errorf("with no list a nameless read is judged %t, %v, identifiers alone %t; want the refusal of an unread list", hidden, err, unread.identifiersOnly(err))
	}
}

func TestASubjectSelectsNoSessionThatATokenNamingNoProjectCannotPlace(t *testing.T) {
	t.Parallel()
	const follower, silent, service = "ses_pub_follower", "ses_pub_silent", "ses_service_interests"
	const pubTopic, pubEvent = "notifications.dispatch.issue.PUB.>", "notifications.dispatch.issue.PUB.PUB-1.comment.created"
	const teamTopic, repository = "notifications.team.review", "notifications.github.acme.widgets"
	rig := newPrivateRig(t)
	answer := listenerPrivacyAnswer(t, rig.harness.client, bus.PrivacyAnswerRestricted)
	attachPrivacyAnswer(rig, answer)
	requireStatus(t, rig.subscribe(t, rig.namedToken(privOwner, "PRIV"), privOwner, privTopic), http.StatusOK, "PRIV's session's registration")
	requireStatus(t, rig.subscribe(t, rig.namedToken(follower, "PUB"), follower, pubTopic), http.StatusOK, "the registration of PUB's session that follows PUB")
	requireStatus(t, rig.subscribe(t, rig.namedToken(silent, "PUB"), silent), http.StatusOK, "the registration of PUB's session that follows nothing")
	requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe",
		consumerRegistration(service, "epoch-1", privTopic, pubTopic, teamTopic, repository+".>")), http.StatusOK, "the service session's registration")
	rig.makePrivate(t, "PRIV")
	losePrivacyAnswer(t, answer)

	topics := func(token, subject string) map[string][]string {
		t.Helper()
		path := "/v1/interests/?subject=" + subject
		shown := map[string][]string{}
		for id, row := range readInterestRows(t, rig.call(t, http.MethodGet, token, path, ""), path) {
			shown[id] = row.Topics
		}
		return shown
	}
	nameless := rig.personToken("ses_names_no_project")
	for _, subject := range []string{privEvent, pubEvent, teamTopic, repository + ".readiness", "notifications.team.nobody-follows-this"} {
		want := map[string][]string{follower: {}, silent: {}}
		if subject == teamTopic {
			want[service] = []string{teamTopic}
		}
		if got := topics(nameless, subject); !reflect.DeepEqual(got, want) {
			t.Errorf("a token that names no project lists %v for %s, want %v: both sessions of PUB, whatever they follow, and none of PRIV", got, subject, want)
		}
	}

	infra, reader := rig.personToken("ses_infra_reader", "INFRA"), rig.personToken("ses_priv_reader", "PRIV")
	if got := topics(infra, privEvent); len(got) != 0 {
		t.Errorf("a token that names INFRA lists %v for PRIV's event, want none", got)
	}
	if got, want := topics(infra, pubEvent), map[string][]string{follower: {pubTopic}, service: {pubTopic}}; !reflect.DeepEqual(got, want) {
		t.Errorf("a token that names INFRA lists %v for PUB's event, want %v as while the answer is known", got, want)
	}
	if got, want := topics(reader, privEvent), map[string][]string{privOwner: {privTopic}, service: {privTopic}}; !reflect.DeepEqual(got, want) {
		t.Errorf("a token that names PRIV lists %v for PRIV's event, want %v", got, want)
	}
}
