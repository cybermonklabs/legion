package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestMandatoryKeptMetadataCannotLeaveATakeoverStalledAtThePayloadLimit(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, "max_payload: 8192\n", []string{"-js"}, true)
	reader := setupPublishTestClientOn(t, uri)
	harness := newListenerDeliveryHarnessOn(t, reader)
	writer := keyedReaderWriter(t, uri)
	cfg := harness.config
	cfg.keepPublish = writer.PublishStoredAckKeptFor
	ctx := testwait.Context(t)
	const role, previous, successor = "metadata-size-role", "ses_metadata_previous", "ses_metadata_successor"
	item := contracts.MessageEnvelope(contracts.Message{Source: "agent", SourceSession: "ses_metadata_sender", Text: "small"}, contracts.RoleTopicPrefix+role, "publish.metadata-size")
	forward := (roleForward{item: item, sessionID: previous}).forwarded()
	subject := contracts.LegacyAgentSubject(previous)
	ack, err := writer.PublishStoredAck(ctx, subject, forward, bus.KeyedMsgID(forward, subject))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := keepTakenRoleFrame(ctx, cfg, originCopyTakeover, role, forward, ack.Sequence, bus.Keep{}); err != nil {
		t.Fatal(err)
	}
	forward.EventID += "-large"
	forward.DedupeKey += "-large"
	prospective := forward
	prospective.DedupeKey = bus.TakenFrameDedupeKey(strings.TrimPrefix(forward.DedupeKey, contracts.RoleForwardDedupePrefix), forward.Source, ack.Sequence+2)
	prospective.HolderEpoch = nil
	prospective.Payload = "p"
	required := natsgo.Header{
		natsgo.MsgIdHdr:     {"envoy.storage.v1." + strings.Repeat("a", 64)},
		bus.KeptSinceHeader: {"9223372036854775807"},
	}
	room := int(writer.PayloadLimit()) - len(marshalListenerEnvelope(t, prospective)) - bus.MessageBytes(&natsgo.Msg{Header: required}) - 8
	if room <= 0 {
		t.Fatal("the calibration copy leaves no payload room")
	}
	forward.Payload = strings.Repeat("p", room+1)
	logical := bus.KeyedMsgID(forward, subject)
	if err := roleCopyAdmissionTooLarge(writer, role, forward, bus.Keep{}); !errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("new keyed admission does not reserve predictable copy bytes: %v", err)
	}
	large, err := writer.PublishStoredAck(ctx, subject, forward, logical)
	if err != nil {
		t.Fatalf("general storage refused already accepted mail for a hypothetical copy: %v", err)
	}
	next := item
	next.EventID, next.DedupeKey = item.EventID+"-next", item.DedupeKey+"-next"
	nextForward := (roleForward{item: next, sessionID: previous}).forwarded()
	nextAck, err := writer.PublishStoredAck(ctx, subject, nextForward, bus.KeyedMsgID(nextForward, subject))
	if err != nil {
		t.Fatal(err)
	}
	claimRoleFor(t, harness.registry, harness.sessions, successor, role, nil)
	recordSubject := bus.TakeoverSubject(role, previous, "size-proof")
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: cfg.now().UnixMilli(), Next: large.Sequence, FloorMissed: true}
	if err := reader.WriteTakeoverRecord(ctx, recordSubject, record); err != nil {
		t.Fatal(err)
	}
	records, err := reader.TakeoverRecords(ctx, role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the real pass cursor: %+v, %v", records, err)
	}
	stored := records[0]
	reportFailure := errors.New("report transport unavailable")
	cfg.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error { return reportFailure }
	_, err = runTakeoverPass(ctx, cfg, stored)
	if !errors.Is(err, reportFailure) {
		t.Fatalf("a failed report did not hold the pass: %v", err)
	}
	records, err = reader.TakeoverRecords(ctx, role)
	if err != nil || len(records) != 1 || records[0].Record.Next != large.Sequence {
		t.Fatalf("failed reporting advanced past the retained frame: %+v, %v", records, err)
	}
	callerKeyCount(t, reader, contracts.LegacyAgentSubject(item.SourceSession), 0)
	cfg.publishDeadLetter = writer.PublishOwnNotice
	result, err := runTakeoverPass(ctx, cfg, records[0])
	if err != nil || result.record.Record.Next <= nextAck.Sequence {
		t.Fatalf("the actual pass did not continue through the fitting frame: %+v, %v", result.record.Record, err)
	}
	letters := storedEnvelopes(t, reader, contracts.LegacyAgentSubject(item.SourceSession))
	if len(letters) != 1 || letters[0].item.SourceEventID != forward.EventID || !strings.Contains(letters[0].item.Payload, "metadata") {
		t.Fatalf("sender was not told the actual copy-size refusal: %+v", letters)
	}
	requireOriginLetter(t, letters[0].item, "role "+role, letterText{hides: []string{previous, successor}, role: true, received: true})
	if err := drainKeptRole(ctx, cfg, role, time.Now); err != nil {
		t.Fatal(err)
	}
	frames := storedEnvelopes(t, reader, contracts.LegacyAgentSubject(successor))
	if len(frames) != 2 {
		t.Fatalf("following fitting frame never reached its consumer: %+v", frames)
	}
	for _, frame := range frames {
		if frame.item.EventID == forward.EventID {
			t.Fatal("the refused retained frame was delivered without required metadata")
		}
	}
	found := false
	for _, frame := range frames {
		found = found || frame.item.EventID == next.EventID
	}
	if !found {
		t.Fatal("the following fitting frame is missing")
	}
}

