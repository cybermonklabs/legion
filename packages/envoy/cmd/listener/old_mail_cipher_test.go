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
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type mailCipher struct {
	dispatch  *projectaccesstest.Server
	provider  *oauth.Provider
	store     *oauthstore.Store
	cipherURL string
	tokens    *brokerTokens
}

type cipherMailRig struct {
	*privateRig
	*mailCipher
	clock *clocktest.Fake
}

const (
	mailPerson         = "member@example.com"
	mailOutsider       = "outsider@example.com"
	cipherSenderTitle  = "Private sender title"
	cipherSenderFolder = "/private/cipher-sender"
	cipherSenderRole   = "legion-priv-priv-8-architect"
)

func startMailCipher(t *testing.T, now func() time.Time) *mailCipher {
	t.Helper()
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"PRIV":  {Visibility: "private", Owner: mailPerson},
		"INFRA": {Visibility: "public", Owner: mailPerson},
	}, map[string]string{mailPerson: projectaccess.MemberFull, mailOutsider: projectaccess.MemberFull})
	access := projectaccess.New(dispatch.URL, dispatch.Account, nil)
	access.UseClock(now)
	st := storetest.Open(t)
	access.Keep(st, nil, nil)
	tokens := oauthstore.New(st.Pool)
	if _, err := tokens.Secret(t.Context()); err != nil {
		t.Fatal(err)
	}
	provider, err := oauth.New(oauth.Config{
		DeviceLifetime: time.Minute, RefreshLifetime: time.Hour, AccessLifetime: time.Hour,
		ProofSkew: time.Minute, IntrospectionNow: now,
		Exchange: oauth.ExchangeConfig{Projects: access},
	}, tokens)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != ciphertoken.IntrospectPath {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		if r.PostForm.Get(oauthwire.FormMailProjects) == oauthwire.FormMailProjectsCurrent {
			ctx = oauth.WithMailProjects(ctx)
		}
		answer, err := provider.IntrospectAs(ctx, r.PostForm.Get("token"), identity.Account{})
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(server.Close)
	return &mailCipher{dispatch: dispatch, provider: provider, store: tokens, cipherURL: server.URL,
		tokens: listenerBrokerTokensOver(t, server.URL, &spentProofsInMemory{}, func(o *ciphertoken.Options) {
			o.AsksCurrentProjects, o.Now = true, now
		})}
}

func newCipherMailRig(t *testing.T) *cipherMailRig {
	t.Helper()
	rig := newCipherMailRigBeforeTheClick(t)
	rig.makePrivate(t, "PRIV")
	return rig
}

func newCipherMailRigBeforeTheClick(t *testing.T) *cipherMailRig {
	t.Helper()
	clk := clocktest.New(time.Now().Truncate(time.Millisecond))
	rig := newPrivateRigWith(t, privateRigOptions{now: clk.Now, nakDelay: 20 * time.Millisecond})
	cipher := startMailCipher(t, clk.Now)
	rig.brokers = cipher.tokens
	rig.rebuildRoutes()
	return &cipherMailRig{privateRig: rig, mailCipher: cipher, clock: clk}
}

func (c *mailCipher) removeMember() {
	c.dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: "other@example.com"})
}

func (r *cipherMailRig) mint(t *testing.T, sessionID string, person bool) string {
	t.Helper()
	claims := oauthwire.Claims{Session: sessionID, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{"PRIV"}}
	principal := mailPerson
	if person {
		claims.Person = mailPerson
	} else {
		claims.Service = jobService
		principal = jobService
	}
	return r.mintFor(t, r.caller.JKT(), principal, claims)
}

func (r *cipherMailRig) mintOutsider(t *testing.T, sessionID string, projects ...string) string {
	t.Helper()
	return r.mintPerson(t, mailOutsider, sessionID, projects...)
}

func (r *cipherMailRig) mintPerson(t *testing.T, person, sessionID string, projects ...string) string {
	t.Helper()
	return r.mintFor(t, r.caller.JKT(), person, oauthwire.Claims{
		Session: sessionID, Person: person,
		ProjectScope: oauthwire.ProjectScopePerson, Projects: append([]string{}, projects...),
	})
}

