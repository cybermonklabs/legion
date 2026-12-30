package main

import (
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func checkedStoredFrame(t *testing.T, subject string, data []byte) copyrules.StoredFrame {
	t.Helper()
	frame, refusal := copyrules.ReadStoredFrame(subject, data)
	if refusal != "" {
		t.Fatalf("the stored fixture is refused: %s", refusal)
	}
	return frame
}

func doorForgedFrames(reader string) []struct{ name, subject, data string } {
	return []struct{ name, subject, data string }{
		{"agent_names_role", contracts.AgentSubject("INFRA", reader), `{"topic":"notifications.role.INFRA.reviewer","event_id":"door-agent","source":"agent","dedupe_key":"door-agent","payload":"text"}`},
		{"team_unreadable_role", "notifications.team.a", `{"topic":"notifications.team.b","role":7,"event_id":"door-team","source":"agent","dedupe_key":"door-team","payload":"text"}`},
	}
}

func TestStoredFrameDoorPaths(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"core", "durable", "edge_relay", "socket", "socket_notice_original", "taken_message"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			h := newListenerDeliveryHarness(t)
			cfg := wireTestRoleForwarder(t, h.config)
			const reader = "ses_door_reader"
			for i, forged := range doorForgedFrames(reader) {
				t.Run(forged.name, func(t *testing.T) {
					msg := bus.SessionMessage{Subject: forged.subject, Data: []byte(forged.data), StreamSeq: uint64(i + 1), StoredAt: time.Now(), Delivered: 1, SessionAcker: &failingAcker{}}
					assertDrop := func(verdict frameVerdict) {
						t.Helper()
						if verdict.reason != copyrules.ForgedTopic || verdict.action != frameDrop && verdict.action != frameEnd {
							t.Fatalf("%s stored-frame door: action %d, reason %q; want forged_topic refusal", path, verdict.action, verdict.reason)
						}
					}
					switch path {
					case "core", "durable":
						before, _ := bodySeriesValue(metricsBody(t, h), `test_messages_delivered{delivery_status="skipped"}`)
						raw := &natsgo.Msg{Subject: msg.Subject, Data: msg.Data}
						if path == "core" {
							coreNATSDeliveryHandler(cfg)(raw)
						} else {
							jetStreamDeliveryHandler(cfg)(t.Context(), raw)
						}
						cfg.roleForwards.settled(t)
						after, _ := bodySeriesValue(metricsBody(t, h), `test_messages_delivered{delivery_status="skipped"}`)
						lines := linesIn(h.logs.String(), forgedTopicRefusedLine, map[string]any{"subject": msg.Subject, "reason": copyrules.ForgedTopic})
						if after-max(before, 0) != 1 || len(lines) != 1 {
							t.Fatalf("%s stored-frame door: counted %g and logged %d refusals of the frame on %s, want one of each", path, after-max(before, 0), len(lines), msg.Subject)
						}
					case "edge_relay":
						frame, _ := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
						assertDrop((&sessionRelays{}).edgeCheckedWithholds(reader, msg, frame))
					case "socket":
						socket := &relaySocket{session: reader}
						header := bus.RelayFrameHeader(msg.Subject, msg.StreamSeq, "stream-1", 1, msg.StoredAt, false, bus.RelayGapRetention)
						verdict, err := socket.frameVerdict(msg.Subject, &natsgo.Msg{Header: header, Data: msg.Data})
						if err != nil {
							t.Fatal(err)
						}
						assertDrop(verdict)
					case "socket_notice_original":
						ack, err := cfg.client.JS().Publish(msg.Subject, msg.Data)
						if err != nil {
							t.Fatal(err)
						}
						stream, err := cfg.client.StreamID(testwait.Context(t))
						if err != nil {
							t.Fatal(err)
						}
						socket := &relaySocket{session: reader, sockets: &relaySockets{client: cfg.client}}
						header := bus.RelayFrameHeader(msg.Subject, ack.Sequence, stream, 1, msg.StoredAt, false, bus.RelayGapRetention)
						verdict, err := socket.noticeVerdict(&natsgo.Msg{Header: header, Data: []byte(`{"source":"envoy","dedupe_key":"envoy.notice.too_large.test"}`)}, msg.Subject)
						if err != nil {
							t.Fatal(err)
						}
						assertDrop(verdict)
					case "taken_message":
						_, kind := takenMessage(bus.StoredMessage{Subject: msg.Subject, Data: msg.Data}, bus.TakeoverRecord{Role: "INFRA.reviewer", Previous: reader}, true, time.Now())
						if kind != takenForged {
							t.Fatalf("taken-message stored-frame door: kind %d, want forged refusal", kind)
						}
					}
					if wakes := storedWakeCopies(t, cfg.client, wakeKindAgent, reader); len(wakes) != 0 {
						t.Fatalf("forged frame woke %s: %+v", reader, wakes)
					}
					if held := storedEnvelopes(t, cfg.client, bus.KeptRoleSubject("INFRA.reviewer")); len(held) != 0 {
						t.Fatalf("forged frame produced kept copies: %+v", held)
					}
				})
			}
		})
	}
}

