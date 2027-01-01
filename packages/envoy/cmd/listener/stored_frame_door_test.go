package main

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	natsgo "github.com/nats-io/nats.go"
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
		{"team_doubled_topic", "notifications.team.a", `{"topic":"notifications.team.a","Topic":"notifications.role.INFRA.reviewer","event_id":"door-doubled-topic","source":"agent","dedupe_key":"door-doubled-topic","payload":"text"}`},
		{"agent_doubled_role", contracts.AgentSubject("INFRA", reader), `{"topic":"` + contracts.AgentSubject("INFRA", reader) + `","Role":"INFRA.reviewer","event_id":"door-doubled-role","source":"agent","dedupe_key":"door-doubled-role","payload":"text"}`},
	}
}

func withKeyAfter(t *testing.T, item contracts.Envelope, key, value string) []byte {
	t.Helper()
	return fmt.Appendf(bytes.TrimSuffix(marshalListenerEnvelope(t, item), []byte("}")), `,%q:%q}`, key, value)
}

func followStopped(t *testing.T, h listenerDeliveryHarness, sessionID, topic string) {
	t.Helper()
	interests, err := h.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := interests.Put(sessionID, fmt.Appendf(nil, `{"session_id":%q,"machine_id":"","topics":[%q],"updated_at":%d,"stopped":true}`, sessionID, topic, time.Now().UnixMilli())); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the listener to hold the interests of "+sessionID, func() bool { _, held := h.registry.Cached(sessionID); return held })
}

func forgedRefusals(h listenerDeliveryHarness, subject string) int {
	return len(linesIn(h.logs.String(), forgedTopicRefusedLine, map[string]any{"subject": subject, "reason": copyrules.ForgedTopic}))
}

func TestStoredFrameDoorPaths(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"core", "durable", "edge_relay", "socket", "socket_notice_original", "taken_message", "hand_off"} {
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
						logged := forgedRefusals(h, msg.Subject)
						raw := &natsgo.Msg{Subject: msg.Subject, Data: msg.Data}
						if path == "core" {
							coreNATSDeliveryHandler(cfg)(raw)
						} else {
							jetStreamDeliveryHandler(cfg)(t.Context(), raw)
						}
						cfg.roleForwards.settled(t)
						after, _ := bodySeriesValue(metricsBody(t, h), `test_messages_delivered{delivery_status="skipped"}`)
						if lines := forgedRefusals(h, msg.Subject) - logged; after-max(before, 0) != 1 || lines != 1 {
							t.Fatalf("%s stored-frame door: counted %g and logged %d refusals of the frame on %s, want one of each", path, after-max(before, 0), lines, msg.Subject)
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
					case "hand_off":
						frame, _ := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
						assertDrop(listedCopy().handOffVerdict(checkedCopyScope(reader, msg.Subject, frame)))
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

func TestAForgedFrameThatMeetsTheListenersStopIsLeftForTheNextListener(t *testing.T) {
	t.Parallel()
	h := newListenerDeliveryHarness(t)
	stopping, next := wireTestRoleForwarder(t, h.config), wireTestRoleForwarder(t, h.config)
	stopping.reports = newTestReportKeeper(t, clock.Real())
	stopping.reports.raising.CloseAdmission()
	forged := doorForgedFrames("ses_door_stop")[slices.IndexFunc(doorForgedFrames("ses_door_stop"), func(frame struct{ name, subject, data string }) bool {
		return frame.subject == contracts.AgentSubject("INFRA", "ses_door_stop")
	})]
	stored, err := h.client.JS().Publish(forged.subject, []byte(forged.data))
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := h.client.JS().PullSubscribe(forged.subject, "door-stop", natsgo.BindStream(bus.Stream), natsgo.StartSequence(stored.Sequence))
	if err != nil {
		t.Fatal(err)
	}
	messages, err := consumer.Fetch(1, natsgo.Context(testwait.Context(t)))
	if err != nil || len(messages) != 1 {
		t.Fatalf("fetch the forged frame: %d messages, %v", len(messages), err)
	}
	unacknowledged := func() int {
		t.Helper()
		info, err := consumer.ConsumerInfo()
		if err != nil {
			t.Fatal(err)
		}
		return info.NumAckPending
	}
	jetStreamDeliveryHandler(stopping)(t.Context(), messages[0])
	coreNATSDeliveryHandler(stopping)(&natsgo.Msg{Subject: forged.subject, Data: []byte(forged.data)})
	if lines, open := forgedRefusals(h, forged.subject), unacknowledged(); lines != 0 || open != 1 {
		t.Fatalf("a listener whose stop waits for no more deliveries refused the frame %d times and left %d unacknowledged, want 0 and 1", lines, open)
	}
	jetStreamDeliveryHandler(next)(t.Context(), messages[0])
	testwait.Eventually(t, "the next listener to acknowledge the forged frame", func() bool { return unacknowledged() == 0 })
	if lines := forgedRefusals(h, forged.subject); lines != 1 {
		t.Fatalf("the next listener refused the frame %d times, want 1", lines)
	}
}

func TestTheSocketEndsTheNoticeOfAForgedMessageThatNoCutReads(t *testing.T) {
	t.Parallel()
	h := newListenerDeliveryHarness(t)
	const reader = "ses_door_notice"
	subject := contracts.AgentSubject("INFRA", reader)
	event := `{"type":"comment.created","issue_key":"INFRA-1","actor":{"kind":"user","id":"alice"},"payload":{"id":"c-1","body":"one","Body":"two"}}`
	forged := `{"topic":"notifications.role.INFRA.reviewer","source":"dispatch","payload":` + mustJSONString(t, event) + `}`
	ack, err := h.client.JS().Publish(subject, []byte(forged))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := h.client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	header := bus.RelayFrameHeader(subject, ack.Sequence, stream, 1, time.Now(), false, bus.RelayGapRetention)
	header[bus.RelayHeaderProjects] = []string{"INFRA"}
	socket := &relaySocket{session: reader, sockets: &relaySockets{client: h.client}}
	verdict, err := socket.noticeVerdict(&natsgo.Msg{Header: header, Data: []byte(`{"source":"envoy","dedupe_key":"envoy.notice.too_large.test"}`)}, subject)
	if verdict.action != frameEnd || verdict.reason != copyrules.ForgedTopic || err != nil {
		t.Fatalf("notice-original stored-frame door: action %d, reason %q, %v; want the notice of a forged message ended, not held", verdict.action, verdict.reason, err)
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
			logged := forgedRefusals(h, forged.subject)
			judged := judge(forged.subject, []byte(forged.data))
			if judged.step != keptCopyEnd || judged.item.EventID != "" || judged.report == nil {
				t.Fatalf("kept-reader stored-frame door: step %d, event %q; want the frame ended unread", judged.step, judged.item.EventID)
			}
			judged.report()
			if lines := forgedRefusals(h, forged.subject) - logged; lines != 1 {
				t.Fatalf("kept-reader stored-frame door: logged %d refusals of the frame on %s, want one", lines, forged.subject)
			}
		})
	}
}

