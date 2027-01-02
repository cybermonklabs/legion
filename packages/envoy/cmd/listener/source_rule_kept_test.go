package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestSourceRuleDrainEndsMissingHeadersBeforeForwarding(t *testing.T) {
	t.Parallel()
	withAndWithoutAMessageIDKey(t, testSourceRuleDrainEndsMissingHeadersBeforeForwarding)
}

func testSourceRuleDrainEndsMissingHeadersBeforeForwarding(t *testing.T, options ...bus.ConnectOption) {
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprint(on), func(t *testing.T) {
			t.Parallel()
			rig := sourceRuleRig(t, on, options...)
			const role, holder = "source-kept", "ses_source_kept"
			standIn := startSessionStandIn(t, rig.url, holder, answerDone)
			rig.register(t, holder, nil)
			sourceRuleClaim(t, rig.harness, holder, role)
			var refused []contracts.Envelope
			for _, row := range []struct{ source, origin string }{
				{"dispatch", "envoy.roles.v1.send.dispatch.caller"}, {"dispatch", ""}, {"github", ""},
			} {
				item := listenerTestEnvelope("notifications.role."+role, "dispatch-"+id.New())
				item.Source, item.SourceSession = row.source, ""
				if row.source == "dispatch" {
					item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
				}
				sourceRuleKeep(t, rig.harness.client, role, item, row.origin)
				if row.origin != "" || !on {
					if err := drainKeptRole(sourceRuleContext(t), rig.harness.config, role, time.Now); err != nil {
						t.Fatal(err)
					}
					if got := standIn.collect(t, 1, 10*time.Second)[0].item; got.EventID != item.EventID || got.Source != item.Source {
						t.Fatalf("received %+v, want %+v", got, item)
					}
				} else {
					refused = append(refused, item)
				}
			}
			ordinary := listenerTestEnvelope("notifications.role."+role, "ordinary-"+id.New())
			sourceRuleKeep(t, rig.harness.client, role, ordinary, ordinary.Topic)
			if err := drainKeptRole(sourceRuleContext(t), rig.harness.config, role, time.Now); err != nil {
				t.Fatal(err)
			}
			if got := standIn.collect(t, 1, 10*time.Second)[0].item; got.EventID != ordinary.EventID {
				t.Fatalf("received %s, want the copy behind the refusals %s", got.EventID, ordinary.EventID)
			}
			wantRefused := int64(0)
			wantNotices, wantForwards := 0, 4
			if on {
				wantRefused, wantNotices, wantForwards = 1, 1, 2
			}
			requireSourceRuleCount(t, rig.harness, "forged_source", "dispatch", wantRefused)
			if got := sourceRuleCountOn(t, rig.harness, "forged_source", "github", "drain"); got != wantRefused {
				t.Errorf("the drain counted %d refusals, want %d", got, wantRefused)
			}
			forwards := storedEnvelopes(t, rig.harness.client, contracts.LegacyAgentSubject(holder))
			if len(forwards) != wantForwards {
				t.Errorf("holder has %d stored forwards, want %d", len(forwards), wantForwards)
			}
			for _, item := range refused {
				if copiesOf(forwards, item.EventID) != 0 {
					t.Errorf("stored a refused forward of %s", item.EventID)
				}
				requireSourceRuleLog(t, rig.harness, "ERROR", holder, item.EventID, bus.KeptRoleSubject(role))
			}
			if got := len(storedEnvelopes(t, rig.harness.client, bus.KeptExpiredSubject(role))); got != wantNotices {
				t.Errorf("Dispatch has %d expiry notices, want %d", got, wantNotices)
			}
		})
	}
}

