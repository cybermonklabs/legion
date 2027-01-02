package bus

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestMessageIDConfigurationFailsBeforeAnyConstructorDials(t *testing.T) {
	t.Parallel()
	for _, background := range []bool{false, true} {
		for _, construct := range []func([]string, ...ConnectOption) (*Client, error){Connect, ConnectOwningStream} {
			for _, path := range []string{messageIDKeyTestFile(t, "malformed"), t.TempDir() + "/missing"} {
				uri, dials := dialsCounted(t)
				options := []ConnectOption{WithEnvironment(messageIDKeyTestLookup(path))}
				if background {
					options = append(options, WithConnectInBackground())
				}
				client, err := construct([]string{uri}, options...)
				if client != nil {
					client.Close()
				}
				if err == nil || !strings.Contains(err.Error(), MessageIDKeyFileEnvVar) || dials.Load() != 0 {
					t.Fatalf("configuration was not refused before dialing: %v, %d dials", err, dials.Load())
				}
			}
		}
	}
}

func TestMessageIDClientsReadTheKeyOnceAndKeepTheirLoadedIdentity(t *testing.T) {
	t.Parallel()
	for _, background := range []bool{false, true} {
		name := "foreground"
		if background {
			name = "background"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			path := messageIDKeyTestFile(t, messageIDKeyTestHex)
			var reads atomic.Int32
			lookup := func(name string) (string, bool) {
				if name == MessageIDKeyFileEnvVar {
					reads.Add(1)
					return path, true
				}
				return "", false
			}
			logs := captureLogs()
			options := []ConnectOption{WithEnvironment(lookup), WithLogger(logs.logger)}
			if background {
				options = append(options, WithConnectInBackground())
			}
			client, err := ConnectOwningStream([]string{uri}, options...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "same input"}, "notifications.dispatch.key-once", "dispatch-key-once")
			ctx := testwait.Context(t)
			if background {
				testwait.Until(t, "the background client's notification stream", func() (bool, bool) {
					js := client.JS()
					if js == nil || !client.Connected() {
						return false, false
					}
					_, err := js.StreamInfo(Stream, nats.Context(ctx))
					return err == nil, err == nil
				})
			}
			first, err := client.PublishAckWithin(ctx, item)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("invalid after startup"), 0600); err != nil {
				t.Fatal(err)
			}
			again, err := client.PublishAckWithin(ctx, item)
			if err != nil || !again.Duplicate || again.Sequence != first.Sequence || reads.Load() != 1 {
				t.Fatalf("loaded identity changed: %+v, %v; %d configuration reads", again, err, reads.Load())
			}
			client.Close()
			if !strings.Contains(logs.String(), `"available":true`) || !strings.Contains(logs.String(), `"fingerprint":"6c86c6aac5fb"`) || strings.Contains(logs.String(), messageIDKeyTestHex) {
				t.Fatalf("startup key report: %s", logs.String())
			}
			if replacement, err := Connect([]string{uri}, WithEnvironment(lookup)); err == nil {
				replacement.Close()
				t.Fatal("a new process accepted the malformed replacement file")
			}
		})
	}
}

