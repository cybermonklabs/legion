package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	outageInfraTopic     = "notifications.dispatch.issue.INFRA.>"
	outageProjectTopic   = "notifications.legion.priv.controller"
	outageController     = "legion-priv-controller"
	outageUnheldRole     = "legion-priv-priv-90-architect"
	outagePublicRole     = "legion-infra-infra-13-reviewer"
	outagePrivateIssue   = "PRIV-4"
	outagePublicIssue    = "INFRA-4"
	outageLastAnswerOver = 9 * time.Minute
)

var outageLookups = []string{
	"/v1/registry/%s",
	"/v1/registry/%s?include=unresponsive",
	"/v1/registry/%s?include=stopped",
	"/v1/registry/%s?include=unresponsive&view=registration",
	"/v1/interests/%s",
	"/v1/legion/agents/sessions/%s",
	"/v1/sessions/%s/successors",
}

type outageAgent struct {
	id, token     string
	topics, roles []string
	taken         string
}

type outageRig struct {
	*cipherMailRig
	lastAnswer                time.Time
	first, second             outageAgent
	private, both, public     outageAgent
	job, silent               outageAgent
	stoppedPrivate, stoppedOf string
	stoppedPublic, daemon     string
}

func newOutageRig(t *testing.T) *outageRig {
	t.Helper()
	r := newCipherMailRig(t)
	r.storesOnTheShownClock()
	r.dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: mailPerson, Listed: []string{mailOutsider}})
	agent := func(id, person string, roles []string, projects ...string) outageAgent {
		topics := []string{}
		for project, topic := range map[string]string{"PRIV": privTopic, "INFRA": outageInfraTopic} {
			if slices.Contains(projects, project) {
				topics = append(topics, topic)
			}
		}
		return outageAgent{id: id, token: r.mintPerson(t, person, id, projects...), topics: topics, roles: roles}
	}
	o := &outageRig{
		cipherMailRig: r, lastAnswer: r.clock.Now(),
		first:          agent("ses_outage_first", mailPerson, []string{"legion-infra-infra-11-architect", "legion-priv-priv-11-architect"}, "INFRA", "PRIV"),
		second:         agent("ses_outage_second", mailOutsider, []string{"legion-infra-infra-12-architect", "legion-priv-priv-12-architect"}, "INFRA", "PRIV"),
		private:        agent("ses_outage_private", mailPerson, []string{outagePublicRole, outageController, "legion-priv-priv-13-architect"}, "PRIV"),
		both:           agent("ses_outage_both", mailPerson, []string{"legion-priv-priv-14-architect"}, "INFRA", "PRIV"),
		public:         agent("ses_outage_public", mailPerson, []string{"legion-infra-infra-15-architect"}, "INFRA"),
		job:            outageAgent{id: "ses_outage_job", token: r.mintJob(t, "ses_outage_job", "PRIV"), topics: []string{privTopic}},
		stoppedPrivate: "ses_outage_stopped_private", stoppedOf: "ses_outage_stopped_both", stoppedPublic: "ses_outage_stopped_public",
	}
	o.first.taken, o.second.taken = "legion-priv-priv-11-tester", "legion-priv-priv-12-tester"
	o.private.topics = append(o.private.topics, outageProjectTopic)
	o.daemon = o.mintDaemon(t, "PRIV")

	record := func(sessionID, project, issue, role string) {
		entry := legionAgentEntry(sessionID, issue, role)
		entry.LegionProject, entry.RoleToken = project, legionclaim.RoleToken(project, issue, role)
		putLegionAgent(t, r.agents, entry)
	}
	r.agents = withLegionAgent(t, r.deps, legionAgentEntry(o.public.id, outagePublicIssue, "implementer"))
	record(o.stoppedPublic, "infra", outagePublicIssue, "tester")
	record(o.private.id, "priv", outagePrivateIssue, "implementer")
	record(o.both.id, "priv", outagePrivateIssue, "tester")
	record(o.stoppedPrivate, "priv", outagePrivateIssue, "reviewer")
	record(o.stoppedOf, "priv", outagePrivateIssue, "architect")
	record(o.first.id, "priv", "PRIV-11", "architect")
	record(o.second.id, "priv", "PRIV-12", "architect")
	stateAnswering(t, r.agents, "priv", true)
	r.rebuildRoutes()

	stopped := map[string]outageAgent{}
	for id, projects := range map[string][]string{o.stoppedPrivate: {"PRIV"}, o.stoppedOf: {"INFRA", "PRIV"}, o.stoppedPublic: {"INFRA"}} {
		stopped[id] = agent(id, mailPerson, nil, projects...)
		o.heartbeat(t, stopped[id])
	}
	r.stopAgents(t, func(sessionID, path string) *httptest.ResponseRecorder {
		return r.call(t, http.MethodDelete, stopped[sessionID].token, path, "")
	}, slices.Sorted(maps.Keys(stopped))...)
	o.silent = agent("ses_outage_silent", mailPerson, nil, "PRIV")
	for _, running := range append(o.others(), o.silent, o.first, o.second) {
		o.heartbeat(t, running)
		roles := running.roles
		if running.taken != "" {
			roles = append(slices.Clone(roles), running.taken)
		}
		for _, role := range roles {
			requireStatus(t, o.claim(t, running, role, ""), http.StatusOK, running.id+"'s claim of "+role)
		}
	}
	return o
}