func TestKeptKeysKeepLegacyDeliveryWithWhitespaceInBothModes(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		for _, takeover := range []bool{false, true} {
			for _, key := range []string{"line\nbreak", " leading-space"} {
				name := "clear/ordinary/"
				if keyed {
					name = "keyed/ordinary/"
				}
				if takeover {
					name = strings.Replace(name, "ordinary", "takeover", 1)
				}
				if key[0] == ' ' {
					name += "leading-space"
				} else {
					name += "newline"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					uri := testnats.URL(t)
					reader := setupPublishTestClientOn(t, uri, bus.WithEnvironment(func(string) (string, bool) { return "", false }))
					writer := reader
					if keyed {
						writer = keyedReaderWriter(t, uri)
					}
					harness := newListenerDeliveryHarnessOn(t, reader)
					cfg := harness.config
					cfg.keepPublish = writer.PublishStoredAckKeptFor
					const role, previous, holder = "whitespace-copy", "ses_whitespace_previous", "ses_whitespace_holder"
					item := contracts.MessageEnvelope(contracts.Message{Source: "agent", SourceSession: "ses_whitespace_sender", Text: "not an empty mark"}, contracts.RoleTopicPrefix+role, key)
					ctx := testwait.Context(t)
					if takeover {
						forward := (roleForward{item: item, sessionID: previous}).forwarded()
						ack, err := writer.PublishStoredAck(ctx, contracts.LegacyAgentSubject(previous), forward, bus.KeyedMsgID(forward, contracts.LegacyAgentSubject(previous)))
						if err != nil {
							t.Fatal(err)
						}
						if _, err := keepTakenRoleFrame(ctx, cfg, originCopyTakeover, role, forward, ack.Sequence, bus.Keep{}); err != nil {
							t.Fatal(err)
						}
					} else if _, err := keepRoleMessage(cfg, role, item, bus.Keep{}); err != nil {
						t.Fatal(err)
					}
					stored, err := reader.LastStoredMessage(ctx, bus.KeptRoleSubject(role))
					if err != nil || (stored.Keep.Copy != nil) != keyed {
						t.Fatalf("metadata presence changed the clear writer contract: %+v, %v", stored.Keep, err)
					}
					claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
					if err := drainKeptRole(ctx, cfg, role, time.Now); err != nil {
						t.Fatal(err)
					}
					delivered := storedEnvelopes(t, reader, contracts.LegacyAgentSubject(holder))
					if len(delivered) != 1 || delivered[0].item.EventID != item.EventID || delivered[0].item.PayloadSummary != item.PayloadSummary {
						t.Fatalf("whitespace key lost accepted mail: %+v", delivered)
					}
				})
			}
		}
	}
}

func TestAnAmpersandTakeoverKeyDoesNotBlockTheFollowingMail(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	reader := setupPublishTestClientOn(t, uri)
	writer := keyedReaderWriter(t, uri)
	harness := newListenerDeliveryHarnessOn(t, reader)
	cfg := harness.config
	cfg.keepPublish = writer.PublishStoredAckKeptFor
	ctx := testwait.Context(t)
	const role, previous, holder = "ampersand-copy", "ses_ampersand_previous", "ses_ampersand_holder"
	item := contracts.MessageEnvelope(contracts.Message{Source: "agent", SourceSession: "ses_ampersand_sender", Text: "large key"}, contracts.RoleTopicPrefix+role, strings.Repeat("&", 11_000))
	subject := contracts.LegacyAgentSubject(previous)
	var first, last bus.StoredAck
	for index := range 2 {
		forward := (roleForward{item: item, sessionID: previous}).forwarded()
		ack, err := writer.PublishStoredAck(ctx, subject, forward, bus.KeyedMsgID(forward, subject))
		if err != nil {
			t.Fatal(err)
		}
		if index == 0 {
			first = ack
		}
		last = ack
		item.EventID, item.DedupeKey, item.PayloadSummary = "ampersand-following-event", "fitting-key", "following mail"
	}
	claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
	recordSubject := bus.TakeoverSubject(role, previous, "ampersand-proof")
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: cfg.now().UnixMilli(), Next: first.Sequence, FloorMissed: true}
	if err := reader.WriteTakeoverRecord(ctx, recordSubject, record); err != nil {
		t.Fatal(err)
	}
	records, err := reader.TakeoverRecords(ctx, role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the takeover cursor: %+v, %v", records, err)
	}
	result, err := runTakeoverPass(ctx, cfg, records[0])
	if err != nil || result.record.Record.Next <= last.Sequence {
		t.Fatalf("the large key stalled the actual takeover: %+v, %v", result.record.Record, err)
	}
	copies := storedEnvelopes(t, reader, bus.KeptRoleSubject(role))
	if len(copies) != 2 {
		t.Fatalf("takeover stored %d copies, want both messages", len(copies))
	}
	large, err := reader.NextStoredMessage(ctx, bus.KeptRoleSubject(role), copies[0].seq)
	if err != nil || len(large.HeaderBlock) >= 20_000 {
		t.Fatalf("original-key metadata expanded through JSON escapes: %d bytes, %v", len(large.HeaderBlock), err)
	}
	if err := drainKeptRole(ctx, cfg, role, time.Now); err != nil {
		t.Fatal(err)
	}
	delivered := storedEnvelopes(t, reader, contracts.LegacyAgentSubject(holder))
	if len(delivered) != 2 || delivered[1].item.EventID != "ampersand-following-event" {
		t.Fatalf("following fitting mail did not reach the holder: %+v", delivered)
	}
}

