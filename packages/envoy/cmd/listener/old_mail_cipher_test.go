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
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type mailCipher struct {
	dispatch  *projectaccesstest.Server
	provider  *oauth.Provider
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
	return &mailCipher{dispatch: dispatch, provider: provider, cipherURL: server.URL,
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
	token, err := c.provider.MintGrantToken(t.Context(), oauthstore.MintedGrant{
		ID: claims.Session, Session: claims.Session, Principal: principal, Subject: principal,
		ExpiresAt: time.Now().Add(time.Hour), Claims: claims,
	}, jkt)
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
	if withheld := r.withheld(t, withheldPrivateProject); withheld != 3 {
		t.Errorf("private frames withheld = %d, want PRIV's issue message once from each of the three that may not see it", withheld)
	}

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
	if got := r.withheld(t, withheldPrivateProject); got != int64(len(queued)) {
		t.Errorf("private frames dropped after the registration = %d, want each of the %d queued", got, len(queued))
	}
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
					answer := acks.answer(t, consumerInfo(t, r.privateRig, id).Name, seq, 1)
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
			if got := r.withheld(t, withheldPrivateProject); got != dropped {
				t.Errorf("private frames dropped = %d, want %d", got, dropped)
			}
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

var recordKeyFields = []string{"key_thumbprint", "key_principal", "key_principal_thumbprint", "proof_hash"}

func (r *cipherMailRig) startWithoutToken(t *testing.T, sessionID string, topics ...string) *httptest.ResponseRecorder {
	t.Helper()
	return r.services(t)["open loopback"](http.MethodPost, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", topics...))
}

func (r *cipherMailRig) requireStopped(t *testing.T, sessionID string, answer *httptest.ResponseRecorder) {
	t.Helper()
	requireStatus(t, answer, http.StatusOK, sessionID+"'s clean stop")
	awaitConsumerDeletes(t, r.deps.consumers, sessionID+"'s next start")
	r.requireNoEntry(t, sessionID, "its clean stop")
}

func (r *cipherMailRig) stopWithToken(t *testing.T, token, sessionID string) {
	t.Helper()
	r.requireStopped(t, sessionID, r.call(t, http.MethodDelete, token, "/v1/sessions/"+sessionID, ""))
}

func (r *cipherMailRig) requireNoEntry(t *testing.T, sessionID, after string) {
	t.Helper()
	if entry, found, err := r.deps.sessions.StoredByWriter(t.Context(), sessionID); err != nil || found {
		t.Fatalf("%s has the live entry %+v after %s, want none: %v", sessionID, entry, after, err)
	}
}

func (r *cipherMailRig) awaitAcknowledged(t *testing.T, sessionID string) {
	t.Helper()
	testwait.Until(t, sessionID+"'s mail to be acknowledged", func() (*natsgo.ConsumerInfo, bool) {
		info := consumerInfo(t, r.privateRig, sessionID)
		return info, info.NumPending == 0 && info.NumAckPending == 0
	})
}

func (r *cipherMailRig) requireUnkeyedRecord(t *testing.T, sessionID string, projects []string) {
	t.Helper()
	record, found, err := r.deps.known.Read(t.Context(), sessionID)
	if err != nil || !found || record.KeyThumbprint != "" || !slices.Equal(record.ScopeProjects(), projects) {
		t.Fatalf("%s's record = %+v naming %v (found %t, %v), want one with no key naming %v", sessionID, record, record.ScopeProjects(), found, err, projects)
	}
}

func (r *cipherMailRig) knownRevision(t *testing.T, sessionID string) uint64 {
	t.Helper()
	records, err := r.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.KnownSessionBucket, err)
	}
	record, err := records.Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's record: %v", sessionID, err)
	}
	return record.Revision()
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
	claim, err := r.deps.registry.RoleClaimFromLeader(t.Context(), privRole)
	if err != nil || claim.HolderSessionID != sessionID {
		t.Fatalf("%s lost its private role %s after %s: holder %q, %v", sessionID, privRole, after, claim.HolderSessionID, err)
	}
	row, _, err := r.deps.registry.FromLeader(t.Context(), sessionID)
	if err != nil || !slices.Contains(row.Topics, privEvent) {
		t.Fatalf("%s lost its private topic %s after %s: %v, %v", sessionID, privEvent, after, row.Topics, err)
	}
}

func latestDelivery(t *testing.T, acks *ackWatch, sessionID string, seq uint64) uint64 {
	t.Helper()
	answers := acks.of(fixedConsumerName(t, sessionID), seq)
	if len(answers) == 0 {
		t.Fatalf("%s was never offered stream sequence %d", sessionID, seq)
	}
	return answers[len(answers)-1].delivered
}

