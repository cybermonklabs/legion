package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const privateKeepWindow = 3 * time.Hour

func (r *cipherMailRig) storesOnTheShownClock() {
	for _, cfg := range []*listenerDeliveryHandlerConfig{r.deps.delivery, &r.harness.config, &r.relays.cfg} {
		cfg.private, cfg.now = r.privateRig.private, r.clock.Now
		since := func(keep bus.Keep) bus.Keep {
			if keep.Since.IsZero() {
				keep.Since = r.clock.Now()
			}
			return keep
		}
		keep, forward := cfg.keepPublish, cfg.forwardRole
		cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, kept bus.Keep) (bus.StoredAck, error) {
			return keep(ctx, subject, item, msgID, since(kept))
		}
		cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, kept bus.Keep) (func() (bus.StoredAck, error), error) {
			return forward(ctx, subject, item, msgID, timeout, since(kept))
		}
	}
}

type keptMessage struct {
	key, eventID, notice, role string
	kept                       time.Time
}

type privateKeepRun struct {
	*outageRig
	role, publicRole string
	sender           outageAgent
	first            time.Time
	sweep            *keptRoleSweep
	toRole           []keptMessage
}

func (p *privateKeepRun) tokenNow(t *testing.T, principal, sessionID string, scopes []string, claims oauthwire.Claims) string {
	t.Helper()
	claims.Session = sessionID
	token, err := p.provider.MintGrantToken(t.Context(), oauthstore.MintedGrant{
		ID: sessionID, Session: sessionID, Principal: principal, Subject: principal, Scopes: scopes,
		ExpiresAt: p.clock.Now().Add(time.Hour), Claims: claims,
	}, p.caller.JKT())
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func (p *privateKeepRun) senderRegisters(t *testing.T) {
	t.Helper()
	p.sender.token = p.tokenNow(t, jobService, p.sender.id, nil, oauthwire.Claims{
		Service: jobService, ProjectScope: oauthwire.ProjectScopePublic, Projects: []string{"INFRA", "PRIV"},
	})
	p.heartbeat(t, p.sender)
}

func (p *privateKeepRun) after(t *testing.T, passed time.Duration) {
	t.Helper()
	p.at(t, p.lastAnswer.Add(passed))
}

func (p *privateKeepRun) sweepNow(t *testing.T) {
	t.Helper()
	sweepPassEnded(testwait.Context(t), *p.deps.delivery, p.sweep)
	for _, role := range []string{p.role, p.publicRole} {
		awaitKeptHandoversIdle(t, p.deps.delivery, role)
	}
}

func (p *privateKeepRun) publish(t *testing.T, status int, token, source, key, project, role string, extra map[string]any) keptMessage {
	t.Helper()
	body := map[string]any{
		"source": "agent", "source_session": source, "idempotency_key": key, "message": "the words of " + key, "topic": contracts.RoleSubject(project, role),
	}
	for field, value := range extra {
		body[field] = value
	}
	notice := contracts.LegacyAgentSubject(source)
	if daemonOf, daemon := strings.CutPrefix(source, ciphertoken.LegionDaemonSessionPrefix); daemon {
		notice = bus.LegionReportSubject(daemonOf)
	}
	answer := p.call(t, http.MethodPost, token, publishRoute, marshalled(t, body))
	requireStatus(t, answer, status, key)
	var sent listenerwire.PublishResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &sent); err != nil || sent.EventID == "" {
		t.Fatalf("decode the event id of %q from %s: %v", key, answer.Body, err)
	}
	return keptMessage{key: key, eventID: sent.EventID, notice: notice, role: role, kept: p.clock.Now()}
}

func (p *privateKeepRun) stores(t *testing.T, subject string, sent keptMessage) bool {
	t.Helper()
	return slices.ContainsFunc(storedEnvelopes(t, p.harness.client, subject), func(stored storedEnvelope) bool { return stored.item.EventID == sent.eventID })
}

