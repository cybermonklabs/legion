package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	lostTopic  = "notifications.team.mail-lost"
	otherEvent = "notifications.dispatch.issue.OTHER.OTHER-1.comment.created"
)

func newLostProjectRig(t *testing.T) *cipherMailRig {
	t.Helper()
	r := newCipherMailRig(t)
	r.dispatch.SetRow("OTHER", projectaccesstest.Row{Visibility: "private", Owner: mailPerson})
	r.makePrivate(t, "OTHER")
	return r
}

func (r *cipherMailRig) mintJob(t *testing.T, sessionID, project string) string {
	t.Helper()
	return r.mintFor(t, r.caller.JKT(), jobService, oauthwire.Claims{
		Session: sessionID, Service: jobService, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project},
	})
}

func (r *cipherMailRig) registerAgent(t *testing.T, sessionID, token string, topics ...string) {
	t.Helper()
	requireStatus(t, r.call(t, http.MethodPost, token, subscribeRoute, marshalled(t, map[string]any{
		"session_id": sessionID, "title": agentTitle(sessionID), "dir": agentFolder(sessionID), "self_subscribed": true,
		"topics": topics, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
	})), http.StatusOK, sessionID+"'s registration")
}

const refusalSettled = 2 * time.Minute

func (r *cipherMailRig) loseProject(t *testing.T) {
	t.Helper()
	r.removeMember()
	r.at(t, r.clock.Now().Add(refusalSettled))
}

func (r *cipherMailRig) requireCheckedNow(t *testing.T, sessionID string) {
	t.Helper()
	if entry := leaderEntry(t, r.privateRig, sessionID); entry.ProjectsCheckedAt != r.clock.Now().UnixMilli() {
		t.Fatalf("%s's entry holds a project check of %d, want Dispatch's answer of %d", sessionID, entry.ProjectsCheckedAt, r.clock.Now().UnixMilli())
	}
}

func (r *cipherMailRig) stopAgents(t *testing.T, stop func(sessionID, path string) *httptest.ResponseRecorder, ids ...string) {
	t.Helper()
	for _, id := range ids {
		requireStatus(t, stop(id, "/v1/sessions/"+id), http.StatusOK, "the stop of "+id)
		testwait.Eventually(t, id+" to be gone with its last projects on its record", func() bool {
			_, state := r.harness.sessions.Lookup(id)
			record, recorded := r.deps.known.Get(id)
			return state == session.Gone && recorded && record.ScopeRecorded()
		})
	}
	awaitConsumerDeletes(t, r.deps.consumers, "the stopped agents' reads and wakes")
}

func agentTitle(sessionID string) string  { return "title of " + sessionID }
func agentFolder(sessionID string) string { return "/folder/of/" + sessionID }

type agentReader struct {
	name, session string
	call          func(method, path, body string) *httptest.ResponseRecorder
}

func (r *cipherMailRig) tokenReader(t *testing.T, name, sessionID, token string) agentReader {
	return agentReader{name, sessionID, func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		return r.call(t, method, token, path, body)
	}}
}

type agentView int

const (
	agentHidden agentView = iota
	agentShown
	agentShownWithoutPRIV
)

type lostAgent struct {
	id, role, privateRole string
}

