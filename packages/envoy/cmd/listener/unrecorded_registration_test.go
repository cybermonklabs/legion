package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type unrecordedAgent struct {
	lostAgent
	recorded, later []string
	job, claimsOnly bool
	afterOpening    bool
	again           []string
	outside         agentView
}

func TestAStoppedAgentIsHiddenByTheLastRegistrationThatWasNotRecorded(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		ends func(t *testing.T, r *cipherMailRig, stop func(ids ...string), ids []string)
	}{
		{"stopped", func(_ *testing.T, _ *cipherMailRig, stop func(ids ...string), ids []string) { stop(ids...) }},
		{"run out", func(t *testing.T, r *cipherMailRig, _ func(ids ...string), ids []string) {
			entries, err := r.harness.client.JS().KeyValue(bus.SessionBucket)
			if err != nil {
				t.Fatalf("open %s: %v", bus.SessionBucket, err)
			}
			for _, id := range ids {
				if err := entries.Delete(id); err != nil {
					t.Fatalf("end %s's entry: %v", id, err)
				}
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stopAfterAnUnrecordedRegistration(t, row.ends)
		})
	}
}

func stopAfterAnUnrecordedRegistration(t *testing.T, ends func(t *testing.T, r *cipherMailRig, stop func(ids ...string), ids []string)) {
	t.Helper()
	r := newCipherMailRig(t)
	named := func(name string) lostAgent {
		return lostAgent{"ses_unrecorded_" + name, "unrecorded-" + name, "legion-priv-priv-1" + name + "-architect"}
	}
	infra, priv, both := []string{"INFRA"}, []string{"PRIV"}, []string{"INFRA", "PRIV"}
	agents := []unrecordedAgent{
		{lostAgent: named("moved"), recorded: infra, later: priv, outside: agentHidden},
		{lostAgent: named("job"), recorded: infra, later: priv, job: true, outside: agentHidden},
		{lostAgent: named("bare"), recorded: infra, later: priv, outside: agentHidden},
		{lostAgent: named("claims"), recorded: infra, later: priv, claimsOnly: true, outside: agentHidden},
		{lostAgent: named("both"), recorded: infra, later: both, outside: agentShownWithoutPRIV},
		{lostAgent: named("public"), recorded: infra, later: infra, outside: agentShown},
		{lostAgent: named("back"), recorded: infra, later: priv, again: infra, outside: agentShown},
		{lostAgent: named("after"), recorded: infra, afterOpening: true, outside: agentShown},
	}
	tokens := map[string]string{}
	mint := func(agent unrecordedAgent, projects []string) string {
		if agent.job {
			return r.mintFor(t, r.caller.JKT(), jobService, oauthwire.Claims{
				Session: agent.id, Service: jobService, ProjectScope: oauthwire.ProjectScopeNamed, Projects: projects,
			})
		}
		return r.mintPerson(t, mailPerson, agent.id, projects...)
	}
	register := func(agent unrecordedAgent, projects []string, folder string) {
		t.Helper()
		tokens[agent.id] = mint(agent, projects)
		topics := []string{issueWild, lostTopic}
		if agent.id == agents[2].id {
			topics = []string{}
		} else if projects[len(projects)-1] == "PRIV" {
			topics = append(topics, privTopic)
		}
		requireStatus(t, r.call(t, http.MethodPost, tokens[agent.id], subscribeRoute, marshalled(t, map[string]any{
			"session_id": agent.id, "title": agentTitle(agent.id), "dir": folder, "self_subscribed": true,
			"topics": topics, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
		})), http.StatusOK, agent.id+"'s registration")
	}
	claim := func(agent unrecordedAgent, role string) {
		t.Helper()
		answer := r.claimAs(t, tokens[agent.id], agent.id, role)
		requireStatus(t, answer, http.StatusOK, agent.id+"'s claim of "+role)
		if strings.Contains(answer.Body.String(), "unrecorded_scope") {
			t.Errorf("%s's claim answers %s, which names a scope that the record lacks", agent.id, answer.Body)
		}
	}
	var ids []string
	for _, agent := range agents {
		ids = append(ids, agent.id)
		folder := "/old/folder"
		if agent.claimsOnly || agent.afterOpening {
			folder = agentFolder(agent.id)
		}
		register(agent, agent.recorded, folder)
		if record, recorded := r.deps.known.Get(agent.id); !recorded || !record.ScopeRecorded() {
			t.Fatalf("UNKNOWN: %s's first registration is not recorded, so the case tests nothing", agent.id)
		}
	}

	known := r.deps.known
	r.deps.known = &session.KnownSessions{}
	r.rebuildRoutes()
	for _, agent := range agents {
		switch {
		case agent.afterOpening:
			continue
		case agent.claimsOnly:
			tokens[agent.id] = mint(agent, agent.later)
		default:
			register(agent, agent.later, agentFolder(agent.id))
		}
		if agent.id == agents[2].id {
			continue
		}
		claim(agent, agent.role)
		if agent.later[len(agent.later)-1] == "PRIV" {
			claim(agent, agent.privateRole)
		}
	}
	stop := func(ids ...string) {
		t.Helper()
		for _, id := range ids {
			requireStatus(t, r.call(t, http.MethodDelete, tokens[id], "/v1/sessions/"+id, ""), http.StatusOK, "the stop of "+id)
		}
	}
	requireGone := func(ids ...string) {
		t.Helper()
		for _, id := range ids {
			testwait.Eventually(t, id+" to be gone", func() bool {
				_, state := r.harness.sessions.Lookup(id)
				return state == session.Gone
			})
		}
		awaitConsumerDeletes(t, r.deps.consumers, "the stopped agents' reads and wakes")
	}
	inOutage, afterIt := ids[:6], ids[6:]
	ends(t, r, stop, inOutage)
	requireGone(inOutage...)
	r.deps.known = known
	r.rebuildRoutes()
	for _, agent := range agents[6:] {
		projects := agent.again
		if agent.afterOpening {
			projects = agent.recorded
		}
		register(agent, projects, agentFolder(agent.id))
		claim(agent, agent.role)
	}
	stop(afterIt...)
	requireGone(afterIt...)
	for _, id := range inOutage {
		if record, recorded := known.Get(id); !recorded || !record.ScopeRecorded() || record.ScopeProjects()[0] != "INFRA" {
			t.Fatalf("UNKNOWN: %s's record holds %v (%t), not the scope of its first registration, so the case tests nothing", id, record.ScopeProjects(), recorded)
		}
	}

	read := func(when string, r *cipherMailRig) {
		const outsider, job, service = "ses_unrecorded_outsider", "ses_unrecorded_reader", "ses_unrecorded_service"
		services := r.services(t)
		outsiders := []agentReader{
			{"a caller with no token", service, services["open loopback"]},
			{"the shared key", service, services["the shared bearer"]},
			r.tokenReader(t, "a token of INFRA", outsider, r.mintOutsider(t, outsider, "INFRA")),
		}
		insiders := []agentReader{
			r.tokenReader(t, "a job's token of PRIV", job, r.mintJob(t, job, "PRIV")),
			{"Dispatch", service, func(method, path, body string) *httptest.ResponseRecorder {
				return r.callDispatch(t, method, path, body)
			}},
		}
		for _, agent := range agents {
			t.Run(when+"/"+agent.id, func(t *testing.T) {
				for _, reader := range outsiders {
					r.requireView(t, reader, agent.lostAgent, agent.outside, false)
					if agent.outside != agentHidden {
						continue
					}
					for _, path := range []string{
						"/v1/registry/%s", "/v1/registry/%s?include=unresponsive", "/v1/registry/%s?include=stopped",
						"/v1/registry/%s?include=unresponsive&view=registration", "/v1/interests/%s",
						"/v1/legion/agents/sessions/%s", "/v1/sessions/%s/successors",
					} {
						answer := reader.call(http.MethodGet, strings.ReplaceAll(path, "%s", agent.id), "")
						for _, text := range []string{agentTitle(agent.id), agentFolder(agent.id), "/old/folder", "test-machine", lostTopic, agent.role, agent.privateRole} {
							if strings.Contains(answer.Body.String(), text) {
								t.Errorf("%s reads %q in the answer to %s: %d %s", reader.name, text, path, answer.Code, answer.Body)
							}
						}
					}
				}
				for _, reader := range append(insiders, r.tokenReader(t, "the agent itself", agent.id, tokens[agent.id])) {
					r.requireView(t, reader, agent.lostAgent, agentShown, false)
				}
			})
		}
	}
	read("the listener that took them", r)
	reapFollowedSession(t, r.sessionConsumerRig, ids...)
	read("reaped", r)
	second := newPrivateRigWith(t, privateRigOptions{now: r.clock.Now, url: r.url, noBucket: true})
	second.brokers, second.caller = r.brokers, r.caller
	second.rebuildRoutes()
	second.read(t)
	restarted := &cipherMailRig{privateRig: second, mailCipher: r.mailCipher, clock: r.clock}
	for _, id := range ids {
		testwait.Eventually(t, "the started listener to hold "+id+"'s record", func() bool {
			_, recorded := second.deps.known.Get(id)
			return recorded
		})
	}
	read("a listener that starts after", restarted)
}

func TestAStoppedSessionIsNotJudgedWhileItsRowCannotBeRead(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	const stopped = "ses_unrecorded_unread"
	registerScoped(t, rig.deps.known, "named:INFRA:fleet@example.com", []string{"INFRA"}, stopped)
	record, recorded := rig.deps.known.Get(stopped)
	held, _ := newRelease(t)
	for _, row := range []struct {
		name     string
		registry *store.Registry
		unread   bool
	}{
		{"a copy of the rows that is not read yet", newListRig(t, listRigOptions{release: map[string]<-chan struct{}{"interest": held}}).registry, true},
		{"a copy that holds no row of the session (control)", rig.deps.registry, false},
	} {
		known := openKnownSessionsOn(t, rig.harness.client.Conn, time.Now, session.WithUnrecordedScopes(row.registry.UnrecordedScope))
		scopes, _, err := stoppedScopes(known, session.SessionEntry{}, record, recorded)
		if errors.Is(err, session.ErrKnownSessionsUnavailable) != row.unread || (err == nil) == row.unread || row.unread && len(scopes) > 0 {
			t.Errorf("%s: the stopped session is judged by %+v, %v; want no judgement %t", row.name, scopes, err, row.unread)
		}
	}
}