func requireMailWaits(t *testing.T, acks *ackWatch, sessionID string, seq, after uint64, when string) {
	t.Helper()
	for delivery := after + 1; delivery <= after+2; delivery++ {
		if answer := acks.answer(t, fixedConsumerName(t, sessionID), seq, delivery); answer.acknowledged() {
			t.Fatalf("private mail offered to %s %s was answered %s; want a NAK asking the server to wait", sessionID, when, answer)
		}
	}
}

func requireMailDropped(t *testing.T, acks *ackWatch, sessionID string, seq, after uint64, when string) {
	t.Helper()
	const offers = 4
	consumer := fixedConsumerName(t, sessionID)
	answers := testwait.Until(t, "the answers to private mail offered to "+sessionID+" "+when, func() ([]ackRecord, bool) {
		answers := acks.of(consumer, seq)
		offered := len(answers) > 0 && answers[len(answers)-1].delivered >= after+offers
		return answers, offered || slices.ContainsFunc(answers, ackRecord.acknowledged)
	})
	if !slices.ContainsFunc(answers, ackRecord.acknowledged) {
		t.Fatalf("private mail offered to %s %s was answered %v; want it dropped", sessionID, when, answers)
	}
}

func (r *cipherMailRig) requirePrivateMailOnce(t *testing.T, sessionID string, stand *sessionStandIn, waiting []string) {
	t.Helper()
	var got []string
	for len(got) < len(waiting) {
		if frame := stand.receive(t, 1)[0]; frame.item.Topic == privEvent {
			got = append(got, frame.item.EventID)
		}
	}
	marker, _ := r.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	for frame := stand.receive(t, 1)[0]; frame.item.EventID != marker.EventID; frame = stand.receive(t, 1)[0] {
		if frame.item.Topic == privEvent {
			got = append(got, frame.item.EventID)
		}
	}
	want := slices.Sorted(slices.Values(waiting))
	if slices.Sort(got); !slices.Equal(got, want) {
		t.Fatalf("%s received the private mail %v after its registration with a token, want each waiting message once: %v", sessionID, got, want)
	}
}

func TestAStartWithoutATokenLosesNothingWhereTheRecordHoldsNoKey(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		tokenless bool
		without   []string
		projects  []string
	}{
		{"the record names a person", false, recordKeyFields, []string{"PRIV"}},
		{"the record names a person and says nothing of projects", false, append([]string{"scope"}, recordKeyFields...), nil},
		{"the agent first registered without a token", true, nil, []string{"PRIV"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCipherMailRigBeforeTheClick(t)
			const id, keyed, subscribe = "ses_mail_unkeyed", "ses_mail_keyed", "/v1/interests/subscribe"
			token, keyedToken := r.mint(t, id, true), r.mint(t, keyed, true)
			stand := startSessionStandIn(t, r.url, id, answerDone)
			if row.tokenless {
				requireStatus(t, r.startWithoutToken(t, id, privEvent), http.StatusOK, id+"'s first registration, without a token")
			} else {
				requireStatus(t, r.subscribe(t, token, id, privEvent), http.StatusOK, id+"'s first registration")
			}
			requireStatus(t, r.claimAs(t, token, id, privRole), http.StatusOK, id+"'s claim of "+privRole)
			requireStatus(t, r.subscribe(t, keyedToken, keyed, privEvent), http.StatusOK, keyed+"'s registration")
			r.makePrivate(t, "PRIV")
			woken, _ := r.storeEvent(t, privEvent)
			requireFrames(t, stand.receive(t, 1), woken)
			r.awaitAcknowledged(t, id)
			r.stopWithToken(t, token, id)
			r.stopWithToken(t, keyedToken, keyed)
			if len(row.without) > 0 {
				rewriteWithout(t, r.harness.client.JS(), bus.KnownSessionBucket, id, row.without...)
			}
			r.requireUnkeyedRecord(t, id, row.projects)
			record := r.knownRevision(t, id)

			queued, _ := r.storeEvent(t, privEvent)
			for who, start := range r.services(t) {
				for _, topics := range [][]string{nil, {privEvent}} {
					what := fmt.Sprintf("a start as %s naming the topics %v", who, topics)
					got := start(http.MethodPost, subscribe, consumerRegistration(id, "epoch-1", topics...))
					want := start(http.MethodPost, subscribe, consumerRegistration(keyed, "epoch-1", topics...))
					r.requirePrivateTopicAndRole(t, id, what)
					if want.Code != http.StatusForbidden || got.Code != want.Code || got.Body.String() != want.Body.String() || strings.Contains(got.Body.String(), privEvent) {
						t.Fatalf("%s was answered %d %s, want the %d %s of an agent whose record holds its key", what, got.Code, got.Body, want.Code, want.Body)
					}
				}
			}
			r.requireNoEntry(t, id, "the refused starts")
			if revision := r.knownRevision(t, id); revision != record {
				t.Errorf("the refused starts moved %s's record from revision %d to %d", id, record, revision)
			}
			select {
			case frame := <-stand.frames:
				t.Fatalf("%s received event %q on %s before its registration with a token", id, frame.item.EventID, frame.item.Topic)
			default:
			}

			requireStatus(t, r.subscribe(t, token, id), http.StatusOK, id+"'s registration with its token")
			r.requirePrivateMailOnce(t, id, stand, []string{queued.EventID})
			r.requirePrivateTopicAndRole(t, id, "its registration with a token")
		})
	}
}