func TestMatchingSynchronousAndWindowProducersShareKeyedSequences(t *testing.T) {
	t.Parallel()
	urls := []string{testnats.URL(t)}
	lookup := messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))
	listener, err := ConnectOwningStream(urls, WithEnvironment(lookup))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(listener.Close)
	dispatch, err := Connect(urls, WithEnvironment(lookup))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dispatch.Close)
	ctx := testwait.Context(t)
	const role, holder = "matching-producers", "ses_matching_producers"
	item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "matching"}, contracts.RoleTopicPrefix+role, "dispatch-42")
	kept := KeptRoleSubject(role)
	identity := &KeptCopyIdentity{Key: item.DedupeKey, Role: role, Attempt: 1}
	first, err := listener.PublishStoredAckKeptFor(ctx, kept, item, identity.LogicalID(), Keep{WriterCopy: identity})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-dispatch.WindowUntil(nil).PublishStoredAsync(kept, item, identity.LogicalID(), identity); err != nil {
		t.Fatal(err)
	}
	forward := item
	forward.DedupeKey = "envoy.role.forward.dispatch-42"
	subject := contracts.LegacyAgentSubject(holder)
	logical := "envoy.role.forward.dispatch-42:" + subject
	second, err := listener.PublishStoredAck(ctx, subject, forward, logical)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-dispatch.WindowUntil(nil).Request(subject, forward, RequestOptions{MsgID: logical, Timeout: testwait.Remaining(t, time.Second)}); err != nil {
		t.Fatal(err)
	}
	queued := contracts.AgentSendEnvelope(holder, "queued", contracts.Message{Source: "dispatch", Text: "direct"})
	third, err := listener.PublishAckWithin(ctx, queued)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-dispatch.WindowUntil(nil).PublishAsync(queued); err != nil {
		t.Fatal(err)
	}
	form, _, err := contracts.DispatchSessionCopyNames("CORE", holder)
	if err != nil {
		t.Fatal(err)
	}
	moved, err := listener.PublishAckAsKeptFor(ctx, form, queued, StoredMsgID(queued), Keep{})
	if err != nil || !moved.Duplicate || moved.Sequence != third.Sequence {
		t.Fatalf("a copy that moved to %s = %+v, %v; want the copy stored at %d", form, moved, err, third.Sequence)
	}
	if err := <-dispatch.WindowUntil(nil).PublishStoredAsync(form, queued, StoredMsgID(queued), nil); err != nil {
		t.Fatal(err)
	}
	setStreamAllowsBatches(t, listener.Conn, true)
	batched := contracts.AgentSendEnvelope(holder, "batched", contracts.Message{Source: "dispatch", Text: "batched"})
	batch := testwait.Receive(t, "the fast batch that repeats the queued send", dispatch.WindowUntil(nil).PublishBatchAsync(ctx, AsPublished([]contracts.Envelope{queued, batched})).Outcome)
	if batch.Err != nil || batch.Stored != 2 {
		t.Fatalf("the fast batch that repeats the queued send = %+v, want both items covered", batch)
	}
	dispatch.Close()
	dispatch, err = Connect(urls, WithEnvironment(lookup))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dispatch.Close)
	for _, row := range []struct {
		subject string
		item    contracts.Envelope
		logical string
		seq     uint64
	}{
		{kept, item, KeptMsgID(item.DedupeKey, role), first.Sequence},
		{subject, forward, logical, second.Sequence},
		{queued.Topic, queued, StoredMsgID(queued), third.Sequence},
		{batched.Topic, batched, StoredMsgID(batched), third.Sequence + 1},
	} {
		ack, err := dispatch.PublishStoredAckKeptFor(ctx, row.subject, row.item, row.logical, Keep{WriterCopy: identity})
		if err != nil || !ack.Duplicate || ack.Sequence != row.seq {
			t.Fatalf("restarted producer disagrees: %+v, %v; want %d", ack, err, row.seq)
		}
	}
	info, err := listener.JS().StreamInfo(Stream, nats.Context(ctx))
	if err != nil || info.State.Msgs != 4 {
		t.Fatalf("matching producers stored more than one copy each: %+v, %v", info, err)
	}
}

func TestAKeyedStoredKeepRefusesItsSubjectBeforeItsCoordinates(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithEnvironment(messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "body"}, contracts.RoleTopicPrefix+"subject-first", "dispatch-subject-first")
	if _, err := client.PublishStoredAck(testwait.Context(t), KeptRoleSubject("two words"), item, "dispatch-subject-first"); !errors.Is(err, ErrInvalidSubject) {
		t.Fatalf("a keyed keep without coordinates on a subject holding a space = %v, want %v", err, ErrInvalidSubject)
	}
}