func (c *mailCipher) mintFor(t *testing.T, jkt, principal string, claims oauthwire.Claims) string {
	t.Helper()
	token, err := c.provider.MintGrantToken(t.Context(), storetest.Grant(t, c.store, oauthstore.MintedGrant{
		ID: claims.Session, Session: claims.Session, Principal: principal, Subject: principal,
		ExpiresAt: time.Now().Add(time.Hour), Claims: claims,
	}), jkt)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func (r *cipherMailRig) at(t *testing.T, at time.Time) {
	t.Helper()
	r.harness.sessionClock.StepWall(at.Sub(r.clock.Now()))
	r.clock.Set(at)
	r.read(t)
}

func (r *cipherMailRig) register(t *testing.T, sessionID, token string) {
	t.Helper()
	requireStatus(t, r.subscribe(t, token, sessionID, issueWild), http.StatusOK, "registration through Cipher")
}

func (r *cipherMailRig) registerSender(t *testing.T, sessionID, token string, roles ...string) {
	t.Helper()
	registration := r.call(t, http.MethodPost, token, "/v1/interests/subscribe", marshalled(t, map[string]any{
		"session_id": sessionID, "title": cipherSenderTitle, "dir": cipherSenderFolder, "topics": []string{},
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
	}))
	requireStatus(t, registration, http.StatusOK, sessionID+"'s registration as a sender")
	for _, role := range roles {
		requireStatus(t, r.claimAs(t, token, sessionID, role), http.StatusOK, sessionID+"'s claim of "+role)
	}
}

func cipherSender(sessionID string, roles ...string) *contracts.EnvelopeSender {
	return &contracts.EnvelopeSender{SessionID: sessionID, Machine: "test-machine", Cwd: cipherSenderFolder, Title: cipherSenderTitle, Roles: roles}
}

func (r *cipherMailRig) sendMail(t *testing.T, token, path, body, what string) string {
	t.Helper()
	answer := r.call(t, http.MethodPost, token, path, body)
	requireStatus(t, answer, http.StatusOK, what)
	var sent struct {
		EventID string `json:"event_id"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &sent); err != nil || sent.EventID == "" {
		t.Fatalf("decode the event id of %s from %s: %v", what, answer.Body.String(), err)
	}
	return sent.EventID
}

func requireCipherSender(t *testing.T, where string, data []byte, eventID string, want *contracts.EnvelopeSender) {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(data, &item); err != nil {
		t.Fatalf("decode %s: %v", where, err)
	}
	if item.EventID != eventID || !reflect.DeepEqual(item.Sender, want) {
		t.Errorf("%s holds event %q from %+v, want %q from %+v", where, item.EventID, item.Sender, eventID, want)
	}
}

func (r *cipherMailRig) requireReceivedSender(t *testing.T, what, reader string, frame relayedFrame, eventID string, want *contracts.EnvelopeSender) {
	t.Helper()
	if frame.item.EventID != eventID {
		t.Fatalf("%s received event %q on %s, want %s as %q", reader, frame.item.EventID, frame.item.Topic, what, eventID)
	}
	requireCipherSender(t, what+" as "+reader+" received it", frame.msg.Data, eventID, want)
	stored, err := r.harness.client.JS().GetMsg(bus.Stream, frame.seq)
	if err != nil {
		t.Fatalf("read the stored copy of %s for %s: %v", what, reader, err)
	}
	requireCipherSender(t, what+" as stored for "+reader, stored.Data, eventID, want)
}

func (r *cipherMailRig) quote(t *testing.T) (contracts.Envelope, uint64) {
	t.Helper()
	item := listenerTestEnvelope(infraEvent, fmt.Sprintf("mail-quote-%d", r.clock.Now().UnixNano()))
	item.Source = "dispatch"
	item.Payload = `{"type":"comment.created","project":"INFRA","issue_key":"INFRA-1","actor":{"kind":"user","id":"author@example.com"},"payload":{"id":"1","body":"Public reply","reply_block_projects":["PRIV"],"reply_block":{"node":"comment/2#b2","text":"Private words","quote":"words","block_id":"b2"}}}`
	ack, err := r.harness.client.JS().Publish(infraEvent, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatal(err)
	}
	return item, ack.Sequence
}

func (r *cipherMailRig) writeLegacyEntry(t *testing.T, sessionID, token string) {
	t.Helper()
	r.register(t, sessionID, token)
	legacy := leaderEntry(t, r.privateRig, sessionID)
	legacy.ProjectsCheckedAt = 0
	if err := r.deps.sessions.Put(sessionID, legacy); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the registry's copy of the legacy entry", func() bool {
		entry, err := r.deps.sessions.Get(sessionID)
		return err == nil && entry.ProjectsCheckedAt == 0
	})
}

func refusedAlone(entry session.SessionEntry, project string) bool {
	return slices.Equal(entry.Projects, []string{project}) && slices.Equal(entry.RefusedProjects, []string{project})
}

func requireMarkerFirst(t *testing.T, who string, stand *sessionStandIn, marker contracts.Envelope) {
	t.Helper()
	frame := testwait.Receive(t, "the public marker for "+who, stand.frames)
	if frame.item.EventID != marker.EventID {
		t.Fatalf("%s received event %q on %s before public marker %q", who, frame.item.EventID, frame.item.Topic, marker.EventID)
	}
}

func TestFourWildcardFollowersThatRegisterAfterTheClickGetOnlyWhatTheyMaySee(t *testing.T) {
	t.Parallel()
	r := newCipherMailRigBeforeTheClick(t)
	const member, sender, subscribe = "ses_mail_member", "ses_mail_sender", "/v1/interests/subscribe"
	const mixed, twoPrivate = "ses_mail_mixed_sender", "ses_mail_two_private_sender"
	const publicRole, teamTopic = "mail-public-role", "notifications.team.mail-senders"
	const controllerRole, projectTopic = "legion-priv-controller", "notifications.legion.priv.controller"
	const infraSenderRole = "legion-infra-infra-8-architect"
	everything := []string{issueWild, "notifications.>", "notifications.team.>"}
	memberToken, senderToken := r.mint(t, member, true), r.mint(t, sender, true)
	nonmemberToken := r.mintOutsider(t, "ses_mail_nonmember", "INFRA")
	followers := []struct {
		id       string
		register func(id string) *httptest.ResponseRecorder
	}{
		{member, func(id string) *httptest.ResponseRecorder { return r.subscribe(t, memberToken, id, everything...) }},
		{"ses_mail_nonmember", func(id string) *httptest.ResponseRecorder { return r.subscribe(t, nonmemberToken, id, everything...) }},
		{"ses_mail_tokenless", func(id string) *httptest.ResponseRecorder {
			return r.services(t)["open loopback"](http.MethodPost, subscribe, consumerRegistration(id, "epoch-1", everything...))
		}},
		{"ses_mail_shared_key", func(id string) *httptest.ResponseRecorder {
			return r.callShared(t, http.MethodPost, subscribe, consumerRegistration(id, "epoch-1", everything...))
		}},
	}
	stands := make([]*sessionStandIn, len(followers))
	for i, follower := range followers {
		stands[i] = startSessionStandIn(t, r.url, follower.id, answerDone)
		requireStatus(t, follower.register(follower.id), http.StatusOK, follower.id+"'s wildcard registration before the click")
	}
	r.registerSender(t, sender, senderToken, cipherSenderRole)
	for _, role := range []string{privRole, publicRole} {
		requireStatus(t, r.claimAs(t, memberToken, member, role), http.StatusOK, "the member's claim of "+role)
	}

	r.makePrivate(t, "PRIV")
	r.at(t, r.clock.Now().Add(90*time.Second))
	for _, follower := range followers {
		requireStatus(t, follower.register(follower.id), http.StatusOK, follower.id+"'s wildcard registration after the click")
	}

	issue, _ := r.storeEvent(t, privEvent)
	role := r.sendMail(t, senderToken, publishRoute, fmt.Sprintf(`{"topic":%q,"message":"for PRIV's architect","source":"agent","source_session":%q}`,
		contracts.RoleSubject("PRIV", privRole), sender), "the message to PRIV's role")
	agent := r.sendMail(t, senderToken, sendRoute, fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for PRIV's agent"}`, member, sender), "the message to PRIV's agent")
	public, _ := r.storeEvent(t, infraEvent)

	idAlone, whole := &contracts.EnvelopeSender{SessionID: sender}, cipherSender(sender, cipherSenderRole)
	var got []string
	for _, frame := range stands[0].receive(t, 4) {
		got = append(got, frame.item.EventID)
		switch frame.item.EventID {
		case role:
			r.requireReceivedSender(t, "the message to PRIV's role", member, frame, role, whole)
		case agent:
			r.requireReceivedSender(t, "the direct message to PRIV's agent", member, frame, agent, whole)
		}
	}
	want := []string{issue.EventID, role, agent, public.EventID}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s received %v, want PRIV's issue, role and agent messages and the public one %v", member, got, want)
	}
	for i, follower := range followers[1:] {
		requireMarkerFirst(t, follower.id, stands[i+1], public)
	}
	r.awaitWithheld(t, withheldPrivateProject, 3, "PRIV's issue message once from each of the three that may not see it")

	r.dispatch.SetRow("OTHER", projectaccesstest.Row{Visibility: "private", Owner: mailPerson})
	r.makePrivate(t, "OTHER")
	mixedToken, twoPrivateToken := r.mintPerson(t, mailPerson, mixed, "INFRA", "PRIV"), r.mintPerson(t, mailPerson, twoPrivate, "OTHER", "PRIV")
	r.registerSender(t, mixed, mixedToken, "legion-priv-priv-9-architect", infraSenderRole)
	r.registerSender(t, twoPrivate, twoPrivateToken, "legion-other-other-8-architect")
	everyone := []int{0, 1, 2, 3}
	for _, row := range []struct {
		what, token, source, path string
		place                     map[string]any
		readers                   []int
		want                      *contracts.EnvelopeSender
	}{
		{"a private sender's message to a public topic", senderToken, sender, publishRoute, map[string]any{"topic": teamTopic}, everyone, idAlone},
		{"a private sender's message to a public role", senderToken, sender, publishRoute, map[string]any{"topic": contracts.RoleTopicPrefix + publicRole}, []int{0}, idAlone},
		{"a private sender's direct message to an outsider", senderToken, sender, sendRoute, map[string]any{"target_session": followers[1].id}, []int{1}, idAlone},
		{"a public and private sender's message to a public topic", mixedToken, mixed, publishRoute, map[string]any{"topic": teamTopic}, everyone, cipherSender(mixed, infraSenderRole)},
		{"a sender of another private project's message to PRIV's role", twoPrivateToken, twoPrivate, publishRoute, map[string]any{"topic": contracts.RoleSubject("PRIV", privRole)}, []int{0}, cipherSender(twoPrivate)},
	} {
		row.place["source_session"], row.place["message"] = row.source, row.what
		eventID := r.sendMail(t, row.token, row.path, marshalled(t, row.place), row.what)
		for _, reader := range row.readers {
			r.requireReceivedSender(t, row.what, followers[reader].id, stands[reader].receive(t, 1)[0], eventID, row.want)
		}
	}

	stopped := legionAgentEntry("ses_mail_stopped", "PRIV-31", "implementer")
	stopped.LegionProject, stopped.RoleToken = "priv", legionclaim.RoleToken("priv", "PRIV-31", "implementer")
	stateAnswering(t, withLegionAgent(t, r.deps, stopped), stopped.LegionProject, true)
	r.rebuildRoutes()
	stored := func(subject string) []byte {
		t.Helper()
		last, err := r.harness.client.JS().GetLastMsg(bus.Stream, subject)
		if err != nil {
			t.Fatalf("read the last message stored on %s: %v", subject, err)
		}
		return last.Data
	}
	requireStatus(t, r.claimAs(t, memberToken, member, controllerRole), http.StatusOK, "the member's claim of PRIV's controller role")
	requireStatus(t, r.subscribe(t, memberToken, member, append(slices.Clone(everything), projectTopic)...), http.StatusOK, "the member's registration on PRIV's own topic")
	noted := r.sendMail(t, senderToken, publishRoute, marshalled(t, map[string]any{
		"topic": projectTopic, "source_session": sender, "message": "for PRIV's controller",
	}), "the message to PRIV's topic")
	requireCipherSender(t, "the message stored on PRIV's topic", stored(projectTopic), noted, whole)
	r.requireReceivedSender(t, "the message to PRIV's topic", member, stands[0].receive(t, 1)[0], noted, whole)
	afterNote, _ := r.storeEvent(t, infraEvent)
	for i, follower := range followers[1:] {
		requireMarkerFirst(t, follower.id+" after the message to PRIV's topic", stands[i+1], afterNote)
	}
	handed := r.sendMail(t, senderToken, sendRoute, marshalled(t, map[string]any{
		"target_session": stopped.SessionID, "source_session": sender, "message": "for PRIV's stopped agent",
	}), "the message to PRIV's stopped agent")
	handoff := decodeHandoff(t, stored(listenerwire.LegionHandoffSubject(stopped.LegionProject, stopped.SessionID)))
	requireCipherSender(t, "the hand-off that PRIV's daemon gets", handoff.Envelope, handed, whole)
}