func TestHeaderBlockMetadataOverflowKeepsPublisherAndSourceLessEndsLogOnly(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"dispatch", "agent"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			reader := setupPublishTestClientOn(t, uri)
			writer := keyedReaderWriter(t, uri)
			harness := newListenerDeliveryHarnessOn(t, reader)
			cfg := harness.config
			cfg.keepPublish = writer.PublishStoredAckKeptFor
			ctx := testwait.Context(t)
			const role, previous, holder = "header-block-copy", "ses_header_block_previous", "ses_header_block_holder"
			item := contracts.MessageEnvelope(contracts.Message{Source: source, Text: "header overflow"}, contracts.RoleTopicPrefix+role, strings.Repeat("k", 50_000))
			if source == "dispatch" {
				item.SourceSession = "ses_publisher_still_gets_no_notice"
			}
			subject := contracts.LegacyAgentSubject(previous)
			forward := (roleForward{item: item, sessionID: previous}).forwarded()
			first, err := writer.PublishStoredAck(ctx, subject, forward, bus.KeyedMsgID(forward, subject))
			if err != nil {
				t.Fatal(err)
			}
			item.EventID, item.DedupeKey, item.PayloadSummary = "header-block-following-event", "following-key", "following mail"
			next := (roleForward{item: item, sessionID: previous}).forwarded()
			last, err := writer.PublishStoredAck(ctx, subject, next, bus.KeyedMsgID(next, subject))
			if err != nil {
				t.Fatal(err)
			}
			cfg.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error {
				t.Error("a publisher or source-less takeover gained a sender notification")
				return errors.New("unexpected sender report")
			}
			claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
			record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: cfg.now().UnixMilli(), Next: first.Sequence, FloorMissed: true}
			if err := reader.WriteTakeoverRecord(ctx, bus.TakeoverSubject(role, previous, "header-block-proof"), record); err != nil {
				t.Fatal(err)
			}
			records, err := reader.TakeoverRecords(ctx, role)
			if err != nil || len(records) != 1 {
				t.Fatalf("read the takeover cursor: %+v, %v", records, err)
			}
			result, err := runTakeoverPass(ctx, cfg, records[0])
			if err != nil || result.record.Record.Next <= last.Sequence {
				t.Fatalf("physical header overflow stalled accepted mail: %+v, %v", result.record.Record, err)
			}
			if err := drainKeptRole(ctx, cfg, role, time.Now); err != nil {
				t.Fatal(err)
			}
			delivered := storedEnvelopes(t, reader, contracts.LegacyAgentSubject(holder))
			if len(delivered) != 1 || delivered[0].item.EventID != "header-block-following-event" {
				t.Fatalf("following fitting mail did not arrive: %+v", delivered)
			}
			requireOriginCopiesEnded(t, harness, "ERROR", originCopyTakeover, forward.EventID, 1)
		})
	}
}

// admissionRows are the ways into a role's mail. A send leaves native.OriginHeaderRoomBytes free, which
// holds what a takeover's copy adds for a short key. For a long key the listener's own reserve decides.
var admissionRows = []struct {
	name, route      string
	key, limit, free int
	copyFits         bool
}{
	{name: "publish", route: "publish", key: 1_000, limit: 4096},
	{name: "send", route: "send", key: 30_000, limit: 96 << 10, free: native.OriginHeaderRoomBytes},
	{name: "send with a short key", route: "send", key: 1_000, limit: 4096 + native.OriginHeaderRoomBytes, free: native.OriginHeaderRoomBytes, copyFits: true},
}