func TestKeyedWritersEncodeCanonicalLookingLogicalIDsAndKeepExceptionsUnidentified(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithEnvironment(messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "body"}, "notifications.dispatch.independent", "dispatch-independent")
	independent := storageIDPrefix + strings.Repeat("a", 64)
	ack, err := client.publishStoredEnvelopeAs(ctx, item.Topic, item, physicalMessageID(independent), nil, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := client.NextStoredMessage(ctx, item.Topic, ack.Sequence)
	if err != nil || stored.MsgID != independent {
		t.Fatalf("independent ID changed: %q, %v", stored.MsgID, err)
	}
	logical, err := client.PublishStoredAck(ctx, item.Topic, item, independent)
	if err != nil || logical.Duplicate {
		t.Fatalf("caller-controlled canonical-looking input was mistaken for physical identity: %+v, %v", logical, err)
	}
	item.Topic = ExceptionTopicPrefix + contracts.RoleTopicPrefix + "independent"
	info, err := client.JS().StreamInfo(Stream, nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	info.Config.Subjects = append(info.Config.Subjects, item.Topic)
	if _, err := client.JS().UpdateStream(&info.Config, nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	one, err := client.PublishAckOn(ctx, item, StoredMsgID(item), true)
	if err != nil {
		t.Fatal(err)
	}
	two, err := client.PublishAckOn(ctx, item, StoredMsgID(item), true)
	if err != nil || two.Duplicate || one.Sequence == two.Sequence {
		t.Fatalf("empty exception identity gained deduplication: %+v, %+v, %v", one, two, err)
	}
	stored, err = client.NextStoredMessage(context.Background(), item.Topic, one.Sequence)
	if err != nil || stored.MsgID != "" {
		t.Fatalf("exception gained a storage ID: %q, %v", stored.MsgID, err)
	}
}

func TestIndependentOwnIDWritersRemainPhysicalWithAKey(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithEnvironment(messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "body"}, "notifications.dispatch.independent-own", "dispatch-independent-own")
	item.SourceEventID = "independent-random-ci-event"
	ack, err := client.publishOnOwnID(ctx, item, physicalMessageID(item.SourceEventID), Stream, testwait.Remaining(t, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := client.NextStoredMessage(ctx, item.Topic, ack.Sequence)
	if err != nil || stored.MsgID != item.SourceEventID {
		t.Fatalf("independent own-ID writer was re-encoded: %q, %v", stored.MsgID, err)
	}
}

func TestAGithubRateReportIsStoredOnceUnderItsEventID(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithEnvironment(messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	report := func(seq int64) contracts.Envelope {
		return contracts.GithubRateEnvelope("dispatch", "github-rate.dispatch.d.p/1.1.none.dispatch."+strconv.FormatInt(seq, 10),
			contracts.GithubRateSubject(contracts.GithubRateScopeNone, "dispatch", ""),
			contracts.GithubRateSummary("dispatch", contracts.GithubRateScopeNone, "dispatch", seq, 0, 0), []byte(`{}`))
	}
	first, second := report(1), report(2)
	if first.EventID == second.EventID {
		t.Fatalf("two reports have one event id, %q", first.EventID)
	}
	for _, send := range []struct {
		item      contracts.Envelope
		duplicate bool
	}{{first, false}, {first, true}, {second, false}} {
		ack, err := client.PublishGithubRate(ctx, send.item)
		if err != nil || ack.Duplicate != send.duplicate {
			t.Fatalf("publish %s: %+v, %v; want duplicate %t", send.item.SourceEventID, ack, err, send.duplicate)
		}
		stored, err := client.NextStoredMessage(ctx, send.item.Topic, ack.Sequence)
		if err != nil || stored.MsgID != send.item.EventID {
			t.Fatalf("%s is stored under %q, %v; want its event id %q", send.item.SourceEventID, stored.MsgID, err, send.item.EventID)
		}
	}
}

func TestKeyedDefaultAndTimedKeepsRetainTheirSharedSequence(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithEnvironment(messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	const role = "matching-keep-lanes"
	item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "one logical keep"}, contracts.RoleTopicPrefix+role, "dispatch-keep-lanes")
	logical := KeptMsgID(item.DedupeKey, role)
	identity := &KeptCopyIdentity{Key: item.DedupeKey, Role: role, Attempt: 1}
	first, err := client.PublishStoredAckKeptFor(ctx, KeptRoleSubject(role), item, logical, Keep{WriterCopy: identity})
	if err != nil {
		t.Fatal(err)
	}
	timed, err := client.PublishStoredAckKeptFor(ctx, KeptRoleForSubject(time.Hour, role), item, logical, Keep{For: time.Hour, Key: item.DedupeKey, WriterCopy: identity})
	if err != nil || !timed.Duplicate || timed.Sequence != first.Sequence {
		t.Fatalf("timed lane split the legacy keep's identity: %+v, %v; first %+v", timed, err, first)
	}
	other := item
	other.EventID, other.DedupeKey = "timed-first-event", "dispatch-timed-first"
	identity = &KeptCopyIdentity{Key: other.DedupeKey, Role: role, Attempt: 1}
	logical = identity.LogicalID()
	first, err = client.PublishStoredAckKeptFor(ctx, KeptRoleForSubject(time.Hour, role), other, logical, Keep{For: time.Hour, Key: other.DedupeKey, WriterCopy: identity})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := client.PublishStoredAckKeptFor(ctx, KeptRoleSubject(role), other, logical, Keep{WriterCopy: identity})
	if err != nil || !plain.Duplicate || plain.Sequence != first.Sequence {
		t.Fatalf("default lane split the timed keep's identity: %+v, %v; first %+v", plain, err, first)
	}
}

func TestCanonicalSessionAliasesShareOneStoredSequenceInBothModes(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		name := "clear"
		if keyed {
			name = "keyed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := lookupOf(nil)
			if keyed {
				env = messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))
			}
			client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithEnvironment(env))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			ctx := testwait.Context(t)
			const old = "notifications.agent.ses_alias"
			const current = "notifications.agent.INFRA.ses_alias"
			item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "same session copy"}, old, "dispatch-alias")
			logical := StoredMsgID(item)
			first, err := client.PublishStoredAck(ctx, old, item, logical)
			if err != nil {
				t.Fatal(err)
			}
			item.Topic = current
			again, err := client.PublishStoredAck(ctx, current, item, logical)
			if err != nil || !again.Duplicate || again.Sequence != first.Sequence {
				t.Fatalf("aliases split one logical publication: first %+v, again %+v, %v", first, again, err)
			}
			stored, err := client.NextStoredMessage(ctx, old, first.Sequence)
			if err != nil || (!keyed && stored.MsgID != logical) || KeyedMessageID(stored.MsgID) != keyed {
				t.Fatalf("stored identity changed mode: %q, %v", stored.MsgID, err)
			}
		})
	}
}