func (r *cipherMailRig) requireView(t *testing.T, reader agentReader, agent lostAgent, want agentView, live bool) {
	t.Helper()
	const unknown, unheld = "ses_mail_lost_unknown", "mail-lost-unheld"
	hidden := []string{agentTitle(agent.id), agentFolder(agent.id), agent.privateRole, privTopic}
	if want == agentShownWithoutPRIV {
		hidden = hidden[2:]
	}
	ask := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		answer := reader.call(method, path, body)
		for _, text := range hidden {
			if want != agentShown && strings.Contains(answer.Body.String(), text) {
				t.Errorf("%s reads %q in the answer to %s %s: %s", reader.name, text, method, path, answer.Body)
			}
		}
		return answer
	}
	get := func(path string) *httptest.ResponseRecorder { t.Helper(); return ask(http.MethodGet, path, "") }
	_, inSessions := listed(t, get("/v1/sessions"))[agent.id]
	_, inInterests := readInterestRows(t, get("/v1/interests/"), "/v1/interests/")[agent.id]
	_, bySubject := readInterestRows(t, get("/v1/interests/?subject="+lostTopic), "/v1/interests/?subject=")[agent.id]
	lookup := get("/v1/registry/" + agent.id + "?include=stopped")
	if want != agentHidden {
		if lookup.Code != http.StatusOK || !strings.Contains(lookup.Body.String(), agentTitle(agent.id)) {
			t.Errorf("%s's lookup of %s answers %d %s, want it with its title", reader.name, agent.id, lookup.Code, lookup.Body)
		}
		if live && (!inSessions || !inInterests || !bySubject) {
			t.Errorf("%s reads %s in the list of sessions %t, of interests %t and of %s's followers %t, want it in each", reader.name, agent.id, inSessions, inInterests, lostTopic, bySubject)
		}
		return
	}
	if inSessions || inInterests || bySubject {
		t.Errorf("%s reads %s in the list of sessions %t, of interests %t and of %s's followers %t, want it in none", reader.name, agent.id, inSessions, inInterests, lostTopic, bySubject)
	}
	requireUnknown := func(what string, answer, never *httptest.ResponseRecorder, name, neverName string) {
		t.Helper()
		if wantBody := strings.ReplaceAll(never.Body.String(), neverName, name); answer.Code != http.StatusNotFound || never.Code != http.StatusNotFound || answer.Body.String() != wantBody {
			t.Errorf("%s's %s answers %d %s, want the answer for a name nobody has heard of, %d %s", reader.name, what, answer.Code, answer.Body, never.Code, wantBody)
		}
	}
	for _, path := range []string{"/v1/registry/%s", "/v1/registry/%s?view=registration", "/v1/registry/%s?include=stopped", "/v1/interests/%s"} {
		requireUnknown("GET "+path, get(fmt.Sprintf(path, agent.id)), get(fmt.Sprintf(path, unknown)), agent.id, unknown)
	}
	requireUnknown("read of the agent's public role", get("/v1/roles/"+agent.role), get("/v1/roles/"+unheld), agent.role, unheld)
	send := func(target string) *httptest.ResponseRecorder {
		t.Helper()
		return ask(http.MethodPost, sendRoute, marshalled(t, map[string]any{"target_session": target, "source_session": reader.session, "message": "for a hidden agent"}))
	}
	requireUnknown("direct send", send(agent.id), send(unknown), agent.id, unknown)
	if storedOn(t, r.privateRig, agent.id) {
		t.Errorf("%s's direct send to %s was stored", reader.name, agent.id)
	}
}

func TestLosingAProjectShowsItsAgentsToNobodyNew(t *testing.T) {
	t.Parallel()
	for _, runsOut := range []bool{false, true} {
		t.Run(fmt.Sprintf("the agents' entries run out %t", runsOut), func(t *testing.T) {
			t.Parallel()
			loseAProjectAndRead(t, runsOut)
		})
	}
}

