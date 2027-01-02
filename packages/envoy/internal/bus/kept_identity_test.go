package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestCompatibleWritersStoreKeptIdentityWithAndWithoutAKey(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		name := "clear"
		if keyed {
			name = "keyed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			urls := []string{testnats.URL(t)}
			env := lookupOf(nil)
			if keyed {
				env = messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))
			}
			writer, err := ConnectOwningStream(urls, WithEnvironment(env))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(writer.Close)
			reader, err := Connect(urls, WithEnvironment(lookupOf(nil)))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(reader.Close)
			ctx := testwait.Context(t)
			const role = "identity-reader"
			for index, path := range []string{"stored", "async", "request"} {
				item := contracts.MessageEnvelope(contracts.Message{Source: "agent", Text: "kept body", SourceSession: "ses_sender"}, contracts.RoleTopicPrefix+role, "withdrawn.caller:after:text-"+path)
				identity := &KeptCopyIdentity{Key: MsgIDKey(item).String(), Role: role, Attempt: index + 1}
				logical := identity.LogicalID()
				subject := KeptRoleSubject(role)
				switch path {
				case "stored":
					_, err = writer.PublishStoredAckKeptFor(ctx, subject, item, logical, Keep{WriterCopy: identity})
				case "async":
					err = <-writer.WindowUntil(nil).PublishStoredAsync(subject, item, logical, identity)
				case "request":
					err = <-writer.WindowUntil(nil).Request(subject, item, RequestOptions{MsgID: logical, KeptCopy: identity, Timeout: testwait.Remaining(t, time.Second)})
				}
				if err != nil {
					t.Fatal(err)
				}
				stored, err := reader.LastStoredMessage(ctx, subject)
				if err != nil {
					t.Fatal(err)
				}
				if (stored.Keep.Copy != nil) != keyed || stored.Keep.CopyInvalid {
					t.Fatalf("%s reader metadata disagrees with keyed mode: %+v", path, stored.Keep)
				}
				attempt, after, known := ValidatedKeptAttempt(stored, item, role)
				if !known || attempt != index+1 || after != 0 {
					t.Fatalf("%s identity = %d after %d, known %t", path, attempt, after, known)
				}
				if WithdrawnKeptFrame(stored, item, role) {
					t.Fatal("a caller's withdrawn. key became a withdrawal")
				}
				if KeyedMessageID(stored.MsgID) != keyed {
					t.Fatalf("%s stored ID %q", path, stored.MsgID)
				}
				forward := item
				forward.Topic = contracts.LegacyAgentSubject("ses_identity_holder")
				if _, err := writer.PublishStoredAckKeptFor(ctx, forward.Topic, forward, KeyedMsgID(forward, forward.Topic), stored.Keep); err != nil {
					t.Fatal(err)
				}
				held, err := reader.LastStoredMessage(ctx, forward.Topic)
				if err != nil || held.Keep.Copy != nil || held.Keep.CopyInvalid {
					t.Fatalf("stale identity copied onto a forward: %+v, %v", held.Keep, err)
				}
			}
		})
	}
}

func TestTheWindowKeepsAMessagePastCopiesThatReachNobody(t *testing.T) {
	t.Parallel()
	url, withKey := testnats.URL(t), messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))
	const elsewhere, another = "notifications.agent.ses_elsewhere", KeptRoleSubjectPrefix + "another-role"
	for n, row := range []struct {
		name  string
		keyed bool
		held  func(lane string) []string
	}{
		{"none", false, func(string) []string { return nil }},
		{"none, with a key", true, func(string) []string { return nil }},
		{"one on another subject", false, func(string) []string { return []string{elsewhere} }},
		{"one on another role's lane", false, func(string) []string { return []string{another} }},
		{"one without coordinates", true, func(lane string) []string { return []string{lane} }},
		{"three", true, func(lane string) []string { return []string{lane, elsewhere, lane} }},
	} {
		t.Run(row.name, func(t *testing.T) {
			environment := func(string) (string, bool) { return "", false }
			if row.keyed {
				environment = withKey
			}
			client, err := ConnectOwningStream([]string{url}, WithEnvironment(environment))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			role := fmt.Sprintf("window-past-%d", n)
			ctx, lane, window := testwait.Context(t), KeptRoleSubject(role), client.WindowUntil(nil)
			item := contracts.MessageEnvelope(contracts.Message{Source: "agent", Text: "kept body", SourceSession: "ses_sender"}, contracts.RoleTopicPrefix+role, "key-of-"+role)
			data, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			identity := KeptCopyIdentity{Key: MsgIDKey(item).String(), Role: role, Attempt: 1}
			last := identity
			for _, subject := range row.held(lane) {
				planted := &nats.Msg{Subject: subject, Data: data, Header: nats.Header{nats.MsgIdHdr: {string(client.storageID("envelope", last.LogicalID()))}}}
				ack, err := client.JS().PublishMsg(planted, nats.Context(ctx))
				if err != nil || ack.Duplicate {
					t.Fatalf("plant a copy on %s: %+v, %v", subject, ack, err)
				}
				last.After = ack.Sequence
			}
			kept := uint64(0)
			for range 2 {
				if err := <-window.PublishStoredAsync(lane, item, identity.LogicalID(), &identity); err != nil {
					t.Fatal(err)
				}
				stored, err := client.LastStoredMessage(ctx, lane)
				if err != nil {
					t.Fatal(err)
				}
				if kept == 0 {
					kept = stored.Sequence
				}
				if got, valid := validatedKeptIdentity(stored, item, role); !valid || got != last || stored.Sequence != kept {
					t.Errorf("the lane's last copy is %+v at %d, want one copy under %+v at %d", got, stored.Sequence, last, kept)
				}
			}
		})
	}
}

