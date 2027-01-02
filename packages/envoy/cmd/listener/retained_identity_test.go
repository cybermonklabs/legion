package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const retainedIdentityRole = "legion-infra-retained"

type retainedIdentityCase struct {
	name   string
	change func(map[string]any)
}

var retainedIdentityCases = []retainedIdentityCase{
	{"absent key", func(f map[string]any) { delete(f, "dedupe_key") }},
	{"empty key", func(f map[string]any) { f["dedupe_key"] = "" }},
	{"number key", func(f map[string]any) { f["dedupe_key"] = 7 }},
	{"prefix only", func(f map[string]any) { f["dedupe_key"] = contracts.RoleForwardDedupePrefix }},
	{"storage prefix key", func(f map[string]any) { f["dedupe_key"] = contracts.RoleForwardDedupePrefix + "envoy.storage.v1.mine" }},
	{"canonical storage prefix key", func(f map[string]any) {
		f["dedupe_key"] = contracts.RoleForwardDedupePrefix + "envoy.storage.v1." + strings.Repeat("a", 64)
	}},
	{"wrong project topic", func(f map[string]any) { f["topic"] = contracts.RoleTopicPrefix + "OTHER." + retainedIdentityRole }},
	{"wrong project mark", func(f map[string]any) {
		f["topic"], f["role"] = contracts.LegacyAgentSubject("ses_retained_previous"), "OTHER."+retainedIdentityRole
	}},
	{"ordinary control", func(map[string]any) {}},
}

func retainedIdentityClient(t *testing.T, uri string, keyed bool) *bus.Client {
	t.Helper()
	env := func(string) (string, bool) { return "", false }
	if keyed {
		env = keyedProofEnvironment(t)
	}
	return setupPublishTestClientOn(t, uri, bus.WithEnvironment(env))
}

func retainedIdentityGateOnClient(t *testing.T, uri string, keyed bool) *bus.Client {
	t.Helper()
	provisionOriginSizeNoticeStream(t, uri)
	env := func(string) (string, bool) { return "", false }
	if keyed {
		env = keyedProofEnvironment(t)
	}
	gated := func(key string) (string, bool) {
		if key == bus.ControllerDeliveryGateEnvVar {
			return "on", true
		}
		return env(key)
	}
	return setupPublishTestClientOn(t, uri, append(originSizeAdmissionOptions(), bus.WithEnvironment(gated))...)
}

func retainedIdentityFrame(t *testing.T, sender string, change func(map[string]any)) (contracts.Envelope, []byte) {
	t.Helper()
	item := contracts.MessageEnvelope(contracts.Message{Source: "agent", SourceSession: sender, Text: "retained frame"}, contracts.RoleTopicPrefix+retainedIdentityRole, "publish.retained")
	forward := (roleForward{item: item, sessionID: "ses_retained_previous"}).forwarded()
	fields := map[string]any{}
	if err := json.Unmarshal(marshalListenerEnvelope(t, forward), &fields); err != nil {
		t.Fatal(err)
	}
	change(fields)
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return item, data
}

func requireRetainedEvents(t *testing.T, client *bus.Client, subject string, events ...string) {
	t.Helper()
	frames := storedEnvelopes(t, client, subject)
	if len(frames) != len(events) {
		t.Fatalf("%s holds %d frames, want %d: %+v", subject, len(frames), len(events), frames)
	}
	for index, event := range events {
		if frames[index].item.EventID != event {
			t.Fatalf("frame %d on %s is %s, want %s", index, subject, frames[index].item.EventID, event)
		}
	}
}