func loseAProjectAndRead(t *testing.T, runsOut bool) {
	t.Helper()
	r := newLostProjectRig(t)
	registering := lostAgent{"ses_mail_lost_registering", "mail-lost-registering", "legion-priv-priv-11-architect"}
	claiming := lostAgent{"ses_mail_lost_claiming", "mail-lost-claiming", "legion-priv-priv-12-architect"}
	silent := lostAgent{"ses_mail_lost_silent", "mail-lost-silent", "legion-priv-priv-13-architect"}
	twoPrivate := lostAgent{"ses_mail_lost_two", "mail-lost-two", "legion-priv-priv-14-architect"}
	mixed := lostAgent{"ses_mail_lost_mixed", "mail-lost-mixed", "legion-priv-priv-15-architect"}
	const outsider, privateJob, otherJob, second, service = "ses_mail_lost_outsider", "ses_mail_lost_job", "ses_mail_lost_other_job", "ses_mail_lost_second", "ses_mail_lost_service"
	services := r.services(t)
	outsiders := []agentReader{
		{"a caller with no token", service, services["open loopback"]},
		{"the shared key", service, services["the shared bearer"]},
		r.tokenReader(t, "a token for INFRA", outsider, r.mintOutsider(t, outsider, "INFRA")),
	}
	ofPRIV := r.tokenReader(t, "a job's token for PRIV", privateJob, r.mintJob(t, privateJob, "PRIV"))
	ofOTHER := r.tokenReader(t, "a job's token for OTHER", otherJob, r.mintJob(t, otherJob, "OTHER"))
	dispatch := agentReader{"Dispatch", service, func(method, path, body string) *httptest.ResponseRecorder {
		return r.callDispatch(t, method, path, body)
	}}
	samePerson := r.tokenReader(t, "another agent of the same person", second, r.mint(t, second, true))
	agents := []struct {
		lostAgent
		token              string
		toOutsiders        agentView
		toOTHER            agentView
		register, claiming bool
	}{
		{registering, r.mint(t, registering.id, true), agentHidden, agentHidden, true, false},
		{claiming, r.mint(t, claiming.id, true), agentHidden, agentHidden, false, true},
		{silent, r.mint(t, silent.id, true), agentHidden, agentHidden, false, false},
		{twoPrivate, r.mintPerson(t, mailPerson, twoPrivate.id, "OTHER", "PRIV"), agentHidden, agentShownWithoutPRIV, true, false},
		{mixed, r.mintPerson(t, mailPerson, mixed.id, "INFRA", "PRIV"), agentShownWithoutPRIV, agentShownWithoutPRIV, true, false},
	}
	ids := make([]string, 0, len(agents))
	for _, agent := range agents {
		ids = append(ids, agent.id)
		r.registerAgent(t, agent.id, agent.token, issueWild, lostTopic, privTopic)
		for _, role := range []string{agent.role, agent.privateRole} {
			requireStatus(t, r.claimAs(t, agent.token, agent.id, role), http.StatusOK, agent.id+"'s claim of "+role)
		}
	}
	read := func(when string, live bool) {
		for _, agent := range agents {
			t.Run(when+"/"+agent.id, func(t *testing.T) {
				for _, reader := range outsiders {
					r.requireView(t, reader, agent.lostAgent, agent.toOutsiders, live)
				}
				r.requireView(t, ofPRIV, agent.lostAgent, agentShown, live)
				r.requireView(t, ofOTHER, agent.lostAgent, agent.toOTHER, live)
				r.requireView(t, dispatch, agent.lostAgent, agentShown, live)
			})
		}
	}
	read("before the removal", true)
	r.requireView(t, samePerson, registering, agentShown, true)

	r.loseProject(t)
	for _, agent := range agents {
		if agent.register {
			r.registerAgent(t, agent.id, agent.token, issueWild, lostTopic)
		}
		if agent.claiming {
			requireStatus(t, r.claimAs(t, agent.token, agent.id, agent.role), http.StatusOK, agent.id+"'s claim after the removal")
		}
		if agent.register || agent.claiming {
			r.requireCheckedNow(t, agent.id)
		}
	}
	read("after the removal", true)
	t.Run("after the removal/the agent itself", func(t *testing.T) {
		for _, agent := range agents {
			r.requireView(t, r.tokenReader(t, "the agent itself", agent.id, agent.token), agent.lostAgent, agentShown, true)
		}
		const taken = "mail-lost-taken"
		requireStatus(t, r.claimAs(t, agents[0].token, registering.id, taken), http.StatusOK, "the agent's claim of another public role")
		if holder := r.holder(t, taken); holder != registering.id {
			t.Errorf("%s is held by %q, want %s", taken, holder, registering.id)
		}
	})
	t.Run("after the removal/another agent of the same person", func(t *testing.T) {
		r.requireView(t, samePerson, registering, agentHidden, true)
	})
	t.Run("after the removal/another person whose token names the session", func(t *testing.T) {
		caller := ciphertokentest.NewCaller(t)
		token := r.mintFor(t, caller.JKT(), mailOutsider, oauthwire.Claims{
			Session: registering.id, Person: mailOutsider, ProjectScope: oauthwire.ProjectScopePerson, Projects: []string{"INFRA"},
		})
		stranger := agentReader{"another person's token that names the session", registering.id, func(method, path, body string) *httptest.ResponseRecorder {
			recorder := httptest.NewRecorder()
			r.handler.ServeHTTP(recorder, brokerTokenRequest(t, caller, method, path, token, body))
			return recorder
		}}
		r.requireView(t, stranger, registering, agentHidden, true)
		sent := stranger.call(http.MethodPost, sendRoute, marshalled(t, map[string]any{"target_session": mixed.id, "source_session": registering.id, "message": "in the agent's name"}))
		for _, text := range []string{agentTitle(registering.id), agentFolder(registering.id)} {
			if strings.Contains(sent.Body.String(), text) {
				t.Errorf("a send in the agent's name answers %d %s, which holds %q", sent.Code, sent.Body, text)
			}
		}
	})

	if runsOut {
		_, gone := r.harness.sessions.Windows()
		r.harness.sessionClock.StepWall(gone + time.Second)
		for _, id := range ids {
			if _, state := r.harness.sessions.Lookup(id); state != session.Gone {
				t.Fatalf("%s is %s, want its entry to have run out", id, state)
			}
		}
		read("run out", false)
		return
	}
	r.stopAgents(t, func(_, path string) *httptest.ResponseRecorder { return r.callDispatch(t, http.MethodDelete, path, "") }, ids...)
	read("stopped", false)
	reapFollowedSession(t, r.sessionConsumerRig, ids...)
	read("stopped and reaped", false)
}