func (o *outageRig) others() []outageAgent {
	return []outageAgent{o.private, o.both, o.public, o.job}
}

func (o *outageRig) mintDaemon(t *testing.T, project string) string {
	t.Helper()
	sessionID := ciphertoken.LegionDaemonSessionPrefix + project
	token, err := o.provider.MintGrantToken(t.Context(), oauthstore.MintedGrant{
		ID: sessionID, Session: sessionID, Principal: mailPerson, Subject: mailPerson,
		Scopes: []string{ciphertoken.ScopeLegionStatus}, ExpiresAt: time.Now().Add(time.Hour),
		Claims: oauthwire.Claims{Session: sessionID, Person: mailPerson, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}},
	}, o.caller.JKT())
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func (o *outageRig) secondLosesPrivWhileDispatchIsAway() {
	o.dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: mailPerson})
	o.dispatch.SetProjectsDown(true)
}

func (o *outageRig) sinceLastAnswer(t *testing.T, passed time.Duration) {
	t.Helper()
	o.at(t, o.lastAnswer.Add(passed))
	for _, other := range o.others() {
		o.heartbeat(t, other)
	}
}

func (o *outageRig) dispatchIsBack(t *testing.T) {
	t.Helper()
	const pastTheKeptAnswers = oauthwire.MaxValidFor + time.Second
	o.dispatch.SetProjectsDown(false)
	o.at(t, o.clock.Now().Add(pastTheKeptAnswers))
}

func outageProcess(sessionID string) string { return "process-of-" + sessionID }

func (o *outageRig) heartbeat(t *testing.T, agent outageAgent) {
	t.Helper()
	requireStatus(t, o.call(t, http.MethodPost, agent.token, subscribeRoute, marshalled(t, map[string]any{
		"session_id": agent.id, "title": agentTitle(agent.id), "dir": agentFolder(agent.id), "self_subscribed": true,
		"client_instance_id": outageProcess(agent.id), "topics": agent.topics,
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
	})), http.StatusOK, agent.id+"'s registration")
}