func (p *privateKeepRun) requireNotice(t *testing.T, when string, sent keptMessage, want bool) {
	t.Helper()
	var notices []string
	for _, stored := range storedEnvelopes(t, p.harness.client, sent.notice) {
		if isDeadLetter(stored.item) && strings.Contains(stored.item.Payload, sent.key) {
			notices = append(notices, stored.item.Payload)
		}
	}
	if !want && len(notices) > 0 || want && (len(notices) != 1 || !strings.Contains(notices[0], sent.role)) {
		t.Errorf("%s the sender of %q, kept at %s, has the notices %q, want one that names %s and the key %t", when, sent.key, sent.kept.UTC().Format(time.RFC3339), notices, sent.role, want)
	}
}

func startPrivateKeepRun(t *testing.T) *privateKeepRun {
	t.Helper()
	p := &privateKeepRun{outageRig: newOutageRig(t), publicRole: "legion-infra-infra-90-architect", sweep: newKeptRoleSweep()}
	p.role = p.outageRig.first.taken
	p.sender = outageAgent{id: "ses_outage_sender", topics: []string{}}
	p.first = p.lastAnswer.Add(time.Minute)
	stream, err := p.harness.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if age := stream.Config.MaxAge; age != 0 && age <= privateKeepWindow {
		t.Fatalf("NATS was given %s for a message of %s, less than the %s that Envoy keeps it", age, bus.Stream, privateKeepWindow)
	}

	p.dispatch.SetProjectsDown(true)
	p.after(t, time.Minute)
	p.senderRegisters(t)
	early := p.publish(t, http.StatusOK, p.sender.token, p.sender.id, "keep-while-live", "PRIV", p.role, nil)
	if !p.stores(t, contracts.LegacyAgentSubject(p.outageRig.first.id), early) {
		t.Fatalf("UNKNOWN: the message sent while %s counted as live is not stored for it, so the case tests nothing", p.outageRig.first.id)
	}

	p.after(t, 10*time.Minute)
	p.senderRegisters(t)
	daemon := ciphertoken.LegionDaemonSessionPrefix + "PRIV"
	fromAgent := p.publish(t, http.StatusAccepted, p.sender.token, p.sender.id, "keep-from-the-agent", "PRIV", p.role, nil)
	fromDaemon := p.publish(t, http.StatusAccepted, p.daemon, daemon, "keep-from-the-daemon", "PRIV", p.role, nil)
	oneHour := []keptMessage{
		p.publish(t, http.StatusAccepted, p.sender.token, p.sender.id, "keep-for-a-public-role", "INFRA", p.publicRole, nil),
		p.publish(t, http.StatusAccepted, p.daemon, daemon, "keep-for-the-stated-hour", "PRIV", p.role, map[string]any{"keep_for": "1h"}),
	}
	p.after(t, 70*time.Minute-time.Second)
	p.sweepNow(t)
	for _, sent := range oneHour {
		p.requireNotice(t, "one second before its hour ends,", sent, false)
	}

	p.after(t, 70*time.Minute)
	gone := func(sessionID string) bool {
		_, state := p.harness.sessions.Lookup(sessionID)
		return state != session.Gone
	}
	if gone(p.outageRig.first.id) {
		t.Fatalf("UNKNOWN: %s does not count as gone 70 minutes after its registration, so the case tests nothing", p.outageRig.first.id)
	}
	if _, err := p.deps.registry.ReapRoleClaims(testwait.Context(t), gone, p.harness.sessions.TTL(), session.LiveWindow); err != nil {
		t.Fatal(err)
	}
	if holder := p.leaderHolder(t, p.role); holder != "" {
		t.Fatalf("UNKNOWN: %s still holds %s 70 minutes after its registration, so the case tests nothing", holder, p.role)
	}
	p.senderRegisters(t)
	late := p.publish(t, http.StatusAccepted, p.sender.token, p.sender.id, "keep-after-the-hour", "PRIV", p.role, nil)
	p.after(t, 70*time.Minute+time.Second)
	p.sweepNow(t)
	for _, sent := range oneHour {
		p.requireNotice(t, "one second after its hour,", sent, true)
	}
	p.toRole = []keptMessage{early, fromAgent, fromDaemon, late}
	for _, sent := range p.toRole {
		p.requireNotice(t, "70 minutes after the holder's registration", sent, false)
	}

	entries, err := p.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	status, err := entries.Status()
	if err != nil {
		t.Fatal(err)
	}
	if ttl := status.TTL(); ttl > 0 && ttl < 2*time.Hour+55*time.Minute {
		p.after(t, ttl)
		if err := entries.Delete(p.outageRig.first.id); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func (p *privateKeepRun) registers(t *testing.T, agent outageAgent) outageAgent {
	t.Helper()
	agent.token = p.tokenNow(t, mailPerson, agent.id, nil, oauthwire.Claims{
		Person: mailPerson, ProjectScope: oauthwire.ProjectScopePerson, Projects: []string{"INFRA", "PRIV"},
	})
	p.heartbeat(t, agent)
	return agent
}

func (p *privateKeepRun) receivedUntilAMarker(t *testing.T, stand *sessionStandIn, sessionID string, waiting []keptMessage) map[string][]time.Time {
	t.Helper()
	got := map[string][]time.Time{}
	next := func(what string) relayedFrame {
		t.Helper()
		select {
		case frame := <-stand.frames:
			kept := time.Time{}
			if frame.item.KeptAt != nil {
				kept = time.UnixMilli(*frame.item.KeptAt)
			}
			got[frame.item.EventID] = append(got[frame.item.EventID], kept)
			return frame
		case <-time.After(30 * time.Second):
			t.Fatalf("%s did not receive %s in 30 seconds; it received %v", sessionID, what, got)
			return relayedFrame{}
		}
	}
	for slices.ContainsFunc(waiting, func(sent keptMessage) bool { return len(got[sent.eventID]) == 0 }) {
		next("each message that waited")
	}
	awaitKeptHandoversIdle(t, p.deps.delivery, p.role)
	marker, _ := p.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	for next("the marker after them").item.EventID != marker.EventID {
	}
	return got
}

func TestAMessageToAPrivateProjectsRoleWaitsThreeHoursForAnAgentThatComesBack(t *testing.T) {
	t.Parallel()
	p := startPrivateKeepRun(t)
	p.dispatch.SetProjectsDown(false)
	p.at(t, p.first.Add(2*time.Hour+55*time.Minute))
	back := p.registers(t, p.outageRig.first)
	stand := startSessionStandIn(t, p.url, back.id, answerDone)
	early := p.toRole[0]
	testwait.Eventually(t, "the opened mail to put the message that it held for a role it does not hold into the role's store", func() bool {
		return p.stores(t, bus.KeptTopicPrefix+">", early)
	})
	p.sweepNow(t)
	for _, sent := range p.toRole {
		p.requireNotice(t, "2 hours 55 minutes after the first message", sent, false)
	}
	requireStatus(t, p.claim(t, back, p.role, ""), http.StatusOK, "the claim after the outage")
	got := p.receivedUntilAMarker(t, stand, back.id, p.toRole)
	for _, sent := range p.toRole {
		if times := got[sent.eventID]; len(times) != 1 || !times[0].Equal(sent.kept) {
			t.Errorf("%s received %q with the times %v, want it once with %s, when it was stored", back.id, sent.key, times, sent.kept)
		}
	}
	for _, sent := range p.toRole {
		p.requireNotice(t, "after the delivery", sent, false)
	}
}

func TestAMessageToAPrivateProjectsRoleThatNobodyTakesEndsAfterThreeHoursWithANotice(t *testing.T) {
	t.Parallel()
	p := startPrivateKeepRun(t)
	for _, together := range [][]keptMessage{p.toRole[1:3], p.toRole[3:]} {
		for _, end := range []struct {
			when string
			from time.Duration
			told bool
		}{{"one second before its three hours end,", -time.Second, false}, {"one second after its three hours,", time.Second, true}} {
			p.at(t, together[0].kept.Add(privateKeepWindow+end.from))
			p.sweepNow(t)
			for _, sent := range together {
				p.requireNotice(t, end.when, sent, end.told)
			}
		}
	}
	p.dispatch.SetProjectsDown(false)
	taker := p.registers(t, outageAgent{id: "ses_outage_taker", topics: []string{}})
	stand := startSessionStandIn(t, p.url, taker.id, answerDone)
	requireStatus(t, p.claim(t, taker, p.role, ""), http.StatusOK, "another agent's claim after the three hours")
	got := p.receivedUntilAMarker(t, stand, taker.id, nil)
	for _, sent := range p.toRole[1:] {
		if times := got[sent.eventID]; len(times) > 0 {
			t.Errorf("%s received %q, which ended before it took the role", taker.id, sent.key)
		}
	}
}

func TestWhichRoleMessagesAreKeptForThreeHours(t *testing.T) {
	t.Parallel()
	const role, public, projectless = "legion-priv-priv-7-tester", "legion-infra-infra-7-tester", "mail-triage"
	agent := contracts.Envelope{Source: "agent", SourceSession: "ses_keep_sender", DedupeKey: "publish.key"}
	dispatch := agent
	dispatch.Source = "dispatch"
	unread := newPrivateProjects(func() *natsgo.Conn { return nil }, nil)
	for _, row := range []struct {
		name    string
		private *privateProjects
		role    string
		item    contracts.Envelope
		stated  time.Duration
		want    time.Duration
	}{
		{"a private project's role", listedCopy("PRIV"), role, agent, 0, privateKeepWindow},
		{"a public project's role", listedCopy("PRIV"), public, agent, 0, 0},
		{"a role of no project", listedCopy("PRIV"), projectless, agent, 0, 0},
		{"a keep time that the sender states", listedCopy("PRIV"), role, agent, time.Hour, time.Hour},
		{"what Dispatch stores", listedCopy("PRIV"), role, dispatch, 0, 0},
		{"a list that cannot be read", unread, role, agent, 0, privateKeepWindow},
		{"a list that cannot be read, a role of no project", unread, projectless, agent, 0, 0},
		{"a listener without a list", nil, role, agent, 0, 0},
	} {
		kept := keepForPrivateProject(row.private, row.role, row.item, bus.KeepFor(row.stated, "stated"))
		if kept.For != row.want {
			t.Errorf("%s: the message is kept for %s, want %s", row.name, kept.For, row.want)
		}
	}
}

func TestAMessageOnAPrivateProjectsRoleLaneIsKeptForThreeHours(t *testing.T) {
	t.Parallel()
	const holder, held, unheld, public = "ses_keep_lane_holder", "legion-priv-priv-7-tester", "legion-priv-priv-8-tester", "legion-infra-infra-8-tester"
	harness := newListenerDeliveryHarness(t)
	claimRoleWith(t, harness, holder, held, transcriptLive)
	cfg := harness.config
	cfg.private = listedCopy("PRIV")
	cfg = wireTestRoleForwarder(t, cfg)
	lane := coreNATSDeliveryHandler(cfg)
	for _, row := range []struct {
		name, role, source, subject string
		want                        time.Duration
	}{
		{"for its live holder", held, "agent", contracts.LegacyAgentSubject(holder), privateKeepWindow},
		{"with no holder", unheld, "agent", bus.KeptTopicPrefix + ">", privateKeepWindow},
		{"with no holder, of a public project", public, "agent", bus.KeptTopicPrefix + ">", 0},
		{"with no holder, from Dispatch", unheld, "dispatch", bus.KeptTopicPrefix + ">", 0},
	} {
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+row.role, "keep-lane-"+row.name)
		item.Source, item.SourceSession = row.source, "ses_keep_lane_sender"
		lane(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
		cfg.roleForwards.settled(t)
		stored, err := readStored(testwait.Context(t), harness.client, row.subject)
		if err != nil {
			t.Fatal(err)
		}
		found := slices.IndexFunc(stored, func(message bus.StoredMessage) bool { return strings.Contains(string(message.Data), item.EventID) })
		if found < 0 {
			t.Errorf("a message on the role lane %s is not stored on %s", row.name, row.subject)
			continue
		}
		if kept := stored[found].Keep.For; kept != row.want {
			t.Errorf("a message on the role lane %s is kept for %s, want %s", row.name, kept, row.want)
		}
	}
}