func TestKeptIdentityRequiresExactLineageAndTrustedCoordinates(t *testing.T) {
	t.Parallel()
	const role = "identity-validation"
	item := contracts.MessageEnvelope(contracts.Message{Source: "agent", Text: "body"}, contracts.RoleTopicPrefix+role, "withdrawn.caller:after:word")
	logical := KeptAttemptMsgID(MsgIDKey(item).String(), role, 2)
	for _, suffix := range []string{"", ":after:7"} {
		stored := StoredMessage{Subject: KeptRoleSubject(role), Sequence: 9, MsgID: logical + suffix}
		attempt, after, known := ValidatedKeptAttempt(stored, item, role)
		wantAfter := uint64(0)
		if suffix != "" {
			wantAfter = 7
		}
		if !known || attempt != 2 || after != wantAfter {
			t.Fatalf("exact lineage %q = %d after %d, %t", suffix, attempt, after, known)
		}
	}
	for _, id := range []string{"unknown", logical + ":after:0", logical + ":after:07", logical + ":after:bad"} {
		if _, _, known := ValidatedKeptAttempt(StoredMessage{Subject: KeptRoleSubject(role), MsgID: id}, item, role); known {
			t.Errorf("unqualified ID %q acquired an attempt", id)
		}
	}
	identity := KeptCopyIdentity{Key: MsgIDKey(item).String(), Role: role, Attempt: 2}
	stored := StoredMessage{Subject: KeptRoleSubject(role), Sequence: 9, MsgID: storageIDPrefix + strings.Repeat("a", 64), Keep: Keep{Copy: &identity}}
	if InvalidKeptIdentity(stored, item, role) {
		t.Fatal("valid metadata was refused")
	}
	for _, change := range []func(*StoredMessage){
		func(s *StoredMessage) { s.Keep.Copy = nil },
		func(s *StoredMessage) { s.Keep.CopyInvalid = true },
		func(s *StoredMessage) { s.Subject = contracts.LegacyAgentSubject("ses_other") },
		func(s *StoredMessage) { s.Keep.Copy = &KeptCopyIdentity{Key: identity.Key, Role: "other", Attempt: 2} },
		func(s *StoredMessage) { s.Keep.Copy = &KeptCopyIdentity{Key: "other", Role: role, Attempt: 2} },
	} {
		bad := stored
		change(&bad)
		if _, _, known := ValidatedKeptAttempt(bad, item, role); known {
			t.Errorf("invalid coordinates acquired an attempt: %+v", bad)
		}
	}
}

func TestKeptMetadataPreflightMatchesTheRealStreamBoundary(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, "max_payload: 4096\n", []string{"-js"}, true)
	writer, err := ConnectOwningStream([]string{uri}, WithEnvironment(messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(writer.Close)
	ctx := testwait.Context(t)
	const role = "size-identity"
	subject := KeptRoleForSubject(time.Hour, role)
	key := "boundary-" + strings.Repeat("k", 300)
	item := contracts.MessageEnvelope(contracts.Message{Source: "agent", Text: "body"}, contracts.RoleTopicPrefix+role, key)
	copyIdentity := &KeptCopyIdentity{Key: MsgIDKey(item).String(), Role: role, Attempt: 3}
	logical := copyIdentity.LogicalID()
	header := nats.Header{nats.MsgIdHdr: {storageIDPrefix + strings.Repeat("a", 64)}, keptIdentityHeader: {"1 3 0 0"}}
	keep := Keep{For: time.Hour, Key: key, WriterCopy: copyIdentity}
	header.Set(KeptKeepForHeader, "1h0m0s")
	header.Set(KeptKeepKeyHeader, key)
	limit := writer.PayloadLimit()
	size := int(limit) - MessageBytes(&nats.Msg{Header: header})
	sizeEnvelopeJSON(t, &item, size)
	if err := writer.RelayFrameTooLarge(subject, item, logical, keep); err != nil {
		t.Fatalf("preflight at boundary: %v", err)
	}
	ack, err := writer.PublishStoredAckKeptFor(ctx, subject, item, logical, keep)
	if err != nil {
		t.Fatalf("publish at boundary: %v", err)
	}
	held, err := writer.NextStoredMessage(ctx, subject, ack.Sequence)
	if err != nil || held.Keep.Copy == nil {
		t.Fatalf("accepted copy lost mandatory metadata: %+v, %v", held.Keep, err)
	}
	if _, err := writer.PublishStoredAckKeptFor(ctx, contracts.LegacyAgentSubject("ses_size_identity"), item, ForwardMsgID(item.EventID, contracts.LegacyAgentSubject("ses_size_identity")), held.Keep); err != nil {
		t.Fatalf("accepted copy cannot be forwarded: %v", err)
	}
	item.Payload += "x"
	if err := writer.RelayFrameTooLarge(subject, item, logical, keep); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("preflight one byte beyond: %v", err)
	}
	if _, err := writer.PublishStoredAckKeptFor(ctx, subject, item, logical, keep); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("publish one byte beyond: %v", err)
	}
	raw, err := writer.JS().GetMsg(Stream, ack.Sequence, nats.Context(ctx))
	if err != nil || int64(MessageBytes(&nats.Msg{Header: raw.Header, Data: raw.Data})) != limit {
		t.Fatalf("stream boundary mismatch: %v", err)
	}
	if got := raw.Header.Get(keptIdentityHeader); got != "1 3 0 0" {
		t.Fatalf("ordinary metadata duplicates the envelope key or loses coordinates: %q", got)
	}
	if attempt, _, known := ValidatedKeptAttempt(held, item, role); !known || attempt != 3 {
		t.Fatalf("the exact-boundary copy lost its attempt: %d, known %t", attempt, known)
	}
}