func TestAnAgentThatLostItsProjectIsNamedByItsIDAloneOutsideIt(t *testing.T) {
	t.Parallel()
	for _, claims := range []bool{false, true} {
		t.Run(fmt.Sprintf("Dispatch's no comes by a role claim %t", claims), func(t *testing.T) {
			t.Parallel()
			r := newCipherMailRig(t)
			const sender, reader = "ses_mail_lost_sender", "ses_mail_lost_reader"
			token := r.mint(t, sender, true)
			stand := startSessionStandIn(t, r.url, reader, answerDone)
			requireStatus(t, r.subscribe(t, r.mintOutsider(t, reader, "INFRA"), reader, lostTopic), http.StatusOK, "the reader's registration")
			r.registerSender(t, sender, token, privRole)
			idAlone := func(when string) {
				t.Run(when, func(t *testing.T) {
					for _, row := range []struct {
						what, path string
						place      map[string]any
					}{
						{"the message to a public topic", publishRoute, map[string]any{"topic": lostTopic}},
						{"the direct message", sendRoute, map[string]any{"target_session": reader}},
					} {
						row.place["source_session"], row.place["message"] = sender, row.what
						eventID := r.sendMail(t, token, row.path, marshalled(t, row.place), row.what)
						r.requireReceivedSender(t, row.what, reader, stand.receive(t, 1)[0], eventID, &contracts.EnvelopeSender{SessionID: sender})
					}
				})
			}
			idAlone("before the removal")
			r.loseProject(t)
			if claims {
				requireStatus(t, r.claimAs(t, token, sender, "mail-lost-public"), http.StatusOK, "the sender's role claim after the removal")
			} else {
				r.registerSender(t, sender, token)
			}
			r.requireCheckedNow(t, sender)
			idAlone("after the removal")
		})
	}
}

func TestAStoppedAgentThatLostItsProjectIsWokenByPublicMailAlone(t *testing.T) {
	t.Parallel()
	for _, reaped := range []bool{false, true} {
		t.Run(fmt.Sprintf("row stopped %t", reaped), func(t *testing.T) {
			t.Parallel()
			r := newCipherMailRig(t)
			const before, registering, claiming, tokenless = "ses_mail_lost_wake_before", "ses_mail_lost_wake_registering", "ses_mail_lost_wake_claiming", "ses_mail_lost_wake_tokenless"
			tokens := map[string]string{}
			for _, id := range []string{before, registering, claiming} {
				tokens[id] = r.mint(t, id, true)
				r.register(t, id, tokens[id])
			}
			loopback := r.services(t)["open loopback"]
			requireStatus(t, loopback(http.MethodPost, subscribeRoute, consumerRegistration(tokenless, "epoch-1", issueWild)), http.StatusOK, "the registration with no token")
			stop := func(id, path string) *httptest.ResponseRecorder {
				if id == tokenless {
					return loopback(http.MethodDelete, path, "")
				}
				return r.call(t, http.MethodDelete, tokens[id], path, "")
			}
			r.stopAgents(t, stop, before)
			r.loseProject(t)
			r.register(t, registering, tokens[registering])
			requireStatus(t, r.claimAs(t, tokens[claiming], claiming, "mail-lost-wake"), http.StatusOK, "the role claim after the removal")
			for _, id := range []string{registering, claiming} {
				r.requireCheckedNow(t, id)
			}
			r.stopAgents(t, stop, registering, claiming, tokenless)
			ids := []string{before, registering, claiming, tokenless}
			if reaped {
				reapFollowedSession(t, r.sessionConsumerRig, ids...)
			}
			wakes := startFollowedWakeRig(t, r.harness, r.deps.known, r.private)
			wakes.handEvent(t, privEvent, before)
			wakes.handEvent(t, infraEvent, ids...)
		})
	}
}