func TestCipherRemovalStopsRegisteredSilentAndRoleOnlyMail(t *testing.T) {
	t.Parallel()
	for _, outage := range []bool{false, true} {
		t.Run(fmt.Sprintf("Dispatch unavailable %t", outage), func(t *testing.T) {
			t.Parallel()
			r := newCipherMailRig(t)
			base := r.clock.Now()
			ids := []string{"ses_mail_registering", "ses_mail_silent", "ses_mail_claiming"}
			tokens := make([]string, len(ids))
			stands := make([]*sessionStandIn, len(ids))
			for i, id := range ids {
				tokens[i] = r.mint(t, id, true)
				stands[i] = startSessionStandIn(t, r.url, id, answerDone)
				r.register(t, id, tokens[i])
			}
			initial, _ := r.storeEvent(t, privEvent)
			marker, _ := r.storeEvent(t, infraEvent)
			for _, stand := range stands {
				requireFrames(t, stand.receive(t, 2), initial, marker)
			}
			const sender = "ses_mail_project_sender"
			senderToken := r.mint(t, sender, false)
			r.registerSender(t, sender, senderToken, cipherSenderRole)
			sendDirect := func(id string) string {
				t.Helper()
				return r.sendMail(t, senderToken, sendRoute, marshalled(t, map[string]any{
					"target_session": id, "source_session": sender, "message": "from PRIV's agent",
				}), "the direct message to "+id)
			}
			before := sendDirect(ids[1])
			r.requireReceivedSender(t, "the direct message before the removal", ids[1], stands[1].receive(t, 1)[0], before, cipherSender(sender, cipherSenderRole))
			r.removeMember()
			r.dispatch.SetProjectsDown(outage)
			for step := 1; step <= 20; step++ {
				r.at(t, base.Add(time.Duration(step)*30*time.Second))
				if step%3 == 0 {
					r.register(t, ids[0], tokens[0])
				}
				if step%2 == 0 {
					requireStatus(t, r.claimAs(t, tokens[2], ids[2], "mail-reviewer"), http.StatusOK, "role-only refresh through Cipher")
				}
			}
			for _, i := range []int{0, 2} {
				entry := leaderEntry(t, r.privateRig, ids[i])
				if entry.CredentialAt <= base.Add(8*time.Minute).UnixMilli() {
					t.Fatalf("the registration or role claim did not refresh %s's credential time: %d", ids[i], entry.CredentialAt)
				}
				if outage && entry.ProjectsCheckedAt != base.UnixMilli() {
					t.Errorf("outage role or registration moved %s's original time to %d", ids[i], entry.ProjectsCheckedAt)
				}
				if !outage && (!refusedAlone(entry, "PRIV") || entry.ProjectsCheckedAt <= base.UnixMilli()) {
					t.Errorf("explicit refusal left %s with %+v", ids[i], entry)
				}
			}
			_, privateSeq := r.storeEvent(t, privEvent)
			quote, _ := r.quote(t)
			public, publicSeq := r.storeEvent(t, infraEvent)
			directs := make([]string, len(ids))
			for i, id := range ids {
				directs[i] = sendDirect(id)
			}
			idAlone := &contracts.EnvelopeSender{SessionID: sender}
			for i, id := range ids {
				t.Run(id, func(t *testing.T) {
					if outage || i == 1 {
						requireMarkerFirst(t, id, stands[i], public)
						r.requireReceivedSender(t, "the direct message at minute ten", id, stands[i].receive(t, 1)[0], directs[i], idAlone)
						awaitConsumer(t, "expired mail and its quote to remain unacknowledged", r.privateRig, id, func(info *natsgo.ConsumerInfo) bool {
							return info.AckFloor.Stream < privateSeq && info.NumAckPending >= 2 && info.Delivered.Stream >= publicSeq
						})
						return
					}
					frames := stands[i].receive(t, 2)
					requireFrames(t, frames, quote, public)
					if strings.Contains(frames[0].item.Payload, "Private words") || strings.Contains(frames[0].item.Payload, `"quote"`) || !strings.Contains(frames[0].item.Payload, "Public reply") {
						t.Fatalf("fresh refusal delivered private reply text: %s", frames[0].item.Payload)
					}
					r.requireReceivedSender(t, "the direct message at minute ten", id, stands[i].receive(t, 1)[0], directs[i], idAlone)
				})
			}
		})
	}
}

func TestCipherRegistrationAfterARemovalDropsTheSilentAgentsQueuedPrivateMail(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	const id = "ses_mail_removed_queue"
	token := r.mint(t, id, true)
	stand := startSessionStandIn(t, r.url, id, answerDone)
	r.register(t, id, token)
	r.removeMember()
	r.at(t, r.clock.Now().Add(10*time.Minute))
	queued, marker, markerSeq := r.queuePrivateMail(t, id, stand)
	if got := r.withheld(t, withheldPrivateProject); got != -1 {
		t.Fatalf("private frames dropped before the registration = %d, want them to wait", got)
	}
	r.register(t, id, token)
	requireMarkerFirst(t, id+" after Dispatch's no", stand, marker)
	awaitConsumer(t, "the removed agent's private queue to leave its consumer", r.privateRig, id, func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Stream >= markerSeq && info.NumAckPending == 0
	})
	r.awaitWithheld(t, withheldPrivateProject, int64(len(queued)), "each of the queued frames, after the registration")
}

func TestCipherOutageKeepsTopicsRolesAndWaitingMailUntilRegistration(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	base := r.clock.Now()
	ids := []string{"ses_mail_outage_registering", "ses_mail_outage_late"}
	roles := []string{"PRIV.mail-outage-0", "PRIV.mail-outage-1"}
	topics := []string{issueWild, privTopic, privEvent}
	tokens := make([]string, len(ids))
	stands := make([]*sessionStandIn, len(ids))
	register := func(i int) {
		t.Helper()
		requireStatus(t, r.subscribe(t, tokens[i], ids[i], topics...), http.StatusOK, "registration through Cipher with explicit private interests")
	}
	requireRetained := func(i int) {
		t.Helper()
		claim, err := r.deps.registry.RoleClaimFromLeader(t.Context(), roles[i])
		if err != nil || claim.HolderSessionID != ids[i] {
			t.Fatalf("outage registration lost %s's private role %s at %s: %+v, %v", ids[i], roles[i], r.clock.Now().Sub(base), claim, err)
		}
		row, _, err := r.deps.registry.FromLeader(t.Context(), ids[i])
		if err != nil {
			t.Fatalf("read %s's stored outage interests: %v", ids[i], err)
		}
		for _, topic := range topics {
			if !slices.Contains(row.Topics, topic) {
				t.Fatalf("outage registration lost %s's interest %s at %s: %+v", ids[i], topic, r.clock.Now().Sub(base), row)
			}
		}
		entry := leaderEntry(t, r.privateRig, ids[i])
		if entry.ProjectsCheckedAt != base.UnixMilli() || !slices.Equal(entry.Projects, []string{"PRIV"}) || len(entry.RefusedProjects) != 0 {
			t.Fatalf("outage registration changed %s's original project check at %s: %+v, want PRIV checked at %d", ids[i], r.clock.Now().Sub(base), entry, base.UnixMilli())
		}
	}
	for i, id := range ids {
		tokens[i] = r.mint(t, id, true)
		stands[i] = startSessionStandIn(t, r.url, id, answerDone)
		register(i)
		requireStatus(t, r.claimAs(t, tokens[i], id, roles[i]), http.StatusOK, "initial private role claim")
		requireRetained(i)
	}
	r.dispatch.SetProjectsDown(true)
	for step := 1; step <= 10; step++ {
		r.at(t, base.Add(time.Duration(step)*90*time.Second))
		register(0)
		requireRetained(0)
		if step == 8 {
			register(1)
			requireRetained(1)
		}
	}
	for i := range ids {
		requireRetained(i)
	}
	acks := watchAcks(t, r.url)
	waiting, waitingSeq := r.storeEvent(t, privEvent)
	quote, _ := r.quote(t)
	public, publicSeq := r.storeEvent(t, infraEvent)
	for i, stand := range stands {
		consumer := consumerInfo(t, r.privateRig, ids[i]).Name
		if answer := acks.answer(t, consumer, waitingSeq, 1); !answer.waited(20 * time.Millisecond) {
			t.Fatalf("outage mail terminal answer for %s = %s; want a NAK asking the server to wait %s", ids[i], answer, 20*time.Millisecond)
		}
		stand.noneBefore(t, public)
		awaitConsumer(t, "outage mail to remain pending", r.privateRig, ids[i], func(info *natsgo.ConsumerInfo) bool {
			return info.AckFloor.Stream < waitingSeq && info.NumAckPending >= 2 && info.Delivered.Stream >= publicSeq
		})
	}
	r.dispatch.SetProjectsDown(false)
	r.at(t, base.Add(15*time.Minute+10*time.Second))
	for i, id := range ids {
		register(i)
		frames := stands[i].receive(t, 2)
		got := []string{frames[0].item.EventID, frames[1].item.EventID}
		slices.Sort(got)
		want := []string{waiting.EventID, quote.EventID}
		slices.Sort(want)
		if !slices.Equal(got, want) || !strings.Contains(frames[0].item.Payload+frames[1].item.Payload, "Private words") {
			t.Fatalf("recovered mail = %v, want both waiting frames with the member's quote", got)
		}
		claim, err := r.deps.registry.RoleClaim(t.Context(), roles[i])
		if err != nil || claim.HolderSessionID != id {
			t.Fatalf("outage lost %s's role: %+v, %v", id, claim, err)
		}
		row, err := r.deps.registry.Get(t.Context(), id)
		if err != nil || !slices.Contains(row.Topics, issueWild) {
			t.Fatalf("outage lost %s's wildcard: %+v, %v", id, row, err)
		}
		for _, topic := range []string{privTopic, privEvent} {
			if !slices.Contains(row.Topics, topic) {
				t.Fatalf("outage lost %s's explicit private interest %s: %+v", id, topic, row)
			}
		}
		awaitConsumer(t, "recovered mail to be acknowledged", r.privateRig, id, func(info *natsgo.ConsumerInfo) bool {
			return info.AckFloor.Stream >= publicSeq && info.NumAckPending == 0
		})
		marker, _ := r.storeEvent(t, contracts.LegacyAgentSubject(id))
		stands[i].noneBefore(t, marker)
	}
}