func TestRetainedFramesKeepLegacyDeliveryThroughTakeoverAndRelay(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		for _, route := range []string{"takeover", "handover", "relay"} {
			for _, row := range retainedIdentityCases {
				t.Run(fmt.Sprintf("keyed=%t/%s/%s", keyed, route, row.name), func(t *testing.T) {
					t.Parallel()
					uri := testnats.URL(t)
					client := retainedIdentityClient(t, uri, keyed)
					const previous, holder, sender = "ses_retained_previous", "ses_retained_holder", "ses_retained_sender"
					ctx := testwait.Context(t)
					var rig *relayRig
					var stand *sessionStandIn
					harness := newListenerDeliveryHarnessOn(t, client)
					if route == "relay" {
						rig = relayRigOver(t, newSessionConsumerRigOnHarness(t, harness, uri, uri, nil, nil), uri, relayPauseFirst, relayPauseMax, nil)
						rig.relays.setOwned(endlessTerm())
						stand = startSessionStandIn(t, uri, previous, answerDone)
						rig.subscribe(t, consumerRegistration(previous, "epoch-1"))
					}
					claimRoleFor(t, harness.registry, harness.sessions, holder, retainedIdentityRole, nil)
					if route == "handover" {
						harness.config.known = openKnownSessionsOn(t, client.Conn, time.Now)
						registerScoped(t, harness.config.known, "person:ada@example.com", nil, previous, holder)
					}
					first, data := retainedIdentityFrame(t, sender, row.change)
					subject := contracts.LegacyAgentSubject(previous)
					ack, err := client.JS().PublishMsg(&natsgo.Msg{Subject: subject, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: {"retained-first"}}}, natsgo.Context(ctx))
					if err != nil {
						t.Fatal(err)
					}
					next := contracts.MessageEnvelope(contracts.Message{Source: "agent", SourceSession: sender, Text: "following mail"}, contracts.RoleTopicPrefix+retainedIdentityRole, "publish.following")
					forward := (roleForward{item: next, sessionID: previous}).forwarded()
					last, err := client.PublishStoredAck(ctx, subject, forward, bus.KeyedMsgID(forward, subject))
					if err != nil {
						t.Fatal(err)
					}
					if route == "relay" {
						marker, _ := rig.storeEvent(t, subject)
						if got := stand.receive(t, 1)[0]; got.item.EventID != marker.EventID {
							t.Fatalf("the previous holder received role mail instead of the following direct frame: %+v", got.item)
						}
						awaitAcked(t, rig.consumers, previous, last.Sequence)
					} else {
						record := bus.TakeoverRecord{Role: retainedIdentityRole, Previous: previous, ClaimedAt: harness.config.now().UnixMilli(), Next: ack.Sequence, FloorMissed: true}
						recordSubject := bus.TakeoverSubject(retainedIdentityRole, previous, "retained-proof")
						if route == "handover" {
							recordSubject = bus.HandoverSubject(retainedIdentityRole, previous, holder)
						}
						if err := client.WriteTakeoverRecord(ctx, recordSubject, record); err != nil {
							t.Fatal(err)
						}
						records, err := client.TakeoverRecords(ctx, retainedIdentityRole)
						if err != nil || len(records) != 1 {
							t.Fatalf("read the takeover cursor: %+v, %v", records, err)
						}
						result, err := runTakeoverPass(ctx, harness.config, records[0])
						if err != nil || result.record.Record.Next <= last.Sequence {
							t.Fatalf("retained input held the following mail: %+v, %v", result.record.Record, err)
						}
					}
					requireRetainedEvents(t, client, bus.KeptRoleSubject(retainedIdentityRole), first.EventID, next.EventID)
					if route == "relay" {
						testwait.Until(t, "the relay's kept-lane drain to deliver both frames to the holder", func() (error, bool) {
							if err := drainKeptRole(ctx, harness.config, retainedIdentityRole, time.Now); err != nil {
								return err, false
							}
							frames, err := readStored(ctx, client, contracts.LegacyAgentSubject(holder))
							return err, err == nil && len(frames) >= 2
						})
					} else if err := drainKeptRole(ctx, harness.config, retainedIdentityRole, time.Now); err != nil {
						t.Fatal(err)
					}
					requireRetainedEvents(t, client, contracts.LegacyAgentSubject(holder), first.EventID, next.EventID)
					if letters := sentTo(t, client, sender); len(letters) != 0 {
						t.Fatalf("compatibility mail was ended instead of delivered: %+v", letters)
					}
				})
			}
		}
	}
}