func TestOnlyAnEnvoyLaneStoresItsWritersMessageIDUnderAKey(t *testing.T) {
	t.Parallel()
	client := &Client{messageIDKey: new(MessageIDKey)}
	wake, err := native.BrokerWakeSubject("ses_a")
	if err != nil {
		t.Fatal(err)
	}
	notice, err := native.NoticeSubject("PRIV", "ses_a")
	if err != nil {
		t.Fatal(err)
	}
	private := contracts.PrivateSubject("PRIV", contracts.DispatchRecordSubject("PRIV", "PRIV-1", "plan.recorded"))
	wakeID, noticeID := laneMessageID(t, wake), laneMessageID(t, notice)
	for _, row := range []struct {
		name, subject, logical string
		plain                  bool
	}{
		{"the broker's wake lane", wake, wakeID, true},
		{"the notice lane", notice, noticeID, true},
		{"a private record", private, "dispatch-42", false},
		{"a private record with a wake's id", private, wakeID, false},
		{"a private record with a notice's id", private, noticeID, false},
		{"a session's agent subject with a notice's id", contracts.LegacyAgentSubject("ses_a"), noticeID, false},
	} {
		header, err := client.envelopeHeader(row.subject, contracts.Envelope{}, row.logical, nil, nil)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if stored := header.Get(nats.MsgIdHdr); (stored == row.logical) != row.plain || KeyedMessageID(stored) == row.plain {
			t.Errorf("%s, on %s: the id %q is stored as %q, want it as it is: %t", row.name, row.subject, row.logical, stored, row.plain)
		}
	}
}
