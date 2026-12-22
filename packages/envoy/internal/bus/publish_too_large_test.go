package bus

import (
	"context"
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
)

// NATS takes a message only whole, and two limits decide what whole can be: nats.go refuses a
// message past the server's max payload before sending it, and the server closes the connection
// over a protocol line past its max control line (4 KiB by default), which a long enough subject
// makes. Both are ErrTooLarge, which names the size. A subject NATS does not accept, one holding
// whitespace or an empty token (which no stream's subjects match, so a JetStream publish waits out
// its deadline for an answer that never comes), is ErrInvalidSubject. Each is an ErrRefused, which
// a caller answers as a refusal rather than a failure to retry, and none may close the connection
// every subscription and watcher of the client runs on.
func TestPublishRefusesAnEnvelopeNATSCannotTakeWhole(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	envelope := func(topic, payload string) contracts.Envelope {
		return contracts.Envelope{
			EventID:        "event",
			Source:         "github",
			SourceEventID:  "delivery",
			Topic:          topic,
			DedupeKey:      "github.delivery",
			IssuedAt:       contracts.NowMillis(),
			PayloadSummary: "push to a branch",
			Payload:        payload,
			TraceID:        "trace",
		}
	}
	push := "notifications.github.acme.widgets.push.branch."
	for _, tc := range []struct {
		name     string
		envelope contracts.Envelope
		want     error
		says     string
	}{
		{"a subject past the server's protocol line", envelope(push+strings.Repeat("r", 5000), "{}"), ErrTooLarge, "a subject of 5046 bytes"},
		{"a subject one byte past the bound", envelope(push+strings.Repeat("r", maxSubjectBytes-len(push)+1), "{}"), ErrTooLarge, "a subject of 4033 bytes, past 4032"},
		{"a payload past the server's max payload", envelope(push+"main", strings.Repeat("p", 1<<20)), ErrTooLarge, "max payload of 1048576 bytes"},
		{"a core subject past the server's protocol line", envelope(contracts.RoleTopicPrefix+strings.Repeat("r", 5000), "{}"), ErrTooLarge, "a subject of 5019 bytes"},
		{"a subject holding a space", envelope(push+"ci yml", "{}"), ErrInvalidSubject, `"notifications.github.acme.widgets.push.branch.ci yml"`},
		{"a subject holding an empty token", envelope(contracts.LegacyAgentSubject("sess..x"), "{}"), ErrInvalidSubject, `"notifications.agent.sess..x"`},
		{"a subject ending in an empty token", envelope(push+"main.", "{}"), ErrInvalidSubject, `"notifications.github.acme.widgets.push.branch.main."`},
		{"a core subject holding an empty token", envelope(contracts.RoleTopicPrefix+"a..b", "{}"), ErrInvalidSubject, `"notifications.role.a..b"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := client.Publish(tc.envelope)
			if !errors.Is(err, tc.want) || !errors.Is(err, ErrRefused) {
				t.Fatalf("publish error = %v, want %v, an ErrRefused", err, tc.want)
			}
			if !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("publish error = %q, want it to say %q", err, tc.says)
			}
			if !client.Conn.IsConnected() {
				t.Fatalf("the refusal left the connection %v, want it connected", client.Conn.Status())
			}
			// The control: the same connection still publishes an envelope that fits.
			if err := client.Publish(envelope(push+"main", "{}")); err != nil {
				t.Fatalf("publish after the refusal: %v", err)
			}
		})
	}
	// The bound itself publishes: its line, reply inbox and sizes included, is within the server's.
	if err := client.Publish(envelope(push+strings.Repeat("r", maxSubjectBytes-len(push)), "{}")); err != nil {
		t.Fatalf("publish on a subject of %d bytes: %v", maxSubjectBytes, err)
	}
	if !client.Conn.IsConnected() {
		t.Fatalf("a subject at the bound left the connection %v, want it connected", client.Conn.Status())
	}
}

// TooLargeToPublish measures an envelope as a publish encodes it and refuses it past the server's
// max payload in the words of the publish's own refusal, sending nothing. The bound is exact: an
// envelope whose JSON is the max payload to the byte is not refused, and one byte more is. The
// JSON is what counts, not the payload's length: a payload of '<', which the encoding writes as
// six bytes each (\u003c), is refused though the payload alone is a quarter of the bound. An
// envelope stored under a Nats-Msg-Id (envelopeMsgID) is measured with that header, so the rows
// that weigh the JSON alone carry neither an event id nor a dedupe key naming their event. A client
// that has not connected yet knows no max payload and refuses nothing, leaving the publish to
// answer for itself. A cached limit left below the server's refuses nothing by itself: an envelope
// within the server's limit is let through, and one past it is refused naming the server's limit,
// under an ended ctx too, since a free lock answers the read of that limit within readWithin's
// floor.
func TestTooLargeToPublishRefusesWhatThePublishWouldWithoutSendingIt(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	maxPayload := int(client.Conn.MaxPayload())
	envelope := func(payload string) contracts.Envelope {
		return contracts.Envelope{
			EventID:        "",
			Source:         "agent",
			SourceEventID:  "source-event",
			Topic:          "notifications.team.too-large",
			DedupeKey:      "publish.too-large",
			IssuedAt:       contracts.NowMillis(),
			PayloadSummary: "a message measured against the max payload",
			Payload:        payload,
			TraceID:        "trace",
		}
	}
	encodedSize := func(item contracts.Envelope) int {
		encoded, err := json.Marshal(item)
		if err != nil {
			t.Fatalf("encode the envelope: %v", err)
		}
		return len(encoded)
	}
	// Each byte of a payload of 'p' encodes as one, so the payload that brings the envelope to the
	// max payload exactly is the bound less what the rest of the envelope weighs.
	fill := maxPayload - (encodedSize(envelope("p")) - 1)
	atBound, pastBound := envelope(strings.Repeat("p", fill)), envelope(strings.Repeat("p", fill+1))
	if size := encodedSize(atBound); size != maxPayload {
		t.Fatalf("UNKNOWN: the envelope at the bound encodes to %d bytes, want the max payload, %d", size, maxPayload)
	}
	escaped := envelope(strings.Repeat("<", maxPayload/4))

	sentBefore := client.Conn.Stats().OutMsgs
	if err := client.TooLargeToPublish(ctx, atBound); err != nil {
		t.Fatalf("an envelope of exactly the max payload, %d bytes, was refused: %v", maxPayload, err)
	}
	for _, refused := range []struct {
		name string
		item contracts.Envelope
	}{
		{"an envelope one byte past the max payload", pastBound},
		{"a payload a quarter of the bound that encodes past it", escaped},
	} {
		err := client.TooLargeToPublish(ctx, refused.item)
		if !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) {
			t.Fatalf("%s: %v, want an ErrRefused naming ErrTooLarge", refused.name, err)
		}
		says := fmt.Sprintf("an envelope of %d bytes against the server's max payload of %d bytes", encodedSize(refused.item), maxPayload)
		if !strings.Contains(err.Error(), says) {
			t.Fatalf("%s: %q, want it to say %q", refused.name, err, says)
		}
	}
	if sent := client.Conn.Stats().OutMsgs - sentBefore; sent != 0 {
		t.Fatalf("the size checks sent %d messages, want none", sent)
	}

	// The publish's own refusal of the same envelope, which nats.go makes, says the same.
	checked := client.TooLargeToPublish(ctx, pastBound)
	if published := client.Publish(pastBound); published == nil || published.Error() != checked.Error() {
		t.Fatalf("the publish of the envelope one byte past the bound answered %v, want the check's own refusal %q", published, checked)
	}

	// An envelope stored under a Nats-Msg-Id (envelopeMsgID: its dedupe key and topic where the key
	// names its event, else its event id and topic) carries that header, and the send weighs it with
	// the data (checkEnvelopePayload), so the check counts it too: the bound is still exact with the
	// header, and an envelope whose JSON alone fits is refused when the header takes it past, in the
	// same words as its publish's refusal.
	for _, stored := range []struct {
		name string
		// mint is the row's envelope around payload, earns reports whether it takes the row's
		// id, and id is the Nats-Msg-Id the row expects it stored under.
		mint  func(payload string) contracts.Envelope
		earns func(contracts.Envelope) bool
		id    func(contracts.Envelope) string
	}{
		{"an envelope whose dedupe key names its event", func(payload string) contracts.Envelope {
			item := envelope(payload)
			item.DedupeKey = "publish." + strings.Repeat("0123456789abcdef", 2)
			return item
		}, contracts.DedupeKeyNamesTheUpstreamEvent, func(item contracts.Envelope) string { return ForwardMsgID(item.DedupeKey, item.Topic) }},
		{"an envelope with an event id under a key its caller chose", func(payload string) contracts.Envelope {
			item := envelope(payload)
			item.EventID = "event"
			return item
		}, func(item contracts.Envelope) bool { return !contracts.DedupeKeyNamesTheUpstreamEvent(item) }, func(item contracts.Envelope) string { return ForwardMsgID(item.EventID, item.Topic) }},
	} {
		t.Run(stored.name+", stored under a Nats-Msg-Id", func(t *testing.T) {
			minted := stored.mint
			if !stored.earns(minted("p")) {
				t.Fatalf("UNKNOWN: the envelope %+v does not take the row's Nats-Msg-Id", minted("p"))
			}
			header := envelopeSize(&nats.Msg{Header: nats.Header{nats.MsgIdHdr: []string{stored.id(minted("p"))}}})
			fill := maxPayload - header - (encodedSize(minted("p")) - 1)
			atBound, pastBound := minted(strings.Repeat("p", fill)), minted(strings.Repeat("p", fill+1))
			if size := encodedSize(pastBound); size > maxPayload {
				t.Fatalf("UNKNOWN: the envelope one byte past the bound with its header encodes alone to %d bytes, past the max payload, %d", size, maxPayload)
			}
			sentBefore := client.Conn.Stats().OutMsgs
			if err := client.TooLargeToPublish(ctx, atBound); err != nil {
				t.Fatalf("an envelope of exactly the max payload with its Nats-Msg-Id header was refused: %v", err)
			}
			checked := client.TooLargeToPublish(ctx, pastBound)
			says := fmt.Sprintf("an envelope of %d bytes against the server's max payload of %d bytes", maxPayload+1, maxPayload)
			if !errors.Is(checked, ErrTooLarge) || !strings.Contains(fmt.Sprint(checked), says) {
				t.Fatalf("an envelope past the max payload only with its Nats-Msg-Id header: %v, want an ErrTooLarge saying %q", checked, says)
			}
			if sent := client.Conn.Stats().OutMsgs - sentBefore; sent != 0 {
				t.Fatalf("the size checks sent %d messages, want none", sent)
			}
			if published := client.Publish(pastBound); published == nil || published.Error() != checked.Error() {
				t.Fatalf("the publish of the envelope past the bound with its header answered %v, want the check's own refusal %q", published, checked)
			}
		})
	}

	// An envelope under a Legion daemon outbox key is stored under a Nats-Msg-Id too, one that
	// carries a 64-digit digest of its content, and the check counts that header: the envelope at
	// the bound with its header is published, and the one a byte past it is refused, by the check
	// and by the publish in the same words.
	for _, key := range []string{"legion-outbox:1", "legion-outbox:1:1795017600000000"} {
		t.Run("an envelope stored under "+key+"'s Nats-Msg-Id", func(t *testing.T) {
			outbox := func(payload string) contracts.Envelope {
				item := envelope(payload)
				item.DedupeKey = key
				return item
			}
			if contracts.DedupeKeyNamesTheUpstreamEvent(outbox("p")) {
				t.Fatalf("UNKNOWN: the outbox key %q names its event, so this row would weigh the header a minted key earns", key)
			}
			msgID := key + "#" + strings.Repeat("0", 64) + ":" + outbox("p").Topic
			header := envelopeSize(&nats.Msg{Header: nats.Header{nats.MsgIdHdr: []string{msgID}}})
			fill := maxPayload - header - (encodedSize(outbox("p")) - 1)
			atBound, pastBound := outbox(strings.Repeat("p", fill)), outbox(strings.Repeat("p", fill+1))
			checked := client.TooLargeToPublish(ctx, pastBound)
			says := fmt.Sprintf("an envelope of %d bytes against the server's max payload of %d bytes", maxPayload+1, maxPayload)
			if !errors.Is(checked, ErrTooLarge) || !strings.Contains(fmt.Sprint(checked), says) {
				t.Fatalf("an envelope past the max payload only with its Nats-Msg-Id header: %v, want an ErrTooLarge saying %q", checked, says)
			}
			if published := client.Publish(pastBound); published == nil || published.Error() != checked.Error() {
				t.Fatalf("the publish of the envelope past the bound with its header answered %v, want the check's own refusal %q", published, checked)
			}
			if err := client.TooLargeToPublish(ctx, atBound); err != nil {
				t.Fatalf("an envelope of exactly the max payload with its Nats-Msg-Id header was refused: %v", err)
			}
			if err := client.Publish(atBound); err != nil {
				t.Fatalf("the publish of the envelope at the bound with its header: %v", err)
			}
		})
	}

	// An envelope the listener's routes publish under the message id of its own dedupe key (a
	// request that names its key) carries that longer id, and TooLargeToPublishByKey measures it:
	// the bound is exact with that header, and the envelope one byte past it, which the shorter
	// event-id measure lets through, is refused in the words of its by-key publish's refusal.
	t.Run("an envelope with an event id under a key its caller chose, published by its key", func(t *testing.T) {
		minted := func(payload string) contracts.Envelope {
			item := envelope(payload)
			item.EventID = "event"
			return item
		}
		if contracts.DedupeKeyNamesTheUpstreamEvent(minted("p")) {
			t.Fatalf("UNKNOWN: the envelope %+v names its event, so its id is already the dedupe key's", minted("p"))
		}
		byKey := envelopeSize(&nats.Msg{Header: nats.Header{nats.MsgIdHdr: []string{ForwardMsgID(minted("p").DedupeKey, minted("p").Topic)}}})
		byEvent := envelopeSize(&nats.Msg{Header: nats.Header{nats.MsgIdHdr: []string{ForwardMsgID(minted("p").EventID, minted("p").Topic)}}})
		if byKey <= byEvent {
			t.Fatalf("UNKNOWN: the by-key header weighs %d bytes, not more than the event-id header's %d", byKey, byEvent)
		}
		fill := maxPayload - byKey - (encodedSize(minted("p")) - 1)
		atBound, pastBound := minted(strings.Repeat("p", fill)), minted(strings.Repeat("p", fill+1))
		sentBefore := client.Conn.Stats().OutMsgs
		if err := client.TooLargeToPublishByKey(ctx, atBound); err != nil {
			t.Fatalf("an envelope of exactly the max payload with its by-key Nats-Msg-Id header was refused: %v", err)
		}
		if err := client.TooLargeToPublish(ctx, pastBound); err != nil {
			t.Fatalf("UNKNOWN: the event-id measure refused the envelope one byte past the by-key bound: %v", err)
		}
		checked := client.TooLargeToPublishByKey(ctx, pastBound)
		says := fmt.Sprintf("an envelope of %d bytes against the server's max payload of %d bytes", maxPayload+1, maxPayload)
		if !errors.Is(checked, ErrTooLarge) || !errors.Is(checked, ErrRefused) || !strings.Contains(fmt.Sprint(checked), says) {
			t.Fatalf("an envelope past the max payload only with its by-key Nats-Msg-Id header: %v, want an ErrRefused naming ErrTooLarge saying %q", checked, says)
		}
		if sent := client.Conn.Stats().OutMsgs - sentBefore; sent != 0 {
			t.Fatalf("the size checks sent %d messages, want none", sent)
		}
		if _, published := client.PublishAckByKeyOn(ctx, pastBound, true); published == nil || published.Error() != checked.Error() {
			t.Fatalf("the by-key publish of the envelope past the bound answered %v, want the check's own refusal %q", published, checked)
		}
	})

	t.Run("a client that has not connected", func(t *testing.T) {
		unconnected, err := Connect([]string{"nats://127.0.0.1:1"}, WithEnvironment(testnats.SeedOnly("")), WithConnectInBackground())
		if err != nil {
			t.Fatalf("connect in the background: %v", err)
		}
		t.Cleanup(unconnected.Close)
		if err := unconnected.TooLargeToPublish(ctx, pastBound); err != nil {
			t.Fatalf("a client that knows no max payload refused an envelope of %d bytes: %v", maxPayload+1, err)
		}
	})

	// The cached limit lags a reconnect or an INFO update, so a limit left at half the server's
	// stands for one the client missed. connFlagMu is held through the row, so no connection
	// callback moves the cache back while the row reads it.
	t.Run("a cached limit below the server's", func(t *testing.T) {
		client.connFlagMu.Lock()
		defer client.connFlagMu.Unlock()
		cached := client.maxPayload.Load()
		if cached != int64(maxPayload) {
			t.Fatalf("UNKNOWN: the cached limit is %d before the row, want the server's, %d", cached, maxPayload)
		}
		stale := cached / 2
		client.maxPayload.Store(stale)
		defer client.maxPayload.Store(cached)
		sentBefore := client.Conn.Stats().OutMsgs
		if err := client.TooLargeToPublish(ctx, atBound); err != nil {
			t.Fatalf("an envelope of the server's max payload, %d bytes, past a cached limit of %d, was refused: %v", maxPayload, stale, err)
		}
		says := fmt.Sprintf("an envelope of %d bytes against the server's max payload of %d bytes", maxPayload+1, maxPayload)
		ended, cancel := context.WithDeadline(testwait.Context(t), time.Unix(0, 0))
		defer cancel()
		for _, under := range []struct {
			name string
			ctx  context.Context
		}{{"a live ctx", ctx}, {"a ctx that had ended", ended}} {
			err := client.TooLargeToPublish(under.ctx, pastBound)
			if !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) || !strings.Contains(fmt.Sprint(err), says) {
				t.Fatalf("an envelope one byte past the server's max payload under %s, with a cached limit of %d: %v, want an ErrRefused naming ErrTooLarge saying %q", under.name, stale, err, says)
			}
		}
		if sent := client.Conn.Stats().OutMsgs - sentBefore; sent != 0 {
			t.Fatalf("the size checks sent %d messages, want none", sent)
		}
	})
}

// A cached limit an envelope is past refuses it only once a read of the connection's advertised
// limit answers. While a write holds nats.go's connection lock, that read under an ended ctx gives
// up at its floor (readWithin), and TooLargeToPublish refuses nothing, leaving the refusal to the
// check before each send. The control: once the lock is free, the same envelope under the same
// ended ctx is refused, naming the server's max payload.
//
//nolint:paralleltest // the control's read under an ended ctx has a wall-clock bound, ConnLockWait.
func TestTooLargeToPublishRefusesNothingWithoutAnAnsweredLimitRead(t *testing.T) {
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	if client.ConnectedConn() != conn {
		t.Fatal("UNKNOWN: the client reads no connected connection, or another than its own")
	}
	maxPayload := conn.MaxPayload()
	if cached := client.maxPayload.Load(); cached != maxPayload {
		t.Fatalf("UNKNOWN: the cached limit is %d, want the server's, %d", cached, maxPayload)
	}
	item := contracts.Envelope{
		EventID:        "event",
		Source:         "agent",
		SourceEventID:  "source-event",
		Topic:          "notifications.team.too-large",
		DedupeKey:      "publish.too-large",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "a message past the max payload",
		Payload:        strings.Repeat("p", int(maxPayload)),
		TraceID:        "trace",
	}
	past, cancel := context.WithDeadline(testwait.Context(t), time.Unix(0, 0))
	defer cancel()
	release := hold.HoldWriteLockUnfrozen(t, conn)
	held := testnats.Answers(t, "the early size check under a held lock", func() error {
		return client.TooLargeToPublish(past, item)
	})[0]
	testnats.RequireLockHeld(t, conn)
	release()
	if held != nil {
		t.Fatalf("the early size check without an answered limit read = %v, want no refusal", held)
	}
	says := fmt.Sprintf("against the server's max payload of %d bytes", maxPayload)
	if err := client.TooLargeToPublish(past, item); !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) || !strings.Contains(fmt.Sprint(err), says) {
		t.Fatalf("control: the early size check once the lock is free = %v, want an ErrRefused naming ErrTooLarge saying %q", err, says)
	}
}
