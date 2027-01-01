package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	lostTopic  = "notifications.team.mail-lost"
	otherEvent = "notifications.dispatch.issue.OTHER.OTHER-1.comment.created"
	privTopics = "notifications.dispatch.issue.PRIV."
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

func (r *cipherMailRig) checkedNow(t *testing.T, sessionID string, judged func()) {
	t.Helper()
	testwait.Eventually(t, sessionID+"'s entry to hold Dispatch's answer of now, for which Cipher waits half a second at each try", func() bool {
		began := time.Now()
		judged()
		took, entry := time.Since(began), leaderEntry(t, r.privateRig, sessionID)
		checked := entry.ProjectsCheckedAt == r.clock.Now().UnixMilli()
		if !checked && took < projectaccess.MailAnswerWait {
			t.Fatalf("%s's entry holds a project check of %d after a call of %s, which Dispatch answered in time, want its answer of %d",
				sessionID, entry.ProjectsCheckedAt, took, r.clock.Now().UnixMilli())
		}
		if !checked {
			r.at(t, r.clock.Now().Add(oauthwire.MaxValidFor))
		}
		return checked
	})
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
	hidden := []string{agentTitle(agent.id), agentFolder(agent.id), agent.privateRole, privTopics}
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
		if live {
			if row := get("/v1/interests/" + agent.id); row.Code != http.StatusOK || !strings.Contains(row.Body.String(), agentFolder(agent.id)) {
				t.Errorf("%s's read of %s's interests answers %d %s, want them with its folder", reader.name, agent.id, row.Code, row.Body)
			}
			if holder := get("/v1/roles/" + agent.role); holder.Code != http.StatusOK || !strings.Contains(holder.Body.String(), agent.id) {
				t.Errorf("%s's read of %s answers %d %s, want %s as its holder", reader.name, agent.role, holder.Code, holder.Body, agent.id)
			}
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
		requireUnknown("GET "+fmt.Sprintf(path, agent.id), get(fmt.Sprintf(path, agent.id)), get(fmt.Sprintf(path, unknown)), agent.id, unknown)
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
	requirePrivateParts := func(when string, registeredAgain bool) {
		t.Helper()
		for _, reader := range []agentReader{ofPRIV, dispatch} {
			sessions := listed(t, reader.call(http.MethodGet, "/v1/sessions", ""))
			interests := readInterestRows(t, reader.call(http.MethodGet, "/v1/interests/", ""), "/v1/interests/")
			for _, agent := range agents {
				row, followed := sessions[agent.id], interests[agent.id].Topics
				want := !registeredAgain || !agent.register
				if slices.Contains(row.Roles, agent.privateRole) != want || slices.Contains(row.Topics, privTopic) != want || slices.Contains(followed, privTopic) != want {
					t.Errorf("%s %s reads %s with the roles %v, the topics %v and the interests %v, want its private role and PRIV's topic in them %t", when, reader.name, agent.id, row.Roles, row.Topics, followed, want)
				}
			}
		}
	}
	requirePrivateParts("before the removal", false)
	r.requireView(t, samePerson, registering, agentShown, true)

	r.loseProject(t)
	for _, agent := range agents {
		if agent.register {
			r.checkedNow(t, agent.id, func() { r.registerAgent(t, agent.id, agent.token, issueWild, lostTopic) })
		}
		if agent.claiming {
			r.checkedNow(t, agent.id, func() {
				requireStatus(t, r.claimAs(t, agent.token, agent.id, agent.role), http.StatusOK, agent.id+"'s claim after the removal")
			})
		}
	}
	read("after the removal", true)
	requirePrivateParts("after the removal", true)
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
		const words = "the agent's own words"
		send := func(call func(method, path, body string) *httptest.ResponseRecorder, message string) *httptest.ResponseRecorder {
			t.Helper()
			return call(http.MethodPost, sendRoute, marshalled(t, map[string]any{"target_session": mixed.id, "source_session": registering.id, "message": message, "idempotency_key": "mail-lost-key"}))
		}
		requireStatus(t, send(r.tokenReader(t, "the agent itself", registering.id, agents[0].token).call, words), http.StatusOK, "the agent's send under the key")
		sent := send(stranger.call, "in the agent's name")
		requireStatus(t, sent, http.StatusOK, "the send in the agent's name under its key")
		if !strings.Contains(sent.Body.String(), `"duplicate":true`) {
			t.Errorf("the send in the agent's name answers %s, want the duplicate of the agent's own", sent.Body)
		}
		for _, text := range []string{words, agentTitle(registering.id), agentFolder(registering.id)} {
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
	itself := func(when string) {
		t.Run(when+"/the agent itself", func(t *testing.T) {
			for _, agent := range agents {
				r.requireView(t, r.tokenReader(t, "the agent itself", agent.id, agent.token), agent.lostAgent, agentShown, false)
			}
			r.requireView(t, samePerson, registering, agentHidden, false)
		})
	}
	r.stopAgents(t, func(_, path string) *httptest.ResponseRecorder { return r.callDispatch(t, http.MethodDelete, path, "") }, ids...)
	read("stopped", false)
	itself("stopped")
	reapFollowedSession(t, r.sessionConsumerRig, ids...)
	read("stopped and reaped", false)
	itself("stopped and reaped")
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
			r.checkedNow(t, sender, func() {
				if claims {
					requireStatus(t, r.claimAs(t, token, sender, "mail-lost-public"), http.StatusOK, "the sender's role claim after the removal")
				} else {
					r.registerSender(t, sender, token)
				}
			})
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
			r.checkedNow(t, registering, func() { r.register(t, registering, tokens[registering]) })
			r.checkedNow(t, claiming, func() {
				requireStatus(t, r.claimAs(t, tokens[claiming], claiming, "mail-lost-wake"), http.StatusOK, "the role claim after the removal")
			})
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
	r.checkedNow(t, id, func() { r.register(t, id, token) })
	r.storeEvent(t, privEvent)
	other, _ := r.storeEvent(t, otherEvent)
	public, _ := r.storeEvent(t, infraEvent)
	requireFrames(t, stand.receive(t, 2), other, public)
	r.awaitWithheld(t, withheldPrivateProject, 1, "PRIV's message alone")
}

func TestARoleClaimGivesAReturnedMembersAgentItsMailAgain(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	const id = "ses_mail_lost_returned"
	token := r.mint(t, id, true)
	stand := startSessionStandIn(t, r.url, id, answerDone)
	r.register(t, id, token)
	r.loseProject(t)
	r.checkedNow(t, id, func() { r.register(t, id, token) })
	r.storeEvent(t, privEvent)
	public, _ := r.storeEvent(t, infraEvent)
	requireMarkerFirst(t, id+" after Dispatch's no", stand, public)
	r.awaitWithheld(t, withheldPrivateProject, 1, "PRIV's message from before the return")

	r.dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: mailPerson})
	r.at(t, r.clock.Now().Add(projectaccess.CacheTTL))
	r.checkedNow(t, id, func() {
		requireStatus(t, r.claimAs(t, token, id, "mail-lost-returned"), http.StatusOK, "the role claim after the return")
	})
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
				r.checkedNow(t, id, func() { r.register(t, id, token) })
				r.at(t, r.clock.Now().Add(projectaccess.CacheTTL))
			}
			before := leaderEntry(t, r.privateRig, id)
			r.private.view.Store(nil)
			requirePrivateProjectsUnknown(t, r.subscribe(t, token, id, issueWild, privTopic), "a registration while the list of private projects cannot be read")
			after := leaderEntry(t, r.privateRig, id)
			if after.UpdatedAt <= before.UpdatedAt {
				t.Errorf("the entry was last renewed at %d, as before the registration", after.UpdatedAt)
			}
			if after.ProjectsCheckedAt != before.ProjectsCheckedAt || !after.TokenProjects().Same(before.TokenProjects()) {
				t.Errorf("the renewal changed the entry's projects from %+v to %+v", before.TokenProjects(), after.TokenProjects())
			}
		})
	}
}

