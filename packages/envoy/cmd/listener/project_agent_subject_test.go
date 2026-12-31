package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	projectAgentPrevious = "ses_project_agent_previous"
	projectAgentNext     = "ses_project_agent_next"
	projectAgentSender   = "ses_project_agent_sender"
)

// TestAMessageOnAProjectAgentSubjectIsHandedOver holds the takeover and hand-over passes over the mail
// that a former session has on its agent subject under a project and under none. The next session gets
// each message once, unless a project rule withholds it, and no copy of it loses the project that its
// first subject alone names. A message there whose topic or role mark names a role is forged: that
// subject names no role, so no pass copies it for one.
//
// Its two rows that hand mail to a connected session count one receipt of each message. The window is
// bus.SessionConsumerAckWait, 60 s. The relay's own wait for a receipt, 3 s, never ends there, because
// that wait reads a clock that the test never moves. In five runs on a build machine with 16
// processors, each of the two rows took 0.50 s or less, with its server's start and every
// acknowledgement in it.
func TestAMessageOnAProjectAgentSubjectIsHandedOver(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"to the session that replaces the former one, its direct and role messages", func(t *testing.T) { projectAgentMailIsHandedOver(t, true) }},
		{"to a session that takes the role alone, its role messages", func(t *testing.T) { projectAgentMailIsHandedOver(t, false) }},
		{"through a shared listener's relay, held to the private project", projectAgentMailThroughTheSharedRelay},
		{"through an edge listener's relay and socket, each held to the project", projectAgentMailThroughTheEdge},
		{"never without the header that alone names its project", projectAgentMailTooLargeForItsOrigin},
		{"to an edge session that takes the role, Dispatch's copies on its form, and none an agent subject names the role on", dispatchCopiesReachTheEdgeSessionThatTakesTheRole},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

func projectAgentMessage(previous, topic string) contracts.Envelope {
	item := listenerTestEnvelope(topic, contracts.AgentSendDedupeKey(previous, id.New()))
	item.SourceSession = projectAgentSender
	return item
}

func requireOneHandedCopy(t *testing.T, client *bus.Client, session, eventID, origin string) {
	t.Helper()
	raw := rawCopy(t, client, contracts.LegacyAgentSubject(session), eventID)
	requireOrigin(t, "the copy of "+eventID+" handed over to "+session, raw.Header[originWire], origin)
}

func projectAgentMailIsHandedOver(t *testing.T, replaces bool) {
	rig := newCopiesRig(t)
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayCopy: copiesRelayCopyHeld(copiesRole)})
	previous := rig.startHolder(t, projectAgentPrevious)
	rig.claim(t, projectAgentPrevious, copiesRole, false)
	rig.crash(t, projectAgentPrevious, previous)
	origins := map[string]string{}
	store := func(subject, topic string) string {
		t.Helper()
		item := projectAgentMessage(projectAgentPrevious, topic)
		if _, err := rig.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item)); err != nil {
			t.Fatalf("store a message on %s: %v", subject, err)
		}
		origins[item.EventID] = subject
		return item.EventID
	}
	var direct, ofRole, forged []string
	for _, project := range []string{"INFRA", contracts.NoProject} {
		subject := contracts.AgentSubject(project, projectAgentPrevious)
		direct = append(direct, store(subject, subject))
		forged = append(forged, store(subject, contracts.RoleTopicPrefix+copiesRole))
	}
	ofRole = append(ofRole, store(contracts.LegacyAgentSubject(projectAgentPrevious), contracts.RoleTopicPrefix+copiesRole))
	rig.sessionClock.advance(session.LiveWindow + 30*time.Second)

	next := rig.startTaker(t, projectAgentNext)
	want := ofRole
	if replaces {
		want = slices.Concat(direct, ofRole)
		rig.claimReplacing(t, projectAgentNext, copiesRole, projectAgentPrevious, "")
	} else {
		rig.claim(t, projectAgentNext, copiesRole, false)
	}
	rig.awaitHandoverIdle(t, copiesRole)
	for _, eventID := range want {
		requireOneHandedCopy(t, rig.harness.client, projectAgentNext, eventID, origins[eventID])
	}
	received := rig.watch(t, next, projectAgentNext, copiesRole, want...)
	for _, eventID := range want {
		if got := received[eventID]; got != 1 {
			t.Errorf("%s received the message %s of %s %d times, want once; it received %v", projectAgentNext, eventID, origins[eventID], got, received)
		}
	}
	copiesRequireNone(t, received, projectAgentNext, forged...)
	if !replaces {
		copiesRequireNone(t, received, projectAgentNext, direct...)
	}
}