func TestAStartWithoutATokenLosesNothingWhileTheRecordCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		unkeyed, stops bool
	}{
		{"the record holds a key", false, false},
		{"the record holds no key and the agent stops again", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCipherMailRig(t)
			const id = "ses_mail_unread_record"
			token := r.mint(t, id, true)
			stand := startSessionStandIn(t, r.url, id, answerDone)
			requireStatus(t, r.subscribe(t, token, id, privEvent, infraEvent), http.StatusOK, id+"'s registration")
			requireStatus(t, r.claimAs(t, token, id, privRole), http.StatusOK, id+"'s claim of "+privRole)
			woken, _ := r.storeEvent(t, privEvent)
			requireFrames(t, stand.receive(t, 1), woken)
			r.awaitAcknowledged(t, id)
			r.stopWithToken(t, token, id)
			if row.unkeyed {
				rewriteWithout(t, r.harness.client.JS(), bus.KnownSessionBucket, id, recordKeyFields...)
				r.requireUnkeyedRecord(t, id, []string{"PRIV"})
			}

			open := r.closeKnownRecords()
			acks := watchAcks(t, r.url)
			queued, queuedSeq := r.storeEvent(t, privEvent)
			waiting := []string{queued.EventID}
			offer := func(after string) {
				t.Helper()
				r.requirePrivateTopicAndRole(t, id, after)
				private, seq := r.storeEvent(t, privEvent)
				public, _ := r.storeEvent(t, infraEvent)
				requireMailWaits(t, acks, id, seq, 0, "after "+after)
				requireMarkerFirst(t, id+" after "+after, stand, public)
				waiting = append(waiting, private.EventID)
			}

			requireStatus(t, r.startWithoutToken(t, id, privEvent), http.StatusServiceUnavailable, "a start naming the private topic while no record can be read")
			r.requirePrivateTopicAndRole(t, id, "a start naming the private topic")
			start := r.startWithoutToken(t, id)
			requireStatus(t, start, http.StatusOK, "a start while no record can be read")
			r.requirePrivateTopicAndRole(t, id, "a start naming no topic")
			if body := start.Body.String(); strings.Contains(body, privEvent) || strings.Contains(body, privRole) {
				t.Errorf("the start without a token was told of the private topic or role: %s", body)
			}
			requireMailWaits(t, acks, id, queuedSeq, 0, "after its start")
			offer("its start")
			requireStatus(t, r.startWithoutToken(t, id), http.StatusOK, "a heartbeat while no record can be read")
			offer("a heartbeat")
			claim := r.services(t)["open loopback"](http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":"mail-reviewer"}`, id))
			offer(fmt.Sprintf("a role claim without a token answered %d", claim.Code))

			offered := latestDelivery(t, acks, id, queuedSeq)
			open()
			requireMailWaits(t, acks, id, queuedSeq, offered, "once its record can be read")
			offer("the opening of the records")
			requireStatus(t, r.startWithoutToken(t, id), http.StatusForbidden, "a heartbeat once the record can be read")
			offer("a refused heartbeat")
			if row.stops {
				r.requireStopped(t, id, r.callDispatch(t, http.MethodDelete, "/v1/sessions/"+id, ""))
				requireStatus(t, r.startWithoutToken(t, id), http.StatusForbidden, "a start after the second stop")
				r.requirePrivateTopicAndRole(t, id, "its second stop")
			}

			requireStatus(t, r.subscribe(t, token, id), http.StatusOK, id+"'s registration with its token")
			r.requirePrivateMailOnce(t, id, stand, waiting)
			r.requirePrivateTopicAndRole(t, id, "its registration with a token")
		})
	}
}