func TestSourceRuleAForgedCopyUnderAForwardsIDIsNoDelivery(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprint(on), func(t *testing.T) {
			t.Parallel()
			rig := sourceRuleRig(t, on)
			const role, holder = "source-walk", "ses_source_walk"
			startSessionStandIn(t, rig.url, holder, answerDone)
			rig.register(t, holder, nil)
			sourceRuleClaim(t, rig.harness, holder, role)
			item := listenerTestEnvelope("notifications.role."+role, "dispatch-"+id.New())
			item.Source, item.SourceSession, item.ControllerDelivery = "dispatch", "", contracts.ControllerDeliveryDeliberate
			agent := contracts.LegacyAgentSubject(holder)
			handed := roleForward{item: item, sessionID: holder}
			forged, err := rig.harness.client.JS().PublishMsg(&natsgo.Msg{Subject: agent, Data: marshalListenerEnvelope(t, handed.forwarded()), Header: natsgo.Header{natsgo.MsgIdHdr: {handed.msgID(agent)}}}, natsgo.Context(sourceRuleContext(t)))
			if err != nil || forged.Duplicate {
				t.Fatalf("UNKNOWN: plant the forged copy: %+v, %v; want it stored", forged, err)
			}
			sourceRuleStore(t, rig.harness.client, bus.KeptRoleSubject(role), item, "envoy.roles.v1.send.dispatch.caller")
			if err := drainKeptRole(sourceRuleContext(t), rig.harness.config, role, time.Now); err != nil {
				t.Fatal(err)
			}
			want := 1
			if on {
				want = 2
			}
			if got := copiesOf(storedEnvelopes(t, rig.harness.client, agent), item.EventID); got != want {
				t.Errorf("the holder has %d copies beside a forged one, want %d", got, want)
			}
			if _, _, err := readHoldersCopy(sourceRuleContext(t), rig.harness.config, holder, forged.Sequence); errors.Is(err, errStoredCopyRefused) != on {
				t.Errorf("the forged copy reads back as %v, want it refused: %t", err, on)
			}
		})
	}
}

func TestTheDrainAndTheJudgeOfADuplicateReadACopyAlike(t *testing.T) {
	t.Parallel()
	const role, holder = "read-alike", "ses_read_alike"
	url, lane, agent := testnats.URL(t), bus.KeptRoleSubject(role), contracts.LegacyAgentSubject(holder)
	item := passEnvelope(role, "agent", passSender, "own-key-"+id.New(), "a kept message")
	identity := keptRoleIdentity(role, item)
	clearID, keyedID := identity.LogicalID(), "envoy.storage.v1."+strings.Repeat("a", 64)
	whole := marshalListenerEnvelope(t, item)
	forged, named := item, item
	forged.Source, named.SourceSession = "dispatch", "github"
	frame := roleForward{item: item, sessionID: holder}.forwarded()
	frame.DedupeKey = callersForwardKey(item)
	key := strings.TrimPrefix(frame.DedupeKey, contracts.RoleForwardDedupePrefix)
	mark := takenCopyIdentity(role, key, 7)
	const never, unchecked, always = "never", "with the check off", "always"
	for _, row := range []struct {
		name, subject, msgID string
		data                 []byte
		copy                 *bus.KeptCopyIdentity
		reaches              string
		withdrawn            bool
	}{
		{"a whole copy", lane, clearID, whole, nil, always, false},
		{"a whole copy under a keyed id", lane, keyedID, whole, &identity, always, false},
		{"a whole copy on the role's keep-time lane", bus.KeptRoleForSubject(2*time.Hour, role), clearID, whole, nil, always, false},
		{"a copy under a keyed id without coordinates", lane, keyedID, whole, nil, never, false},
		{"no envelope", lane, clearID, undecodableCopy(t, item), nil, never, false},
		{"a copy on another subject", agent, clearID, whole, nil, never, false},
		{"a copy on another role's lane", bus.KeptRoleSubject(role + "-other"), clearID, whole, nil, never, false},
		{"a publisher's source", lane, clearID, marshalListenerEnvelope(t, forged), nil, unchecked, false},
		{"a publisher's name for its sender", lane, clearID, marshalListenerEnvelope(t, named), nil, unchecked, false},
		{"two sources", lane, clearID, bytes.Replace(whole, []byte("{"), []byte(`{"source":"agent",`), 1), nil, unchecked, false},
		{"a withdrawal mark", lane, mark.LogicalID(), marshalListenerEnvelope(t, withdrawnFrame(frame, key, 7)), nil, always, true},
	} {
		for _, on := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/check=%t", row.name, on), func(t *testing.T) {
				t.Parallel()
				cfg := newListenerDeliveryHarnessOn(t, sourceRuleClient(t, url, on)).config
				stored := bus.StoredMessage{Subject: row.subject, Sequence: 9, MsgID: row.msgID, Data: row.data, Time: time.Now(), Keep: bus.Keep{Origin: item.Topic, Copy: row.copy}}
				if _, keepFor, kept := bus.ParseKeptRoleSubject(row.subject); kept && keepFor > 0 {
					stored.Keep.For, stored.Keep.Key = keepFor, item.DedupeKey
				}
				want := row.reaches == always || row.reaches == unchecked && !on
				if _, reaches := readKeptCopy(cfg, stored, role); reaches != want {
					t.Errorf("a writer that meets the copy as a duplicate lets it stand: %t, want %t", reaches, want)
				}
				drained := judgeKeptRoleCopy(cfg, role, holder, session.SessionEntry{}, stored, keptCopyClaim{}, time.Now, func(bus.MsgKey, string) bool { return false })
				if forwards := drained.step == keptCopyForward; forwards != (want && !row.withdrawn) {
					t.Errorf("the drain hands the copy over: %t (step %d), want %t", forwards, drained.step, want && !row.withdrawn)
				}
			})
		}
	}
}