func TestMailOfferedOnceDispatchsNoIsNineMinutesOldWaitsForTheNextAnswer(t *testing.T) {
	t.Parallel()
	for _, restored := range []bool{true, false} {
		t.Run(fmt.Sprintf("the person has the project again %t", restored), func(t *testing.T) {
			t.Parallel()
			r := newCipherMailRig(t)
			ids := []string{"ses_mail_no_silent", "ses_mail_no_registering"}
			tokens := make([]string, len(ids))
			stands := make([]*sessionStandIn, len(ids))
			refused := r.clock.Now().Add(2 * time.Minute)
			r.removeMember()
			r.at(t, refused)
			for i, id := range ids {
				tokens[i] = r.mint(t, id, true)
				stands[i] = startSessionStandIn(t, r.url, id, answerDone)
				r.register(t, id, tokens[i])
				if entry := leaderEntry(t, r.privateRig, id); !refusedAlone(entry, "PRIV") || entry.ProjectsCheckedAt != refused.UnixMilli() {
					t.Fatalf("Dispatch's no left %s with %+v, want PRIV named and refused at the time of the no", id, entry)
				}
			}
			r.dispatch.SetProjectsDown(true)

			acks := watchAcks(t, r.url)
			offer := func(after time.Duration, waits bool) string {
				t.Helper()
				private, seq := r.storeEvent(t, privEvent)
				public, _ := r.storeEvent(t, infraEvent)
				for i, id := range ids {
					consumer := consumerInfo(t, r.privateRig, id).Name
					answer := acks.answer(t, consumer, seq, 1)
					for delivery := uint64(1); !waits && answer.waited(relayNakDelayFor(20*time.Millisecond, delivery)); delivery++ {
						answer = acks.answer(t, consumer, seq, delivery+1)
					}
					if waits && !answer.waited(20*time.Millisecond) {
						t.Fatalf("mail offered to %s %s after Dispatch's no was answered %s; want a NAK asking the server to wait", id, after, answer)
					}
					if !waits && !answer.acknowledged() {
						t.Fatalf("mail offered to %s %s after Dispatch's no was answered %s; want it dropped", id, after, answer)
					}
					requireMarkerFirst(t, fmt.Sprintf("%s %s after Dispatch's no", id, after), stands[i], public)
				}
				return private.EventID
			}
			for after := 90 * time.Second; after < 9*time.Minute; after += 90 * time.Second {
				r.at(t, refused.Add(after))
				r.register(t, ids[1], tokens[1])
			}
			r.at(t, refused.Add(9*time.Minute-time.Second))
			offer(9*time.Minute-time.Second, false)
			var waiting []string
			for _, after := range []time.Duration{9 * time.Minute, 10*time.Minute + 30*time.Second} {
				r.at(t, refused.Add(after))
				r.register(t, ids[1], tokens[1])
				waiting = append(waiting, offer(after, true))
			}
			slices.Sort(waiting)

			dropped := int64(2)
			if restored {
				r.dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: mailPerson})
			} else {
				waiting, dropped = nil, 6
			}
			r.dispatch.SetProjectsDown(false)
			r.at(t, refused.Add(12*time.Minute))
			for i, id := range ids {
				r.register(t, id, tokens[i])
				var got []string
				for _, frame := range stands[i].receive(t, len(waiting)) {
					got = append(got, frame.item.EventID)
				}
				slices.Sort(got)
				if !slices.Equal(got, waiting) {
					t.Fatalf("%s received %v after Dispatch's next answer, want the mail that waited %v", id, got, waiting)
				}
			}
			last, lastSeq := r.storeEvent(t, infraEvent)
			for i, id := range ids {
				requireMarkerFirst(t, id+" after Dispatch's next answer", stands[i], last)
				awaitConsumer(t, "the mail that waited to leave "+id+"'s consumer", r.privateRig, id, func(info *natsgo.ConsumerInfo) bool {
					return info.AckFloor.Stream >= lastSeq && info.NumAckPending == 0
				})
			}
			r.awaitWithheld(t, withheldPrivateProject, dropped, "the mail that Dispatch's no drops")
		})
	}
}

func TestCipherPersonlessRegistrationKeepsItsProjectAfterElevenMinutes(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	const id = "ses_mail_job_eleven_minutes"
	token := r.mint(t, id, false)
	stand := startSessionStandIn(t, r.url, id, answerDone)
	r.register(t, id, token)
	first := leaderEntry(t, r.privateRig, id).ProjectsCheckedAt
	r.dispatch.SetDown(true)
	r.at(t, r.clock.Now().Add(11*time.Minute))
	r.register(t, id, token)
	entry := leaderEntry(t, r.privateRig, id)
	if entry.ProjectsCheckedAt <= first || !slices.Equal(entry.Projects, []string{"PRIV"}) {
		t.Fatalf("personless registration after eleven minutes = %+v", entry)
	}
	item, _ := r.storeEvent(t, privEvent)
	requireFrames(t, stand.receive(t, 1), item)
}

func TestTheListenersOwnVerifierBringsAMembersProjectsWithTheirCheck(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	tokens := newBrokerTokens(listenerBrokerConfig{
		BrokerURL: r.cipherURL, AccountTokenFile: accountTokenFile(t, "listener-account-token"), Origin: listenerBrokerOrigin,
	})
	if err := tokens.open(t.Context(), r.harness.client.Conn, 1); err != nil {
		t.Fatalf("open the listener's own verifier: %v", err)
	}
	r.brokers = tokens
	r.rebuildRoutes()

	const member, removed = "ses_mail_wired_member", "ses_mail_wired_removed"
	stand := startSessionStandIn(t, r.url, member, answerDone)
	r.register(t, member, r.mint(t, member, true))
	private, _ := r.storeEvent(t, privEvent)
	public, _ := r.storeEvent(t, infraEvent)
	if first := testwait.Receive(t, "the member's first message", stand.frames); first.item.EventID != private.EventID {
		t.Fatalf("%s received event %q on %s first, want PRIV's event %q before the public one %q", member, first.item.EventID, first.item.Topic, private.EventID, public.EventID)
	}

	r.removeMember()
	r.at(t, r.clock.Now().Add(projectaccess.CacheTTL))
	r.register(t, removed, r.mint(t, removed, true))
	if entry := leaderEntry(t, r.privateRig, removed); !refusedAlone(entry, "PRIV") || entry.ProjectsCheckedAt != r.clock.Now().UnixMilli() {
		t.Fatalf("the removed person's registration left %+v, want PRIV named and refused at the time of Dispatch's no", entry)
	}
}