func TestStoredFrameDoorKeptReaders(t *testing.T) {
	t.Parallel()
	h := newListenerDeliveryHarness(t)
	const role = "door-kept-reader"
	judge := func(subject string, data []byte) keptCopyVerdict {
		return judgeKeptRoleCopy(h.config, role, "", session.SessionEntry{}, bus.StoredMessage{Subject: subject, Data: data, Time: time.Now()},
			keptCopyClaim{}, time.Now, func(bus.MsgKey, string) bool { return false })
	}
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "door-kept-reader")
	if judged := judge(bus.KeptRoleSubject(role), marshalListenerEnvelope(t, item)); judged.step != keptCopyWait || judged.item.EventID != item.EventID {
		t.Fatalf("kept reader lost an accepted service frame: %+v", judged)
	}
	for _, forged := range doorForgedFrames("ses_door_kept") {
		t.Run(forged.name, func(t *testing.T) {
			judged := judge(forged.subject, []byte(forged.data))
			if judged.step != keptCopyEnd || judged.item.EventID != "" || judged.report == nil {
				t.Fatalf("kept-reader stored-frame door: step %d, event %q; want the frame ended unread", judged.step, judged.item.EventID)
			}
			judged.report()
			if lines := linesIn(h.logs.String(), forgedTopicRefusedLine, map[string]any{"subject": forged.subject, "reason": copyrules.ForgedTopic}); len(lines) != 1 {
				t.Fatalf("kept-reader stored-frame door: logged %d refusals of the frame on %s, want one", len(lines), forged.subject)
			}
		})
	}
}

func TestTheRelayRefusesAnUncheckedStoredFrame(t *testing.T) {
	t.Parallel()
	relays := &sessionRelays{}
	verdict, taken := relays.judgeCheckedFrame(t.Context(), "ses_unchecked", "stream-1", bus.SessionMessage{},
		copyrules.StoredFrame{}, framePasses(), nil)
	if verdict.action != frameDrop || verdict.reason != copyrules.ForgedTopic || taken.handled {
		t.Fatalf("unchecked stored frame: action %d, reason %q, handled %t; want forged_topic refusal", verdict.action, verdict.reason, taken.handled)
	}
}