func TestRetainedIdentityRefusalReportsBeforeTakeoverAdvances(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		for _, source := range []string{"agent", "dispatch", "no sender"} {
			t.Run(fmt.Sprintf("keyed=%t/%s", keyed, source), func(t *testing.T) {
				t.Parallel()
				client := retainedIdentityGateOnClient(t, testnats.URL(t), keyed)
				harness := newListenerDeliveryHarnessOn(t, client)
				cfg := harness.config
				enableOriginSizeNoticeAdmission(t, &cfg, client)
				ctx := testwait.Context(t)
				const previous, holder, sender = "ses_identity_previous", "ses_identity_holder", "ses_identity_sender"
				item := contracts.MessageEnvelope(contracts.Message{Source: "agent", SourceSession: sender, Text: "refused coordinates"}, contracts.RoleTopicPrefix+retainedIdentityRole, "publish.refused")
				if source == "dispatch" {
					item.Source, item.ControllerDelivery = source, contracts.ControllerDeliveryDeliberate
				}
				if source == "no sender" {
					item.SourceSession = ""
				}
				subject := contracts.LegacyAgentSubject(previous)
				first := (roleForward{item: item, sessionID: previous}).forwarded()
				ack, err := client.PublishStoredAck(ctx, subject, first, bus.KeyedMsgID(first, subject))
				if err != nil {
					t.Fatal(err)
				}
				next := item
				next.EventID, next.DedupeKey = item.EventID+"-next", "publish.next"
				forward := (roleForward{item: next, sessionID: previous}).forwarded()
				last, err := client.PublishStoredAck(ctx, subject, forward, bus.KeyedMsgID(forward, subject))
				if err != nil {
					t.Fatal(err)
				}
				publish := cfg.keepPublish
				cfg.keepPublish = func(ctx context.Context, subject string, copy contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
					if copy.EventID == item.EventID {
						return bus.StoredAck{}, bus.ErrInvalidKeptIdentity
					}
					return publish(ctx, subject, copy, msgID, keep)
				}
				claimRoleFor(t, harness.registry, harness.sessions, holder, retainedIdentityRole, nil)
				if err := client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(retainedIdentityRole, previous, "refused-proof"), bus.TakeoverRecord{Role: retainedIdentityRole, Previous: previous, ClaimedAt: cfg.now().UnixMilli(), Next: ack.Sequence, FloorMissed: true}); err != nil {
					t.Fatal(err)
				}
				records, err := client.TakeoverRecords(ctx, retainedIdentityRole)
				if err != nil || len(records) != 1 {
					t.Fatalf("read the takeover cursor: %+v, %v", records, err)
				}
				reportFailure := errors.New("sender report unavailable")
				cfg.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error { return reportFailure }
				automatic := cfg.publishAutomaticEnvelope
				cfg.publishAutomatic = func(ctx context.Context, session, subject string, notice contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
					if notice.Source == "envoy" && notice.SourceEventID == first.EventID {
						return bus.StoredAck{}, reportFailure
					}
					return automatic(ctx, session, subject, notice, msgID, keep)
				}
				result, err := runTakeoverPass(ctx, cfg, records[0])
				if source == "agent" {
					if !errors.Is(err, reportFailure) {
						t.Fatalf("the report failure did not retain the frame: %v", err)
					}
					records, err = client.TakeoverRecords(ctx, retainedIdentityRole)
					if err != nil || len(records) != 1 || records[0].Record.Next != ack.Sequence {
						t.Fatalf("failed reporting advanced the cursor: %+v, %v", records, err)
					}
					cfg.publishDeadLetter = client.PublishOwnNotice
					cfg.publishAutomatic = nil
					result, err = runTakeoverPass(ctx, cfg, records[0])
				}
				if err != nil || result.record.Record.Next <= last.Sequence {
					t.Fatalf("completed identity disposition held following mail: %+v, %v", result.record.Record, err)
				}
				if err := drainKeptRole(ctx, cfg, retainedIdentityRole, time.Now); err != nil {
					t.Fatal(err)
				}
				requireRetainedEvents(t, client, contracts.LegacyAgentSubject(holder), next.EventID)
				letters := sentTo(t, client, sender)
				if source == "agent" {
					if len(letters) != 1 || letters[0].SourceEventID != item.EventID || !strings.Contains(letters[0].Payload, "identity") || strings.Contains(letters[0].PayloadSummary+letters[0].Payload, "too large") {
						t.Fatalf("identity refusal has an inaccurate sender report: %+v", letters)
					}
					requireLetterText(t, letters[0], letterText{hides: []string{previous, holder}, role: true, received: true})
				} else if len(letters) != 0 {
					t.Fatalf("a publisher or source-less frame gained a sender report: %+v", letters)
				}
				if count, _ := bodySeriesValue(string(harness.metrics.Text("envoy_origin_copies_too_large_total")), `envoy_origin_copies_too_large_total{path="takeover"}`); count != 0 {
					t.Fatalf("identity refusal incremented the size metric: %v", count)
				}
				if lines := linesIn(harness.logs.String(), keptIdentityRefusedLine, map[string]any{"level": "ERROR", "event_id": item.EventID}); len(lines) != 1 {
					t.Fatalf("completed identity refusal has %d invariant error lines, want one", len(lines))
				}
			})
		}
	}
}