func TestLegacyMailWaitsUntilARoleClaimSuppliesACheck(t *testing.T) {
	t.Parallel()
	for _, ownToken := range []bool{false, true} {
		t.Run(fmt.Sprintf("claims with its own token %t", ownToken), func(t *testing.T) {
			t.Parallel()
			r := newCipherMailRig(t)
			const id, publicID, role = "ses_mail_legacy_claiming", "ses_mail_legacy_public", "legacy-reviewer"
			token := r.mint(t, id, true)
			stand := startSessionStandIn(t, r.url, id, answerDone)
			r.writeLegacyEntry(t, id, token)
			sharedClaim := func(sessionID string) *httptest.ResponseRecorder {
				return r.callShared(t, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role))
			}
			if !ownToken {
				requireStatus(t, r.subscribe(t, r.mintOutsider(t, publicID, "INFRA"), publicID), http.StatusOK, "the public session's registration")
				requireStatus(t, sharedClaim(publicID), http.StatusOK, "the shared key's claim for a public session")
			}
			r.removeMember()
			r.dispatch.SetProjectsDown(!ownToken)
			for minute := 0; minute <= 10; minute++ {
				if minute > 0 {
					r.at(t, r.clock.Now().Add(time.Minute))
					before := leaderEntry(t, r.privateRig, id)
					if ownToken {
						requireStatus(t, r.claimAs(t, token, id, role), http.StatusOK, "the legacy entry's role claim")
					} else {
						hidden, unknown := sharedClaim(id), sharedClaim("ses_mail_legacy_unknown")
						requireStatus(t, hidden, http.StatusNotFound, "the shared key's claim for the hidden legacy entry")
						if hidden.Code != unknown.Code || hidden.Body.String() != unknown.Body.String() {
							t.Fatalf("the shared key's claim answers %d %s for the hidden entry and %d %s for an unknown session", hidden.Code, hidden.Body, unknown.Code, unknown.Body)
						}
					}
					entry := leaderEntry(t, r.privateRig, id)
					if ownToken && (!refusedAlone(entry, "PRIV") || entry.ProjectsCheckedAt == 0) {
						t.Fatalf("the token's claim after Dispatch's refusal left %+v, want PRIV named and refused with a check time", entry)
					}
					if !ownToken && entry.ProjectsCheckedAt != 0 {
						t.Fatalf("a role claim created legacy mail time %d", entry.ProjectsCheckedAt)
					}
					if !ownToken && !reflect.DeepEqual(entry, before) {
						t.Fatalf("the shared key's claim changed the hidden legacy entry from %+v to %+v", before, entry)
					}
				}
				_, privateSeq := r.storeEvent(t, privEvent)
				marker, markerSeq := r.storeEvent(t, infraEvent)
				stand.noneBefore(t, marker)
				if ownToken {
					continue
				}
				awaitConsumer(t, "the legacy entry's private mail to stay unacknowledged", r.privateRig, id, func(info *natsgo.ConsumerInfo) bool {
					return info.AckFloor.Stream < privateSeq && info.NumAckPending >= 1 && info.Delivered.Stream >= markerSeq
				})
			}
			if ownToken {
				return
			}
			if holder := r.holder(t, role); holder != publicID {
				t.Errorf("%s is held by %q after the claims for the hidden entry, want the public session %s", role, holder, publicID)
			}
		})
	}
}

func TestALegacyAgentsOwnClaimsDuringAnOutageGiveNoPrivateMailFromMinuteTen(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	const id = "ses_mail_legacy_outage"
	token := r.mint(t, id, true)
	stand := startSessionStandIn(t, r.url, id, answerDone)
	removed := r.clock.Now()
	r.writeLegacyEntry(t, id, token)
	r.removeMember()
	r.dispatch.SetProjectsDown(true)
	claimAt := func(after time.Duration) {
		t.Helper()
		r.at(t, removed.Add(after))
		requireStatus(t, r.claimAs(t, token, id, "legacy-reviewer"), http.StatusOK, "the legacy agent's own role claim")
	}
	unclaimed, _ := r.storeEvent(t, privEvent)
	marker, _ := r.storeEvent(t, infraEvent)
	requireMarkerFirst(t, id+" before its first claim", stand, marker)

	claimAt(time.Minute)
	requireFrames(t, stand.receive(t, 1), unclaimed)
	for minute := 2; minute < 10; minute++ {
		claimAt(time.Duration(minute) * time.Minute)
	}
	claimAt(10 * time.Minute)
	_, privateSeq := r.storeEvent(t, privEvent)
	for _, after := range []time.Duration{10*time.Minute + 15*time.Second, 10*time.Minute + 30*time.Second, 11 * time.Minute} {
		claimAt(after)
		public, publicSeq := r.storeEvent(t, infraEvent)
		requireMarkerFirst(t, fmt.Sprintf("%s after its claim %s after the removal", id, after), stand, public)
		awaitConsumer(t, "the legacy agent's private mail to stay unacknowledged", r.privateRig, id, func(info *natsgo.ConsumerInfo) bool {
			return info.AckFloor.Stream < privateSeq && info.NumAckPending >= 1 && info.Delivered.Stream >= publicSeq
		})
	}
}

func (r *cipherMailRig) startWithoutToken(t *testing.T, sessionID string, topics ...string) *httptest.ResponseRecorder {
	t.Helper()
	return r.services(t)["open loopback"](http.MethodPost, subscribeRoute, consumerRegistration(sessionID, "epoch-1", topics...))
}

func (r *cipherMailRig) requirePublicClaimWithoutToken(t *testing.T, sessionID string, want int, when string) {
	t.Helper()
	claim := fmt.Sprintf(`{"session_id":%q,"role":"legion-infra-infra-3-tester"}`, sessionID)
	if answer := r.services(t)["open loopback"](http.MethodPost, "/v1/roles/set", claim); answer.Code != want {
		t.Errorf("%s's claim of a public role without a token %s is answered %d %s, want %d", sessionID, when, answer.Code, answer.Body, want)
	}
}

func (r *cipherMailRig) stopWithToken(t *testing.T, sessionID, token string) {
	t.Helper()
	r.stopAgents(t, func(_, path string) *httptest.ResponseRecorder {
		return r.call(t, http.MethodDelete, token, path, "")
	}, sessionID)
	if entry, found, err := r.deps.sessions.StoredByWriter(testwait.Context(t), sessionID); err != nil || found {
		t.Fatalf("%s has the entry %+v after its clean stop (found %t, %v), want none", sessionID, entry, found, err)
	}
}

func (r *cipherMailRig) dropRecordedKey(t *testing.T, sessionID string) {
	t.Helper()
	rewriteWithout(t, r.harness.client.JS(), bus.KnownSessionBucket, sessionID, "key_thumbprint", "key_principal", "key_principal_thumbprint", "proof_hash")
}

func (r *cipherMailRig) requireRecord(t *testing.T, sessionID, project string, keyed bool) {
	t.Helper()
	record, found, err := r.deps.known.Read(testwait.Context(t), sessionID)
	if err != nil || !found || (record.KeyThumbprint != "") != keyed || !slices.Equal(record.ScopeProjects(), []string{project}) {
		t.Fatalf("%s's record is %+v naming %v (found %t, %v), want one naming %s, with a key %t", sessionID, record, record.ScopeProjects(), found, err, project, keyed)
	}
}

func (r *cipherMailRig) wakeByPrivateMail(t *testing.T, sessionID string) (contracts.Envelope, uint64) {
	t.Helper()
	item := listenerTestEnvelope(privEvent, "mail-that-woke-"+sessionID)
	startFollowedWakeRig(t, r.harness, r.deps.known, r.private).hand(t, privEvent, marshalListenerEnvelope(t, item), sessionID)
	stored, err := r.harness.client.JS().GetLastMsg(bus.Stream, privEvent)
	if err != nil {
		t.Fatalf("read the message that woke %s: %v", sessionID, err)
	}
	return item, stored.Sequence
}

func (r *cipherMailRig) closeKnownRecords() (open func()) {
	known := r.deps.known
	r.deps.known = &session.KnownSessions{}
	r.rebuildRoutes()
	return func() {
		r.deps.known = known
		r.rebuildRoutes()
	}
}

func (r *cipherMailRig) requirePrivateTopicAndRole(t *testing.T, sessionID, after string) {
	t.Helper()
	claim, err := r.deps.registry.RoleClaimFromLeader(testwait.Context(t), privRole)
	if err != nil || claim.HolderSessionID != sessionID {
		t.Errorf("%s lost its private role %s after %s: holder %q, %v", sessionID, privRole, after, claim.HolderSessionID, err)
	}
	row, _, err := r.deps.registry.FromLeader(testwait.Context(t), sessionID)
	if err != nil || !slices.Contains(row.Topics, privEvent) {
		t.Errorf("%s lost its private topic %s after %s: %v, %v", sessionID, privEvent, after, row.Topics, err)
	}
}

func (r *cipherMailRig) requirePrivateMail(t *testing.T, sessionID string, stand *sessionStandIn, want ...string) {
	t.Helper()
	_, settled := r.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	awaitConsumer(t, sessionID+"'s mail to be settled", r.privateRig, sessionID, func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Stream >= settled && info.NumAckPending == 0
	})
	marker, _ := r.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	var got []string
	for frame := stand.receive(t, 1)[0]; frame.item.EventID != marker.EventID; frame = stand.receive(t, 1)[0] {
		if frame.item.Topic == privEvent {
			got = append(got, frame.item.EventID)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s received the private mail %v after its registration with a token, want %v, once each", sessionID, got, want)
	}
}

