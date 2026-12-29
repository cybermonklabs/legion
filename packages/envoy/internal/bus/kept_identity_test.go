package bus

import (
	"encoding/json"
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
				logical := KeptAttemptMsgID(MsgIDKey(item).String(), role, index+1)
				subject := KeptRoleSubject(role)
				switch path {
				case "stored":
					_, err = writer.PublishStoredAck(ctx, subject, item, logical)
				case "async":
					err = <-writer.WindowUntil(nil).PublishStoredAsync(subject, item, logical)
				case "request":
					err = <-writer.WindowUntil(nil).Request(subject, item, RequestOptions{MsgID: logical, Timeout: time.Second})
				}
				if err != nil {
					t.Fatal(err)
				}
				stored, err := reader.LastStoredMessage(ctx, subject)
				if err != nil {
					t.Fatal(err)
				}
				if stored.Keep.Copy == nil || stored.Keep.CopyInvalid {
					t.Fatalf("%s stored no valid reader metadata: %+v", path, stored.Keep)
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
	subject := KeptRoleSubject(role)
	key := "boundary-" + strings.Repeat("k", 300)
	item := contracts.MessageEnvelope(contracts.Message{Source: "agent", Text: "body"}, contracts.RoleTopicPrefix+role, key)
	logical := KeptMsgID(MsgIDKey(item).String(), role)
	identity := `{"key":"envoy.caller.` + key + `","role":"size-identity","attempt":1}`
	header := nats.Header{nats.MsgIdHdr: {storageIDPrefix + strings.Repeat("a", 64)}, keptIdentityHeader: {identity}}
	limit := writer.PayloadLimit()
	size := int(limit) - MessageBytes(&nats.Msg{Header: header})
	sizeEnvelopeJSON(t, &item, size)
	if err := writer.RelayFrameTooLarge(subject, item, logical, Keep{}); err != nil {
		t.Fatalf("preflight at boundary: %v", err)
	}
	ack, err := writer.PublishStoredAck(ctx, subject, item, logical)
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
	if err := writer.RelayFrameTooLarge(subject, item, logical, Keep{}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("preflight one byte beyond: %v", err)
	}
	if _, err := writer.PublishStoredAck(ctx, subject, item, logical); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("publish one byte beyond: %v", err)
	}
	raw, err := writer.JS().GetMsg(Stream, ack.Sequence, nats.Context(ctx))
	if err != nil || int64(MessageBytes(&nats.Msg{Header: raw.Header, Data: raw.Data})) != limit {
		t.Fatalf("stream boundary mismatch: %v", err)
	}
	var decoded KeptCopyIdentity
	if err := json.Unmarshal([]byte(raw.Header.Get(keptIdentityHeader)), &decoded); err != nil || decoded.Key != "envoy.caller."+key {
		t.Fatalf("stored identity: %+v, %v", decoded, err)
	}
}