func TestKeyedKeptPublicationsRequireExplicitCoordinatesBeforeStorage(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithEnvironment(messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	const role = "missing-coordinates"
	item := contracts.MessageEnvelope(contracts.Message{Source: "agent", Text: "body"}, contracts.RoleTopicPrefix+role, "explicit")
	subject := KeptRoleSubject(role)
	logical := KeptMsgID(MsgIDKey(item).String(), role)
	for _, identity := range []*KeptCopyIdentity{nil, {Key: "wrong", Role: role, Attempt: 1}, {Key: MsgIDKey(item).String(), Role: role, Attempt: 0}} {
		for _, path := range []string{"stored", "async", "request", "synchronous-request"} {
			var err error
			switch path {
			case "stored":
				_, err = client.PublishStoredAckKeptFor(ctx, subject, item, logical, Keep{WriterCopy: identity})
			case "async":
				err = <-client.WindowUntil(nil).PublishStoredAsync(subject, item, logical, identity)
			case "request":
				err = <-client.WindowUntil(nil).Request(subject, item, RequestOptions{MsgID: logical, KeptCopy: identity})
			case "synchronous-request":
				_, err = client.StartRequestStoredWithin(ctx, subject, item, logical, Keep{WriterCopy: identity})
			}
			if !errors.Is(err, ErrInvalidKeptIdentity) {
				t.Fatalf("%s without valid coordinates = %v", path, err)
			}
		}
	}
	info, err := client.JS().StreamInfo(Stream, nats.Context(ctx))
	if err != nil || info.State.Msgs != 0 {
		t.Fatalf("invalid publications reached storage: %+v, %v", info, err)
	}
}

func TestClearKeptCopiesIgnoreContradictoryCompatibilityMetadata(t *testing.T) {
	t.Parallel()
	const role = "legacy-header"
	item := contracts.MessageEnvelope(contracts.Message{Source: "agent", Text: "body"}, contracts.RoleTopicPrefix+role, "newline\nkey")
	stored := StoredMessage{Subject: KeptRoleSubject(role), MsgID: strings.ReplaceAll(KeptMsgID(MsgIDKey(item).String(), role), "\n", " "), Keep: Keep{CopyInvalid: true}}
	if InvalidKeptIdentity(stored, item, role) {
		t.Fatal("clear legacy publication was subjected to keyed metadata validation")
	}
}

func TestCompactKeptMetadataRejectsMalformedCoordinatesAndRetainsAttempts(t *testing.T) {
	t.Parallel()
	const role = "compact-reader"
	item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "body"}, contracts.RoleTopicPrefix+role, "dispatch-key")
	for _, value := range []string{"1 0 0 0", "1 02 0 0", "1 2 0 00", "1 2 1 0 YQ", "2 2 0 0", "1 2 0 0 extra", "1 1 1 0 YQ=="} {
		keep := KeepOf(KeptRoleSubject(role), nats.Header{keptIdentityHeader: {value}})
		stored := StoredMessage{Subject: KeptRoleSubject(role), Sequence: 9, MsgID: storageIDPrefix + strings.Repeat("a", 64), Keep: keep}
		if !InvalidKeptIdentity(stored, item, role) {
			t.Errorf("malformed metadata %q acquired delivery authority", value)
		}
	}
	keep := KeepOf(KeptRoleSubject(role), nats.Header{keptIdentityHeader: {"1 3 0 7"}})
	stored := StoredMessage{Subject: KeptRoleSubject(role), Sequence: 9, MsgID: storageIDPrefix + strings.Repeat("a", 64), Keep: keep}
	attempt, after, known := ValidatedKeptAttempt(stored, item, role)
	if !known || attempt != 3 || after != 7 || keep.Copy.Key != "" {
		t.Fatalf("compact ordinary identity lost its attempt or duplicated its key: %+v, %d, %d, %t", keep.Copy, attempt, after, known)
	}
	wrongRole := item
	wrongRole.Topic = contracts.RoleTopicPrefix + "other-role"
	if !InvalidKeptIdentity(stored, wrongRole, role) {
		t.Fatal("metadata granted a copy to another role")
	}
}