func requireMailWaits(t *testing.T, acks *ackWatch, sessionID string, seq uint64, when string) {
	t.Helper()
	consumer, offered := fixedConsumerName(t, sessionID), uint64(0)
	if answers := acks.of(consumer, seq); len(answers) > 0 {
		offered = answers[len(answers)-1].delivered
	}
	for delivery := offered + 1; delivery <= offered+2; delivery++ {
		if answer := acks.answer(t, consumer, seq, delivery); answer.acknowledged() {
			t.Fatalf("private mail offered to %s %s was answered %s, want a NAK asking the server to wait", sessionID, when, answer)
		}
	}
}

func TestAStartWithoutATokenLosesNothingWhereTheRecordHoldsNoKey(t *testing.T) {
	t.Parallel()
	for _, record := range []struct {
		name      string
		tokenless bool
	}{
		{"the record names a person", false},
		{"the agent first registered without a token", true},
	} {
		for _, topics := range [][]string{nil, {privEvent}} {
			t.Run(fmt.Sprintf("%s/the start names %d topics", record.name, len(topics)), func(t *testing.T) {
				t.Parallel()
				r := newCipherMailRigBeforeTheClick(t)
				const id = "ses_mail_unkeyed"
				token := r.mint(t, id, true)
				stand := startSessionStandIn(t, r.url, id, answerDone)
				if record.tokenless {
					requireStatus(t, r.startWithoutToken(t, id, privEvent), http.StatusOK, id+"'s first registration, without a token")
				} else {
					requireStatus(t, r.subscribe(t, token, id, privEvent), http.StatusOK, id+"'s first registration")
				}
				requireStatus(t, r.claimAs(t, token, id, privRole), http.StatusOK, id+"'s claim of "+privRole)
				r.makePrivate(t, "PRIV")
				r.stopWithToken(t, id, token)
				if !record.tokenless {
					r.dropRecordedKey(t, id)
				}
				r.requireRecord(t, id, "PRIV", false)
				waiting, _ := r.wakeByPrivateMail(t, id)

				answer := r.startWithoutToken(t, id, topics...)
				r.requirePrivateTopicAndRole(t, id, "a start without a token")
				if answer.Code != http.StatusForbidden || strings.Contains(answer.Body.String(), privEvent) {
					t.Errorf("a start without a token is answered %d %s, want 403 that lists no topic", answer.Code, answer.Body)
				}
				if len(stand.frames) != 0 {
					t.Errorf("%s received %d frames before its registration with a token, want none", id, len(stand.frames))
				}

				requireStatus(t, r.subscribe(t, token, id), http.StatusOK, id+"'s registration with its token")
				r.requirePrivateMail(t, id, stand, waiting.EventID)
				r.requirePrivateTopicAndRole(t, id, "its registration with a token")
			})
		}
	}
}

func (r *cipherMailRig) breakRecord(t *testing.T, sessionID string) (requireBroken func(after string)) {
	t.Helper()
	records, err := r.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	broken, err := records.Put(sessionID, []byte(`{"session_id":`))
	if err != nil {
		t.Fatal(err)
	}
	return func(after string) {
		t.Helper()
		if entry, err := records.Get(sessionID); err != nil || entry.Revision() != broken {
			t.Errorf("%s's record does not stand as it was after %s: %+v, %v", sessionID, after, entry, err)
		}
	}
}

func (r *cipherMailRig) deleteRecord(t *testing.T, sessionID string) {
	t.Helper()
	records, err := r.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := records.Delete(sessionID); err != nil {
		t.Fatal(err)
	}
}

func (r *cipherMailRig) startWithoutTokenIn(t *testing.T, sessionID, dir string, topics ...string) *httptest.ResponseRecorder {
	t.Helper()
	return r.services(t)["open loopback"](http.MethodPost, subscribeRoute, consumerRegistrationIn(t, sessionID, "epoch-1", dir, topics...))
}

func requireNothingPrivate(t *testing.T, answer *httptest.ResponseRecorder, what string) {
	t.Helper()
	for _, private := range []string{"PRIV", "-priv-"} {
		if strings.Contains(answer.Body.String(), private) {
			t.Errorf("%s is answered %s, want nothing with %q", what, answer.Body, private)
		}
	}
}

func TestAStartWithoutATokenLosesNothingWhileTheRecordCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, record := range []struct {
		name         string
		broken       bool
		refusedClaim int
		warning      string
	}{
		{"the store is not open", false, http.StatusServiceUnavailable, knownBucketNotOpenWarning},
		{"the record does not decode", true, http.StatusNotFound, knownRecordUnreadWarning},
	} {
		for _, again := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/registers again without a token %t", record.name, again), func(t *testing.T) {
				t.Parallel()
				r := newCipherMailRig(t)
				const id, folder = "ses_mail_unread_record", "/folder/of/the/first/registration"
				inbox := contracts.AgentSubject("PRIV", id)
				token := r.mint(t, id, true)
				stand := startSessionStandIn(t, r.url, id, answerDone)
				first := r.call(t, http.MethodPost, token, subscribeRoute, consumerRegistrationIn(t, id, "epoch-1", folder, privEvent, infraEvent, inbox))
				requireStatus(t, first, http.StatusOK, id+"'s first registration")
				requireStatus(t, r.claimAs(t, token, id, privRole), http.StatusOK, id+"'s claim of "+privRole)
				r.stopWithToken(t, id, token)
				r.requireRecord(t, id, "PRIV", true)
				waiting, seq := r.wakeByPrivateMail(t, id)
				open, requireUnchanged := func() {}, func(string) {}
				if record.broken {
					requireUnchanged = r.breakRecord(t, id)
				} else {
					open = r.closeKnownRecords()
				}
				acks := watchAcks(t, r.url)
				waits := func(when string) {
					t.Helper()
					if !t.Failed() {
						requireMailWaits(t, acks, id, seq, when)
					}
				}
				keepsAll := func(after string) {
					t.Helper()
					r.requirePrivateTopicAndRole(t, id, after)
					requireUnchanged(after)
				}

				named := r.startWithoutToken(t, id, privEvent)
				if named.Code != http.StatusServiceUnavailable || !strings.Contains(named.Body.String(), listenerwire.CodeKnownRecordUnreadable) || named.Header().Get("Retry-After") != "1" {
					t.Errorf("a start without a token that names %s is answered %d %s (Retry-After %q), want 503 %s with Retry-After 1",
						privEvent, named.Code, named.Body, named.Header().Get("Retry-After"), listenerwire.CodeKnownRecordUnreadable)
				}
				keepsAll("a start without a token that names its private topic")

				answer := r.startWithoutToken(t, id)
				requireWarned(t, answer, record.warning, "a start without a token while no record can be read")
				keepsAll("a start without a token")
				requireNothingPrivate(t, answer, "a start without a token while no record can be read")
				if strings.Contains(answer.Body.String(), folder) {
					t.Errorf("the start without a token is told of the session's folder: %s", answer.Body)
				}
				row, _, err := r.deps.registry.FromLeader(testwait.Context(t), id)
				if err != nil || row.Dir != "" || !slices.Contains(row.Topics, inbox) {
					t.Errorf("%s's row after a start without a token is %+v, %v, want no folder and the topic %s in it", id, row, err, inbox)
				}
				r.requirePublicClaimWithoutToken(t, id, record.refusedClaim, "while no record can be read")
				waits("after its start without a token")
				if again {
					const ownFolder = "/folder/the/caller/names"
					next := r.startWithoutTokenIn(t, id, ownFolder)
					requireStatus(t, next, http.StatusOK, "the next registration without a token while no record can be read")
					keepsAll("the next registration without a token")
					requireNothingPrivate(t, next, "the next registration without a token")
					if !strings.Contains(next.Body.String(), ownFolder) {
						t.Errorf("the next registration without a token is answered %s, want the folder %s that it names", next.Body, ownFolder)
					}
					waits("after the next registration without a token")
				}
				public, _ := r.storeEvent(t, infraEvent)
				requireMarkerFirst(t, id+" after its start without a token", stand, public)

				open()
				if !record.broken {
					r.requirePublicClaimWithoutToken(t, id, http.StatusNotFound, "once its record can be read")
					waits("once its record can be read")
					if again {
						requireStatus(t, r.startWithoutToken(t, id), http.StatusForbidden, "a registration without a token once the record can be read")
						r.requirePrivateTopicAndRole(t, id, "a registration without a token once the record can be read")
						waits("after a registration without a token once the record can be read")
					}
				}

				requireStatus(t, r.subscribe(t, token, id), http.StatusOK, id+"'s registration with its token")
				r.requirePrivateMail(t, id, stand, waiting.EventID)
				r.requirePrivateTopicAndRole(t, id, "its registration with a token")
				r.requireRecord(t, id, "PRIV", true)
			})
		}
	}
}