func TestADoubledTopicWakesNoSessionThatTheSubjectDoesNotAddress(t *testing.T) {
	t.Parallel()
	const addressed, other = "ses_doubled_addressed", "ses_doubled_other"
	const team, otherTeam, push = "notifications.team.doubled-a", "notifications.team.doubled-b", "notifications.github.acme.private.push"
	otherAgent := contracts.AgentSubject(contracts.NoProject, other)
	for _, row := range []struct {
		name, subject, doubled, wake string
		refusals, wakes              int
	}{
		{"team_names_team", team, otherTeam, wakeKindFollowed, 1, 0},
		{"team_names_session", team, otherAgent, wakeKindAgent, 1, 0},
		{"publisher_names_team", push, otherTeam, wakeKindFollowed, 0, 1},
		{"publisher_names_session", push, otherAgent, wakeKindAgent, 0, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newListenerDeliveryHarness(t)
			followStopped(t, h, addressed, row.subject)
			followStopped(t, h, other, otherTeam)
			handler := durableTestHandler(t, wireTestRoleForwarder(t, h.config))
			hand := func(subject string, data []byte) {
				t.Helper()
				ack, err := h.client.JS().Publish(subject, data)
				if err != nil {
					t.Fatal(err)
				}
				handFollowedMessage(t, h.client, handler, ack.Sequence)
			}
			hand(row.subject, withKeyAfter(t, listenerTestEnvelope(row.subject, "doubled-topic"), "Topic", row.doubled))
			if woken := len(storedWakeCopies(t, h.client, row.wake, other)); woken != 0 {
				t.Fatalf("doubled topic: a message stored on %s woke %s, which its second topic key names", row.subject, other)
			}
			if woken, refused := len(storedWakeCopies(t, h.client, wakeKindFollowed, addressed)), forgedRefusals(h, row.subject); woken != row.wakes || refused != row.refusals {
				t.Errorf("a message stored on %s with a doubled topic woke its follower %d times and was refused %d times, want %d and %d", row.subject, woken, refused, row.wakes, row.refusals)
			}
			hand(row.doubled, marshalListenerEnvelope(t, listenerTestEnvelope(row.doubled, "genuine-topic")))
			if len(storedWakeCopies(t, h.client, row.wake, other)) == 0 {
				t.Fatalf("UNKNOWN: a genuine message on %s did not wake %s either", row.doubled, other)
			}
		})
	}
}