func TestGeneralWindowAndStoredSendsDoNotReserveHypotheticalCopies(t *testing.T) {
	t.Parallel()
	const limit = 96 << 10
	_, uri := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", limit), []string{"-js"}, true)
	client, err := ConnectOwningStream([]string{uri}, WithEnvironment(messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	const subject, role = "notifications.agent.ses_accepted_mail", "accepted-mail"
	item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "accepted"}, subject, strings.Repeat("k", 30_000))
	item.Role, item.ControllerDelivery = role, contracts.ControllerDeliveryDeliberate
	item = item.ForBroker()
	sizeEnvelopeJSON(t, &item, limit-native.OriginHeaderRoomBytes-max(MessageBytes(&nats.Msg{Header: withMsgID(windowHeader(), physicalMessageID(storageIDPrefix+strings.Repeat("a", 64)))}), RelayFrameHeaderBytes(subject)))
	copy := item
	copy.DedupeKey = TakenFrameDedupeKey(item.DedupeKey, item.Source, ^uint64(0))
	identity := &KeptCopyIdentity{Key: item.DedupeKey, Role: role, Frame: ^uint64(0), Attempt: 1}
	if err := client.KeyedKeptCopyTooLarge(KeptRoleSubject(role), copy, identity.LogicalID(), Keep{WriterCopy: identity}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("control: explicit admission fits a future copy unexpectedly: %v", err)
	}
	first, err := client.PublishStoredAck(ctx, subject, item, StoredMsgID(item))
	if err != nil {
		t.Fatalf("general stored send reserved a hypothetical copy: %v", err)
	}
	if err := <-client.WindowUntil(nil).PublishAsync(item); err != nil {
		t.Fatalf("general own-topic send reserved a hypothetical copy: %v", err)
	}
	if err := <-client.WindowUntil(nil).PublishStoredAsync(subject, item, StoredMsgID(item), nil); err != nil {
		t.Fatalf("general async send reserved a hypothetical copy: %v", err)
	}
	if err := <-client.WindowUntil(nil).Request(subject, item, RequestOptions{MsgID: StoredMsgID(item), Timeout: testwait.Remaining(t, time.Second)}); err != nil {
		t.Fatalf("general window request reserved a hypothetical copy: %v", err)
	}
	again, err := client.PublishAckWithin(ctx, item)
	if err != nil || !again.Duplicate || first.Sequence != again.Sequence {
		t.Fatalf("general own-topic stored send split accepted mail: %+v, %v", again, err)
	}
}

func TestKeyedTakeoverMetadataRetainsOriginalKeyAndAfterLineage(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithEnvironment(messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	const role = "frame-coordinates"
	original := " \nkey&with:after:text"
	item := contracts.MessageEnvelope(contracts.Message{Source: "agent", Text: "body"}, contracts.RoleTopicPrefix+role, "unrelated")
	item.DedupeKey = TakenFrameDedupeKey(original, item.Source, 1)
	identity := &KeptCopyIdentity{Key: original, Role: role, Frame: 1, Attempt: 1, After: 2}
	subject := KeptRoleSubject(role)
	for range 2 {
		if _, err := client.JS().Publish(subject, []byte("earlier frame"), nats.Context(ctx)); err != nil {
			t.Fatal(err)
		}
	}
	ack, err := client.PublishStoredAckKeptFor(ctx, subject, item, identity.LogicalID(), Keep{WriterCopy: identity})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := client.NextStoredMessage(ctx, subject, ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	key, frame, known := KeptFrameOriginal(stored, item, role)
	attempt, after, attemptKnown := ValidatedKeptAttempt(stored, item, role)
	if !known || key != original || frame != 1 || !attemptKnown || attempt != 1 || after != 2 {
		t.Fatalf("reader lost explicit takeover coordinates: %q, %d, %t; %d, %d, %t", key, frame, known, attempt, after, attemptKnown)
	}
	item.DedupeKey = WithdrawnCopyPrefix + item.DedupeKey
	if !WithdrawnKeptFrame(stored, item, role) {
		t.Fatal("validated original key did not identify its withdrawal")
	}
}

func TestAdmissionReservationIncludesTheStoredKeptAtHeader(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, "max_payload: 4096\n", []string{"-js"}, true)
	client, err := ConnectOwningStream([]string{uri}, WithEnvironment(messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	const subject, role = "notifications.agent.ses_kept_at_admission", "kept-at-admission"
	item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "already kept"}, subject, "dispatch-kept-at")
	item.Role = role
	keptAt := int64(1_800_000_000_000)
	item.KeptAt = &keptAt
	key := item.DedupeKey
	copy := item
	copy.DedupeKey = TakenFrameDedupeKey(key, item.Source, ^uint64(0))
	value := "1 1 18446744073709551615 0 " + "ZGlzcGF0Y2gta2VwdC1hdA"
	header := nats.Header{nats.MsgIdHdr: {storageIDPrefix + strings.Repeat("a", 64)}, keptIdentityHeader: {value}, KeptSinceHeader: {"1800000000000"}}
	sizeEnvelopeJSON(t, &copy, 4096-MessageBytes(&nats.Msg{Header: header}))
	identity := &KeptCopyIdentity{Key: key, Role: role, Frame: ^uint64(0), Attempt: 1}
	keep := Keep{Since: time.UnixMilli(keptAt), WriterCopy: identity}
	if err := client.KeyedKeptCopyTooLarge(KeptRoleSubject(role), copy, identity.LogicalID(), keep); err != nil {
		t.Fatalf("copy at the boundary with its kept-at header was refused: %v", err)
	}
	copy.Payload += "p"
	var metadata *KeptMetadataTooLargeError
	if err := client.KeyedKeptCopyTooLarge(KeptRoleSubject(role), copy, identity.LogicalID(), keep); !errors.As(err, &metadata) {
		t.Fatalf("copy one byte past the kept-at boundary: %v", err)
	}
}

func TestKeptCopyFormerPreservesLegacyMarkerSemantics(t *testing.T) {
	t.Parallel()
	const role = "former-legacy"
	item := contracts.MessageEnvelope(contracts.Message{Source: "agent", Text: "body"}, contracts.RoleTopicPrefix+role, " \ncaller-key")
	normalized := strings.ReplaceAll(MsgIDKey(item).String(), "\n", " ")
	for _, row := range []struct {
		name, logical string
		former        bool
	}{
		{"ordinary", KeptMsgID(normalized, role), false},
		{"taken frame with normalized whitespace", TakenFrameMsgID(normalized, role, 3), true},
		{"repeat with normalized whitespace", KeptMsgID(normalized, role) + KeptAfterSeparator + "5", true},
		{"taken frame with no key", TakenFrameMsgID("", role, 3), true},
		{"repeat with no key", KeptMsgID("", role) + KeptAfterSeparator + "5", true},
		{"legacy zero frame", TakenFrameMsgID(normalized, role, 0), true},
		{"legacy zero repeat", KeptMsgID(normalized, role) + KeptAfterSeparator + "0", true},
		{"legacy leading-zero frame", KeptMsgID(normalized, role) + keptFrameSeparator + "03", true},
		{"legacy leading-zero repeat", KeptMsgID(normalized, role) + KeptAfterSeparator + "05", true},
		{"other role", TakenFrameMsgID(normalized, "another-role", 3), false},
		{"malformed frame", KeptMsgID(normalized, role) + keptFrameSeparator + "bad", false},
		{"malformed repeat", KeptMsgID(normalized, role) + KeptAfterSeparator + "bad", false},
		{"sender key contains repeat marker", KeptMsgID(normalized+KeptMsgID("", role)+KeptAfterSeparator+"5", role), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			stored := StoredMessage{Subject: KeptRoleSubject(role), Sequence: 9, MsgID: row.logical, Keep: Keep{CopyInvalid: true}}
			if got := KeptCopyFormer(stored, item, role); got != row.former {
				t.Fatalf("former holder = %t, want %t for legacy ID %q", got, row.former, row.logical)
			}
		})
	}
	if _, _, ok := LegacyTakenFrameOf(TakenFrameMsgID("", role, 3), role); ok {
		t.Fatal("the former-holder reader granted an empty original key to the takeover reader")
	}
	key, frame, ok := LegacyTakenFrameOf(KeptMsgID(normalized, role)+keptFrameSeparator+"03", role)
	if !ok || key != normalized || frame != 3 {
		t.Fatalf("legacy original frame changed: %q, %d, %t", key, frame, ok)
	}
}