func TestAStartWithoutATokenWritesARecordThatDoesNotDecodeAgainWhereNothingIsPrivate(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		tokenless bool
	}{
		{"no project is private", false},
		{"the session last registered without a token", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCipherMailRigBeforeTheClick(t)
			const id = "ses_mail_unread_public"
			if row.tokenless {
				r.makePrivate(t, "PRIV")
				requireStatus(t, r.startWithoutToken(t, id, infraEvent), http.StatusOK, id+"'s first registration, without a token")
			} else {
				token := r.mint(t, id, true)
				requireStatus(t, r.subscribe(t, token, id, infraEvent), http.StatusOK, id+"'s first registration")
				r.stopWithToken(t, id, token)
			}
			r.breakRecord(t, id)
			if row.tokenless {
				requireStatus(t, r.startWithoutToken(t, id, privEvent), http.StatusForbidden, "a start without a token that names "+privEvent)
			}

			requireStatus(t, r.startWithoutToken(t, id), http.StatusOK, "a start without a token over a record that does not decode")
			record, found, err := r.deps.known.Read(testwait.Context(t), id)
			if err != nil || !found || len(record.ScopeProjects()) != 0 || !slices.Contains(record.Topics, infraEvent) {
				t.Errorf("%s's record after that start is %+v (found %t, %v), want one that names no project and holds %s", id, record, found, err, infraEvent)
			}
			r.requirePublicClaimWithoutToken(t, id, http.StatusOK, "after that start")
		})
	}
}

func TestAStartWithoutATokenOverARecordThatDoesNotDecodeIsJudgedByTheEntryTheLeaderHolds(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	const id = "ses_mail_unread_leader"
	requireStatus(t, r.startWithoutToken(t, id, infraEvent), http.StatusOK, id+"'s first registration, without a token")
	r.deps.sessions.StopWatch()
	rewriteWithout(t, r.harness.client.JS(), bus.SessionBucket, id, "credential_at")
	requireUnchanged := r.breakRecord(t, id)

	requireStatus(t, r.startWithoutToken(t, id), http.StatusOK, "a start without a token over a record that does not decode")
	requireUnchanged("a start without a token where the leader's entry records no credential")
}

func TestAStartWithoutATokenKeepsAStoredPrivateTopicAndLeavesItsOwnWildcardOut(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	const (
		id     = "ses_mail_overlap"
		stored = "notifications.envoy.exceptions.notifications.dispatch.issue.PRIV.>"
		own    = "notifications.envoy.exceptions.*.dispatch.issue.*.opened"
	)
	token := r.mint(t, id, true)
	requireStatus(t, r.subscribe(t, token, id, stored), http.StatusOK, id+"'s first registration")
	r.stopWithToken(t, id, token)
	r.closeKnownRecords()

	answer := r.startWithoutToken(t, id, own)
	requireStatus(t, answer, http.StatusOK, "a start without a token that follows "+own)
	row, _, err := r.deps.registry.FromLeader(testwait.Context(t), id)
	if err != nil || !slices.Contains(row.Topics, stored) || slices.Contains(row.Topics, own) {
		t.Errorf("%s follows %v after that start (%v), want %s in it and not %s", id, row.Topics, err, stored, own)
	}
	requireNothingPrivate(t, answer, "a start without a token that follows "+own)
	if !slices.ContainsFunc(registrationWarnings(t, answer), func(warning string) bool { return strings.HasPrefix(warning, own+" was not registered") }) {
		t.Errorf("that start is answered %s, want a warning that %s was not registered", answer.Body, own)
	}
}