func TestKeyedListenerAdmissionReservesCopiesForRoleForwardsAndMarkedSends(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		for _, row := range admissionRows {
			route, name := row.route, "clear/"+row.name
			if keyed {
				name = "keyed/" + row.name
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				uri := testnats.URL(t)
				env := func(string) (string, bool) { return "", false }
				if keyed {
					env = keyedProofEnvironment(t)
				}
				client := setupPublishTestClientOn(t, uri, bus.WithEnvironment(env), bus.WithMaxPayloadCap(int64(row.limit)))
				harness := newListenerDeliveryHarnessOn(t, client)
				d := withPublishRoute(t, harness.publishDeps(t))
				useDispatchPrincipal(d, rigDispatchPrincipal)
				const role, holder = "admission-copy", "ses_admission_copy"
				claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
				body := map[string]any{
					"source": "agent", "source_session": "ses_admission_sender", "message": "fits the current publication",
					"payload": "p",
				}
				if route == "publish" {
					body["topic"], body["dedupe_key"] = contracts.RoleTopicPrefix+role, strings.Repeat("c", row.key)
				} else {
					body["target_session"], body["role"], body["idempotency_key"] = holder, role, strings.Repeat("c", row.key)
				}
				callerKeyAccepted(t, callerKeyPost(t, d, route, body, callerKeyCredential{principal: rigDispatchPrincipal}), http.StatusOK, false)
				subject := contracts.LegacyAgentSubject(holder)
				calibration, err := client.LastStoredMessage(testwait.Context(t), subject)
				if err != nil {
					t.Fatal(err)
				}
				room := row.limit - max(len(calibration.HeaderBlock)+row.free, bus.RelayFrameHeaderBytes(subject)) - len(calibration.Data) + 1
				if room <= 0 {
					t.Fatal("the calibration publication leaves no body room")
				}
				body["payload"] = strings.Repeat("p", room)
				if route == "publish" {
					body["dedupe_key"] = strings.Repeat("d", row.key)
				} else {
					body["idempotency_key"] = strings.Repeat("d", row.key)
				}
				answer := callerKeyPost(t, d, route, body, callerKeyCredential{principal: rigDispatchPrincipal})
				if keyed && !row.copyFits {
					if answer.Code != http.StatusRequestEntityTooLarge || !strings.Contains(answer.Body.String(), "too large") {
						t.Fatalf("keyed %s admitted an uncopyable publication: %d %s", route, answer.Code, answer.Body)
					}
					callerKeyCount(t, client, contracts.LegacyAgentSubject(holder), 1)
				} else {
					callerKeyAccepted(t, answer, http.StatusOK, false)
					callerKeyCount(t, client, contracts.LegacyAgentSubject(holder), 2)
				}
			})
		}
	}
}

func TestAdmissionMeasuresTheTakeoverCopyThatIsActuallyStored(t *testing.T) {
	t.Parallel()
	for _, marked := range []bool{false, true} {
		for _, timed := range []bool{false, true} {
			for _, empty := range []bool{false, true} {
				name := "topic"
				if marked {
					name = "mark"
				}
				if timed {
					name += "/timed"
				}
				if empty {
					name += "/empty-key"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					uri := testnats.URL(t)
					client := retainedIdentityClient(t, uri, true)
					harness := newListenerDeliveryHarnessOn(t, client)
					ctx := testwait.Context(t)
					const role, previous = "measured-copy", "ses_measured_previous"
					item := contracts.MessageEnvelope(contracts.Message{Source: "agent", SourceSession: "ses_measured_sender", Text: "copy bytes", Payload: new("p")}, contracts.RoleTopicPrefix+role, "publish.copy")
					if marked {
						item.Topic, item.Role = contracts.LegacyAgentSubject(previous), role
					}
					item.KeptAt, item.HolderEpoch = new(int64(1_800_000_000_000)), new(int64(7))
					item.DedupeKey = contracts.RoleForwardDedupePrefix + strings.Repeat("&", 73)
					if empty {
						item.DedupeKey = contracts.RoleForwardDedupePrefix
					}
					keep := bus.Keep{Origin: item.Topic, Receipts: true, Receipt: bus.KeptReceipt{ID: "envoy.receipt.previous", Key: "receipt-key", Role: role}}
					if timed {
						keep.For, keep.Key = 2*time.Hour, item.DedupeKey
					}
					subject := contracts.LegacyAgentSubject(previous)
					first, err := client.PublishStoredAck(ctx, subject, item, bus.KeyedMsgID(item, subject))
					if err != nil {
						t.Fatal(err)
					}
					actualKeep := takenFrameKeep(keep, item, time.Now())
					ack, err := keepTakenRoleFrame(ctx, harness.config, originCopyTakeover, role, item, first.Sequence, actualKeep)
					if err != nil {
						t.Fatal(err)
					}
					lane := (keptLane{role: role, keepFor: keep.For}).subject()
					stored, err := client.NextStoredMessage(ctx, lane, ack.Sequence)
					if err != nil {
						t.Fatal(err)
					}
					var actual contracts.Envelope
					if err := json.Unmarshal(stored.Data, &actual); err != nil {
						t.Fatal(err)
					}
					built := buildTakenRoleCopy(role, item, first.Sequence, actualKeep)
					if built.subject != lane || !reflect.DeepEqual(actual, built.item) || actual.HolderEpoch != nil ||
						stored.Keep.Copy == nil || !reflect.DeepEqual(*stored.Keep.Copy, *built.keep.WriterCopy) ||
						!stored.Keep.Since.Equal(time.UnixMilli(*item.KeptAt)) || stored.Keep.Receipt != (bus.KeptReceipt{}) ||
						stored.Keep.For != keep.For || stored.Keep.Key != keep.Key || stored.Keep.Origin != keep.Origin {
						t.Fatalf("actual copy diverged from its admission inputs: built %+v, stored %+v, item %+v", built, stored.Keep, actual)
					}
					wide := buildTakenRoleCopy(role, item, math.MaxUint64, actualKeep)
					extra := len(strconv.FormatUint(math.MaxUint64, 10)) - len(strconv.FormatUint(first.Sequence, 10))
					raw, err := client.JS().GetMsg(bus.Stream, ack.Sequence, natsgo.Context(ctx))
					if err != nil {
						t.Fatal(err)
					}
					if timed {
						extra += len("2h59m0s") - len(keep.For.String())
					} else {
						extra += len("Envoy-Keep-For: 2h59m0s\r\n")
						wide.keep.Key = strings.TrimPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix)
					}
					wide.keep.For = bus.KeptRoleWindowMax - time.Minute
					wide.subject = bus.KeptRoleForSubject(wide.keep.For, role)
					actualBytes := len(raw.Data) + bus.MessageBytes(&natsgo.Msg{Header: raw.Header})
					preflight := setupPublishTestClientOn(t, uri, bus.WithEnvironment(keyedProofEnvironment(t)), bus.WithMaxPayloadCap(int64(actualBytes+extra)))
					if err := roleCopyAdmissionTooLarge(preflight, role, item, keep); err != nil {
						t.Fatalf("admission refused the actual copy's measured boundary: %v", err)
					}
					without := maps.Clone(raw.Header)
					without.Del("Envoy-Origin-Subject")
					withoutOrigin := len(raw.Data) + bus.MessageBytes(&natsgo.Msg{Header: without}) + extra
					boundary := setupPublishTestClientOn(t, uri, bus.WithEnvironment(keyedProofEnvironment(t)), bus.WithMaxPayloadCap(int64(withoutOrigin)))
					if err := roleCopyAdmissionTooLarge(boundary, role, item, keep); err != nil {
						t.Fatalf("admission refused the fitting copy after dropping optional origin: %v", err)
					}
					if _, err := boundary.PublishStoredAckKeptFor(ctx, wide.subject, wide.item, wide.keep.WriterCopy.LogicalID(), wide.keep); err != nil {
						t.Fatalf("actual publication disagreed with admission at the measured boundary: %v", err)
					}
					wide.item.Payload += "p"
					item.Payload += "p"
					if err := roleCopyAdmissionTooLarge(boundary, role, item, keep); !errors.Is(err, bus.ErrTooLarge) {
						t.Fatalf("admission accepted a copy one byte beyond the actual measured boundary: %v", err)
					}
					if _, err := boundary.PublishStoredAckKeptFor(ctx, wide.subject, wide.item, wide.keep.WriterCopy.LogicalID(), wide.keep); !errors.Is(err, bus.ErrTooLarge) {
						t.Fatalf("actual publication disagreed with admission one byte beyond the boundary: %v", err)
					}
				})
			}
		}
	}
}