func projectAgentMailThroughTheSharedRelay(t *testing.T) {
	route := throughTheSharedRelay(t, projectAgentNext)
	for i, project := range []string{route.lacks, contracts.NoProject, route.holds} {
		previous := fmt.Sprintf("%s_%d", projectAgentPrevious, i)
		subject := contracts.AgentSubject(project, previous)
		item := projectAgentMessage(previous, subject)
		route.store(t, subject, item, "")
		handOverMail(t, route.client, route.cfg, copiesRole, previous, projectAgentNext)
		requireOneHandedCopy(t, route.client, projectAgentNext, item.EventID, subject)
		marker := route.mark(t)
		got := route.next(t)
		if shown := got == item.EventID; shown != (project != route.lacks) {
			t.Fatalf("the relay's message after the hand-over from %s is %s: the handed message %s shown = %t, before the marker %s", subject, got, item.EventID, shown, marker)
		}
		if project != route.lacks {
			got = route.next(t)
		}
		if got != marker {
			t.Fatalf("the relay's next message is %s, want the marker %s", got, marker)
		}
	}
	if count := route.withheld(withheldPrivateProject); count != 1 {
		t.Errorf("the relay counts %v frames withheld for %s, want 1", count, withheldPrivateProject)
	}
}

func projectAgentMailThroughTheEdge(t *testing.T) {
	both, other := []string{relaySocketOtherProject, relaySocketProject}, []string{relaySocketOtherProject}
	for _, row := range []struct {
		name, project string
		relay, socket []string
	}{
		{"a relay whose token lacks the project", relaySocketProject, other, other},
		{"a socket whose token lacks it under a relay that holds it", relaySocketProject, both, other},
		{"a socket that holds it", relaySocketProject, both, both},
		{"no project", contracts.NoProject, other, other},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayScopeRig(t)
			cfg := rig.cfg
			cfg.known = openKnownSessionsOn(t, rig.owner.harness.client.Conn, time.Now)
			client, tap := rig.open(t, projectAgentNext, row.relay, row.socket)
			subject := contracts.AgentSubject(row.project, projectAgentPrevious)
			item := projectAgentMessage(projectAgentPrevious, subject)
			rig.store(t, subject, item, nil)
			handOverMail(t, rig.owner.harness.client, cfg, copiesRole, projectAgentPrevious, projectAgentNext)
			requireOneHandedCopy(t, rig.owner.harness.client, projectAgentNext, item.EventID, subject)
			switch {
			case row.project == contracts.NoProject || slices.Contains(row.socket, row.project):
				marker, _ := rig.owner.storeEvent(t, contracts.LegacyAgentSubject(projectAgentNext))
				requireHosted(t, client, item.EventID)
				requireHosted(t, client, marker.EventID)
			case slices.Contains(row.relay, row.project):
				rig.requireWithheldAtTheSocket(t, client, tap, projectAgentNext, item.EventID, subject)
			default:
				rig.requireWithheldAtTheRelay(t, client, tap, projectAgentNext, item.EventID)
			}
		})
	}
}

func projectAgentMailTooLargeForItsOrigin(t *testing.T) {
	const text, calibration = "the private text", 300
	rig := newSizedRig(t)
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, sizedHolder, copiesRole, nil)
	store := func(previous string, length int) (contracts.Envelope, string) {
		t.Helper()
		subject := contracts.AgentSubject("PRIV", previous)
		item := listenerTestEnvelope(subject, contracts.AgentSendDedupeKey(previous, id.New()))
		item.SourceSession, item.PayloadSummary, item.Payload = sizedSender, text, sizedPayload(length)
		rig.store(t, subject, item, item.DedupeKey, "")
		return item, subject
	}
	own := contracts.LegacyAgentSubject(sizedHolder)
	first, origin := store("ses_project_agent_sized_1", calibration)
	rig.handOver(t, copiesRole, "ses_project_agent_sized_1", sizedHolder)
	raw := rawCopy(t, rig.harness.client, own, first.EventID)
	requireOrigin(t, "the first message's copy", raw.Header[originWire], origin)

	large, _ := store("ses_project_agent_sized_2", sizedCap-storedBytes(raw.Header, raw.Data)+calibration+sizedMargin)
	behind, _ := store("ses_project_agent_sized_2", calibration)
	rig.handOver(t, copiesRole, "ses_project_agent_sized_2", sizedHolder)

	var held []string
	for _, stored := range storedEnvelopes(t, rig.harness.client, own) {
		held = append(held, stored.item.EventID)
	}
	if want := []string{first.EventID, behind.EventID}; !slices.Equal(held, want) {
		t.Errorf("the next session's subject holds %q, want the first message and the one behind the large one, %q, and no copy of the large one %s", held, want, large.EventID)
	}
	requireWithheldWithoutPRIV(t, rig, sizedHolder)
	letters := sentTo(t, rig.harness.client, sizedSender)
	if len(letters) != 1 {
		t.Fatalf("the sender's subject holds %+v, want one dead letter", letters)
	}
	if said := letters[0].PayloadSummary + letters[0].Payload; letters[0].Source != "envoy" || letters[0].SourceEventID != large.EventID ||
		strings.Contains(said, text) || strings.Contains(said, sizedPayload(8)) {
		t.Errorf("the dead letter is %+v, want one from envoy of %s that quotes none of the message", letters[0], large.EventID)
	}
}