func TestAStartWithoutATokenDropsMailWhereTheRecordNamesOnlyAPublicProject(t *testing.T) {
	t.Parallel()
	for _, tokenless := range []bool{false, true} {
		t.Run(fmt.Sprintf("the agent first registered without a token %t", tokenless), func(t *testing.T) {
			t.Parallel()
			r := newCipherMailRig(t)
			const id = "ses_mail_public_record"
			publicToken := r.mintOutsider(t, id, "INFRA")
			stand := startSessionStandIn(t, r.url, id, answerDone)
			if tokenless {
				requireStatus(t, r.startWithoutToken(t, id, issueWild), http.StatusOK, id+"'s first registration, without a token")
				requireStatus(t, r.claimAs(t, publicToken, id, "mail-reviewer"), http.StatusOK, id+"'s claim with a token of INFRA")
			} else {
				r.register(t, id, publicToken)
			}
			woken, _ := r.storeEvent(t, infraEvent)
			requireFrames(t, stand.receive(t, 1), woken)
			r.awaitAcknowledged(t, id)
			r.stopWithToken(t, publicToken, id)
			if !tokenless {
				rewriteWithout(t, r.harness.client.JS(), bus.KnownSessionBucket, id, recordKeyFields...)
			}
			r.requireUnkeyedRecord(t, id, []string{"INFRA"})

			_, firstSeq := r.storeEvent(t, privEvent)
			acks := watchAcks(t, r.url)
			requireStatus(t, r.startWithoutToken(t, id), http.StatusOK, "a start where the record names only INFRA")
			later, _ := r.storeEvent(t, infraEvent)
			stand.noneBefore(t, later)
			requireMailDropped(t, acks, id, firstSeq, 0, "where its record names only INFRA")
			requireStatus(t, r.subscribe(t, r.mint(t, id, true), id), http.StatusOK, id+"'s registration with a token of PRIV")
			second, _ := r.storeEvent(t, privEvent)
			stand.noneBefore(t, second)
			if got := r.withheld(t, withheldPrivateProject); got != 1 {
				t.Errorf("private frames dropped = %d, want the one offered before the registration of PRIV", got)
			}
		})
	}
}

func TestMailOfAnAgentThatNeverHadATokenWaitsOnlyUntilItsRecordCanBeRead(t *testing.T) {
	t.Parallel()
	for _, recorded := range []bool{false, true} {
		t.Run(fmt.Sprintf("an earlier start left a record %t", recorded), func(t *testing.T) {
			t.Parallel()
			r := newCipherMailRig(t)
			const id = "ses_mail_never_a_token"
			stand := startSessionStandIn(t, r.url, id, answerDone)
			if recorded {
				requireStatus(t, r.startWithoutToken(t, id, issueWild), http.StatusOK, id+"'s first registration")
				r.requireStopped(t, id, r.services(t)["open loopback"](http.MethodDelete, "/v1/sessions/"+id, ""))
				r.requireUnkeyedRecord(t, id, nil)
			}
			open := r.closeKnownRecords()
			acks := watchAcks(t, r.url)
			requireStatus(t, r.startWithoutToken(t, id, issueWild), http.StatusOK, "a start while no record can be read")
			_, privateSeq := r.storeEvent(t, privEvent)
			public, publicSeq := r.storeEvent(t, infraEvent)
			requireMailWaits(t, acks, id, privateSeq, 0, "while no record can be read")
			requireMarkerFirst(t, id+" while no record can be read", stand, public)

			open()
			requireStatus(t, r.startWithoutToken(t, id, issueWild), http.StatusOK, "a registration once the record can be read")
			requireMailDropped(t, acks, id, privateSeq, latestDelivery(t, acks, id, privateSeq), "after a registration once the record can be read")
			testwait.Until(t, "the private mail to leave "+id+"'s consumer", func() (*natsgo.ConsumerInfo, bool) {
				info := consumerInfo(t, r.privateRig, id)
				return info, info.AckFloor.Stream >= publicSeq && info.NumAckPending == 0
			})
			r.storeEvent(t, privEvent)
			marker, _ := r.storeEvent(t, infraEvent)
			requireMarkerFirst(t, id+" once the record can be read", stand, marker)
		})
	}
}

func TestAStartWithoutATokenWaitsForThePrivateProjectsWhereTheRecordNamesAProject(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	const id = "ses_mail_unread_list"
	token := r.mint(t, id, true)
	stand := startSessionStandIn(t, r.url, id, answerDone)
	r.register(t, id, token)
	woken, _ := r.storeEvent(t, privEvent)
	requireFrames(t, stand.receive(t, 1), woken)
	r.awaitAcknowledged(t, id)
	r.stopWithToken(t, token, id)
	rewriteWithout(t, r.harness.client.JS(), bus.KnownSessionBucket, id, recordKeyFields...)
	r.requireUnkeyedRecord(t, id, []string{"PRIV"})
	queued, _ := r.storeEvent(t, privEvent)

	r.clock.Set(r.clock.Now().Add(privateProjectsStale + time.Minute))
	requirePrivateProjectsUnknown(t, r.startWithoutToken(t, id), "a start while the private projects cannot be read")
	r.requireNoEntry(t, id, "a start while the private projects cannot be read")
	r.at(t, r.clock.Now())
	requireStatus(t, r.startWithoutToken(t, id), http.StatusForbidden, "a start once the private projects can be read")
	r.register(t, id, token)
	r.requirePrivateMailOnce(t, id, stand, []string{queued.EventID})
}