func TestARefusedRegistrationWithoutAnInterestRowTakesDispatchsNo(t *testing.T) {
	t.Parallel()
	for id, named := range map[string][]string{"ses_mail_lost_rowless": {"INFRA", "PRIV"}, "ses_mail_lost_rowless_alone": {"PRIV"}} {
		t.Run(strings.Join(named, " and "), func(t *testing.T) {
			t.Parallel()
			r := newCipherMailRig(t)
			token := r.mintPerson(t, mailPerson, id, named...)
			stand := startSessionStandIn(t, r.url, id, answerDone)
			r.register(t, id, token)
			relayed, _ := r.storeEvent(t, infraEvent)
			requireMarkerFirst(t, id+" before its row is lost", stand, relayed)
			r.loseProject(t)
			interests, err := r.harness.client.JS().KeyValue(bus.InterestBucket)
			if err != nil {
				t.Fatal(err)
			}
			if err := interests.Delete(id); err != nil {
				t.Fatalf("delete %s's interest row: %v", id, err)
			}
			r.checkedNow(t, id, func() {
				requireStatus(t, r.subscribe(t, token, id, privTopic), http.StatusForbidden, "the registration that asks for PRIV's topic after the removal")
			})
			want := session.TokenProjects{Named: named, Refused: []string{"PRIV"}}
			if entry := leaderEntry(t, r.privateRig, id); !entry.TokenProjects().Same(want) {
				t.Fatalf("after the refusal the entry holds %+v, want %+v", entry.TokenProjects(), want)
			}
			testwait.Eventually(t, "the relay's copy of the entry to hold Dispatch's no", func() bool {
				entry, err := r.deps.sessions.Get(id)
				return err == nil && slices.Equal(entry.RefusedProjects, want.Refused)
			})
			r.storeEvent(t, privEvent)
			public, publicSeq := r.storeEvent(t, infraEvent)
			requireMarkerFirst(t, id+" after the refusal", stand, public)
			r.awaitWithheld(t, withheldPrivateProject, 1, "PRIV's message, after the refusal")
			awaitConsumer(t, "the private message to leave the agent's consumer", r.privateRig, id, func(info *natsgo.ConsumerInfo) bool {
				return info.AckFloor.Stream >= publicSeq && info.NumAckPending == 0
			})

			before := leaderEntry(t, r.privateRig, id)
			r.at(t, r.clock.Now().Add(time.Minute))
			r.private.view.Store(nil)
			requirePrivateProjectsUnknown(t, r.subscribe(t, token, id, issueWild, privTopic), "a registration while the list of private projects cannot be read")
			if after := leaderEntry(t, r.privateRig, id); after.UpdatedAt <= before.UpdatedAt {
				t.Errorf("the entry was last renewed at %d, as before the registration", after.UpdatedAt)
			}
		})
	}
}