func TestNoHolderAcceptanceReservesKeyedTakeoverRoom(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		for _, row := range admissionRows {
			route, name := row.route, "clear/"+row.name
			if keyed {
				name = "keyed/" + row.name
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				uri := testnats.URL(t)
				env := func(string) (string, bool) { return "", false }
				if keyed {
					env = keyedProofEnvironment(t)
				}
				client := setupPublishTestClientOn(t, uri, bus.WithEnvironment(env), bus.WithMaxPayloadCap(int64(row.limit)))
				harness := newListenerDeliveryHarnessOn(t, client)
				d := withPublishRoute(t, harness.publishDeps(t))
				useDispatchPrincipal(d, rigDispatchPrincipal)
				wakes := reportWakes(t, d)
				const role, target = "unheld-admission", "ses_unheld_target"
				body := map[string]any{
					"source": "agent", "source_session": "ses_unheld_sender", "message": "wait for a holder", "payload": "p",
				}
				if route == "publish" {
					body["topic"], body["dedupe_key"] = contracts.RoleTopicPrefix+role, strings.Repeat("c", row.key)
				} else {
					body["target_session"], body["role"], body["idempotency_key"] = target, role, strings.Repeat("c", row.key)
				}
				first := callerKeyAccepted(t, callerKeyPost(t, d, route, body, callerKeyCredential{principal: rigDispatchPrincipal}), http.StatusAccepted, false)
				if !first.Kept {
					t.Fatal("no-holder calibration was not kept")
				}
				lane := bus.KeptRoleSubject(role)
				stored, err := client.LastStoredMessage(testwait.Context(t), lane)
				if err != nil {
					t.Fatal(err)
				}
				raw, err := client.JS().GetMsg(bus.Stream, stored.Sequence, natsgo.Context(testwait.Context(t)))
				if err != nil {
					t.Fatal(err)
				}
				room := row.limit - row.free - len(raw.Data) - bus.MessageBytes(&natsgo.Msg{Header: raw.Header})
				if route == "publish" {
					room = row.limit - max(len(raw.Data)+bus.MessageBytes(&natsgo.Msg{Header: raw.Header}), len(raw.Data)+bus.RelayFrameHeaderBytes(contracts.RoleTopicPrefix+role))
				}
				if room <= 0 {
					t.Fatal("the calibration keep leaves no payload room")
				}
				awaitNoWakeInFlight(t, d.wakes)
				if kept, all := roleWakeCounts(t, client.Conn, wakes, role); kept != 1 || all != 1 {
					t.Fatalf("calibration keep wakes = %d, kept %d; want one kept wake", all, kept)
				}
				body["payload"] = strings.Repeat("p", room)
				if route == "publish" {
					body["dedupe_key"] = strings.Repeat("d", row.key)
				} else {
					body["idempotency_key"] = strings.Repeat("d", row.key)
				}
				answer := callerKeyPost(t, d, route, body, callerKeyCredential{principal: rigDispatchPrincipal})
				if keyed && !row.copyFits {
					if answer.Code != http.StatusRequestEntityTooLarge || !strings.Contains(answer.Body.String(), "too large") {
						t.Fatalf("no-holder %s accepted a predictably uncopyable keep: %d %s", route, answer.Code, answer.Body)
					}
					callerKeyCount(t, client, lane, 1)
					requireNoWake(t, d.wakes, wakes, wakeKindRole, role)
				} else {
					callerKeyAccepted(t, answer, http.StatusAccepted, false)
					callerKeyCount(t, client, lane, 2)
				}
			})
		}
	}
}