func sourceRulePass(t *testing.T, rig *sizedRig, handover bool, role, previous, successor string) {
	t.Helper()
	if handover {
		rig.handOver(t, role, previous, successor)
		return
	}
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: rig.cfg.now().UnixMilli(), FloorMissed: true}
	subject := bus.TakeoverSubject(role, previous, id.New())
	if err := rig.harness.client.WriteTakeoverRecord(sourceRuleContext(t), subject, record); err != nil {
		t.Fatal(err)
	}
	runPassOfRecord(t, rig.harness.client, rig.cfg, role, subject)
}

func TestSourceRulePassesRefuseBeforeCopyAndSizeChecks(t *testing.T) {
	t.Parallel()
	for _, handover := range []bool{false, true} {
		for _, on := range []bool{false, true} {
			t.Run(fmt.Sprintf("handover=%t/on=%t", handover, on), func(t *testing.T) {
				t.Parallel()
				url := testnats.URL(t)
				client := sourceRuleClient(t, url, on, bus.WithMaxPayloadCap(sizedCap))
				harness := newListenerDeliveryHarnessOn(t, client)
				cfg := harness.config
				cfg.known = openKnownSessionsOn(t, client.Conn, time.Now)
				rig := &sizedRig{harness: harness, cfg: cfg, writer: setupPublishTestClientOn(t, url)}
				const previous, successor, role = "ses_source_previous", "ses_source_successor", "PP.source-handover"
				const written = "notifications.agent.PP." + previous
				for subject, size := range map[string]int{written: 20, contracts.LegacyAgentSubject(previous): sourceRuleTakenPayload(t, role, written)} {
					item := listenerTestEnvelope("notifications.role."+role, "forged-pass-"+id.New())
					item.SourceSession = ""
					item.Source, item.Payload, item.ControllerDelivery = "dispatch", strings.Repeat("x", size), contracts.ControllerDeliveryDeliberate
					rig.store(t, subject, item, item.DedupeKey, written)
				}
				ordinary := listenerTestEnvelope("notifications.role."+role, "ordinary-pass-"+id.New())
				rig.store(t, contracts.LegacyAgentSubject(previous), ordinary, ordinary.DedupeKey, ordinary.Topic)
				sourceRulePass(t, rig, handover, role, previous, successor)
				kept := storedEnvelopes(t, client, bus.KeptRoleSubject(role))
				want, door, count := 2, 1, int64(0)
				if on {
					want, door, count = 1, 0, 2
				}
				if len(kept) != want || copiesOf(kept, ordinary.EventID) != 1 {
					t.Errorf("kept %+v, want %d copies including ordinary mail", kept, want)
				}
				if got := forgedRefusals(harness, written); got != door {
					t.Errorf("the stored-frame door refused %d messages, want %d", got, door)
				}
				path := "takeover"
				if handover {
					path = "handover"
				}
				if got := sourceRuleCountOn(t, harness, "forged_source", "dispatch", path); got != count {
					t.Errorf("the %s pass counted %d refusals, want %d", path, got, count)
				}
				requireSourceRuleCount(t, harness, "topic_mismatch", "dispatch", 0)
				if on && strings.Contains(harness.logs.String(), originCopyTooLargeLine) {
					t.Error("forged copy was measured before its source was refused")
				}
			})
		}
	}
}