func TestKeptCopyFormerRequiresValidatedKeyedCoordinates(t *testing.T) {
	t.Parallel()
	const role = "former-keyed"
	original := " \noriginal-key"
	base := contracts.MessageEnvelope(contracts.Message{Source: "agent", Text: "body"}, contracts.RoleTopicPrefix+role, original)
	for _, row := range []struct {
		name     string
		identity KeptCopyIdentity
		former   bool
	}{
		{"ordinary", KeptCopyIdentity{Key: MsgIDKey(base).String(), Role: role, Attempt: 1}, false},
		{"later attempt alone", KeptCopyIdentity{Key: MsgIDKey(base).String(), Role: role, Attempt: 3}, false},
		{"repeat after a later attempt", KeptCopyIdentity{Key: MsgIDKey(base).String(), Role: role, Attempt: 3, After: 5}, true},
		{"taken frame", KeptCopyIdentity{Key: original, Role: role, Frame: 3, Attempt: 1}, true},
		{"taken frame after a repeat", KeptCopyIdentity{Key: original, Role: role, Frame: 3, Attempt: 1, After: 5}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			item := base
			identity := row.identity
			if identity.Frame != 0 {
				item.DedupeKey = TakenFrameDedupeKey(identity.Key, item.Source, identity.Frame)
			} else {
				identity.Key = ""
			}
			stored := StoredMessage{Subject: KeptRoleSubject(role), Sequence: 9, MsgID: storageIDPrefix + strings.Repeat("a", 64), Keep: Keep{Copy: &identity}}
			if got := KeptCopyFormer(stored, item, role); got != row.former {
				t.Fatalf("former holder = %t, want %t for keyed coordinates %+v", got, row.former, identity)
			}
			if !row.former {
				return
			}
			for _, change := range []func(*StoredMessage){
				func(s *StoredMessage) { s.Keep.Copy = nil },
				func(s *StoredMessage) { s.Keep.CopyInvalid = true },
				func(s *StoredMessage) { s.Subject = contracts.LegacyAgentSubject("ses_other") },
				func(s *StoredMessage) {
					bad := *s.Keep.Copy
					bad.Role = "another-role"
					s.Keep.Copy = &bad
				},
				func(s *StoredMessage) {
					bad := *s.Keep.Copy
					bad.Key = "unrelated"
					s.Keep.Copy = &bad
				},
			} {
				bad := stored
				change(&bad)
				if KeptCopyFormer(bad, item, role) {
					t.Errorf("invalid keyed coordinates claimed a former holder: %+v", bad)
				}
			}
			wrongRole := item
			wrongRole.Topic = contracts.RoleTopicPrefix + "another-role"
			if KeptCopyFormer(stored, wrongRole, role) {
				t.Fatal("a contradictory envelope claimed a former holder")
			}
		})
	}
}