func TestACallerWithoutATokenIsToldOfRemovedPrivateTopicsAndRolesWithoutTheirNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		refused bool
		claim   string
	}{
		{"the session has no record", false, ""},
		{"Dispatch refused the project at the last check", true, ""},
		{"the release of the role fails", false, `{"holder_session_id":7}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCipherMailRig(t)
			const id = "ses_mail_removed_names"
			inbox := contracts.AgentSubject("PRIV", id)
			token := r.mint(t, id, true)
			requireStatus(t, r.subscribe(t, token, id, privEvent, inbox), http.StatusOK, id+"'s first registration")
			requireStatus(t, r.claimAs(t, token, id, privRole), http.StatusOK, id+"'s claim of "+privRole)
			if row.refused {
				r.removeMember()
				r.at(t, r.clock.Now().Add(10*time.Minute))
				requireStatus(t, r.claimAs(t, token, id, "legion-infra-infra-3-tester"), http.StatusOK, id+"'s claim of a public role after Dispatch's no")
			}
			r.stopWithToken(t, id, token)
			r.requirePrivateTopicAndRole(t, id, "its stop")
			if row.refused {
				r.dropRecordedKey(t, id)
			} else {
				r.deleteRecord(t, id)
			}
			if row.claim != "" {
				if _, err := registryRoleKV(t, r.deps.registry).Put(privRole, []byte(row.claim)); err != nil {
					t.Fatal(err)
				}
			}
			logs := &logtest.Buffer{}
			r.harness.config.logger = logging.NewWithWriter("test", logs)
			r.rebuildRoutes()

			answer := r.startWithoutToken(t, id)
			requireNothingPrivate(t, answer, "a start without a token")
			if row.claim != "" {
				if answer.Code != http.StatusServiceUnavailable || !strings.Contains(answer.Body.String(), listenerwire.CodeEdgeReleaseFailed) {
					t.Errorf("a start without a token whose release of a role fails is answered %d %s, want 503 %s", answer.Code, answer.Body, listenerwire.CodeEdgeReleaseFailed)
				}
				return
			}
			requireStatus(t, answer, http.StatusOK, "a start without a token")
			if holder := r.holder(t, privRole); holder == id {
				t.Errorf("%s holds %s after that start", id, privRole)
			}
			if stored, _, err := r.deps.registry.FromLeader(testwait.Context(t), id); err != nil || slices.Contains(stored.Topics, privEvent) {
				t.Errorf("%s follows %v after that start (%v), want no %s", id, stored.Topics, err, privEvent)
			}
			for line, name := range map[string]string{"listener subscribe warned about": privEvent, "listener released a role claim": privRole} {
				if logged := logs.Lines(line); !strings.Contains(logged, name) {
					t.Errorf("the listener's log says %q of that start, want a line with %s", logged, name)
				}
			}
			for _, told := range []string{"topics of private projects were removed", "roles of private projects were released"} {
				if !slices.ContainsFunc(registrationWarnings(t, answer), func(warning string) bool { return strings.HasPrefix(warning, told) }) {
					t.Errorf("a start without a token is answered %s, want a warning that begins %q", answer.Body, told)
				}
			}
		})
	}
}

func TestACallerThatMayNotReadAPrivateProjectIsAnsweredNoTopicThatNamesIt(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	const (
		id     = "ses_mail_answered_topics"
		other  = "ses_mail_answered_other_token"
		member = "ses_mail_answered_member"
	)
	inbox := func(id string) string { return contracts.AgentSubject("PRIV", id) }
	requireTopics := func(answer *httptest.ResponseRecorder, what string) {
		t.Helper()
		requireStatus(t, answer, http.StatusOK, what)
		requireNothingPrivate(t, answer, what)
		if !strings.Contains(answer.Body.String(), infraEvent) {
			t.Errorf("%s is answered %s, want %s in it", what, answer.Body, infraEvent)
		}
	}
	claim := fmt.Sprintf(`{"session_id":%q,"role":"legion-infra-infra-3-tester"}`, id)
	requireTopics(r.startWithoutToken(t, id, infraEvent, inbox(id)), "a registration without a token")
	requireTopics(r.services(t)["open loopback"](http.MethodPost, "/v1/roles/set", claim), "a claim of a public role without a token")
	otherToken, memberToken := r.mintPerson(t, mailPerson, other, "INFRA"), r.mint(t, member, true)
	requireTopics(r.subscribe(t, otherToken, other, infraEvent, inbox(other)), "a registration whose token names INFRA alone")
	requireTopics(r.claimAs(t, otherToken, other, "legion-infra-infra-4-tester"), "a claim of a public role whose token names INFRA alone")

	callers := r.services(t)
	callers["a token that names INFRA alone"] = func(method, path, body string) *httptest.ResponseRecorder {
		return r.call(t, method, otherToken, path, body)
	}
	for caller, call := range callers {
		for _, path := range []string{"/v1/sessions", "/v1/registry/" + id, "/v1/interests/", "/v1/interests/" + id} {
			requireTopics(call(http.MethodGet, path, ""), caller+"'s GET "+path)
		}
		bySubject := call(http.MethodGet, "/v1/interests/?subject="+inbox(id), "")
		requireStatus(t, bySubject, http.StatusOK, caller+"'s read of the sessions that follow one topic")
		requireNothingPrivate(t, bySubject, caller+"'s read of the sessions that follow one topic")
	}
	for _, row := range []struct {
		what, topic string
		answer      *httptest.ResponseRecorder
	}{
		{"registration", inbox(member), r.subscribe(t, memberToken, member, infraEvent, inbox(member))},
		{"role claim", inbox(member), r.claimAs(t, memberToken, member, "legion-infra-infra-5-tester")},
		{"read of another session's topics", inbox(id), r.call(t, http.MethodGet, memberToken, "/v1/interests/"+id, "")},
	} {
		if row.answer.Code != http.StatusOK || !strings.Contains(row.answer.Body.String(), row.topic) {
			t.Errorf("a %s whose token names PRIV is answered %d %s, want %s in it", row.what, row.answer.Code, row.answer.Body, row.topic)
		}
	}

	r.stopAgents(t, func(_, path string) *httptest.ResponseRecorder {
		return r.services(t)["open loopback"](http.MethodDelete, path, "")
	}, id)
	for caller, call := range callers {
		requireTopics(call(http.MethodGet, "/v1/registry/"+id+"?include=stopped", ""), caller+"'s read of the stopped session")
	}
}

func TestAStartWithoutATokenKeepsTheStoredFolderOnlyWhereTheLastOneCameWithoutAToken(t *testing.T) {
	t.Parallel()
	stop := func(t *testing.T, r *cipherMailRig, id, token string) {
		r.stopAgents(t, func(_, path string) *httptest.ResponseRecorder {
			if token != "" {
				return r.call(t, http.MethodDelete, token, path, "")
			}
			return r.services(t)["open loopback"](http.MethodDelete, path, "")
		}, id)
	}
	for _, row := range []struct {
		name     string
		public   bool
		projects []string
		before   func(t *testing.T, r *cipherMailRig, id, token string)
		kept     bool
	}{
		{"the session has no record", false, []string{"PRIV"}, func(t *testing.T, r *cipherMailRig, id, token string) {
			stop(t, r, id, token)
			r.deleteRecord(t, id)
		}, false},
		{"the record names a token's public project", false, []string{"INFRA"}, func(t *testing.T, r *cipherMailRig, id, token string) {
			stop(t, r, id, token)
			r.dropRecordedKey(t, id)
		}, false},
		{"the entry names a token's public project and no record can be read", false, []string{"INFRA"}, func(t *testing.T, r *cipherMailRig, id, _ string) {
			rewriteWithout(t, r.harness.client.JS(), bus.SessionBucket, id, "admission_token")
			r.closeKnownRecords()
		}, false},
		{"no project is private", true, []string{"PRIV"}, func(t *testing.T, r *cipherMailRig, id, token string) {
			stop(t, r, id, token)
			r.deleteRecord(t, id)
		}, true},
		{"the record says that the last one came without a token", false, nil, stop, true},
		{"the entry says that the last one came without a token and no record can be read", false, nil, func(_ *testing.T, r *cipherMailRig, _, _ string) {
			r.closeKnownRecords()
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCipherMailRigBeforeTheClick(t)
			if !row.public {
				r.makePrivate(t, "PRIV")
			}
			const id, folder = "ses_mail_stored_folder", "/folder/of/the/first/registration"
			token := ""
			if row.projects == nil {
				requireStatus(t, r.startWithoutTokenIn(t, id, folder, infraEvent), http.StatusOK, id+"'s first registration, without a token")
			} else {
				token = r.mintPerson(t, mailPerson, id, row.projects...)
				requireStatus(t, r.call(t, http.MethodPost, token, subscribeRoute, consumerRegistrationIn(t, id, "epoch-1", folder, infraEvent)), http.StatusOK, id+"'s first registration")
			}
			row.before(t, r, id, token)

			want := ""
			if row.kept {
				want = folder
			}
			requireFolder := func(after string) {
				t.Helper()
				stored, _, err := r.deps.registry.FromLeader(testwait.Context(t), id)
				if err != nil || stored.Dir != want || !slices.Contains(stored.Topics, infraEvent) {
					t.Errorf("%s's row after %s is %+v (%v), want the folder %q and the topic %s in it", id, after, stored, err, want, infraEvent)
				}
			}
			answer := r.startWithoutToken(t, id)
			requireStatus(t, answer, http.StatusOK, "a start without a token that names no folder")
			if strings.Contains(answer.Body.String(), folder) != row.kept {
				t.Errorf("a start without a token that names no folder is answered %s, want the folder %s in it: %t", answer.Body, folder, row.kept)
			}
			requireFolder("that start")
			r.requirePublicClaimWithoutToken(t, id, http.StatusOK, "after that start")
			requireFolder("a role claim after that start")
		})
	}
}

func TestAClaimWithoutATokenIsTakenWhereNoProjectIsPrivateAlsoWhileNoRecordCanBeRead(t *testing.T) {
	t.Parallel()
	r := newCipherMailRigBeforeTheClick(t)
	const id = "ses_mail_nothing_private"
	r.closeKnownRecords()
	requireStatus(t, r.startWithoutToken(t, id), http.StatusOK, "a start without a token while no record can be read")
	r.requirePublicClaimWithoutToken(t, id, http.StatusOK, "where no project is private")
}

func TestAStartWithoutATokenDropsPrivateMailWhereTheRecordNamesOnlyAPublicProject(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	const id = "ses_mail_public_record"
	publicToken := r.mintPerson(t, mailPerson, id, "INFRA")
	stand := startSessionStandIn(t, r.url, id, answerDone)
	r.register(t, id, publicToken)
	r.stopWithToken(t, id, publicToken)
	r.dropRecordedKey(t, id)
	r.requireRecord(t, id, "INFRA", false)
	r.storeEvent(t, privEvent)

	requireStatus(t, r.startWithoutToken(t, id), http.StatusOK, "a start without a token where the record names only INFRA")
	later, _ := r.storeEvent(t, infraEvent)
	requireMarkerFirst(t, id+" after its start without a token", stand, later)
	r.awaitWithheld(t, withheldPrivateProject, 1, "the private message that came while the agent was stopped")

	r.register(t, id, r.mint(t, id, true))
	second, _ := r.storeEvent(t, privEvent)
	r.requirePrivateMail(t, id, stand, second.EventID)
}

func TestPrivateMailOfAnAgentThatNeverHadATokenWaitsOnlyUntilItsRecordCanBeRead(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	const id = "ses_mail_never_a_token"
	stand := startSessionStandIn(t, r.url, id, answerDone)
	open, acks := r.closeKnownRecords(), watchAcks(t, r.url)
	requireStatus(t, r.startWithoutToken(t, id, issueWild), http.StatusOK, "a start while no record can be read")
	_, seq := r.storeEvent(t, privEvent)
	public, _ := r.storeEvent(t, infraEvent)
	requireMailWaits(t, acks, id, seq, "while no record can be read")
	requireMarkerFirst(t, id+" while no record can be read", stand, public)

	open()
	requireStatus(t, r.startWithoutToken(t, id, issueWild), http.StatusOK, "a registration without a token once its record can be read")
	r.requirePublicClaimWithoutToken(t, id, http.StatusOK, "after that registration")
	r.awaitWithheld(t, withheldPrivateProject, 1, "the private message that waited")
	awaitConsumer(t, "the private message to leave "+id+"'s consumer", r.privateRig, id, func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Stream >= seq && info.NumAckPending == 0
	})
	r.requirePrivateMail(t, id, stand)
}

func TestAStartWithoutATokenWaitsForTheListOfPrivateProjectsWhereTheRecordNamesAProject(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	const id = "ses_mail_unread_list"
	token := r.mint(t, id, true)
	stand := startSessionStandIn(t, r.url, id, answerDone)
	r.register(t, id, token)
	r.stopWithToken(t, id, token)
	r.dropRecordedKey(t, id)
	r.requireRecord(t, id, "PRIV", false)
	waiting, _ := r.wakeByPrivateMail(t, id)

	list := r.private.view.Swap(nil)
	answer := r.startWithoutToken(t, id)
	if answer.Code != http.StatusServiceUnavailable || !strings.Contains(answer.Body.String(), listenerwire.CodePrivateProjectsUnknown) || answer.Header().Get("Retry-After") != "1" {
		t.Errorf("a start without a token while the list of private projects cannot be read is answered %d %s (Retry-After %q), want 503 %s with Retry-After 1",
			answer.Code, answer.Body, answer.Header().Get("Retry-After"), listenerwire.CodePrivateProjectsUnknown)
	}
	r.private.view.Store(list)

	requireStatus(t, r.subscribe(t, token, id), http.StatusOK, id+"'s registration with its token")
	r.requirePrivateMail(t, id, stand, waiting.EventID)
}