func TestSourceRuleUnsetKeepsExistingOutcomesOnEveryReader(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"relay", "core", "durable", "takeover", "handover", "drain"} {
		for _, source := range []string{"dispatch", "not-a-source", ""} {
			t.Run(path+"/"+source, func(t *testing.T) {
				t.Parallel()
				decodes := source == "dispatch"
				rig := sourceRuleRig(t, false)
				const sid, role = "ses_source_unset", "PP.source-unset"
				subject := "notifications.agent.PP." + sid
				item := listenerTestEnvelope(subject, "unset-"+path+"-"+id.New())
				item.Source = source
				item = sourceRuleDispatchMail(subject, item)
				if path == "durable" {
					cfg := callerKeyDurableConfig(t, rig.harness, sid)
					if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sid, MachineID: cfg.machineID, Dir: "/work/source-unset"}, nil); err != nil {
						t.Fatal(err)
					}
					if err := rig.harness.sessions.Put(sid, session.SessionEntry{MachineID: cfg.machineID}); err != nil {
						t.Fatal(err)
					}
					if err := rig.harness.sessions.Delete(sourceRuleContext(t), sid); err != nil {
						t.Fatal(err)
					}
					acks := watchHarnessAcks(t)
					run := startStoredDeliveryThrough(t, rig.harness, jetStreamDeliveryHandler(cfg), sid, subject, item, natsgo.Header{})
					delivery := uint64(1)
					if decodes {
						callerKeyAwaitHandoffs(t, rig.harness.client, sid, 1)
						delivery = 2
					}
					if answer := acks.answer(t, run.consumer, run.seq, delivery); !answer.acknowledged() {
						t.Fatalf("rule unset: durable answered %s, want ack", answer)
					}
					want := uint64(1)
					if !decodes {
						want = 0
					}
					if count, _ := handoffs(t, rig.harness.client, sid); count != want {
						t.Errorf("durable made %d handoffs, want %d", count, want)
					}
				} else {
					reader := startSessionStandIn(t, rig.url, sid, answerDone)
					rig.register(t, sid, nil)
					sourceRuleClaim(t, rig.harness, sid, role)
					switch path {
					case "relay":
						sourceRuleStore(t, rig.harness.client, subject, item, "")
						requireFrames(t, reader.collect(t, 1, 10*time.Second), item)
					case "core":
						item.Topic = contracts.RoleTopicPrefix + role
						rig.harness.coreHandler(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
						rig.harness.config.roleForwards.settled(t)
						if !decodes {
							if got := len(storedEnvelopes(t, rig.harness.client, contracts.LegacyAgentSubject(sid))); got != 0 {
								t.Fatalf("the undecodable message has %d forwards", got)
							}
						} else {
							requireFrames(t, reader.collect(t, 1, 10*time.Second), item)
						}
					case "drain":
						item.Topic = contracts.RoleTopicPrefix + role
						sourceRuleStore(t, rig.harness.client, bus.KeptRoleSubject(role), item, "")
						if err := drainKeptRole(sourceRuleContext(t), rig.harness.config, role, time.Now); err != nil {
							t.Fatal(err)
						}
						requireFrames(t, reader.collect(t, 1, 10*time.Second), item)
					case "takeover", "handover":
						const previous, successor = "ses_source_unset_previous", "ses_source_unset_successor"
						item.Topic = contracts.RoleTopicPrefix + role
						sourceRuleStore(t, rig.harness.client, contracts.LegacyAgentSubject(previous), item, "")
						cfg := rig.harness.config
						cfg.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
						pass := &sizedRig{harness: rig.harness, cfg: cfg, writer: rig.harness.client}
						sourceRulePass(t, pass, path == "handover", role, previous, successor)
						if got := copiesOf(storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)), item.EventID); got != 1 {
							t.Fatalf("kept %d copies, want one", got)
						}
					}
					sourceRuleMarker(t, rig, reader, sid)
				}
				requireSourceRuleCount(t, rig.harness, "forged_source", "dispatch", 0)
				requireSourceRuleCount(t, rig.harness, "forged_source", "other", 0)
			})
		}
	}
}