func outageClaim(agent outageAgent, role, form string) (path, body string) {
	path = "/v1/roles/set"
	switch form {
	case "soft":
		form = `,"soft":true`
	case "if-holder":
		path, form = "/v1/roles/set-if-holder", fmt.Sprintf(`,"if_holder_session_id":%q`, agent.id)
	}
	return path, fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q%s}`, agent.id, role, outageProcess(agent.id), form)
}

var outageClaimForms = []string{"", "soft", "if-holder"}

func (o *outageRig) claim(t *testing.T, agent outageAgent, role, form string) *httptest.ResponseRecorder {
	t.Helper()
	path, body := outageClaim(agent, role, form)
	return o.call(t, http.MethodPost, agent.token, path, body)
}

func (o *outageRig) get(t *testing.T, token, path string) *httptest.ResponseRecorder {
	t.Helper()
	return o.call(t, http.MethodGet, token, path, "")
}

func (o *outageRig) leaderHolder(t *testing.T, role string) string {
	t.Helper()
	claim, err := o.deps.registry.RoleClaimFromLeader(t.Context(), role)
	if err != nil {
		t.Fatalf("read the claim of %s from the leader: %v", role, err)
	}
	return claim.HolderSessionID
}

func (o *outageRig) requireCannotCheck(t *testing.T, who, asked string, answer *httptest.ResponseRecorder) {
	t.Helper()
	body := answer.Body.String()
	secret := []string{privTopic, outageProjectTopic, o.job.id, o.stoppedPrivate, o.stoppedOf}
	for _, agent := range []outageAgent{o.private, o.both, o.first, o.second} {
		secret = append(append(secret, agent.id, agentTitle(agent.id)), agent.roles...)
	}
	unasked := slices.DeleteFunc(secret, func(name string) bool { return !strings.Contains(body, name) || strings.Contains(asked, name) })
	if answer.Code != http.StatusServiceUnavailable || !strings.Contains(body, privateProjectsUnknown) || answer.Header().Get("Retry-After") != "1" || len(unasked) > 0 {
		t.Errorf("%s: %s answers %d (Retry-After %q) naming %v beside what it asked for, want 503 %s with a time to try again and no such name: %s",
			who, asked, answer.Code, answer.Header().Get("Retry-After"), unasked, privateProjectsUnknown, body)
	}
}

func (o *outageRig) privateAgents() []string {
	return []string{o.private.id, o.both.id, o.stoppedPrivate, o.stoppedOf}
}

func (o *outageRig) privateReads() []string {
	reads := []string{
		"/v1/sessions", "/v1/sessions?include=unresponsive", "/v1/sessions?dir=" + url.QueryEscape(agentFolder(o.public.id)), "/v1/sessions?ids=" + o.public.id,
		"/v1/interests/", "/v1/interests/?subject=" + infraEvent,
		"/v1/legion/agents?issue=" + outagePrivateIssue,
		"/v1/legion/agents/roles/" + legionclaim.RoleToken("priv", outagePrivateIssue, "implementer"),
		"/v1/roles/" + outageUnheldRole, "/v1/roles/" + o.both.roles[0], "/v1/roles/" + outagePublicRole,
	}
	for _, id := range o.privateAgents() {
		for _, lookup := range outageLookups {
			reads = append(reads, fmt.Sprintf(lookup, id))
		}
	}
	return reads
}

func TestFromNineMinutesAfterDispatchsLastAnswerAPrivateProjectCannotBeChecked(t *testing.T) {
	t.Parallel()
	o := newOutageRig(t)
	o.secondLosesPrivWhileDispatchIsAway()
	for _, passed := range []time.Duration{outageLastAnswerOver, 10 * time.Minute, 55 * time.Minute} {
		o.sinceLastAnswer(t, passed)
		for _, agent := range []outageAgent{o.first, o.second} {
			requireStatus(t, o.claim(t, o.job, agent.taken, ""), http.StatusOK, "the job's take of "+agent.taken)
			who := fmt.Sprintf("%s %s after Dispatch's last answer", agent.id, passed)
			for _, path := range append(o.privateReads(), "/v1/roles/"+agent.taken) {
				o.requireCannotCheck(t, who, "GET "+path, o.get(t, agent.token, path))
			}
			for role, holder := range map[string]string{outageUnheldRole: "", agent.taken: o.job.id, o.both.roles[0]: o.both.id} {
				for _, form := range outageClaimForms {
					path, body := outageClaim(agent, role, form)
					o.requireCannotCheck(t, who, "POST "+path+" "+body, o.claim(t, agent, role, form))
					if got := o.leaderHolder(t, role); got != holder {
						t.Fatalf("%s: %s is held by %q after the refused claim, want %q", who, role, got, holder)
					}
				}
			}
			path, body := outageClaim(agent, outagePublicRole, "soft")
			o.requireCannotCheck(t, who, "POST "+path+" "+body, o.claim(t, agent, outagePublicRole, "soft"))
		}
		o.requireCannotCheck(t, "PRIV's daemon", "GET /v1/roles/"+outageController, o.get(t, o.daemon, "/v1/roles/"+outageController))
	}
}

func TestUntilNineMinutesAfterDispatchsLastAnswerAnOutageChangesNothing(t *testing.T) {
	t.Parallel()
	o := newOutageRig(t)
	o.secondLosesPrivWhileDispatchIsAway()
	o.sinceLastAnswer(t, outageLastAnswerOver-time.Millisecond)
	for i, agent := range []outageAgent{o.first, o.second} {
		o.requireSeesPriv(t, agent)
		role := fmt.Sprintf("legion-priv-priv-8%d-architect", i)
		requireStatus(t, o.claim(t, agent, role, ""), http.StatusOK, agent.id+"'s new role of PRIV")
	}
	o.requireController(t)
}

func (o *outageRig) requireController(t *testing.T) {
	t.Helper()
	if answer := o.get(t, o.daemon, "/v1/roles/"+outageController); answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), o.private.id) {
		t.Errorf("PRIV's daemon reads its controller's role as %d %s, want the holder %s", answer.Code, answer.Body, o.private.id)
	}
}

func (o *outageRig) requireSeesPriv(t *testing.T, agent outageAgent) {
	t.Helper()
	sessions := listed(t, o.get(t, agent.token, "/v1/sessions"))
	interests := readInterestRows(t, o.get(t, agent.token, "/v1/interests/"), "/v1/interests/")
	for _, other := range []outageAgent{o.private, o.both, o.public, o.job} {
		if row, shown := sessions[other.id]; !shown || !slices.Equal(slices.Sorted(slices.Values(row.Roles)), slices.Sorted(slices.Values(other.roles))) {
			t.Errorf("%s reads %s in the list of agents as %+v, want it with the roles %v", agent.id, other.id, row, other.roles)
		}
		for _, topic := range other.topics {
			if !slices.Contains(interests[other.id].Topics, topic) {
				t.Errorf("%s reads %s in the list of topics with %v, want %s in it", agent.id, other.id, interests[other.id].Topics, topic)
			}
		}
		for _, role := range other.roles {
			if answer := o.get(t, agent.token, "/v1/roles/"+role); answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), other.id) {
				t.Errorf("%s reads the role %s as %d %s, want the holder %s", agent.id, role, answer.Code, answer.Body, other.id)
			}
		}
	}
	for _, id := range o.privateAgents() {
		for _, lookup := range []string{"/v1/registry/%s?include=stopped", "/v1/legion/agents/sessions/%s", "/v1/interests/%s"} {
			path := fmt.Sprintf(lookup, id)
			if answer := o.get(t, agent.token, path); answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), id) {
				t.Errorf("%s reads GET %s as %d %s, want %s in it", agent.id, path, answer.Code, answer.Body, id)
			}
		}
	}
	requireLegionAgents(t, o.get(t, agent.token, "/v1/legion/agents?issue="+outagePrivateIssue), o.privateAgents()...)
}

func requireLegionAgents(t *testing.T, answer *httptest.ResponseRecorder, want ...string) {
	t.Helper()
	requireStatus(t, answer, http.StatusOK, "the list of Legion's agents")
	var list listenerwire.LegionAgentList
	if err := json.Unmarshal(answer.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode %s: %v", answer.Body, err)
	}
	got := []string{}
	for _, entry := range list.Entries {
		got = append(got, entry.SessionID)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the list of Legion's agents names %v, want %v", got, want)
	}
}

func TestInALongOutageAnAgentKeepsItsSessionItsRolesAndThePublicProjects(t *testing.T) {
	t.Parallel()
	o := newOutageRig(t)
	o.secondLosesPrivWhileDispatchIsAway()
	for step, passed := range []time.Duration{outageLastAnswerOver, 30 * time.Minute} {
		o.sinceLastAnswer(t, passed)
		for i, agent := range []outageAgent{o.first, o.second} {
			o.heartbeat(t, agent)
			roles := slices.Sorted(slices.Values(append(slices.Clone(agent.roles), agent.taken)))
			if step > 0 {
				roles = slices.Sorted(slices.Values(append(roles, fmt.Sprintf("legion-infra-infra-20%d-architect", i))))
			}
			var own listenerwire.SessionInfo
			answer := o.get(t, agent.token, "/v1/registry/"+agent.id)
			requireStatus(t, answer, http.StatusOK, agent.id+"'s own session")
			if err := json.Unmarshal(answer.Body.Bytes(), &own); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(slices.Sorted(slices.Values(own.Roles)), roles) {
				t.Errorf("%s's own session shows the roles %v, want %v", agent.id, own.Roles, roles)
			}
			row := o.get(t, agent.token, "/v1/interests/"+agent.id)
			requireStatus(t, row, http.StatusOK, agent.id+"'s own topics")
			for _, topic := range agent.topics {
				if !slices.Contains(own.Topics, topic) || !strings.Contains(row.Body.String(), strings.TrimSuffix(topic, ">")) {
					t.Errorf("%s's own session shows the topics %v and its row %s, want %s in each", agent.id, own.Topics, row.Body, topic)
				}
			}
			for _, path := range []string{"/v1/registry/%s?view=registration", "/v1/legion/agents/sessions/%s", "/v1/sessions/%s/successors"} {
				requireStatus(t, o.get(t, agent.token, fmt.Sprintf(path, agent.id)), http.StatusOK, agent.id+"'s read of "+path)
			}
			for _, role := range roles {
				var holder listenerwire.RoleHolder
				answer := o.get(t, agent.token, "/v1/roles/"+role)
				requireStatus(t, answer, http.StatusOK, agent.id+"'s lookup of its role "+role)
				if err := json.Unmarshal(answer.Body.Bytes(), &holder); err != nil || holder.Holder != agent.id {
					t.Errorf("%s's lookup of its role %s names %q (%v), want itself", agent.id, role, holder.Holder, err)
				}
				for _, form := range outageClaimForms {
					requireStatus(t, o.claim(t, agent, role, form), http.StatusOK, fmt.Sprintf("%s's %q claim of its role %s", agent.id, form, role))
				}
				if got := o.leaderHolder(t, role); got != agent.id {
					t.Errorf("%s holds %s after the claims of %s", got, role, agent.id)
				}
			}
			requireStatus(t, o.claim(t, agent, fmt.Sprintf("legion-infra-infra-2%d%d-architect", step, i), ""), http.StatusOK, agent.id+"'s new role of INFRA")

			for path, want := range map[string]string{
				"/v1/registry/" + o.public.id:                          agentTitle(o.public.id),
				"/v1/registry/" + o.stoppedPublic + "?include=stopped": agentTitle(o.stoppedPublic),
				"/v1/interests/" + o.public.id:                         o.public.id,
				"/v1/legion/agents/sessions/" + o.public.id:            o.public.id,
				"/v1/roles/" + o.public.roles[0]:                       o.public.id,
			} {
				if answer := o.get(t, agent.token, path); answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), want) {
					t.Errorf("%s reads GET %s as %d %s, want %s", agent.id, path, answer.Code, answer.Body, want)
				}
			}
			requireLegionAgents(t, o.get(t, agent.token, "/v1/legion/agents?issue="+outagePublicIssue), o.public.id, o.stoppedPublic)
			requireStatus(t, o.get(t, agent.token, "/v1/roles/legion-infra-infra-99-architect"), http.StatusNotFound, "the lookup of a role of INFRA nobody holds")
			requireStatus(t, o.get(t, agent.token, "/v1/registry/ses_outage_unknown"), http.StatusNotFound, "the lookup of an agent nobody knows")
		}
	}
}

func TestAnUnsubscribeAndAStopGoOnInALongOutage(t *testing.T) {
	t.Parallel()
	o := newOutageRig(t)
	o.secondLosesPrivWhileDispatchIsAway()
	o.sinceLastAnswer(t, outageLastAnswerOver)
	for _, agent := range []outageAgent{o.first, o.second} {
		o.heartbeat(t, agent)
		held, err := o.deps.registry.RoleClaimFromLeader(t.Context(), agent.taken)
		if err != nil || held.HolderSessionID != agent.id || held.HolderEpoch() == 0 {
			t.Fatalf("%s's claim of %s reads %+v (%v), want its own with a holder epoch to state", agent.id, agent.taken, held, err)
		}
		left := o.call(t, http.MethodPost, agent.token, "/v1/interests/unsubscribe", marshalled(t, map[string]any{
			"session_id": agent.id, "client_instance_id": outageProcess(agent.id), "topics": []string{privTopic, contracts.RoleTopicPrefix + agent.taken},
			"holder_epochs": map[string]uint64{agent.taken: held.HolderEpoch()},
		}))
		requireStatus(t, left, http.StatusOK, agent.id+"'s unsubscribe")
		if !strings.Contains(left.Body.String(), strings.TrimSuffix(privTopic, ">")) || !strings.Contains(left.Body.String(), agent.taken) {
			t.Errorf("%s's unsubscribe removed %s, want %s and the role %s", agent.id, left.Body, privTopic, agent.taken)
		}
		if holder := o.leaderHolder(t, agent.taken); holder != "" {
			t.Errorf("%s is held by %s after its holder gave it back", agent.taken, holder)
		}
		requireStatus(t, o.call(t, http.MethodDelete, agent.token, "/v1/sessions/"+agent.id, ""), http.StatusOK, agent.id+"'s stop")
		o.requireNoEntry(t, agent.id, "its own stop")
	}
}

func TestInALongOutageAnAgentsOwnLegionEntryDoesNotShowItsSuccessor(t *testing.T) {
	t.Parallel()
	o := newOutageRig(t)
	const successor = "ses_outage_successor"
	next := legionAgentEntry(successor, "PRIV-11", "architect")
	next.LegionProject, next.RoleToken, next.StartedAt = "priv", legionclaim.RoleToken("priv", "PRIV-11", "architect"), "2026-10-26T04:00:00Z"
	putLegionAgent(t, o.agents, next)
	path := "/v1/legion/agents/sessions/" + o.first.id
	read := func() *httptest.ResponseRecorder { return o.get(t, o.first.token, path) }
	if answer := read(); answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), successor) {
		t.Fatalf("before the outage the agent's own entry reads %d %s, want its successor %s in it", answer.Code, answer.Body, successor)
	}
	o.secondLosesPrivWhileDispatchIsAway()
	o.sinceLastAnswer(t, outageLastAnswerOver)
	answer := read()
	o.requireCannotCheck(t, o.first.id, "GET "+path, answer)
	if strings.Contains(answer.Body.String(), successor) {
		t.Errorf("the agent's own entry names its successor %s in the outage: %s", successor, answer.Body)
	}
}

func TestARefusalOfDispatchNineMinutesOldCannotBeCheckedEither(t *testing.T) {
	t.Parallel()
	o := newOutageRig(t)
	o.secondLosesPrivWhileDispatchIsAway()
	o.dispatch.SetProjectsDown(false)
	const refused = 3 * time.Minute
	o.sinceLastAnswer(t, refused)
	requireStatus(t, o.get(t, o.second.token, "/v1/roles/"+outageUnheldRole), http.StatusForbidden, "the lookup of a role of PRIV after Dispatch's refusal")
	o.dispatch.SetProjectsDown(true)
	for _, row := range []struct {
		passed time.Duration
		counts bool
	}{{outageLastAnswerOver - time.Millisecond, true}, {outageLastAnswerOver, false}} {
		o.sinceLastAnswer(t, refused+row.passed)
		list, lookup := o.get(t, o.second.token, "/v1/sessions"), o.get(t, o.second.token, "/v1/roles/"+outageUnheldRole)
		claim := o.claim(t, o.second, outageUnheldRole, "")
		if row.counts {
			requireStatus(t, list, http.StatusOK, "the list while the refusal counts")
			requireStatus(t, lookup, http.StatusForbidden, "the lookup while the refusal counts")
			requireStatus(t, claim, http.StatusForbidden, "the claim while the refusal counts")
			continue
		}
		path, body := outageClaim(o.second, outageUnheldRole, "")
		o.requireCannotCheck(t, o.second.id, "GET /v1/sessions", list)
		o.requireCannotCheck(t, o.second.id, "GET /v1/roles/"+outageUnheldRole, lookup)
		o.requireCannotCheck(t, o.second.id, "POST "+path+" "+body, claim)
	}
}

func (o *outageRig) deliverOnceAfter(t *testing.T, stand *sessionStandIn, sessionID string, waiting []string) {
	t.Helper()
	seen := map[string]int{}
	next := func(what string) relayedFrame {
		t.Helper()
		select {
		case frame := <-stand.frames:
			return frame
		case <-time.After(30 * time.Second):
			t.Fatalf("%s did not receive %s in 30 seconds; it received %v and %v waited for it", sessionID, what, seen, waiting)
			return relayedFrame{}
		}
	}
	count := func(frame relayedFrame) { seen[frame.item.EventID]++ }
	for slices.ContainsFunc(waiting, func(eventID string) bool { return seen[eventID] == 0 }) {
		count(next("the messages that waited"))
	}
	marker, _ := o.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	for {
		frame := next("the marker after them")
		if frame.item.EventID == marker.EventID {
			break
		}
		count(frame)
	}
	for _, eventID := range waiting {
		if seen[eventID] != 1 {
			t.Errorf("%s received %s %d times, want once", sessionID, eventID, seen[eventID])
		}
	}
}

func TestMessagesIntoAPrivateProjectAreStoredInALongOutageAndArriveOnceAfterIt(t *testing.T) {
	t.Parallel()
	o := newOutageRig(t)
	firstStand := startSessionStandIn(t, o.url, o.first.id, answerDone)
	privateStand := startSessionStandIn(t, o.url, o.private.id, answerDone)
	o.heartbeat(t, o.first)
	o.heartbeat(t, o.private)
	o.secondLosesPrivWhileDispatchIsAway()
	o.sinceLastAnswer(t, outageLastAnswerOver)
	o.heartbeat(t, o.first)

	send := func(from outageAgent, path string, place map[string]any, what string) string {
		t.Helper()
		place["source_session"], place["message"] = from.id, what
		return o.sendMail(t, from.token, path, marshalled(t, place), what)
	}
	fromFirst := []string{
		send(o.first, publishRoute, map[string]any{"topic": outageProjectTopic}, "the first agent's message to a topic of PRIV"),
		send(o.first, publishRoute, map[string]any{"topic": contracts.RoleSubject("PRIV", o.private.roles[2])}, "the first agent's message to a role of PRIV"),
		send(o.first, sendRoute, map[string]any{"target_session": o.private.id}, "the first agent's message to an agent of PRIV"),
	}
	event, _ := o.storeEvent(t, privEvent)
	toFirst := []string{
		event.EventID,
		send(o.private, publishRoute, map[string]any{"topic": contracts.RoleSubject("PRIV", o.first.roles[1])}, "a message to the first agent's role of PRIV"),
		send(o.private, sendRoute, map[string]any{"target_session": o.first.id}, "a message to the first agent"),
	}
	if holder := o.leaderHolder(t, o.first.roles[1]); holder != o.first.id {
		t.Errorf("%s holds the first agent's role of PRIV in the outage", holder)
	}

	o.dispatchIsBack(t)
	o.heartbeat(t, o.first)
	o.heartbeat(t, o.private)
	o.deliverOnceAfter(t, firstStand, o.first.id, toFirst)
	o.deliverOnceAfter(t, privateStand, o.private.id, fromFirst)
}

func TestTheDaemonStillStopsAnAgentOfItsProjectInALongOutage(t *testing.T) {
	t.Parallel()
	o := newOutageRig(t)
	o.secondLosesPrivWhileDispatchIsAway()
	o.sinceLastAnswer(t, outageLastAnswerOver)
	lookup := "/v1/registry/" + o.silent.id + "?include=unresponsive&view=registration"
	answer := o.get(t, o.daemon, lookup)
	requireStatus(t, answer, http.StatusOK, "the daemon's lookup before its stop")
	var fields map[string]any
	var registration listenerwire.SessionRegistration
	if err := json.Unmarshal(answer.Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &registration); err != nil {
		t.Fatal(err)
	}
	if registration.ClientInstanceID != outageProcess(o.silent.id) {
		t.Fatalf("the daemon's lookup answers %s, want the process %s", answer.Body, outageProcess(o.silent.id))
	}
	for field := range fields {
		if !slices.Contains([]string{"session_id", "state", "last_seen", "updated_at", "client_instance_id"}, field) {
			t.Errorf("the daemon's lookup answers the field %s: %s", field, answer.Body)
		}
	}
	for _, path := range []string{"/v1/registry/" + o.silent.id + "?include=unresponsive", "/v1/registry/" + o.silent.id + "?include=stopped", "/v1/interests/" + o.silent.id, "/v1/sessions"} {
		o.requireCannotCheck(t, "PRIV's daemon", "GET "+path, o.get(t, o.daemon, path))
	}
	for _, agent := range []outageAgent{o.first, o.second} {
		o.requireCannotCheck(t, agent.id, "GET "+lookup, o.get(t, agent.token, lookup))
	}
	stop := fmt.Sprintf("/v1/sessions/%s?if_not_registered_after=%d&client_instance_id=%s", o.silent.id, o.lastAnswer.Add(time.Second).UnixMilli(), registration.ClientInstanceID)
	stopped := o.call(t, http.MethodDelete, o.daemon, stop, "")
	requireStatus(t, stopped, http.StatusOK, "the daemon's stop")
	var outcome listenerwire.DeleteSessionResponse
	if err := json.Unmarshal(stopped.Body.Bytes(), &outcome); err != nil || outcome.Deleted == nil || !*outcome.Deleted {
		t.Errorf("the daemon's stop answers %s (%v), want it deleted", stopped.Body, err)
	}
	o.requireNoEntry(t, o.silent.id, "the daemon's stop")
}

func outageClaimRecord(t *testing.T, holder string) []byte {
	t.Helper()
	return []byte(fmt.Sprintf(`{"holder_session_id":%q,"claimed_at":%d,"client_instance_id":%q}`, holder, time.Now().UnixMilli(), outageProcess(holder)))
}

func TestARoleTakenThroughAnotherListenerIsNotJudgedFromAnOlderCopyInALongOutage(t *testing.T) {
	t.Parallel()
	o := newOutageRig(t)
	o.secondLosesPrivWhileDispatchIsAway()
	o.sinceLastAnswer(t, outageLastAnswerOver)
	o.deps.registry.StopWatch()
	for _, agent := range []outageAgent{o.first, o.second} {
		role := agent.roles[1]
		restore := holdRoleCopyBehind(t, o.deps.registry, role)
		bucket, err := o.harness.client.JS().KeyValue(bus.RoleClaimBucket)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bucket.Put(role, outageClaimRecord(t, o.job.id)); err != nil {
			t.Fatal(err)
		}
		if held, err := o.deps.registry.RolesHeldBy(agent.id); err != nil || !slices.Contains(held, role) || o.holder(t, role) != agent.id {
			t.Fatalf("this listener's copies name %v (%v) for %s and %s as the holder of %s; the row needs copies that lag", held, err, agent.id, o.holder(t, role), role)
		}
		o.requireCannotCheck(t, agent.id, "GET /v1/roles/"+role, o.get(t, agent.token, "/v1/roles/"+role))
		for _, form := range outageClaimForms {
			path, body := outageClaim(agent, role, form)
			o.requireCannotCheck(t, agent.id, "POST "+path+" "+body, o.claim(t, agent, role, form))
			if holder := o.leaderHolder(t, role); holder != o.job.id {
				t.Fatalf("%s holds %s after the %q claim, want %s, who took it", holder, role, form, o.job.id)
			}
		}
		restore()
	}
}

func TestARoleTakenDuringItsHoldersClaimIsNotTakenBackInALongOutage(t *testing.T) {
	t.Parallel()
	o := newOutageRig(t)
	o.secondLosesPrivWhileDispatchIsAway()
	o.sinceLastAnswer(t, outageLastAnswerOver)
	agent, role := o.second, o.second.roles[1]
	base := registryRoleKV(t, o.deps.registry)
	for _, form := range outageClaimForms {
		requireStatus(t, o.claim(t, agent, role, form), http.StatusOK, "the holder's claim of its role before the take")
		taken, takeErr := false, error(nil)
		setRegistryRoleKV(t, o.deps.registry, &racingRoleClaimUpdate{KeyValue: base, beforeFirstUpdate: func(roles natsgo.KeyValue) {
			_, takeErr = roles.Put(role, outageClaimRecord(t, o.job.id))
			taken = takeErr == nil
		}})
		path, body := outageClaim(agent, role, form)
		o.requireCannotCheck(t, agent.id, "POST "+path+" "+body, o.claim(t, agent, role, form))
		if !taken {
			t.Fatalf("%s did not take %s during the %q claim (%v), so the row tests nothing", o.job.id, role, form, takeErr)
		}
		if holder := o.leaderHolder(t, role); holder != o.job.id {
			t.Errorf("%s holds %s after the %q claim during which %s took it", holder, role, form, o.job.id)
		}
		setRegistryRoleKV(t, o.deps.registry, base)
		if _, err := base.Put(role, outageClaimRecord(t, agent.id)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTheFirstCheckAfterALongOutageDecidesWhatAnAgentSeesOfAPrivateProject(t *testing.T) {
	t.Parallel()
	o := newOutageRig(t)
	o.secondLosesPrivWhileDispatchIsAway()
	o.sinceLastAnswer(t, 12*time.Minute)
	for _, agent := range []outageAgent{o.first, o.second} {
		o.requireCannotCheck(t, agent.id, "GET /v1/sessions", o.get(t, agent.token, "/v1/sessions"))
	}

	o.dispatchIsBack(t)
	o.requireSeesPriv(t, o.first)
	if entry := leaderEntry(t, o.privateRig, o.first.id); entry.ProjectsCheckedAt != o.lastAnswer.UnixMilli() {
		t.Fatalf("%s's entry holds a check of %d, want the one of its only registration, %d", o.first.id, entry.ProjectsCheckedAt, o.lastAnswer.UnixMilli())
	}
	requireStatus(t, o.claim(t, o.first, outageUnheldRole, ""), http.StatusOK, "the first agent's new role of PRIV")
	o.requireController(t)

	sessions := listed(t, o.get(t, o.second.token, "/v1/sessions"))
	interests := readInterestRows(t, o.get(t, o.second.token, "/v1/interests/"), "/v1/interests/")
	for _, id := range []string{o.private.id, o.job.id, o.stoppedPrivate} {
		_, inSessions := sessions[id]
		_, inInterests := interests[id]
		if inSessions || inInterests {
			t.Errorf("the second agent reads %s in the list of agents %t and of topics %t, want neither", id, inSessions, inInterests)
		}
	}
	if _, shown := sessions[o.public.id]; !shown {
		t.Errorf("the second agent does not read %s in the list of agents", o.public.id)
	}
	secret := append([]string{privTopic, outageProjectTopic, o.both.roles[0]}, o.private.roles...)
	paths := []string{"/v1/sessions", "/v1/interests/", "/v1/registry/" + o.both.id, "/v1/registry/" + o.stoppedOf + "?include=stopped", "/v1/interests/" + o.both.id}
	for _, path := range paths {
		answer := o.get(t, o.second.token, path)
		requireStatus(t, answer, http.StatusOK, "the second agent's GET "+path)
		for _, name := range secret {
			if strings.Contains(answer.Body.String(), name) {
				t.Errorf("the second agent reads %s in GET %s: %s", name, path, answer.Body)
			}
		}
	}
	for _, id := range []string{o.private.id, o.stoppedPrivate} {
		for _, lookup := range outageLookups[:6] {
			requireStatus(t, o.get(t, o.second.token, fmt.Sprintf(lookup, id)), http.StatusNotFound, "the second agent's lookup of "+id)
		}
	}
	requireLegionAgents(t, o.get(t, o.second.token, "/v1/legion/agents?issue="+outagePrivateIssue))
	requireStatus(t, o.get(t, o.second.token, "/v1/roles/"+outagePublicRole), http.StatusNotFound, "the second agent's lookup of a role that PRIV's agent holds")
	for _, role := range []string{"legion-priv-priv-91-architect", o.both.roles[0], o.second.roles[1]} {
		requireStatus(t, o.get(t, o.second.token, "/v1/roles/"+role), http.StatusForbidden, "the second agent's lookup of "+role)
		before := o.leaderHolder(t, role)
		for _, form := range outageClaimForms {
			requireStatus(t, o.claim(t, o.second, role, form), http.StatusForbidden, "the second agent's claim of "+role)
		}
		if holder := o.leaderHolder(t, role); holder != before {
			t.Errorf("%s moved from %q to %q by the second agent's refused claims", role, before, holder)
		}
	}
}

func withoutTimes(value any) any {
	switch value := value.(type) {
	case map[string]any:
		for field, held := range value {
			if slices.Contains([]string{"last_seen", "updated_at", "claim_revision"}, field) {
				delete(value, field)
				continue
			}
			value[field] = withoutTimes(held)
		}
	case []any:
		for i := range value {
			value[i] = withoutTimes(value[i])
		}
	}
	return value
}

func TestALongOutageChangesNothingForThoseWithoutAPersonsPrivateProject(t *testing.T) {
	t.Parallel()
	o := newOutageRig(t)
	readers := map[string]func(method, path, body string) *httptest.ResponseRecorder{
		"an agent of INFRA alone": func(method, path, body string) *httptest.ResponseRecorder {
			return o.call(t, method, o.public.token, path, body)
		},
		"a job's agent": func(method, path, body string) *httptest.ResponseRecorder {
			return o.call(t, method, o.job.token, path, body)
		},
		"Dispatch": func(method, path, body string) *httptest.ResponseRecorder {
			return o.callDispatch(t, method, path, body)
		},
	}
	paths := o.privateReads()
	for _, id := range []string{o.public.id, o.stoppedPublic, o.job.id} {
		for _, lookup := range outageLookups {
			paths = append(paths, fmt.Sprintf(lookup, id))
		}
	}
	paths = append(paths, "/v1/roles/"+o.public.roles[0], "/v1/legion/agents?issue="+outagePublicIssue)
	read := func() map[string]any {
		answers := map[string]any{}
		for name, call := range readers {
			for _, path := range paths {
				answer := call(http.MethodGet, path, "")
				var body any
				if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
					t.Fatalf("decode %s's GET %s %s: %v", name, path, answer.Body, err)
				}
				answers[name+": GET "+path] = []any{answer.Code, withoutTimes(body)}
			}
		}
		return answers
	}
	o.sinceLastAnswer(t, 0)
	before := read()
	for name, want := range map[string]bool{"an agent of INFRA alone": false, "a job's agent": true, "Dispatch": true} {
		if _, shown := listed(t, readers[name](http.MethodGet, "/v1/sessions", ""))[o.private.id]; shown != want {
			t.Fatalf("%s reads PRIV's agent in the list %t before the outage, want %t", name, shown, want)
		}
	}

	o.secondLosesPrivWhileDispatchIsAway()
	for _, passed := range []time.Duration{outageLastAnswerOver, 50 * time.Minute} {
		o.sinceLastAnswer(t, passed)
		for _, agent := range []outageAgent{o.silent, o.first, o.second} {
			o.heartbeat(t, agent)
		}
		for asked, answer := range read() {
			if !reflect.DeepEqual(answer, before[asked]) {
				t.Errorf("%s after Dispatch's last answer, %s answers %v, want %v as before", passed, asked, answer, before[asked])
			}
		}
	}
	requireStatus(t, o.claim(t, o.public, "legion-infra-infra-92-architect", ""), http.StatusOK, "the INFRA agent's new role of INFRA")
	requireStatus(t, o.claim(t, o.job, "legion-priv-priv-92-architect", ""), http.StatusOK, "the job's new role of PRIV")
}
