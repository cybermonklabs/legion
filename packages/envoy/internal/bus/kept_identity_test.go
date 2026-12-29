package bus

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
				if canonicalStorageID(stored.MsgID) != keyed {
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
		func(s *StoredMessage) {
			s.Keep.Copy = &KeptCopyIdentity{Key: identity.Key, Role: role, Attempt: 2, After: 9}
		},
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
	_, uri := testnats.StartConfig(t, "max_payload: 4096\n", []string{"-js"}, true)
	client, err := ConnectOwningStream([]string{uri}, WithEnvironment(messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	const subject, role = "notifications.agent.ses_accepted_mail", "accepted-mail"
	item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "accepted"}, subject, strings.Repeat("k", 1_000))
	item.Role = role
	sizeEnvelopeJSON(t, &item, 4096-max(MessageBytes(&nats.Msg{Header: windowHeader(physicalMessageID(storageIDPrefix + strings.Repeat("a", 64)))}), RelayFrameHeaderBytes(subject)))
	if err := client.RoleCopyAdmissionTooLarge(subject, item, Keep{}); !errors.Is(err, ErrTooLarge) {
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
	item.Payload = copy.Payload
	if err := client.RoleCopyAdmissionTooLarge(subject, item, Keep{}); err != nil {
		t.Fatalf("copy at the boundary with its kept-at header was refused: %v", err)
	}
	item.Payload += "p"
	var metadata *KeptMetadataTooLargeError
	if err := client.RoleCopyAdmissionTooLarge(subject, item, Keep{}); !errors.As(err, &metadata) {
		t.Fatalf("copy one byte past the kept-at boundary: %v", err)
	}
}