func TestSourceRulePendingHandoverFindsNoRefusedMail(t *testing.T) {
	t.Parallel()
	const previous, role = "ses_source_pending", "PP.source-pending"
	for _, on := range []bool{false, true} {
		for _, row := range []struct {
			name, subject, topic, source, origin string
			unread                               bool
		}{
			{"a forged source", contracts.AgentSubject("PP", previous), contracts.AgentSubject("PP", previous), "dispatch", "", !on},
			{"a session's message", contracts.AgentSubject("PP", previous), contracts.AgentSubject("PP", previous), "agent", "", true},
			{"Dispatch's hand-over", contracts.LegacyAgentSubject(previous), contracts.RoleTopicPrefix + role, "dispatch", passDispatchSends, true},
		} {
			t.Run(fmt.Sprintf("%t/%s", on, row.name), func(t *testing.T) {
				t.Parallel()
				harness := newListenerDeliveryHarnessOn(t, sourceRuleClient(t, testnats.URL(t), on))
				item := listenerTestEnvelope(row.topic, "pending-"+id.New())
				item.Source = row.source
				sourceRuleStore(t, harness.client, row.subject, item, row.origin)
				unread, err := handoverUnread(sourceRuleContext(t), harness.config, bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: time.Now().UnixMilli()})
				if err != nil || unread != row.unread {
					t.Errorf("the check for unread mail answered %t, %v; want %t", unread, err, row.unread)
				}
			})
		}
	}
}

func TestSourceRuleEveryReaderRefusesTheSameStoredCopy(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarnessOn(t, sourceRuleClient(t, testnats.URL(t), true))
	const subject = "notifications.agent.PP.ses_source_twice"
	item := listenerTestEnvelope("notifications.role.PP.source-twice", "second-path-"+id.New())
	item.Source = "dispatch"
	data := marshalListenerEnvelope(t, item)
	for _, durableFirst := range []bool{false, true} {
		runDurable := func() {
			jetStreamDeliveryHandler(harness.config)(t.Context(), &natsgo.Msg{Subject: subject, Data: data})
		}
		runRelay := func() {
			relays := &sessionRelays{cfg: harness.config, logger: harness.config.logger}
			acker := &countingAcker{}
			msg := bus.SessionMessage{Subject: subject, Data: data, SessionAcker: acker}
			verdict, taken := judgeRelayedFrame(t, relays, "ses_source_twice", msg)
			if verdict.action != frameDrop || verdict.reason != "forged_source" || taken.handled {
				t.Fatalf("second-path relay verdict %+v, taken %+v", verdict, taken)
			}
			if !relays.acknowledgeWithheld("ses_source_twice", bus.Stream, msg, verdict) || acker.acks.Load() != 1 {
				t.Fatal("the relay did not acknowledge its own refused copy")
			}
		}
		if durableFirst {
			runDurable()
			runRelay()
		} else {
			runRelay()
			runDurable()
		}
	}
	requireSourceRuleCount(t, harness, "forged_source", "dispatch", 4)
	requireSourceRuleCount(t, harness, topicMismatchReason, "dispatch", 0)
	if got := forgedRefusals(harness, subject); got != 0 {
		t.Errorf("the stored-frame door reported %d refusals of a copy that the source rule refused, want none", got)
	}
}