func TestAddingAKeepTimeToALongKeyRetryPreservesTheStoredAnswer(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		for _, route := range []string{"publish", "send"} {
			for _, held := range []bool{false, true} {
				t.Run(fmt.Sprintf("keyed=%t/%s/held=%t", keyed, route, held), func(t *testing.T) {
					t.Parallel()
					client := retainedIdentityClient(t, testnats.URL(t), keyed)
					harness := newListenerDeliveryHarnessOn(t, client)
					d := withPublishRoute(t, harness.publishDeps(t))
					useDispatchPrincipal(d, rigDispatchPrincipal)
					const role, holder = "long-key-retry", "ses_long_key_retry"
					if held {
						claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
					}
					body := map[string]any{"source": "dispatch", "message": "repeat the same accepted message"}
					if route == "publish" || !held {
						body["keep_for"] = "2h"
					}
					key := strings.Repeat("k", 30_000)
					if route == "send" {
						body["target_session"], body["role"], body["idempotency_key"] = holder, role, key
					} else {
						body["topic"], body["idempotency_key"] = contracts.RoleTopicPrefix+role, key
					}
					status := http.StatusAccepted
					if held {
						status = http.StatusOK
					}
					first := callerKeyAccepted(t, callerKeyPost(t, d, route, body, callerKeyCredential{principal: rigDispatchPrincipal}), status, false)
					body["keep_for"] = "30m"
					repeat := callerKeyAccepted(t, callerKeyPost(t, d, route, body, callerKeyCredential{principal: rigDispatchPrincipal}), status, true)
					if repeat.EventID != first.EventID {
						t.Fatalf("adding a keep time changed the stored answer: first %+v, repeat %+v", first, repeat)
					}
				})
			}
		}
	}
}