func TestKeyedTakeoverIdentityRoundTripsAnEmptyOriginalKey(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithEnvironment(messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	const role = "empty-original-key"
	item := contracts.MessageEnvelope(contracts.Message{Source: "agent", Text: "retained mail"}, contracts.RoleTopicPrefix+role, TakenFrameDedupeKey("", "agent", 7))
	identity := &KeptCopyIdentity{Role: role, Frame: 7, Attempt: 1}
	subject := KeptRoleSubject(role)
	ack, err := client.PublishStoredAckKeptFor(ctx, subject, item, identity.LogicalID(), Keep{WriterCopy: identity})
	if err != nil {
		t.Fatalf("copy of an accepted empty-key frame was refused: %v", err)
	}
	stored, err := client.NextStoredMessage(ctx, subject, ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := client.JS().GetMsg(Stream, ack.Sequence, nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if value := raw.Header.Get(keptIdentityHeader); value != "1 1 7 0 =" {
		t.Fatalf("the empty original key needs an explicit non-whitespace field: %q", value)
	}
	key, frame, valid := KeptFrameOriginal(stored, item, role)
	if InvalidKeptIdentity(stored, item, role) || !valid || key != "" || frame != 7 {
		t.Fatalf("keyless reader lost the empty original key: %q, %d, %t; %+v", key, frame, valid, stored.Keep)
	}
	item.DedupeKey = WithdrawnCopyPrefix + item.DedupeKey
	if !WithdrawnKeptFrame(stored, item, role) {
		t.Fatal("an empty original key made a keyed withdrawal deliverable")
	}
	for _, value := range []string{"1 1 7 0", "1 1 7 0 ", "1 1 7 0 ==", "1 1 0 0 ="} {
		bad := stored
		bad.Keep = KeepOf(subject, nats.Header{keptIdentityHeader: {value}})
		if !InvalidKeptIdentity(bad, item, role) {
			t.Errorf("malformed empty-key metadata acquired authority: %q", value)
		}
	}
	ordinary := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "ordinary keep"}, contracts.RoleTopicPrefix+role, "")
	identity = &KeptCopyIdentity{Role: role, Attempt: 1}
	ack, err = client.PublishStoredAckKeptFor(ctx, subject, ordinary, identity.LogicalID(), Keep{WriterCopy: identity})
	if err != nil {
		t.Fatalf("an accepted publisher's empty key was refused: %v", err)
	}
	stored, err = client.NextStoredMessage(ctx, subject, ack.Sequence)
	attempt, _, valid := ValidatedKeptAttempt(stored, ordinary, role)
	if err != nil || InvalidKeptIdentity(stored, ordinary, role) || !valid || attempt != 1 {
		t.Fatalf("ordinary empty-key coordinates did not round trip: %+v, %d, %t, %v", stored.Keep, attempt, valid, err)
	}
}

func TestKeyedKeptIdentityUsesTheFramesCanonicalRole(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithEnvironment(messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	const role = "legion-infra-retained"
	for _, marked := range []bool{false, true} {
		item := contracts.MessageEnvelope(contracts.Message{Source: "agent", Text: "retained role"}, contracts.RoleTopicPrefix+"OTHER."+role, "retained")
		frame := uint64(7)
		if marked {
			item.Topic, item.Role = contracts.LegacyAgentSubject("ses_retained_previous"), "OTHER."+role
			frame = 8
		}
		item.DedupeKey = TakenFrameDedupeKey("retained", item.Source, frame)
		identity := &KeptCopyIdentity{Key: "retained", Role: role, Frame: frame, Attempt: 1}
		ack, err := client.PublishStoredAckKeptFor(ctx, KeptRoleSubject(role), item, identity.LogicalID(), Keep{WriterCopy: identity})
		if err != nil {
			t.Fatalf("canonical fallback role was refused (marked %t): %v", marked, err)
		}
		stored, err := client.NextStoredMessage(ctx, KeptRoleSubject(role), ack.Sequence)
		if err != nil || InvalidKeptIdentity(stored, item, role) {
			t.Fatalf("canonical fallback role was unreadable (marked %t): %+v, %v", marked, stored.Keep, err)
		}
		wrongLane := stored
		wrongLane.Subject = KeptRoleSubject("OTHER." + role)
		if !InvalidKeptIdentity(wrongLane, item, "OTHER."+role) {
			t.Fatal("a wrong project prefix overruled the canonical role lane")
		}
	}
}

func TestExplicitKeptCoordinatesMatchTheirLogicalIDInBothModes(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		t.Run(map[bool]string{false: "clear", true: "keyed"}[keyed], func(t *testing.T) {
			t.Parallel()
			env := func(string) (string, bool) { return "", false }
			if keyed {
				env = messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))
			}
			client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithEnvironment(env))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			ctx := testwait.Context(t)
			const role = "explicit-logical"
			item := contracts.MessageEnvelope(contracts.Message{Source: "agent", Text: "body"}, contracts.RoleTopicPrefix+role, "key")
			identity := &KeptCopyIdentity{Key: MsgIDKey(item).String(), Role: role, Attempt: 2}
			for _, logical := range []string{"unrelated", KeptMsgID(identity.Key, role), identity.LogicalID() + KeptAfterSeparator + "3"} {
				if _, err := client.PublishStoredAckKeptFor(ctx, KeptRoleSubject(role), item, logical, Keep{WriterCopy: identity}); !errors.Is(err, ErrInvalidKeptIdentity) {
					t.Errorf("explicit coordinates accepted logical ID %q: %v", logical, err)
				}
			}
			info, err := client.JS().StreamInfo(Stream, nats.Context(ctx))
			if err != nil || info.State.Msgs != 0 {
				t.Fatalf("contradictory coordinates reached storage: %+v, %v", info, err)
			}
			if !keyed {
				if _, err := client.PublishStoredAck(ctx, KeptRoleSubject(role), item, identity.LogicalID()); err != nil {
					t.Fatalf("missing coordinates changed the legacy writer contract: %v", err)
				}
			}
		})
	}
}