func TestRetainedIdentityRefusalKeepsRelayAckUntilSenderReportStores(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		t.Run(fmt.Sprintf("keyed=%t", keyed), func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			client := retainedIdentityGateOnClient(t, uri, keyed)
			harness := newListenerDeliveryHarnessOn(t, client)
			enableOriginSizeNoticeAdmission(t, &harness.config, client)
			const previous, holder, sender = "ses_identity_relay_previous", "ses_identity_relay_holder", "ses_identity_relay_sender"
			item := contracts.MessageEnvelope(contracts.Message{Source: "agent", SourceSession: sender, Text: "identity refusal"}, contracts.RoleTopicPrefix+retainedIdentityRole, "publish.relay-refused")
			failed := make(chan struct{}, 1)
			var reports atomic.Int32
			releaseReport := make(chan struct{})
			released := false
			t.Cleanup(func() {
				if !released {
					close(releaseReport)
				}
			})
			automatic := harness.config.publishAutomaticEnvelope
			harness.config.publishAutomatic = func(ctx context.Context, session, subject string, notice contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
				if notice.Source != "envoy" || notice.SourceEventID != item.EventID {
					return automatic(ctx, session, subject, notice, msgID, keep)
				}
				if reports.Add(1) == 1 {
					failed <- struct{}{}
					return bus.StoredAck{}, context.DeadlineExceeded
				}
				select {
				case <-ctx.Done():
					return bus.StoredAck{}, ctx.Err()
				case <-releaseReport:
					return automatic(ctx, session, subject, notice, msgID, keep)
				}
			}
			keepPublish := harness.config.keepPublish
			harness.config.keepPublish = func(ctx context.Context, subject string, copy contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
				if copy.EventID == item.EventID {
					return bus.StoredAck{}, bus.ErrInvalidKeptIdentity
				}
				return keepPublish(ctx, subject, copy, msgID, keep)
			}
			rig := relayRigOver(t, newSessionConsumerRigOnHarness(t, harness, uri, uri, nil, nil), uri, relayPauseFirst, relayPauseMax, nil)
			rig.relays.nakDelay = 20 * time.Millisecond
			rig.relays.setOwned(endlessTerm())
			stand := startSessionStandIn(t, uri, previous, answerDone)
			rig.subscribe(t, consumerRegistration(previous, "epoch-1"))
			claimRoleFor(t, harness.registry, harness.sessions, holder, retainedIdentityRole, nil)
			first := (roleForward{item: item, sessionID: previous}).forwarded()
			ack, err := client.PublishStoredAck(testwait.Context(t), contracts.LegacyAgentSubject(previous), first, bus.KeyedMsgID(first, contracts.LegacyAgentSubject(previous)))
			if err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the first sender report to fail", failed)
			testwait.Until(t, "the refused frame to remain unacknowledged while its report waits", func() (string, bool) {
				info, err := rig.consumers.Info(testwait.Context(t), previous)
				if err != nil {
					return err.Error(), false
				}
				return fmt.Sprintf("pending %d, ack floor %d", info.NumAckPending, info.AckFloor.Stream), info.NumAckPending == 1 && info.AckFloor.Stream < ack.Sequence
			})
			released = true
			close(releaseReport)
			marker, sequence := rig.storeEvent(t, contracts.LegacyAgentSubject(previous))
			if got := stand.receive(t, 1)[0]; got.item.EventID != marker.EventID {
				t.Fatalf("the relay delivered a refused role frame: %+v", got.item)
			}
			awaitAcked(t, rig.consumers, previous, sequence)
			letters := sentTo(t, client, sender)
			if len(letters) != 1 || letters[0].SourceEventID != item.EventID || !strings.Contains(letters[0].Payload, "identity") || reports.Load() < 2 {
				t.Fatalf("the retained sender report never stored: %+v, sends %d", letters, reports.Load())
			}
			if strings.Contains(letters[0].PayloadSummary+letters[0].Payload, "too large") {
				t.Fatalf("identity refusal was called a size failure: %s", letters[0].Payload)
			}
			requireLetterText(t, letters[0], letterText{hides: []string{previous, holder}, role: true, received: true})
			if !strings.Contains(letters[0].Payload, rolenotice.FormerHolder) {
				t.Fatalf("the role letter lost former-holder uncertainty: %s", letters[0].Payload)
			}
			if count, _ := bodySeriesValue(string(harness.metrics.Text("envoy_origin_copies_too_large_total")), `envoy_origin_copies_too_large_total{path="relay"}`); count != 0 {
				t.Fatalf("relay identity refusal incremented the size metric: %v", count)
			}
			if lines := linesIn(harness.logs.String(), keptIdentityRefusedLine, map[string]any{"level": "ERROR", "path": originCopyRelay, "event_id": item.EventID}); len(lines) == 0 {
				t.Fatal("completed relay identity refusal has no invariant error line")
			}
		})
	}
}