func TestTheRelayLoopRefusesForgedStoredFrames(t *testing.T) {
	t.Parallel()
	const reader = "ses_door_loop"
	for _, relay := range []struct {
		name string
		edge *edgeGrant
	}{{"shared_relay", nil}, {"edge_listener", &edgeGrant{}}} {
		t.Run(relay.name, func(t *testing.T) {
			t.Parallel()
			for _, forged := range doorForgedFrames(reader) {
				t.Run(forged.name, func(t *testing.T) {
					rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
					rig.relays.privateWithheld = newPrivateWithheldCounter(metrics.New())
					rig.relays.cfg.edge = relay.edge
					standIn := startSessionStandIn(t, rig.url, reader, answerDone)
					rig.subscribe(t, consumerRegistration(reader, "epoch-1", "notifications.team.a"))
					if _, err := rig.harness.client.JS().Publish(forged.subject, []byte(forged.data)); err != nil {
						t.Fatal(err)
					}
					marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(reader))
					rig.relays.setOwned(true)
					first := standIn.receive(t, 1)[0]
					lines := linesIn(rig.harness.logs.String(), "listener withheld a frame from a session", map[string]any{"subject": forged.subject, "reason": copyrules.ForgedTopic})
					if first.item.EventID != marker.EventID || len(lines) != 1 {
						t.Fatalf("%s stored-frame door: the session was first sent %q and %d refusals were logged, want the genuine %q and one", relay.name, first.item.EventID, len(lines), marker.EventID)
					}
				})
			}
		})
	}
}

func TestTheReservedRoleForwardKeyCountsItsRefusal(t *testing.T) {
	t.Parallel()
	h := newListenerDeliveryHarness(t)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+"reserved-door", "reserved-door")
	item.DedupeKey = roleForwardDedupePrefix + item.DedupeKey
	coreNATSDeliveryHandler(h.config)(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
	count, _ := bodySeriesValue(metricsBody(t, h), `test_messages_delivered{delivery_status="skipped"}`)
	if count != 1 || !strings.Contains(h.logs.String(), `"reason":"reserved_forward_key"`) {
		t.Fatalf("reserved forward key: counted %g, logs %s; want one refusal", count, h.logs.String())
	}
}

func TestARoleMessageNamingTheOldFormIsCountedOnEverySubject(t *testing.T) {
	t.Parallel()
	const oldForm, currentForm = "legion-infra-infra-8633-reviewer", "INFRA.legion-infra-infra-8633-reviewer"
	for _, row := range []struct {
		name, subject, named string
		want                 float64
	}{
		{"role_topic_old_form", contracts.RoleTopicPrefix + oldForm, oldForm, 1},
		{"role_topic_current_form", contracts.RoleTopicPrefix + currentForm, currentForm, 0},
		{"role_topic_current_form_naming_the_old", contracts.RoleTopicPrefix + currentForm, oldForm, 1},
		{"publisher_copy", "notifications.github.acme.private.push", oldForm, 1},
		{"listener_forward", contracts.LegacyAgentSubject("ses_role_read"), oldForm, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			met := metrics.New()
			reads := met.NewCounter("test_legacy_subjects", "test")
			h := newListenerDeliveryHarnessWith(t, setupPublishTestClient(t), []store.OpenOption{store.WithLegacySubjectCounter(reads)})
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+row.named, "role-read-"+row.name)
			coreNATSDeliveryHandler(h.config)(&natsgo.Msg{Subject: row.subject, Data: marshalListenerEnvelope(t, item)})
			h.config.roleForwards.settled(t)
			if kept := storedEnvelopes(t, h.client, bus.KeptRoleSubject(oldForm)); copiesOf(kept, item.EventID) != 1 {
				t.Fatalf("UNKNOWN: the message on %s did not take the role lane, so it says nothing of its role read", row.subject)
			}
			count, _ := bodySeriesValue(string(met.Text("test_legacy_subjects")), `test_legacy_subjects{kind="role_read"}`)
			if count != row.want {
				t.Fatalf("a role message on %s naming %s counted %g reads of an old form, want %g", row.subject, row.named, count, row.want)
			}
		})
	}
}