func TestAnAgentThatLostOneOfTwoPrivateProjectsReceivesTheOthersMail(t *testing.T) {
	t.Parallel()
	r := newLostProjectRig(t)
	const id = "ses_mail_lost_partial"
	token := r.mintPerson(t, mailPerson, id, "OTHER", "PRIV")
	stand := startSessionStandIn(t, r.url, id, answerDone)
	r.register(t, id, token)
	r.loseProject(t)
	r.register(t, id, token)
	r.requireCheckedNow(t, id)
	r.storeEvent(t, privEvent)
	other, _ := r.storeEvent(t, otherEvent)
	public, _ := r.storeEvent(t, infraEvent)
	requireFrames(t, stand.receive(t, 2), other, public)
	if withheld := r.withheld(t, withheldPrivateProject); withheld != 1 {
		t.Errorf("private frames withheld = %d, want PRIV's message alone", withheld)
	}
}

func TestARoleClaimGivesAReturnedMembersAgentItsMailAgain(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	const id = "ses_mail_lost_returned"
	token := r.mint(t, id, true)
	stand := startSessionStandIn(t, r.url, id, answerDone)
	r.register(t, id, token)
	r.loseProject(t)
	r.register(t, id, token)
	r.requireCheckedNow(t, id)
	r.storeEvent(t, privEvent)
	public, _ := r.storeEvent(t, infraEvent)
	requireMarkerFirst(t, id+" after Dispatch's no", stand, public)

	r.dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: mailPerson})
	r.at(t, r.clock.Now().Add(projectaccess.CacheTTL))
	requireStatus(t, r.claimAs(t, token, id, "mail-lost-returned"), http.StatusOK, "the role claim after the return")
	r.requireCheckedNow(t, id)
	private, _ := r.storeEvent(t, privEvent)
	r.storeEvent(t, infraEvent)
	requireFrames(t, stand.receive(t, 1), private)
}

func TestAnAgentThatLostAProjectIsRenewedWhileTheListOfPrivateProjectsCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, told := range []bool{false, true} {
		t.Run(fmt.Sprintf("the entry holds Dispatch's no %t", told), func(t *testing.T) {
			t.Parallel()
			r := newCipherMailRig(t)
			const id = "ses_mail_lost_renewed"
			token := r.mintPerson(t, mailPerson, id, "INFRA", "PRIV")
			r.register(t, id, token)
			r.loseProject(t)
			if told {
				r.register(t, id, token)
				r.requireCheckedNow(t, id)
				r.at(t, r.clock.Now().Add(projectaccess.CacheTTL))
			}
			before := leaderEntry(t, r.privateRig, id)
			r.private.view.Store(nil)
			requirePrivateProjectsUnknown(t, r.subscribe(t, token, id, issueWild, privTopic), "a registration while the list of private projects cannot be read")
			after := leaderEntry(t, r.privateRig, id)
			if after.UpdatedAt <= before.UpdatedAt {
				t.Errorf("the entry was last renewed at %d, as before the registration", after.UpdatedAt)
			}
			if after.ProjectsCheckedAt != before.ProjectsCheckedAt || !slices.Equal(after.Projects, before.Projects) {
				t.Errorf("the renewal changed the entry's projects from %v checked at %d to %v checked at %d", before.Projects, before.ProjectsCheckedAt, after.Projects, after.ProjectsCheckedAt)
			}
		})
	}
}

func TestAnAgentThatLostItsProjectTakesAPublicRoleWithoutTheKnownSessions(t *testing.T) {
	t.Parallel()
	for _, told := range []bool{false, true} {
		t.Run(fmt.Sprintf("the entry holds Dispatch's no %t", told), func(t *testing.T) {
			t.Parallel()
			r := newCipherMailRig(t)
			const id, role = "ses_mail_lost_unrecorded", "mail-lost-unrecorded"
			token := r.mint(t, id, true)
			r.register(t, id, token)
			r.loseProject(t)
			if told {
				r.register(t, id, token)
				r.requireCheckedNow(t, id)
			}
			mailAuthorizationKnownStore(t, r.privateRig, knownStoreNotOpen)
			requireStatus(t, r.claimAs(t, token, id, role), http.StatusOK, "the claim of a public role while the known sessions cannot be read")
			if holder := r.holder(t, role); holder != id {
				t.Errorf("%s is held by %q, want %s", role, holder, id)
			}
		})
	}
}