func TestPublisherEmptyKeysSurviveOrdinaryKeepsInBothModes(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		t.Run(fmt.Sprintf("keyed=%t", keyed), func(t *testing.T) {
			t.Parallel()
			client := retainedIdentityClient(t, testnats.URL(t), keyed)
			harness := newListenerDeliveryHarnessOn(t, client)
			ctx := testwait.Context(t)
			const role, holder = "empty-publisher-keep", "ses_empty_publisher_holder"
			item := contracts.MessageEnvelope(contracts.Message{Source: "github", Text: "empty publisher key"}, contracts.RoleTopicPrefix+role, "")
			if _, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); err != nil {
				t.Fatalf("the publisher's explicit empty key refused an ordinary keep: %v", err)
			}
			claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
			if err := drainKeptRole(ctx, harness.config, role, time.Now); err != nil {
				t.Fatal(err)
			}
			requireRetainedEvents(t, client, contracts.LegacyAgentSubject(holder), item.EventID)
		})
	}
}

func TestWithdrawalMarksClearTheForwardsReceiptFields(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		t.Run(fmt.Sprintf("keyed=%t", keyed), func(t *testing.T) {
			t.Parallel()
			client := retainedIdentityClient(t, testnats.URL(t), keyed)
			harness := newListenerDeliveryHarnessOn(t, client)
			ctx := testwait.Context(t)
			const role, previous, holder = "withdraw-receipt", "ses_withdraw_previous", "ses_withdraw_holder"
			claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
			item := contracts.MessageEnvelope(contracts.Message{Source: "agent", SourceSession: "ses_withdraw_sender", Text: "late forward"}, contracts.RoleTopicPrefix+role, "publish.withdraw")
			forward := (roleForward{item: item, sessionID: previous}).forwarded()
			ack, err := client.PublishStoredAck(ctx, contracts.LegacyAgentSubject(previous), forward, bus.KeyedMsgID(forward, contracts.LegacyAgentSubject(previous)))
			if err != nil {
				t.Fatal(err)
			}
			keep := bus.Keep{Receipts: true, Receipt: bus.KeptReceipt{ID: "envoy.receipt.late", Key: "late-key", Role: role, Project: "INFRA"}}
			withdrawn, err := withdrawLateForward(ctx, harness.config, role, previous, forward, ack.Sequence, keep)
			if err != nil || !withdrawn {
				t.Fatalf("the late forward was not withdrawn: %t, %v", withdrawn, err)
			}
			stored, err := client.LastStoredMessage(ctx, bus.KeptRoleSubject(role))
			if err != nil {
				t.Fatal(err)
			}
			raw, err := client.JS().GetMsg(bus.Stream, stored.Sequence, natsgo.Context(ctx))
			if err != nil {
				t.Fatal(err)
			}
			for _, header := range []string{bus.KeptReceiptIDHeader, bus.KeptReceiptKeyHeader, bus.KeptReceiptRoleHeader, bus.KeptReceiptProjectHeader} {
				if value := raw.Header.Get(header); value != "" {
					t.Errorf("the withdrawal retained unused receipt field %s: %q", header, value)
				}
			}
			if stored.Keep.Receipt != (bus.KeptReceipt{}) || !stored.Keep.Receipts {
				t.Fatalf("withdrawal changed the role's receipt request rather than clearing only owed fields: %+v", stored.Keep)
			}
		})
	}
}