func TestADurableHoldTakesNoForgedStoredFrame(t *testing.T) {
	t.Parallel()
	const target = "ses_door_hold"
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+"INFRA.reviewer", "door-hold")
	rig := startHold(t, target, holdOptions{item: &item, subject: contracts.AgentSubject("INFRA", target)})
	rig.requireAcknowledged(t, 1)
	requireNoWake(t, newWakeReporter(t.Context(), rig.harness.client), rig.wakes, wakeKindAgent, target)
	if !strings.Contains(rig.harness.logs.String(), `"reason":"forged_topic"`) {
		t.Fatalf("durable-hold stored-frame door: no forged_topic refusal in %s", rig.harness.logs.String())
	}
}

func TestAPreUpgradeExpiryRecordWaitsForASyncedPrivateList(t *testing.T) {
	t.Parallel()
	rules := newRulesBothWays(t, "ses_pre_upgrade")
	list := newPrivateProjects(nil, logging.New("test"))
	list.recordAbsent(errPrivateProjectsUnsynced)
	if _, readable := list.current(); !readable || list.present() {
		t.Fatal("UNKNOWN: the list is not one that was read and is not synced")
	}
	unsynced := &sessionRelays{sessions: rules.sessions, private: list}
	if verdict := unsynced.expiryVerdict(rules.sessionID, session.ExpiryAccessFacts{}); verdict.action != frameGiveBack {
		t.Fatalf("pre-upgrade record with no synced list: action %d, reason %q; want held", verdict.action, verdict.reason)
	}
	synced := &sessionRelays{sessions: rules.sessions, private: listedCopy()}
	if verdict := synced.expiryVerdict(rules.sessionID, session.ExpiryAccessFacts{}); verdict != framePasses() {
		t.Fatalf("pre-upgrade record with a synced list: action %d, reason %q; want it judged as today", verdict.action, verdict.reason)
	}
}

func TestThePauseProbeRefusesForgedStoredFrames(t *testing.T) {
	t.Parallel()
	for _, forged := range doorForgedFrames("ses_door_probe") {
		t.Run(forged.name, func(t *testing.T) {
			rig := newSessionConsumerRig(t)
			const reader = "ses_door_probe"
			rig.subscribe(t, consumerRegistration(reader, "epoch-1", "notifications.team.a"))
			m := &sessionRelays{cfg: rig.harness.config, delivery: rig.deps.consumers, registry: rig.harness.registry,
				sessions: rig.harness.sessions, machineID: "test-machine", logger: rig.harness.config.logger,
				privateWithheld: newPrivateWithheldCounter(metrics.New())}
			m.owned.Store(true)
			info, err := rig.consumers.Info(t.Context(), reader)
			if err != nil {
				t.Fatal(err)
			}
			filter, err := m.probedFilter(t.Context(), reader)
			if err != nil {
				t.Fatal(err)
			}
			ack, err := rig.harness.client.JS().Publish(forged.subject, []byte(forged.data))
			if err != nil {
				t.Fatal(err)
			}
			raw, err := rig.harness.client.JS().GetMsg(bus.Stream, ack.Sequence)
			if err != nil {
				t.Fatal(err)
			}
			stream, err := rig.harness.client.StreamID(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			standIn := startSessionStandIn(t, testnats.URL(t), reader, answerDone)
			run := &relayRun{sessionID: reader, consumerName: info.Name, consumerCreated: info.Created, filter: filter}
			run.probe = &relayFrame{subject: raw.Subject, streamSeq: raw.Sequence, storedAt: raw.Time, streamID: stream,
				delivered: 1, acker: &failingAcker{}}
			outcome, _ := m.probeNATS(t.Context(), run, false)
			if outcome != relayRewind || !strings.Contains(rig.harness.logs.String(), `"reason":"forged_topic"`) {
				t.Fatalf("pause-probe stored-frame door: outcome %d, logs %s; want a counted forged_topic refusal", outcome, rig.harness.logs.String())
			}
			select {
			case frame := <-standIn.frames:
				t.Errorf("the forged pause probe delivered %+v", frame)
			default:
			}
		})
	}
}
