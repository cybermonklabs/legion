package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
		natsgo.MsgIdHdr: {"envoy.storage.v1." + strings.Repeat("a", 64)},
		bus.KeptSinceHeader: {"9223372036854775807"},
	}
	room := int(writer.PayloadLimit()) - len(marshalListenerEnvelope(t, prospective)) - bus.MessageBytes(&natsgo.Msg{Header: required}) - 8
	if room <= 0 {
		t.Fatal("the calibration copy leaves no payload room")
	}
	forward.Payload = strings.Repeat("p", room+1)
	logical := bus.KeyedMsgID(forward, subject)
	if err := writer.RoleCopyAdmissionTooLarge(subject, forward, bus.Keep{}); !errors.Is(err, bus.ErrTooLarge) {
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
	cfg.publishDeadLetter = writer.PublishStoredAs
	result, err := runTakeoverPass(ctx, cfg, records[0])
	if err != nil || result.record.Record.Next <= nextAck.Sequence {
		t.Fatalf("the actual pass did not continue through the fitting frame: %+v, %v", result.record.Record, err)
	}
	letters := storedEnvelopes(t, reader, contracts.LegacyAgentSubject(item.SourceSession))
	if len(letters) != 1 || letters[0].item.SourceEventID != forward.EventID || !strings.Contains(letters[0].item.Payload, "metadata") {
		t.Fatalf("sender was not told the actual copy-size refusal: %+v", letters)
	}
	if mayHaveIt, dropped := saidOfTheMessage(letters[0].item); mayHaveIt != "Session "+previous || dropped {
		t.Fatalf("the size report changed arrival certainty: %s", letters[0].item.Payload)
	}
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

func TestKeyedListenerAdmissionReservesCopiesForRoleForwardsAndMarkedSends(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		for _, route := range []string{"publish", "send"} {
			name := "clear/" + route
			if keyed {
				name = "keyed/" + route
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				uri := testnats.URL(t)
				env := func(string) (string, bool) { return "", false }
				if keyed {
					env = keyedProofEnvironment(t)
				}
				client := setupPublishTestClientOn(t, uri, bus.WithEnvironment(env), bus.WithMaxPayloadCap(4096))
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
					body["topic"], body["dedupe_key"] = contracts.RoleTopicPrefix+role, strings.Repeat("c", 1_000)
				} else {
					body["target_session"], body["role"], body["idempotency_key"] = holder, role, strings.Repeat("c", 1_000)
				}
				callerKeyAccepted(t, callerKeyPost(t, d, route, body, callerKeyCredential{principal: rigDispatchPrincipal}), http.StatusOK, false)
				subject := contracts.LegacyAgentSubject(holder)
				calibration, err := client.LastStoredMessage(testwait.Context(t), subject)
				if err != nil {
					t.Fatal(err)
				}
				room := 4096 - max(len(calibration.HeaderBlock), bus.RelayFrameHeaderBytes(subject)) - len(calibration.Data) + 1
				if room <= 0 {
					t.Fatal("the calibration publication leaves no body room")
				}
				body["payload"] = strings.Repeat("p", room)
				if route == "publish" {
					body["dedupe_key"] = strings.Repeat("d", 1_000)
				} else {
					body["idempotency_key"] = strings.Repeat("d", 1_000)
				}
				answer := callerKeyPost(t, d, route, body, callerKeyCredential{principal: rigDispatchPrincipal})
				if keyed {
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