func TestATimedKeyedTakeoverPreservesItsOriginalExpiryKey(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, route, key, wireKey string
	}{
		{"plain", "publish", "timed-original", "timed-original"},
		{"newline-inside", "publish", strings.Repeat("k", 14_999) + "\n" + strings.Repeat("k", 15_000), strings.Repeat("k", 14_999) + " " + strings.Repeat("k", 15_000)},
		{"trailing-space", "publish", strings.Repeat("k", 29_999) + " ", strings.Repeat("k", 29_999)},
		{"trailing-space", "send", strings.Repeat("k", 29_999) + " ", strings.Repeat("k", 29_999)},
	} {
		t.Run(row.route+"/"+row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			client := retainedIdentityClient(t, uri, true)
			reader := retainedIdentityClient(t, uri, false)
			harness := newListenerDeliveryHarnessOn(t, client)
			d := withPublishRoute(t, harness.publishDeps(t))
			useDispatchPrincipal(d, rigDispatchPrincipal)
			const role, previous = "timed-keyed-copy", "ses_timed_previous"
			claimRoleFor(t, harness.registry, harness.sessions, previous, role, nil)
			body := map[string]any{
				"source": "dispatch", "message": "timed mail", "keep_for": "30m", "idempotency_key": row.key,
			}
			key, wireKey := "publish."+row.key, "publish."+row.wireKey
			if row.route == "send" {
				body["target_session"], body["role"] = previous, role
				key, wireKey = "agent."+previous+"."+row.key, "agent."+previous+"."+row.wireKey
			} else {
				body["topic"] = contracts.RoleTopicPrefix + role
			}
			first := callerKeyAccepted(t, callerKeyPost(t, d, row.route, body, callerKeyCredential{principal: rigDispatchPrincipal}), http.StatusOK, false)
			if first.DedupeKey != key {
				t.Fatal("the listener changed the original envelope key")
			}
			ctx := testwait.Context(t)
			forward, err := reader.LastStoredMessage(ctx, contracts.LegacyAgentSubject(previous))
			if err != nil {
				t.Fatal(err)
			}
			var item contracts.Envelope
			if err := json.Unmarshal(forward.Data, &item); err != nil {
				t.Fatal(err)
			}
			forwardKey := key
			if row.route == "publish" {
				forwardKey = contracts.RoleForwardDedupePrefix + key
			}
			if item.EventID != first.EventID || item.DedupeKey != forwardKey || item.PayloadSummary != "timed mail" ||
				forward.Keep.For != 30*time.Minute || forward.Keep.Key != wireKey {
				t.Fatal("the stored forward lost its raw envelope key or wire keep header")
			}
			keep := takenFrameKeep(forward.Keep, item, forward.Time)
			ack, err := keepTakenRoleFrame(ctx, harness.config, originCopyTakeover, role, item, forward.Sequence, keep)
			if err != nil || ack.Duplicate {
				t.Fatalf("take over the accepted stored forward: %+v, %v", ack, err)
			}
			subject := bus.KeptRoleForSubject(30*time.Minute, role)
			stored, err := reader.NextStoredMessage(ctx, subject, ack.Sequence)
			if err != nil {
				t.Fatal(err)
			}
			var copied contracts.Envelope
			if err := json.Unmarshal(stored.Data, &copied); err != nil {
				t.Fatal(err)
			}
			raw, err := reader.JS().GetMsg(bus.Stream, ack.Sequence, natsgo.Context(ctx))
			if err != nil {
				t.Fatal(err)
			}
			headerValues := raw.Header.Values(bus.KeptKeepKeyHeader)
			if len(headerValues) != 0 {
				t.Fatal("the takeover repeated a wire-equivalent keep key")
			}
			original, frame, valid := bus.KeptFrameOriginal(stored, copied, role)
			if !valid || original != key || frame != forward.Sequence || stored.Sequence != ack.Sequence ||
				stored.Keep.Copy == nil || stored.Keep.Copy.Key != key || stored.Keep.Key != key ||
				stored.Keep.For != 30*time.Minute || copied.EventID != first.EventID || copied.PayloadSummary != item.PayloadSummary ||
				copied.DedupeKey != bus.TakenFrameDedupeKey(key, "dispatch", forward.Sequence) {
				t.Fatal("the keyless reader lost the takeover's original identity or keep key")
			}
			started := time.UnixMilli(forward.Time.UnixMilli())
			if item.KeptAt != nil {
				started = time.UnixMilli(*item.KeptAt)
			}
			if !forward.Keep.Since.IsZero() {
				started = forward.Keep.Since
			}
			dropped := started.Add(time.Hour)
			wantNotice := bus.KeptCopyExpiry{
				NoticedCopy: bus.NoticedCopy{
					EventID: first.EventID, SourceEventID: first.SourceEventID, Role: role,
					DedupeKey: key, Sequence: ack.Sequence, KeptAt: started.UnixMilli(),
				},
				Attempt: 1, DroppedAt: dropped.UnixMilli(), KeepFor: "30m0s", Cause: listenerwire.KeptExpiryCauseExpired,
			}
			if !stored.Keep.Since.Equal(started) || keptCopyExpiry(role, stored, copied, dropped, rolenotice.Drop{Reason: rolenotice.Expired}) != wantNotice {
				t.Fatal("the expiry notice changed the original timed keep's identity or exact lifetime")
			}
			if forwarded := noticedCopyOf(role, stored, copied); forwarded != wantNotice.NoticedCopy {
				t.Fatalf("the forward notice of the takeover's copy names %+v, want the copy its expiry notice names, %+v", forwarded, wantNotice.NoticedCopy)
			}
			mark := withdrawnFrame(item, key, forward.Sequence)
			wrongMark := withdrawnFrame(item, key, forward.Sequence+1)
			if !isWithdrawnFrame(mark, stored, role) || isWithdrawnFrame(wrongMark, stored, role) {
				t.Fatal("the takeover's original identity no longer distinguishes its withdrawal")
			}
		})
	}
}