func TestADoubledFieldOnARolesSubjectReachesNoRole(t *testing.T) {
	t.Parallel()
	const own, other, holder = "doubled-own", "doubled-other", "ses_doubled_holder"
	for _, row := range []struct{ name, key, value string }{
		{"topic", "Topic", contracts.RoleTopicPrefix + other},
		{"role", "Role", other},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newListenerDeliveryHarness(t)
			cfg := wireTestRoleForwarder(t, h.config)
			claimRoleWith(t, h, holder, own, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+own, "doubled-role")
			hand := func(data []byte) int {
				coreNATSDeliveryHandler(cfg)(&natsgo.Msg{Subject: item.Topic, Data: data})
				cfg.roleForwards.settled(t)
				return len(storedEnvelopes(t, h.client, contracts.LegacyAgentSubject(holder)))
			}
			if copies, refused := hand(withKeyAfter(t, item, row.key, row.value)), forgedRefusals(h, item.Topic); copies != 0 || refused != 1 {
				t.Fatalf("a role message with a doubled %s was forwarded %d times and refused %d times, want 0 and 1", row.name, copies, refused)
			}
			assertNothingKept(t, h.client, own)
			assertNothingKept(t, h.client, other)
			if copies := hand(marshalListenerEnvelope(t, item)); copies != 1 {
				t.Fatalf("UNKNOWN: the genuine message was forwarded %d times, want 1", copies)
			}
		})
	}
}

func TestTheReadersBehindTheDoorTakeExactKeys(t *testing.T) {
	t.Parallel()
	own, push := contracts.LegacyAgentSubject("ses_exact"), "notifications.github.acme.private.push"
	item := listenerTestEnvelope(own, "exact")
	item.SourceSession = "ses_exact_sender"
	t.Run("the stored copy of a duplicate send", func(t *testing.T) {
		reader := &standInReader{stored: &bus.StoredMessage{Subject: own, Sequence: 7, Data: withKeyAfter(t, item, "Dedupe_Key", "another")}}
		if held, _, err := storedCopy(t.Context(), reader, own, item, 7); err != nil || held.DedupeKey != item.DedupeKey {
			t.Errorf("the stored copy reads as key %q, %v; want %q", held.DedupeKey, err, item.DedupeKey)
		}
	})
	t.Run("the notice of a message too large", func(t *testing.T) {
		notice := newTooLargeMessage(bus.SessionMessage{Subject: own, Data: withKeyAfter(t, item, "Source_Session", "ses_exact_other")}, "stream", 0, 0, 0)
		if notice.held.sourceSession != item.SourceSession {
			t.Errorf("the notice names the sender %q, want %q", notice.held.sourceSession, item.SourceSession)
		}
	})
	t.Run("the scope of a relayed copy", func(t *testing.T) {
		copied := item
		copied.Topic = push
		if scopeDecides(bus.SessionMessage{Subject: own, Data: marshalListenerEnvelope(t, copied)}, push) {
			t.Fatal("UNKNOWN: the scope decides for a copy whose topic names the scope's repository, so a doubled topic changes nothing")
		}
		if scopeDecides(bus.SessionMessage{Subject: own, Data: withKeyAfter(t, copied, "Topic", own)}, push) {
			t.Errorf("a copy with the topic %s and a second topic key is judged as one that names no repository", push)
		}
	})
}