func TestMalformedReservedStorageIDsNeverAcquireKeptAuthority(t *testing.T) {
	t.Parallel()
	const role = "reserved-kept"
	item := contracts.MessageEnvelope(contracts.Message{Source: "agent", Text: "body"}, contracts.RoleTopicPrefix+role, "key")
	identity := &KeptCopyIdentity{Key: MsgIDKey(item).String(), Role: role, Attempt: 1, After: 3}
	for _, msgID := range []string{storageIDPrefix, storageIDPrefix + "short", storageIDPrefix + strings.Repeat("A", 64)} {
		stored := StoredMessage{Subject: KeptRoleSubject(role), Sequence: 9, MsgID: msgID, Keep: Keep{Copy: identity}}
		if !InvalidKeptIdentity(stored, item, role) || KeptCopyFormer(stored, item, role) {
			t.Errorf("malformed reserved ID acquired kept authority: %q", msgID)
		}
		if _, _, valid := KeptFrameOriginal(stored, item, role); valid {
			t.Errorf("malformed reserved ID acquired original-frame coordinates: %q", msgID)
		}
		if _, _, valid := ValidatedKeptAttempt(stored, item, role); valid {
			t.Errorf("malformed reserved ID acquired an attempt: %q", msgID)
		}
	}
}

func TestClearKeptCoordinatesRemainReadableWithReservedCallerPrefixes(t *testing.T) {
	t.Parallel()
	const role = "reserved-caller-key"
	for _, key := range []string{storageIDPrefix + "mine", storageIDPrefix + strings.Repeat("a", 64)} {
		for _, source := range []struct {
			frame   uint64
			attempt int
		}{{0, 1}, {0, 2}, {41, 1}} {
			for _, after := range []uint64{0, 49} {
				frame := source.frame
				item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "retained mail"}, contracts.RoleTopicPrefix+role, key)
				identity := KeptCopyIdentity{Key: key, Role: role, Frame: frame, Attempt: source.attempt, After: after}
				if frame != 0 {
					item.DedupeKey = TakenFrameDedupeKey(key, item.Source, frame)
				}
				stored := StoredMessage{Subject: KeptRoleSubject(role), Sequence: 50, MsgID: identity.LogicalID()}
				if InvalidKeptIdentity(stored, item, role) {
					t.Fatalf("a clear caller key was treated as a malformed storage id: %q", stored.MsgID)
				}
				if attempt, gotAfter, valid := ValidatedKeptAttempt(stored, item, role); !valid || attempt != source.attempt || gotAfter != after {
					t.Fatalf("clear coordinates were lost for %q: attempt %d, after %d, valid %t", stored.MsgID, attempt, gotAfter, valid)
				}
				if former := KeptCopyFormer(stored, item, role); former != (frame != 0 || after != 0) {
					t.Errorf("former-holder uncertainty for %q = %t", stored.MsgID, former)
				}
				if frame != 0 {
					if original, sequence, valid := KeptFrameOriginal(stored, item, role); !valid || original != key || sequence != frame {
						t.Fatalf("clear original frame was lost: %q, %d, %t", original, sequence, valid)
					}
					item.DedupeKey = WithdrawnCopyPrefix + item.DedupeKey
					if !WithdrawnKeptFrame(stored, item, role) {
						t.Fatalf("clear withdrawal became mail: %q", stored.MsgID)
					}
				}
			}
		}
	}
}

func TestAnOmittedKeepKeyIsReadOnlyFromAValidatedKeyedCopy(t *testing.T) {
	t.Parallel()
	const role, key, frame = "omitted-keep-key", "publish.original", uint64(7)
	subject, keyed := KeptRoleForSubject(time.Hour, role), storageIDPrefix+strings.Repeat("a", 64)
	copied := contracts.MessageEnvelope(contracts.Message{Source: "agent", Text: "timed mail"}, contracts.RoleTopicPrefix+role, TakenFrameDedupeKey(key, "agent", frame))
	mark, other := copied, copied
	mark.DedupeKey, other.DedupeKey = WithdrawnCopyPrefix+copied.DedupeKey, TakenFrameDedupeKey("publish.another", "agent", frame)
	const metadata = "Envoy-Kept-Copy: 1 1 7 0 cHVibGlzaC5vcmlnaW5hbA\r\n"
	for _, row := range []struct {
		name, subject, msgID, headers string
		sequence                      uint64
		item                          contracts.Envelope
		want                          string
	}{
		{"a takeover copy", subject, keyed, metadata, 9, copied, key},
		{"its withdrawal mark", subject, keyed, metadata, 9, mark, key},
		{"a copy that names a keep key of its own", subject, keyed, metadata + "Envoy-Keep-Key: dispatch-41\r\n", 9, copied, "dispatch-41"},
		{"a copy that names an empty keep key", subject, keyed, metadata + "Envoy-Keep-Key: \r\n", 9, copied, ""},
		{"metadata of another message", subject, keyed, metadata, 9, other, ""},
		{"metadata beside a clear id", subject, TakenFrameMsgID(key, role, frame), metadata, 9, copied, ""},
		{"no metadata", subject, keyed, "", 9, copied, ""},
		{"no stored sequence", subject, keyed, metadata, 0, copied, ""},
		{"a copy whose stream was numbered anew", subject, keyed, strings.Replace(metadata, " 7 0 ", " 7 90 ", 1), 9, copied, key},
		{"another role's lane", KeptRoleForSubject(time.Hour, "another-role"), keyed, metadata, 9, copied, ""},
		{"a listener forward rather than a kept lane", "notifications.agent.ses_omitted_keep_key", keyed, metadata, 9, copied, ""},
	} {
		data, err := json.Marshal(row.item)
		if err != nil {
			t.Fatal(err)
		}
		answer := &storedAnswer{Subject: row.subject, Sequence: row.sequence, Data: data,
			Header: []byte("NATS/1.0\r\nNats-Msg-Id: " + row.msgID + "\r\nEnvoy-Keep-For: 1h0m0s\r\n" + row.headers + "\r\n")}
		if stored := answer.stored(); stored.Keep.For != time.Hour || stored.Keep.Key != row.want {
			t.Errorf("%s reads a keep of %s under %q, want 1h0m0s under %q", row.name, stored.Keep.For, stored.Keep.Key, row.want)
		}
	}
}