func TestATimedKeyedTakeoverPreservesADistinctKeepKeyAcrossHolders(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client := retainedIdentityClient(t, uri, true)
	reader := retainedIdentityClient(t, uri, false)
	harness := newListenerDeliveryHarnessOn(t, client)
	d := withPublishRoute(t, harness.publishDeps(t))
	useDispatchPrincipal(d, rigDispatchPrincipal)
	const role, previous, holder = "timed-keyed-copy", "ses_timed_previous", "ses_timed_holder"
	const key, keepKey = "publish.distinct-original", "dispatch-41"
	claimRoleFor(t, harness.registry, harness.sessions, previous, role, nil)
	body := map[string]any{
		"topic": contracts.RoleTopicPrefix + role, "source": "dispatch", "message": "timed mail",
		"keep_for": "30m", "idempotency_key": "distinct-original",
	}
	first := callerKeyAccepted(t, callerKeyPost(t, d, "publish", body, callerKeyCredential{principal: rigDispatchPrincipal}), http.StatusOK, false)
	if first.DedupeKey != key {
		t.Fatal("the listener changed the original envelope key")
	}
	ctx := testwait.Context(t)
	forward, err := reader.LastStoredMessage(ctx, contracts.LegacyAgentSubject(previous))
	if err != nil {
		t.Fatal(err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(forward.Data, &item); err != nil {
		t.Fatal(err)
	}
	if item.EventID != first.EventID || item.DedupeKey != contracts.RoleForwardDedupePrefix+key || item.PayloadSummary != "timed mail" ||
		forward.Keep.For != 30*time.Minute || forward.Keep.Key != key {
		t.Fatal("the stored forward lost its raw envelope key or wire keep header")
	}
	keep := takenFrameKeep(forward.Keep, item, forward.Time)
	keep.Key = keepKey
	ack, err := keepTakenRoleFrame(ctx, harness.config, originCopyTakeover, role, item, forward.Sequence, keep)
	if err != nil || ack.Duplicate {
		t.Fatalf("take over the accepted stored forward: %+v, %v", ack, err)
	}
	subject := bus.KeptRoleForSubject(30*time.Minute, role)
	stored, err := reader.NextStoredMessage(ctx, subject, ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	var copied contracts.Envelope
	if err := json.Unmarshal(stored.Data, &copied); err != nil {
		t.Fatal(err)
	}
	raw, err := reader.JS().GetMsg(bus.Stream, ack.Sequence, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	headerValues := raw.Header.Values(bus.KeptKeepKeyHeader)
	if len(headerValues) != 1 || headerValues[0] != keepKey {
		t.Fatal("the takeover omitted its distinct keep header")
	}
	original, frame, valid := bus.KeptFrameOriginal(stored, copied, role)
	if !valid || original != key || frame != forward.Sequence || stored.Sequence != ack.Sequence ||
		stored.Keep.Copy == nil || stored.Keep.Copy.Key != key || stored.Keep.Key != keepKey ||
		stored.Keep.For != 30*time.Minute || copied.EventID != first.EventID || copied.PayloadSummary != item.PayloadSummary ||
		copied.DedupeKey != bus.TakenFrameDedupeKey(key, "dispatch", forward.Sequence) {
		t.Fatal("the keyless reader lost the takeover's original identity or keep key")
	}
	started := time.UnixMilli(forward.Time.UnixMilli())
	if item.KeptAt != nil {
		started = time.UnixMilli(*item.KeptAt)
	}
	if !forward.Keep.Since.IsZero() {
		started = forward.Keep.Since
	}
	dropped := started.Add(time.Hour)
	wantNotice := bus.KeptCopyExpiry{
		NoticedCopy: bus.NoticedCopy{
			EventID: first.EventID, SourceEventID: first.SourceEventID, Role: role,
			DedupeKey: keepKey, Sequence: ack.Sequence, KeptAt: started.UnixMilli(),
		},
		Attempt: 1, DroppedAt: dropped.UnixMilli(), KeepFor: "30m0s", Cause: listenerwire.KeptExpiryCauseExpired,
	}
	if !stored.Keep.Since.Equal(started) || keptCopyExpiry(role, stored, copied, dropped, rolenotice.Drop{Reason: rolenotice.Expired}) != wantNotice {
		t.Fatal("the expiry notice changed the original timed keep's identity or exact lifetime")
	}
	if forwarded := noticedCopyOf(role, stored, copied); forwarded != wantNotice.NoticedCopy {
		t.Fatalf("the forward notice of the takeover's copy names %+v, want the copy its expiry notice names, %+v", forwarded, wantNotice.NoticedCopy)
	}
	mark := withdrawnFrame(item, key, forward.Sequence)
	wrongMark := withdrawnFrame(item, key, forward.Sequence+1)
	if !isWithdrawnFrame(mark, stored, role) || isWithdrawnFrame(wrongMark, stored, role) {
		t.Fatal("the takeover's original identity no longer distinguishes its withdrawal")
	}
	callerKeyDrain(t, d, role, holder)
	next, err := reader.LastStoredMessage(ctx, contracts.LegacyAgentSubject(holder))
	if err != nil {
		t.Fatal(err)
	}
	var forwarded contracts.Envelope
	if err := json.Unmarshal(next.Data, &forwarded); err != nil {
		t.Fatal(err)
	}
	if forwarded.EventID != first.EventID || next.Keep.Key != keepKey {
		t.Fatal("the distinct keep key did not survive forwarding to the next holder")
	}
	second, err := keepTakenRoleFrame(ctx, harness.config, originCopyTakeover, role, forwarded, next.Sequence, takenFrameKeep(next.Keep, forwarded, next.Time))
	if err != nil || second.Duplicate {
		t.Fatalf("take over the next holder's stored forward: %+v, %v", second, err)
	}
	stored, err = reader.NextStoredMessage(ctx, subject, second.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	var secondCopy contracts.Envelope
	if err := json.Unmarshal(stored.Data, &secondCopy); err != nil {
		t.Fatal(err)
	}
	raw, err = reader.JS().GetMsg(bus.Stream, second.Sequence, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	original, frame, valid = bus.KeptFrameOriginal(stored, secondCopy, role)
	wantNotice.Sequence = second.Sequence
	headerValues = raw.Header.Values(bus.KeptKeepKeyHeader)
	if !valid || original != strings.TrimPrefix(forwarded.DedupeKey, contracts.RoleForwardDedupePrefix) || frame != next.Sequence ||
		stored.Sequence != second.Sequence || len(headerValues) != 1 || headerValues[0] != keepKey ||
		stored.Keep.Key != keepKey || stored.Keep.For != 30*time.Minute ||
		!stored.Keep.Since.Equal(started) || keptCopyExpiry(role, stored, secondCopy, dropped, rolenotice.Drop{Reason: rolenotice.Expired}) != wantNotice ||
		noticedCopyOf(role, stored, secondCopy) != wantNotice.NoticedCopy {
		t.Fatal("the second takeover lost the distinct keep header, original identity or exact expiry")
	}
}