func TestAHeldHandoverFindsNoMailInAForgedStoredFrame(t *testing.T) {
	t.Parallel()
	const role, previous, successor = "INFRA.reviewer", "ses_door_handover", "ses_door_successor"
	h := newListenerDeliveryHarness(t)
	countHandoversPending(&h.config, h.metrics)
	stored := 0
	for _, forged := range doorForgedFrames(previous) {
		if forged.subject != contracts.AgentSubject("INFRA", previous) {
			continue
		}
		stored++
		if _, err := h.client.JS().Publish(forged.subject, []byte(forged.data)); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: now.UnixMilli()}
	check := func() int {
		t.Helper()
		if err := handoverPending(testwait.Context(t), h.config, record, successor, now, now.Add(time.Hour)); err != nil {
			t.Fatalf("hold the handover: %v", err)
		}
		return len(handoverPendingRecords(t, h.logs.String()))
	}
	if found := check(); stored == 0 || found != 0 || handoversPendingOn(t, h) != 0 {
		t.Fatalf("held-handover stored-frame door: %d forged frames raised %d alerts for mail and counted %d, want none", stored, found, handoversPendingOn(t, h))
	}
	assertNothingKept(t, h.client, role)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "door-handover-control")
	if _, err := h.client.JS().Publish(contracts.LegacyAgentSubject(previous), marshalListenerEnvelope(t, item)); err != nil {
		t.Fatal(err)
	}
	if found := check(); found != 1 {
		t.Fatalf("UNKNOWN: the genuine role message raised %d alerts for mail, want 1", found)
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
					rig.relays.setOwned(endlessTerm())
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
	requireNoWake(t, newTestWakeReporter(t, rig.harness.client), rig.wakes, wakeKindAgent, target)
	if !strings.Contains(rig.harness.logs.String(), `"reason":"forged_topic"`) {
		t.Fatalf("durable-hold stored-frame door: no forged_topic refusal in %s", rig.harness.logs.String())
	}
}

func TestAPreUpgradeExpiryRecordWaitsForASyncedPrivateList(t *testing.T) {
	t.Parallel()
	rules := newRulesBothWays(t, "ses_pre_upgrade")
	list := newPrivateProjects(nil, logging.New("test"))
	list.recordAbsent(errPrivateProjectsUnsynced, list.now())
	if state := list.visibilityList().State; state != visible.ListAbsent {
		t.Fatalf("UNKNOWN: the list has state %d, not that none was ever written", state)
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

func probeForgedFrame(t *testing.T, rig *sessionConsumerRig, reader, subject, data string) relayOutcome {
	t.Helper()
	rig.subscribe(t, consumerRegistration(reader, "epoch-1", "notifications.team.a"))
	m := &sessionRelays{ctx: t.Context(), cfg: rig.harness.config, delivery: rig.deps.consumers, registry: rig.harness.registry,
		sessions: rig.harness.sessions, machineID: "test-machine", logger: rig.harness.config.logger,
		privateWithheld: newPrivateWithheldCounter(metrics.New()), term: endlessTerm()}
	m.owned.Store(true)
	info, err := rig.consumers.Info(t.Context(), reader)
	if err != nil {
		t.Fatal(err)
	}
	filter, err := m.probedFilter(t.Context(), reader)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := rig.harness.client.JS().Publish(subject, []byte(data))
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
	select {
	case frame := <-standIn.frames:
		t.Errorf("the forged pause probe delivered %+v", frame)
	default:
	}
	return outcome
}

func TestThePauseProbeRefusesForgedStoredFrames(t *testing.T) {
	t.Parallel()
	const reader = "ses_door_probe"
	for _, forged := range doorForgedFrames(reader) {
		t.Run(forged.name, func(t *testing.T) {
			rig := newSessionConsumerRig(t)
			outcome := probeForgedFrame(t, rig, reader, forged.subject, forged.data)
			if outcome != relayRewind || !strings.Contains(rig.harness.logs.String(), `"reason":"forged_topic"`) {
				t.Fatalf("pause-probe stored-frame door: outcome %d, logs %s; want a counted forged_topic refusal", outcome, rig.harness.logs.String())
			}
		})
	}
}

func TestThePauseProbeLeavesTheReportToTheSourceRuleThatRefusesFirst(t *testing.T) {
	t.Parallel()
	const reader = "ses_door_probe_source"
	for _, forged := range doorForgedFrames(reader) {
		t.Run(forged.name, func(t *testing.T) {
			url := testnats.URL(t)
			rig := newSessionConsumerRigOn(t, sourceRuleClient(t, url, true, heldClient(t)...), url)
			outcome := probeForgedFrame(t, rig, reader, forged.subject, strings.Replace(forged.data, `"source":"agent"`, `"source":"dispatch"`, 1))
			if got := forgedRefusals(rig.harness, forged.subject); outcome != relayRewind || got != 0 {
				t.Fatalf("the pause probe of a message that both checks refuse: outcome %d and %d reports of its topic, want a rewind and none", outcome, got)
			}
		})
	}
}