func dispatchCopiesReachTheEdgeSessionThatTakesTheRole(t *testing.T) {
	const role = relaySocketProject + ".project-agent"
	forward := func(t *testing.T, project string) contracts.Envelope {
		return formsEnvelope(t, routed(t, issueEvent(project, "comment.created", comment(project+"-1", "The build is green.")), contracts.RoleTopicPrefix+role, ""))
	}
	send := func(t *testing.T, project, topic string) contracts.Envelope {
		event := apiEvent(project+"-1", "comment.created", comment(project+"-1", "Please look."))
		mention := map[string]any{"attempt": 1, "mode": "steer", "comment_id": commentID, "target": "role:" + role}
		return formsEnvelope(t, withTopic(t, edgeDispatchPayloadTo(t, projectAgentPrevious, event, mention, id.New(), role), topic))
	}
	own := func(project string) string { return contracts.AgentSubject(project, projectAgentPrevious) }
	form := func(t *testing.T, project string) string { return formSubject(t, project, projectAgentPrevious) }
	const held, lacked, none = relaySocketProject, relaySocketOtherProject, contracts.NoProject
	for _, row := range []struct {
		name            string
		copy            func(t *testing.T) (subject string, item contracts.Envelope)
		reaches, forged bool
	}{
		{"a role forward on Dispatch's form", func(t *testing.T) (string, contracts.Envelope) { return form(t, held), forward(t, held) }, true, false},
		{"refused: a role forward on the project's agent subject", func(t *testing.T) (string, contracts.Envelope) { return own(held), forward(t, held) }, false, true},
		{"refused: a role forward on the agent subject of no project", func(t *testing.T) (string, contracts.Envelope) { return own(none), forward(t, held) }, false, true},
		{"a send for the role on Dispatch's form", func(t *testing.T) (string, contracts.Envelope) { return form(t, held), send(t, held, own(held)) }, true, false},
		{"refused: a send for the role on the project's agent subject", func(t *testing.T) (string, contracts.Envelope) { return own(held), send(t, held, own(held)) }, false, true},
		{"a send for the role on Dispatch's form of no project", func(t *testing.T) (string, contracts.Envelope) { return form(t, none), send(t, held, own(none)) }, true, false},
		{"another project's send for the role on Dispatch's form", func(t *testing.T) (string, contracts.Envelope) { return form(t, lacked), send(t, lacked, own(lacked)) }, false, false},
		{"refused: another project's send for the role on its agent subject", func(t *testing.T) (string, contracts.Envelope) { return own(lacked), send(t, lacked, own(lacked)) }, false, true},
		{"another project's send for the role on Dispatch's form of no project", func(t *testing.T) (string, contracts.Envelope) { return form(t, none), send(t, lacked, own(none)) }, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayScopeRig(t)
			owner := rig.owner.harness
			claimRoleFor(t, owner.registry, owner.sessions, projectAgentNext, role, nil)
			client, tap := rig.open(t, projectAgentNext, []string{held, lacked}, []string{held})
			rig.owner.subscribe(t, steeredRegistration(t, projectAgentNext))
			rig.owner.storeProjects(t, projectAgentNext, held, lacked)
			subject, item := row.copy(t)
			item.IssuedAt = contracts.NowMillis()
			rig.store(t, subject, item, nil)

			ctx := testwait.Context(t)
			record := bus.TakeoverSubject(role, projectAgentPrevious, id.New())
			if err := owner.client.WriteTakeoverRecord(ctx, record, bus.TakeoverRecord{Role: role, Previous: projectAgentPrevious, ClaimedAt: rig.cfg.now().UnixMilli(), FloorMissed: true}); err != nil {
				t.Fatalf("write the takeover record: %v", err)
			}
			runPassOfRecord(t, owner.client, rig.cfg, role, record)
			if copies, want := copiesOf(storedEnvelopes(t, owner.client, bus.KeptRoleSubject(role)), item.EventID), map[bool]int{false: 1}[row.forged]; copies != want {
				t.Fatalf("the pass kept %d copies of the message on %s, want %d", copies, subject, want)
			}
			if row.forged {
				return
			}
			if err := drainKeptRole(ctx, rig.cfg, role, time.Now); err != nil {
				t.Fatalf("drain role %s's kept lane: %v", role, err)
			}
			requireOneHandedCopy(t, owner.client, projectAgentNext, item.EventID, subject)
			if row.reaches {
				marker, _ := rig.owner.storeEvent(t, contracts.LegacyAgentSubject(projectAgentNext))
				requireHosted(t, client, item.EventID)
				requireHosted(t, client, marker.EventID)
				return
			}
			rig.requireWithheldAtTheSocket(t, client, tap, projectAgentNext, item.EventID, subject)
		})
	}
}

func steeredRegistration(t *testing.T, sessionID string) string {
	t.Helper()
	body, err := json.Marshal(listenerwire.SubscribeRequest{
		SessionID: sessionID, Topics: []string{}, Capabilities: []string{"steer"}, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-1"},
	})
	if err != nil {
		t.Fatalf("encode the registration of %s: %v", sessionID, err)
	}
	return string(body)
}