func TestKeyedTakeoversOmitOnlyWireEquivalentKeepKeys(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, key, header string
		keyed             bool
		frame             uint64
		omitted           bool
	}{
		{"clear/ordinary/raw-different", "line\nbreak ", "\tline\rbreak", false, 0, false},
		{"clear/takeover/raw-different", "line\nbreak ", "\tline\rbreak", false, 7, false},
		{"keyed/ordinary/raw-different", "line\nbreak ", "\tline\rbreak", true, 0, false},
		{"keyed/takeover/identical", "original", "original", true, 7, true},
		{"keyed/takeover/newline", "line\nbreak", "line break", true, 7, true},
		{"keyed/takeover/carriage-return", "line\rbreak", "line break", true, 7, true},
		{"keyed/takeover/crlf", "line\r\nbreak", "line  break", true, 7, true},
		{"keyed/takeover/edge-whitespace", " \toriginal\r\n", "original", true, 7, true},
		{"keyed/takeover/raw-different", "line\nbreak ", "\tline\rbreak", true, 7, true},
		{"keyed/takeover/distinct", "original", "dispatch-41", true, 7, false},
		{"keyed/takeover/uncollapsed-spaces", "line\r\nbreak", "line break", true, 7, false},
		{"keyed/takeover/non-ASCII-whitespace", "\u00a0original\u00a0", "original", true, 7, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := &Client{}
			if row.keyed {
				client.messageIDKey = new(MessageIDKey)
			}
			const role = "wire-equivalent-keep-key"
			item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "timed mail"}, contracts.RoleTopicPrefix+role, row.key)
			identity := &KeptCopyIdentity{Key: row.key, Role: role, Frame: row.frame, Attempt: 1}
			if row.frame != 0 {
				item.DedupeKey = TakenFrameDedupeKey(row.key, "dispatch", row.frame)
			}
			keep := KeepFor(time.Hour, row.header)
			header, err := client.envelopeHeader(KeptRoleForSubject(time.Hour, role), item, identity.LogicalID(), identity, keep.header())
			if err != nil {
				t.Fatal(err)
			}
			values := header.Values(KeptKeepKeyHeader)
			if row.omitted {
				if len(values) != 0 {
					t.Fatal("the keyed takeover retained a wire-equivalent keep header")
				}
				for _, withdrawn := range []bool{false, true} {
					copy := item
					if withdrawn {
						copy.DedupeKey = WithdrawnCopyPrefix + copy.DedupeKey
					}
					header, err := client.envelopeHeader(KeptRoleForSubject(time.Hour, role), copy, identity.LogicalID(), identity, keep.header())
					if err != nil || len(header.Values(KeptKeepKeyHeader)) != 0 {
						t.Fatalf("wire-equivalent copy header was not omitted: %v", err)
					}
					data, err := json.Marshal(copy)
					if err != nil {
						t.Fatal(err)
					}
					for _, second := range []string{"", `,"Dedupe_Key":"another"`} {
						answer := &storedAnswer{Subject: KeptRoleForSubject(time.Hour, role), Sequence: 9, Data: []byte(strings.TrimSuffix(string(data), "}") + second + "}"),
							Header: []byte("NATS/1.0\r\nNats-Msg-Id: " + header.Get(nats.MsgIdHdr) +
								"\r\nEnvoy-Keep-For: 1h0m0s\r\nEnvoy-Kept-Copy: " + header.Get(keptIdentityHeader) + "\r\n\r\n")}
						stored := answer.stored()
						original, sequence, valid := KeptFrameOriginal(stored, copy, role)
						if !valid || original != row.key || sequence != row.frame || stored.Keep.Key != row.key ||
							WithdrawnKeptFrame(stored, copy, role) != withdrawn {
							t.Fatalf("omission lost the raw original key or withdrawal identity of a message with a second key %q", second)
						}
					}
				}
			} else if len(values) != 1 || values[0] != row.header {
				t.Fatal("the writer changed a keep header outside keyed wire-equivalent omission")
			}
			if identity.Key != row.key || keep.Key != row.header {
				t.Fatal("header omission changed a raw identity or keep input")
			}
		})
	}
}