func TestAnOutsiderNeitherLearnsOfNorStopsAnAgentThatLostItsProject(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	const id, role, outsider, instance, unknown = "ses_mail_lost_target", "mail-lost-target", "ses_mail_lost_caller", "authorization", "ses_mail_lost_unknown"
	register := func(sessionID, token string) {
		requireStatus(t, r.call(t, http.MethodPost, token, subscribeRoute, marshalled(t, map[string]any{
			"session_id": sessionID, "title": agentTitle(sessionID), "dir": agentFolder(sessionID), "client_instance_id": instance,
			"topics": []string{issueWild, "notifications.team.authorization"}, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
		})), http.StatusOK, sessionID+"'s registration")
	}
	mutations := authorizationMutations()
	targets := []string{id}
	for i := range mutations {
		targets = append(targets, fmt.Sprintf("%s_%d", id, i))
	}
	stand := startSessionStandIn(t, r.url, id, answerDone)
	tokens := map[string]string{}
	for _, target := range targets {
		tokens[target] = r.mint(t, target, true)
		register(target, tokens[target])
	}
	requireStatus(t, r.claimAs(t, tokens[id], id, role), http.StatusOK, "the agent's claim of its public role")
	r.loseProject(t)
	for _, target := range targets {
		register(target, tokens[target])
		r.requireCheckedNow(t, target)
	}
	services := r.services(t)
	for _, caller := range []agentReader{
		{"a caller with no token", outsider + "_open", services["open loopback"]},
		{"the shared key", outsider + "_shared", services["the shared bearer"]},
		r.tokenReader(t, "a token for INFRA", outsider, r.mintOutsider(t, outsider, "INFRA")),
	} {
		name := caller.name
		requireStatus(t, caller.call(http.MethodPost, subscribeRoute, consumerRegistration(caller.session, "epoch-1")), http.StatusOK, name+"'s own registration")
		tellsNothing := func(what string, answer *httptest.ResponseRecorder) {
			t.Helper()
			for _, text := range []string{id, agentTitle(id), agentFolder(id)} {
				if strings.Contains(answer.Body.String(), text) {
					t.Errorf("%s reads %q in the answer to %s: %s", name, text, what, answer.Body)
				}
			}
		}
		sent := caller.call(http.MethodPost, publishRoute, marshalled(t, map[string]any{
			"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": caller.session, "message": "for a public role",
		}))
		requireStatus(t, sent, http.StatusOK, name+"'s message to the agent's public role")
		tellsNothing("its message to the role", sent)
		if got := stand.receive(t, 1)[0].item.EventID; !strings.Contains(sent.Body.String(), got) {
			t.Errorf("the agent received %s after %s's message to its role, which answered %s", got, name, sent.Body)
		}
		claimed := caller.call(http.MethodPost, "/v1/roles/set", marshalled(t, map[string]any{"session_id": caller.session, "role": role, "soft": true}))
		requireStatus(t, claimed, http.StatusConflict, name+"'s soft claim of the agent's public role")
		tellsNothing("its soft claim", claimed)
	}
	for i, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			target := targets[i+1]
			before, filters := mailAuthorizationState(t, r.privateRig, target), mailAuthorizationFilters(t, r.privateRig, target)
			never := r.callShared(t, mutation.method, mutation.path(unknown), mutation.body(unknown))
			hidden := r.callShared(t, mutation.method, mutation.path(target), mutation.body(target))
			if hidden.Code != never.Code || hidden.Body.String() != never.Body.String() {
				t.Errorf("the shared key gets %d %s for the agent and %d %s for a session nobody has heard of", hidden.Code, hidden.Body, never.Code, never.Body)
			}
			if after := mailAuthorizationState(t, r.privateRig, target); !reflect.DeepEqual(after, before) {
				t.Errorf("the shared key changed the agent from %+v to %+v", before, after)
			}
			if after := mailAuthorizationFilters(t, r.privateRig, target); !slices.Equal(after, filters) {
				t.Errorf("the shared key changed the agent's consumer from %v to %v", filters, after)
			}
		})
	}
}
