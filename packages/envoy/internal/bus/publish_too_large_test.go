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
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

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
			if err := client.Publish(envelope(push+"main", "{}")); err != nil {
				t.Fatalf("publish after the refusal: %v", err)
			}
		})
	}
	if err := client.Publish(envelope(push+strings.Repeat("r", maxSubjectBytes-len(push)), "{}")); err != nil {
		t.Fatalf("publish on a subject of %d bytes: %v", maxSubjectBytes, err)
	}
	if !client.Conn.IsConnected() {
		t.Fatalf("a subject at the bound left the connection %v, want it connected", client.Conn.Status())
	}
}

// A client whose inbox prefix is the outbox's, _INBOX_envoy.dispatch.<machine id>.outbox, sends a
// fast batch's message only where its protocol line fits the server's 4,096-byte control line with
// orbit.go's longest batch reply (<prefix>.<nuid>.<flow>.<gap>.<sequence>.<operation>.$FI) and the
// decimal digits of the message's own sizes: for a header and a total of 4 digits each, a subject
// of 3,989 bytes. A batch on subjects of that length is stored. A byte more, BatchRefusals answers
// ErrBatchSubjectTooLong for each item and no refusal of the window, a batch of them stops with
// nothing sent, and a single publish of one, whose reply is shorter, is stored. The connection
// stays up throughout.
func TestASendLeavesRoomForTheReplyOfTheOutboxsInboxPrefix(t *testing.T) {
	t.Parallel()
	const outboxInbox = "_INBOX_envoy.dispatch.host-1.outbox"
	const batchBound = 3989
	_, url := testnats.Start(t)
	client, err := ConnectOwningStream([]string{url}, WithInboxPrefix(outboxInbox))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	setStreamAllowsBatches(t, client.Conn, true)
	push := "notifications.github.acme.widgets.push.branch."
	batch := func(id string, size int) []contracts.Envelope {
		items := make([]contracts.Envelope, 2)
		for i := range items {
			event := fmt.Sprintf("%s-%d", id, i)
			items[i] = contracts.Envelope{
				EventID: event, Source: "dispatch", SourceEventID: event, DedupeKey: event,
				Topic: push + strings.Repeat("r", size-len(push)), Payload: "{}"}
		}
		return items
	}
	at := batch("at", batchBound)
	msg, err := messageOf(client, at[0])
	if err != nil {
		t.Fatal(err)
	}
	if total := MessageBytes(msg); total-len(msg.Data) < 1000 || total > 9999 {
		t.Fatalf("setup: the batch's message has a header of %d bytes and a total of %d, want 4 digits each", total-len(msg.Data), total)
	}
	w := client.WindowUntil(nil)
	if refused, window := w.BatchRefusals(AsPublished(at)); window != nil || refused[0] != nil || refused[1] != nil {
		t.Fatalf("the refusals of items on subjects of %d bytes = %v (the window's %v), want none", batchBound, refused, window)
	}
	if outcome := testwait.Receive(t, "a batch at its bound", w.PublishBatchAsync(t.Context(), AsPublished(at)).Outcome); outcome.Err != nil || outcome.Stored != 2 {
		t.Fatalf("a batch on subjects of %d bytes = %+v, want both stored", batchBound, outcome)
	}
	past := batch("past", batchBound+1)
	refused, window := w.BatchRefusals(AsPublished(past))
	if window != nil || !errors.Is(refused[0], ErrBatchSubjectTooLong) || !errors.Is(refused[1], ErrBatchSubjectTooLong) || errors.Is(refused[0], ErrRefused) {
		t.Fatalf("the refusals of items on subjects of %d bytes = %v (the window's %v), want %v for each and no ErrRefused", batchBound+1, refused, window, ErrBatchSubjectTooLong)
	}
	outcome := testwait.Receive(t, "a batch past its bound", w.PublishBatchAsync(t.Context(), AsPublished(past)).Outcome)
	var stopped *BatchStopError
	if !errors.As(outcome.Err, &stopped) || !errors.Is(stopped.Cause, ErrBatchSubjectTooLong) || outcome.Sent != 0 {
		t.Fatalf("a batch on subjects of %d bytes = %+v, want it stopped unsent for %v", batchBound+1, outcome, ErrBatchSubjectTooLong)
	}
	if err := testwait.Receive(t, "a single publish past the batch's bound", w.PublishAsync(past[0])); err != nil {
		t.Fatalf("a single publish on a subject of %d bytes = %v, want it stored", batchBound+1, err)
	}
	if held := storedMessages(t, client); held != 3 {
		t.Fatalf("the stream holds %d messages, want the batch's two and the single publish", held)
	}
	const bucket, readBound = "outbox_inbox_keys", 4026
	if _, err := client.JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	kv, err := OpenKeyValue(testwait.Context(t), client.Conn, client.JS(), bucket)
	if err != nil {
		t.Fatalf("open the bucket on the client's connection: %v", err)
	}
	longest := strings.Repeat("k", readBound-getOverhead(bucket))
	if _, err := kv.Legacy().Put(longest, []byte("held")); err != nil {
		t.Fatalf("setup: store the key of %d bytes past the handle's shorter write bound: %v", len(longest), err)
	}
	for _, read := range []struct {
		name string
		get  func(key string) (nats.KeyValueEntry, error)
	}{
		{"Get", kv.Get},
		{"GetWithin", func(key string) (nats.KeyValueEntry, error) { return kv.GetWithin(testwait.Context(t), key) }},
	} {
		if entry, err := read.get(longest); err != nil || string(entry.Value()) != "held" {
			t.Fatalf("%s of a key of %d bytes = %v, %v, want its value", read.name, len(longest), entry, err)
		}
		if _, err := read.get(longest + "k"); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("%s of a key of %d bytes = %v, want it refused too large", read.name, len(longest)+1, err)
		}
	}
	if reconnects := client.Conn.Stats().Reconnects; !client.Conn.IsConnected() || reconnects != 0 {
		t.Fatalf("the connection is %v after %d reconnects, want it up with none", client.Conn.Status(), reconnects)
	}
}

// TestAWindowSendTakesEverySubjectTheServerTakesUpToMainsBound sends, on the outbox's inbox
// prefix, a window's single publish of an envelope on each subject of 4,009 to 4,032 bytes, and
// the stream stores each. A subject of 4,033 bytes is refused too large, by maxSubjectBytes, with
// nothing sent. The window's message at 4,032 bytes, under a message id of the same length and
// another value, published raw (nats.go's PublishMsgAsync) on a second connection of the same
// prefix, is stored too, so the server takes the line the rule takes: a line past the server's
// limit would close that connection, not the window's. A batch's longer reply leaves those
// subjects no room, and BatchRefusals answers ErrBatchSubjectTooLong for each.
func TestAWindowSendTakesEverySubjectTheServerTakesUpToMainsBound(t *testing.T) {
	t.Parallel()
	const outboxInbox = "_INBOX_envoy.dispatch.host-1.outbox"
	_, url := testnats.Start(t)
	client, err := ConnectOwningStream([]string{url}, WithInboxPrefix(outboxInbox))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	push := "notifications.github.acme.widgets.push.branch."
	envelope := func(size int) contracts.Envelope {
		id := fmt.Sprint("subject-", size)
		return contracts.Envelope{EventID: id, Source: "dispatch", SourceEventID: id, DedupeKey: id,
			Topic: push + strings.Repeat("r", size-len(push)), Payload: "{}"}
	}
	w := client.WindowUntil(nil)
	var items []contracts.Envelope
	for size := 4009; size <= 4032; size++ {
		item := envelope(size)
		if err := testwait.Receive(t, "a window's send on a long subject", w.PublishAsync(item)); err != nil {
			t.Fatalf("a window's send on a subject of %d bytes = %v, want it stored", size, err)
		}
		items = append(items, item)
	}
	if err := testwait.Receive(t, "a window's send past maxSubjectBytes", w.PublishAsync(envelope(4033))); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("a window's send on a subject of 4033 bytes = %v, want it refused too large", err)
	}
	refusals, window := w.BatchRefusals(AsPublished(items))
	if window != nil || len(refusals) != len(items) {
		t.Fatalf("the refusals of the stored subjects = %v (the window's %v), want one for each item", refusals, window)
	}
	for i, refused := range refusals {
		if !errors.Is(refused, ErrBatchSubjectTooLong) || errors.Is(refused, ErrRefused) {
			t.Fatalf("the refusal of a batch item on a subject of %d bytes = %v, want %v and no ErrRefused", len(items[i].Topic), refused, ErrBatchSubjectTooLong)
		}
	}

	raw := testnats.Connect(t, url, nats.CustomInboxPrefix(outboxInbox))
	js, err := raw.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	item := envelope(4032)
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	other := strings.Repeat("o", len(StoredMsgID(item)))
	future, err := js.PublishMsgAsync(&nats.Msg{Subject: item.Topic, Data: data, Header: withMsgID(windowHeader(), physicalMessageID(other))})
	if err != nil {
		t.Fatalf("the raw publish of the window's message at 4032 bytes: %v", err)
	}
	select {
	case <-future.Ok():
	case err := <-future.Err():
		t.Fatalf("the raw publish of the window's message at 4032 bytes = %v, want it stored", err)
	case <-testwait.Context(t).Done():
		t.Fatal("the raw publish of the window's message at 4032 bytes had no answer")
	}
	if held, want := storedMessages(t, client), uint64(len(items)+1); held != want {
		t.Fatalf("the stream holds %d messages, want the window's %d and the raw one", held, len(items))
	}
	if reconnects := client.Conn.Stats().Reconnects; !client.Conn.IsConnected() || !raw.IsConnected() || reconnects != 0 {
		t.Fatalf("the window's connection is %v after %d reconnects and the raw one %v, want both up", client.Conn.Status(), reconnects, raw.Status())
	}
}

type sizeRig struct {
	client     *Client
	url        string
	maxPayload int
}

func newSizeRig(t *testing.T, options ...ConnectOption) sizeRig {
	t.Helper()
	url := testnats.URL(t)
	client, err := ConnectOwningStream([]string{url}, options...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	return sizeRig{client: client, url: url, maxPayload: int(client.Conn.MaxPayload())}
}

func sizeEnvelope(topic, payload string) contracts.Envelope {
	return contracts.Envelope{
		EventID:        "event",
		Source:         "dispatch",
		SourceEventID:  "source-event",
		Topic:          topic,
		DedupeKey:      "dispatch-size",
		IssuedAt:       1_800_000_000_000,
		PayloadSummary: "a message measured against the max payload",
		Payload:        payload,
		TraceID:        "trace",
	}
}

func encodedSize(t *testing.T, item contracts.Envelope) int {
	t.Helper()
	encoded, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("encode the envelope: %v", err)
	}
	return len(encoded)
}

func sizedPayload(t *testing.T, topic string, size int) string {
	t.Helper()
	fixed := encodedSize(t, sizeEnvelope(topic, "p")) - 1
	if size <= fixed {
		t.Fatalf("UNKNOWN: an envelope of %d bytes is smaller than its fixed fields, %d bytes", size, fixed)
	}
	return strings.Repeat("p", size-fixed)
}

func sizeText(size, maxPayload int) string {
	return fmt.Sprintf("a message of %d bytes, its headers included, against the server's max payload of %d bytes", size, maxPayload)
}

func frameText(size int, subject string, maxPayload int) string {
	return fmt.Sprintf("a message of %d bytes, which reaches a session in a relay frame of %d bytes with the relay's headers, against the server's max payload of %d bytes",
		size, size+RelayFrameHeaderBytes(subject), maxPayload)
}

func TestTooLargeToPublishRefusesWhatThePublishWouldWithoutSendingIt(t *testing.T) {
	t.Parallel()
	rig := newSizeRig(t)
	const topic = "notifications.team.too-large"
	header := MessageBytes(&nats.Msg{Header: msgIDHeader(physicalMessageID(StoredMsgID(sizeEnvelope(topic, ""))))})
	if header == 0 {
		t.Fatal("UNKNOWN: the envelope earns no message id, so its publish carries no header to count")
	}
	reserved := RelayFrameHeaderBytes(topic)
	if reserved <= header {
		t.Fatalf("UNKNOWN: the relay's headers take %d bytes and the message id header %d: the rows below stand on the relay's being the larger reserve", reserved, header)
	}
	atBound := sizeEnvelope(topic, sizedPayload(t, topic, rig.maxPayload-reserved))
	pastBound := sizeEnvelope(topic, sizedPayload(t, topic, rig.maxPayload-reserved+1))
	escaped := sizeEnvelope(topic, strings.Repeat("<", rig.maxPayload/4))

	sentBefore := rig.client.Conn.Stats().OutMsgs
	if err := rig.client.TooLargeToPublish(atBound); err != nil {
		t.Fatalf("a message leaving the relay's %d header bytes exactly their room under the max payload of %d was refused: %v", reserved, rig.maxPayload, err)
	}
	for _, refused := range []struct {
		name string
		item contracts.Envelope
		says string
	}{
		{"a message one byte past the room the relay's headers need", pastBound, frameText(encodedSize(t, pastBound), topic, rig.maxPayload)},
		{"a payload a quarter of the bound that encodes past it", escaped, sizeText(encodedSize(t, escaped)+header, rig.maxPayload)},
	} {
		err := rig.client.TooLargeToPublish(refused.item)
		if !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) {
			t.Fatalf("%s: %v, want an ErrRefused naming ErrTooLarge", refused.name, err)
		}
		if !strings.Contains(err.Error(), refused.says) {
			t.Fatalf("%s: %q, want it to say %q", refused.name, err, refused.says)
		}
	}
	if sent := rig.client.Conn.Stats().OutMsgs - sentBefore; sent != 0 {
		t.Fatalf("the size checks sent %d messages, want none", sent)
	}

	if err := rig.client.Publish(atBound); err != nil {
		t.Fatalf("the publish of a message leaving the relay's headers exactly their room: %v, want it stored", err)
	}
	checked := rig.client.TooLargeToPublish(pastBound)
	if published := rig.client.Publish(pastBound); published == nil || published.Error() != checked.Error() {
		t.Fatalf("the publish of a message one byte past the bound answered %v, want the check's own refusal %q", published, checked)
	}

	t.Run("a message id that outgrows the relay's headers", func(t *testing.T) {
		long := func(payload string) contracts.Envelope {
			item := sizeEnvelope(topic, payload)
			item.DedupeKey = "dispatch-size-" + strings.Repeat("k", 300)
			return item
		}
		header := MessageBytes(&nats.Msg{Header: msgIDHeader(physicalMessageID(StoredMsgID(long(""))))})
		if header <= reserved {
			t.Fatalf("UNKNOWN: the message id header takes %d bytes and the relay's headers %d: the row wants the message id the larger reserve", header, reserved)
		}
		fixed := encodedSize(t, long("p")) - 1
		atBound, pastBound := long(strings.Repeat("p", rig.maxPayload-header-fixed)), long(strings.Repeat("p", rig.maxPayload-header-fixed+1))
		if err := rig.client.TooLargeToPublish(atBound); err != nil {
			t.Fatalf("a message of exactly the max payload with its %d-byte message id header was refused: %v", header, err)
		}
		err := rig.client.TooLargeToPublish(pastBound)
		if says := sizeText(encodedSize(t, pastBound)+header, rig.maxPayload); !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), says) {
			t.Fatalf("a message one byte past the max payload with its message id header: %v, want ErrTooLarge saying %q", err, says)
		}
	})

	for _, row := range []struct {
		name, key    string
		headerBounds bool
	}{
		{"legion-outbox:1", "legion-outbox:1", false},
		{"legion-outbox:1:1795017600000000", "legion-outbox:1:1795017600000000", false},
		{"a 316-byte outbox key", "legion-outbox:1:" + strings.Repeat("9", 300), true},
	} {
		key := row.key
		t.Run("an envelope stored under "+row.name+"'s Nats-Msg-Id", func(t *testing.T) {
			outbox := func(payload string) contracts.Envelope {
				item := sizeEnvelope(topic, payload)
				item.Source = "agent"
				item.DedupeKey = key
				return item
			}
			if contracts.DedupeKeyNamesTheUpstreamEvent(outbox("p")) {
				t.Fatalf("UNKNOWN: the outbox key %q names its event, so this row would weigh the header a minted key earns", key)
			}
			msgID := StoredMsgID(outbox("p"))
			if prefix, suffix := key+"#", ":"+topic; !strings.HasPrefix(msgID, prefix) || !strings.HasSuffix(msgID, suffix) || len(msgID) != len(prefix)+64+len(suffix) {
				t.Fatalf("the outbox envelope is stored under %q, want %s, a 64-digit digest of its content and %s", msgID, prefix, suffix)
			}
			header := MessageBytes(&nats.Msg{Header: msgIDHeader(physicalMessageID(msgID))})
			if (header > reserved) != row.headerBounds {
				t.Fatalf("UNKNOWN: under %q the message id header takes %d bytes and the relay's headers %d: the row wants the message id the larger reserve: %v", key, header, reserved, row.headerBounds)
			}
			bound := max(header, reserved)
			fixed := encodedSize(t, outbox("p")) - 1
			atBound, pastBound := outbox(strings.Repeat("p", rig.maxPayload-bound-fixed)), outbox(strings.Repeat("p", rig.maxPayload-bound-fixed+1))
			checked := rig.client.TooLargeToPublish(pastBound)
			if !errors.Is(checked, ErrTooLarge) || !errors.Is(checked, ErrRefused) {
				t.Fatalf("an envelope one byte past the max payload with its Nats-Msg-Id and the relay's headers: %v, want an ErrRefused naming ErrTooLarge", checked)
			}
			if published := rig.client.Publish(pastBound); published == nil || published.Error() != checked.Error() {
				t.Fatalf("the publish of the envelope past the bound answered %v, want the check's own refusal %q", published, checked)
			}
			if err := rig.client.TooLargeToPublish(atBound); err != nil {
				t.Fatalf("an envelope at the bound with its Nats-Msg-Id header was refused: %v", err)
			}
			if err := rig.client.Publish(atBound); err != nil {
				t.Fatalf("the publish of the envelope at the bound: %v", err)
			}
		})
	}

	t.Run("an envelope with an event id under a key its caller chose, published by its key", func(t *testing.T) {
		minted := func(payload string) contracts.Envelope {
			item := sizeEnvelope(topic, payload)
			item.Source = "agent"
			item.DedupeKey = "caller-chosen-" + strings.Repeat("k", 300)
			return item
		}
		if contracts.DedupeKeyNamesTheUpstreamEvent(minted("p")) {
			t.Fatalf("UNKNOWN: the envelope %+v names its event, so its id is already the dedupe key's", minted("p"))
		}
		byKey := MessageBytes(&nats.Msg{Header: msgIDHeader(physicalMessageID(KeyedMsgID(minted("p"), topic)))})
		byEvent := MessageBytes(&nats.Msg{Header: msgIDHeader(physicalMessageID(StoredMsgID(minted("p"))))})
		if byKey <= reserved || byEvent >= byKey {
			t.Fatalf("UNKNOWN: the by-key header takes %d bytes, the event-id header %d and the relay's headers %d: the row wants the by-key header the larger reserve", byKey, byEvent, reserved)
		}
		fixed := encodedSize(t, minted("p")) - 1
		atBound, pastBound := minted(strings.Repeat("p", rig.maxPayload-byKey-fixed)), minted(strings.Repeat("p", rig.maxPayload-byKey-fixed+1))
		sentBefore := rig.client.Conn.Stats().OutMsgs
		if err := rig.client.TooLargeToPublishAs(atBound, KeyedMsgID(atBound, topic)); err != nil {
			t.Fatalf("a message of exactly the max payload with its %d-byte by-key message id header was refused: %v", byKey, err)
		}
		if err := rig.client.TooLargeToPublish(pastBound); err != nil {
			t.Fatalf("UNKNOWN: the event-id measure refused the envelope one byte past the by-key bound: %v", err)
		}
		checked := rig.client.TooLargeToPublishAs(pastBound, KeyedMsgID(pastBound, topic))
		says := sizeText(encodedSize(t, pastBound)+byKey, rig.maxPayload)
		if !errors.Is(checked, ErrTooLarge) || !errors.Is(checked, ErrRefused) || !strings.Contains(fmt.Sprint(checked), says) {
			t.Fatalf("a message past the max payload only with its by-key message id header: %v, want an ErrRefused naming ErrTooLarge saying %q", checked, says)
		}
		if sent := rig.client.Conn.Stats().OutMsgs - sentBefore; sent != 0 {
			t.Fatalf("the size checks sent %d messages, want none", sent)
		}
		if _, published := rig.client.PublishAckOn(context.Background(), pastBound, KeyedMsgID(pastBound, topic), true); published == nil || published.Error() != checked.Error() {
			t.Fatalf("the by-key publish of the message past the bound answered %v, want the check's own refusal %q", published, checked)
		}
	})

	t.Run("a cached limit below the server's", func(t *testing.T) {
		rig.client.connFlagMu.Lock()
		defer rig.client.connFlagMu.Unlock()
		cached := rig.client.maxPayload.Load()
		if cached != int64(rig.maxPayload) {
			t.Fatalf("UNKNOWN: the cached limit is %d before the row, want the server's, %d", cached, rig.maxPayload)
		}
		stale := cached / 2
		rig.client.maxPayload.Store(stale)
		defer rig.client.maxPayload.Store(cached)
		sentBefore := rig.client.Conn.Stats().OutMsgs
		if err := rig.client.TooLargeToPublish(atBound); err != nil {
			t.Fatalf("a message within the server's max payload of %d, past a cached limit of %d, was refused: %v", rig.maxPayload, stale, err)
		}
		says := frameText(encodedSize(t, pastBound), topic, rig.maxPayload)
		if err := rig.client.TooLargeToPublish(pastBound); !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) || !strings.Contains(fmt.Sprint(err), says) {
			t.Fatalf("a message one byte past the server's bound, with a cached limit of %d: %v, want an ErrRefused naming ErrTooLarge saying %q", stale, err, says)
		}
		if sent := rig.client.Conn.Stats().OutMsgs - sentBefore; sent != 0 {
			t.Fatalf("the size checks sent %d messages, want none", sent)
		}
	})
}

func TestStoredKeepHeadersCountTowardThePhysicalPayloadLimit(t *testing.T) {
	t.Parallel()
	rig := newSizeRig(t)
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	const role = "keep-headers"
	const keepFor = 3 * time.Hour
	long := func(topic, payload string) contracts.Envelope {
		item := sizeEnvelope(topic, payload)
		item.Source, item.DedupeKey = "agent", "agent-keep-"+strings.Repeat("k", 300)
		return item
	}
	ownTopic := "notifications.team.keep-headers"
	keptSubject := KeptRoleForSubject(keepFor, role)
	ownID := StoredMsgID(long(ownTopic, ""))
	if ownID == "" {
		t.Fatal("UNKNOWN: the keep's envelope earns no message id on its own topic, so its publish carries no Nats-Msg-Id to count")
	}
	for _, path := range []struct {
		name, subject, topic, msgID string
		publish                     func(ctx context.Context, item contracts.Envelope, keep Keep) error
	}{
		{"a keep on the envelope's own topic", ownTopic, ownTopic, ownID, func(ctx context.Context, item contracts.Envelope, keep Keep) error {
			_, err := rig.client.PublishAckAsKeptFor(ctx, item.Topic, item, StoredMsgID(item), keep)
			return err
		}},
		{"a keep on a keep-time kept subject", keptSubject, contracts.RoleTopicPrefix + role, ForwardMsgID(long("", "").DedupeKey, keptSubject), func(ctx context.Context, item contracts.Envelope, keep Keep) error {
			_, err := rig.client.PublishStoredAckKeptFor(ctx, keptSubject, item, ForwardMsgID(item.DedupeKey, keptSubject), keep)
			return err
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			key := long(path.topic, "").DedupeKey
			keep := KeepFor(keepFor, key)
			header := nats.Header{}
			header.Set(nats.MsgIdHdr, path.msgID)
			header.Set(KeptKeepForHeader, keepFor.String())
			header.Set(KeptKeepKeyHeader, key)
			headerBytes := MessageBytes(&nats.Msg{Header: header})
			if reserved := RelayFrameHeaderBytes(path.subject); headerBytes <= reserved {
				t.Fatalf("UNKNOWN: the keep's headers take %d bytes and the relay's %d: the row wants the keep's the tighter bound", headerBytes, reserved)
			}
			fixed := encodedSize(t, long(path.topic, "p")) - 1
			atBound := long(path.topic, strings.Repeat("p", rig.maxPayload-headerBytes-fixed))
			pastBound := long(path.topic, strings.Repeat("p", rig.maxPayload-headerBytes-fixed+1))
			if size := encodedSize(t, atBound); size+RelayFrameHeaderBytes(path.subject) > rig.maxPayload {
				t.Fatalf("UNKNOWN: the bound's envelope of %d bytes does not fit its relay frame under %d", size, rig.maxPayload)
			}

			if err := path.publish(ended, atBound, keep); !errors.Is(err, context.Canceled) || errors.Is(err, ErrTooLarge) {
				t.Fatalf("control: the bound under an ended context: %v, want it refused for the context and not for its size", err)
			}
			err := path.publish(ended, pastBound, keep)
			if says := sizeText(encodedSize(t, pastBound)+headerBytes, rig.maxPayload); !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), says) {
				t.Fatalf("one byte past the bound with the keep's headers: %v, want ErrTooLarge saying %q before the publish reads its ended context", err, says)
			}
			if err := path.publish(testnats.Context(t), atBound, keep); err != nil {
				t.Fatalf("the bound itself: %v, want it stored", err)
			}
			stored, err := rig.client.JS().GetLastMsg(Stream, path.subject, nats.Context(testnats.Context(t)))
			if err != nil {
				t.Fatalf("read the stored keep on %s: %v", path.subject, err)
			}
			if string(stored.Data) != string(mustEncode(t, atBound)) || stored.Header.Get(nats.MsgIdHdr) != path.msgID ||
				stored.Header.Get(KeptKeepForHeader) != keepFor.String() || stored.Header.Get(KeptKeepKeyHeader) != key {
				t.Fatalf("the stream holds %d bytes under headers %v, want the %d-byte envelope sent under its message id and both keep headers", len(stored.Data), stored.Header, encodedSize(t, atBound))
			}
			if size := MessageBytes(&nats.Msg{Data: stored.Data, Header: stored.Header}); size != rig.maxPayload {
				t.Fatalf("the stored keep takes %d bytes with its headers, want the max payload of %d to the byte", size, rig.maxPayload)
			}
		})
	}
}

func mustEncode(t *testing.T, item contracts.Envelope) []byte {
	t.Helper()
	encoded, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("encode the envelope: %v", err)
	}
	return encoded
}

func TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext(t *testing.T) {
	t.Parallel()
	rig := newSizeRig(t)
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	freshWindow := func() *window {
		return rig.client.WindowUntil(func() time.Time { return time.Now().Add(time.Minute) }).(*window)
	}
	setStreamAllowsBatches(t, rig.client.Conn, true)
	spentWindow := rig.client.WindowUntil(func() time.Time { return time.Now().Add(-time.Second) })
	consumers, err := ConnectSessionConsumers([]string{rig.url}, 0, nil)
	if err != nil {
		t.Fatalf("connect the session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	const stored, core = "notifications.team.spent-time", contracts.RoleTopicPrefix + "spent-time"
	holder := contracts.LegacyAgentSubject("ses_spent_time")
	storedID, forwardID := StoredMsgID(sizeEnvelope(stored, "")), ForwardMsgID("dispatch-size", holder)
	frame := nats.Header{"Envoy-Test-Frame": []string{"1"}}
	refusedFor := func(want error) func(error) bool {
		return func(err error) bool { return errors.Is(err, want) && !errors.Is(err, ErrTooLarge) }
	}
	sent := func(err error) bool { return err == nil }
	var lastWindow *window
	pinned := func() bool { return lastWindow.lifeEnded() != nil }
	for _, path := range []struct {
		name, when string
		topic      string
		header     nats.Header
		send       func(data string) error
		control    func(error) bool
		pinned     func() bool
	}{
		{"a stored publish", "its context ended", stored, msgIDHeader(physicalMessageID(storedID)), func(payload string) error {
			_, err := rig.client.PublishAckWithin(ended, sizeEnvelope(stored, payload))
			return err
		}, refusedFor(context.Canceled), nil},
		{"a core publish", "its context ended", core, nil, func(payload string) error {
			return rig.client.PublishCoreContext(ended, core, sizeEnvelope(core, payload))
		}, refusedFor(context.Canceled), nil},
		{"a raw stored write", "its context ended", "", expectLastSubjectSequence(0), func(data string) error {
			_, err := rig.client.PublishCursorAt(ended, stored+"-cursor", []byte(data), 0)
			return err
		}, refusedFor(context.Canceled), nil},
		{"a role forward", "its window of no time", core, msgIDHeader(physicalMessageID(forwardID)), func(payload string) error {
			forward, err := rig.client.StartRequestStoredTo(holder, sizeEnvelope(core, payload), forwardID, 0, Keep{})
			if err == nil {
				_, err = forward.Wait()
			}
			return err
		}, refusedFor(ErrWindowEndedBeforePublish), nil},
		{"a publish window's send", "its deadline live", stored, withMsgID(windowHeader(), physicalMessageID(storedID)), func(payload string) error {
			lastWindow = freshWindow()
			return <-lastWindow.PublishStoredAsync(stored, sizeEnvelope(stored, payload), storedID, nil)
		}, sent, pinned},
		{"a publish window's batch refusal", "its deadline live", stored, withMsgID(windowHeader(), physicalMessageID(storedID)), func(payload string) error {
			lastWindow = freshWindow()
			item := sizeEnvelope(stored, payload)
			refusals, refused := lastWindow.BatchRefusals(AsPublished([]contracts.Envelope{item}))
			if refused != nil {
				return refused
			}
			if err := refusals[0]; err != nil {
				return err
			}
			return <-lastWindow.PublishAsync(item)
		}, sent, nil},
		{"a publish window's batch", "its deadline live", stored, withMsgID(windowHeader(), physicalMessageID(storedID)), func(payload string) error {
			lastWindow = freshWindow()
			items := []contracts.Envelope{sizeEnvelope(stored, payload), sizeEnvelope(stored, "control")}
			outcome := <-lastWindow.PublishBatchAsync(context.Background(), AsPublished(items)).Outcome
			var stopped *BatchStopError
			if errors.As(outcome.Err, &stopped) {
				if errors.Is(outcome.Err, ErrRefused) || errors.Is(outcome.Err, ErrTooLarge) || outcome.Sent != 0 {
					t.Errorf("batch refusal = %+v, want an unsent stop without an envelope refusal", outcome)
				}
				return stopped.Cause
			}
			return outcome.Err
		}, sent, pinned},
		{"a publish window's request", "its deadline live", core, withMsgID(windowHeader(), physicalMessageID(forwardID)), func(payload string) error {
			lastWindow = freshWindow()
			return <-lastWindow.Request(holder, sizeEnvelope(core, payload), RequestOptions{MsgID: forwardID})
		}, sent, pinned},
		{"a relay frame", "its connection up", "", frame, func(data string) error {
			return consumers.Publish(ended, &nats.Msg{Subject: DeliverSubject("ses_spent_time"), Header: frame, Data: []byte(data)}, nil)
		}, sent, nil},
	} {
		header := MessageBytes(&nats.Msg{Header: path.header})
		body := func(size int) string {
			if path.topic == "" {
				return strings.Repeat("p", size)
			}
			return sizedPayload(t, path.topic, size)
		}
		rows := []struct {
			name string
			data int
		}{{"a body past the bound by itself", rig.maxPayload + 1}}
		if header > 0 {
			rows = append(rows, struct {
				name string
				data int
			}{"a body within the bound that its header takes past it", rig.maxPayload + 1 - header})
		}
		for _, row := range rows {
			err := path.send(body(row.data))
			if says := sizeText(row.data+header, rig.maxPayload); !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), says) {
				t.Errorf("%s of %s, %s: %v, want ErrTooLarge saying %q", path.name, row.name, path.when, err, says)
			}
			if path.pinned != nil && path.pinned() {
				t.Errorf("%s of %s, %s, pinned the connection before it was refused: the refusal was nats.go's, not the window's own check", path.name, row.name, path.when)
			}
		}
		small := "{}"
		if path.topic != "" {
			small = "p"
		}
		if err := path.send(small); !path.control(err) {
			t.Errorf("control: %s of a small body, %s: %v, want the send's own answer to that, not ErrTooLarge", path.name, path.when, err)
		}
		if path.pinned != nil && !path.pinned() {
			t.Errorf("control: %s of a small body, %s, was sent without pinning the connection, so the pin tells nothing", path.name, path.when)
		}
	}

	for _, past := range []struct {
		name string
		send func(payload string) error
	}{
		{"a publish window's send", func(payload string) error {
			return <-spentWindow.PublishStoredAsync(stored, sizeEnvelope(stored, payload), storedID, nil)
		}},
		{"a publish window's request", func(payload string) error {
			return <-spentWindow.Request(holder, sizeEnvelope(core, payload), RequestOptions{MsgID: forwardID})
		}},
	} {
		err := past.send(sizedPayload(t, stored, rig.maxPayload+1))
		if !errors.Is(err, ErrWindowDeadline) || errors.Is(err, ErrTooLarge) {
			t.Errorf("%s of a body past the bound, its deadline passed: %v, want ErrWindowDeadline (WindowUntil)", past.name, err)
		}
	}
}

func TestARefusalNatsGoMakesIsTheSameErrTooLargeHeadersIncluded(t *testing.T) {
	t.Parallel()
	rig := newSizeRig(t)
	const topic = contracts.RoleTopicPrefix + "unread"
	holder := contracts.LegacyAgentSubject("ses_size_unread")
	msgID := ForwardMsgID("dispatch-size", holder)
	header := MessageBytes(&nats.Msg{Header: msgIDHeader(physicalMessageID(msgID))})
	item := sizeEnvelope(topic, sizedPayload(t, topic, rig.maxPayload+1-header))
	says := sizeText(rig.maxPayload+1, rig.maxPayload)

	data, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("encode the forward: %v", err)
	}
	msg := &nats.Msg{Subject: holder, Data: data, Header: msgIDHeader(physicalMessageID(msgID))}
	refusal := rig.client.Conn.PublishMsg(msg)
	if !errors.Is(refusal, nats.ErrMaxPayload) {
		t.Fatalf("nats.go's refusal = %v, want ErrMaxPayload", refusal)
	}
	if err := rig.client.refused(refusal, msg); !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), says) {
		t.Fatalf("nats.go's refusal of a forward one byte past the bound with its header = %v, want ErrTooLarge saying %q", err, says)
	}
	if _, err := rig.client.StartRequestStoredTo(holder, item, msgID, 5*time.Second, Keep{}); !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), says) {
		t.Fatalf("the size check's refusal of the same forward = %v, want ErrTooLarge saying %q", err, says)
	}
}

func TestAClientThatHasNotConnectedRefusesNoMessageForItsSize(t *testing.T) {
	t.Parallel()
	client, err := Connect([]string{"nats://127.0.0.1:1"}, WithEnvironment(testnats.SeedOnly("")), WithConnectInBackground())
	if err != nil {
		t.Fatalf("connect in the background: %v", err)
	}
	t.Cleanup(client.Close)
	if known := client.Connection().MaxPayload(); known != 0 {
		t.Fatalf("UNKNOWN: a connection that has not connected reports a max payload of %d, want none, so this row checks nothing", known)
	}
	const topic = "notifications.team.unconnected"
	payload := strings.Repeat("p", 2<<20)
	big := sizeEnvelope(topic, payload)
	if err := client.TooLargeToPublish(big); err != nil {
		t.Errorf("TooLargeToPublish on a client that knows no max payload = %v, want nil", err)
	}
	if err := client.checkSend(&nats.Msg{Subject: topic, Data: []byte(payload)}); err != nil {
		t.Errorf("checkSend on a client that knows no max payload = %v, want nil", err)
	}
	spent, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := client.PublishAckWithin(spent, big); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrTooLarge) {
		t.Errorf("a stored publish of a 2 MiB message under a deadline already past = %v, want the wait's own context.DeadlineExceeded", err)
	}
}

func TestAPublishersCopyForASessionLeavesRoomForLaterHeaders(t *testing.T) {
	t.Parallel()
	t.Run("without a message-id key", func(t *testing.T) {
		t.Parallel()
		testAPublishersCopyLeavesRoomForLaterHeaders(t, func(id string) physicalMessageID { return physicalMessageID(id) })
	})
	t.Run("with a message-id key", func(t *testing.T) {
		t.Parallel()
		testAPublishersCopyLeavesRoomForLaterHeaders(t, func(string) physicalMessageID { return physicalMessageID(storageIDPrefix + strings.Repeat("a", 64)) },
			WithEnvironment(messageIDKeyTestLookup(messageIDKeyTestFile(t, messageIDKeyTestHex))))
	})
}

func testAPublishersCopyLeavesRoomForLaterHeaders(t *testing.T, storedID func(string) physicalMessageID, options ...ConnectOption) {
	rig := newSizeRig(t, options...)
	const sid, role = "ses_room", "room"
	agent, kept := contracts.LegacyAgentSubject(sid), KeptRoleSubject(role)
	form, err := native.DispatchAgentSubject("CORE", sid)
	if err != nil {
		t.Fatalf("name Dispatch's subject for %s: %v", sid, err)
	}
	const owner = "notifications.dispatch.CORE.issue"
	const msgID = "dispatch-size"
	window := func() Sender {
		return rig.client.WindowUntil(func() time.Time { return time.Now().Add(time.Minute) })
	}
	send := func(subject string) func(contracts.Envelope, string) error {
		return func(item contracts.Envelope, id string) error {
			return <-window().PublishStoredAsync(subject, item, id, nil)
		}
	}
	request := func(later bool) func(contracts.Envelope, string) error {
		return func(item contracts.Envelope, id string) error {
			return <-window().Request(agent, item, RequestOptions{MsgID: id, LaterCopy: later})
		}
	}
	setStreamAllowsBatches(t, rig.client.Conn, true)
	batch := func(item contracts.Envelope, _ string) error {
		small := sizeEnvelope(owner, "p")
		small.EventID, small.DedupeKey = item.Topic, item.Topic
		outcome := <-window().PublishBatchAsync(testnats.Context(t), AsPublished([]contracts.Envelope{item, small})).Outcome
		var stopped *BatchStopError
		if errors.As(outcome.Err, &stopped) && outcome.Sent == 0 {
			return stopped.Cause
		}
		return outcome.Err
	}
	windowID := func(id string) nats.Header { return withMsgID(windowHeader(), storedID(id)) }
	plainID := func(id string) nats.Header { return msgIDHeader(storedID(id)) }
	keptID := func(id string) nats.Header {
		header := windowID(id)
		if rig.client.UsesKeyedMessageIDs() {
			header.Set(keptIdentityHeader, "1 1 0 0")
		}
		return header
	}
	keep := func(item contracts.Envelope, id string) error {
		var identity *KeptCopyIdentity
		if rig.client.UsesKeyedMessageIDs() {
			identity = &KeptCopyIdentity{Key: MsgIDKey(item).String(), Role: role, Attempt: 1}
			id = identity.LogicalID()
		}
		return <-window().PublishStoredAsync(kept, item, id, identity)
	}
	batchHeader := func(topic string) func(string) nats.Header {
		return func(string) nats.Header { return windowID(StoredMsgID(sizeEnvelope(topic, ""))) }
	}
	const epoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	enrolled := listenerwire.DirectSend{MessageID: "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4a", Attempt: 1}
	enrolledHeader := func(id string) nats.Header {
		return nats.Header{
			nats.MsgIdHdr: {string(storedID(id))}, FirstHandlingHeader: {epoch}, directSendAttemptHeader: {"1"},
			directSendMessageHeader: {enrolled.MessageID}, directSendEventHeader: {sizeEnvelope(agent, "").EventID},
		}
	}
	for _, path := range []struct {
		name, topic string
		room        int
		header      func(string) nats.Header
		send        func(item contracts.Envelope, id string) error
	}{
		{"a window's send on the agent subject", agent, native.OriginHeaderRoomBytes, windowID, send(agent)},
		{"a window's send on Dispatch's own form", agent, native.OriginHeaderRoomBytes, windowID, send(form)},
		{"a window's keep for a role", contracts.RoleTopicPrefix + role, native.OriginHeaderRoomBytes, keptID, keep},
		{"a window's request to a session", agent, native.OriginHeaderRoomBytes, windowID, request(false)},
		{"control: a window's request with a copy that the stream holds already", agent, 0, windowID, request(true)},
		{"control: a window's send on an owner's topic", agent, 0, windowID, send(owner)},
		{"a fast batch's message on the agent subject", agent, native.OriginHeaderRoomBytes, batchHeader(agent), batch},
		{"control: a fast batch's message on a topic", "notifications.team.room", 0, batchHeader("notifications.team.room"), batch},
		{"one publish of a session's copy", agent, native.OriginHeaderRoomBytes, plainID, func(item contracts.Envelope, id string) error {
			_, err := rig.client.PublishSessionCopy(testnats.Context(t), form, item, id)
			return err
		}},
		{"a direct message that records its first handling", agent, native.OriginHeaderRoomBytes, enrolledHeader, func(item contracts.Envelope, id string) error {
			_, err := rig.client.PublishEnrolledDirectSend(testnats.Context(t), form, item, id, enrolled, epoch)
			return err
		}},
		{"a route's publish with its keep's headers", agent, native.OriginHeaderRoomBytes, func(id string) nats.Header {
			return nats.Header{nats.MsgIdHdr: {string(storedID(id))}, KeptKeepForHeader: {time.Hour.String()}, KeptKeepKeyHeader: {msgID}}
		}, func(item contracts.Envelope, id string) error {
			_, err := rig.client.PublishAckAsKeptFor(testnats.Context(t), form, item, id, KeepFor(time.Hour, msgID))
			return err
		}},
		{"the check of a copy whose first subject goes in the room", agent, native.OriginHeaderRoomBytes, plainID, func(item contracts.Envelope, id string) error {
			return rig.client.FirstCopyTooLarge(item, id, ForwardKeep(agent, Keep{}))
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			id := msgID + ":" + path.name
			bound := rig.maxPayload - path.room - MessageBytes(&nats.Msg{Header: path.header(id)})
			if err := path.send(sizeEnvelope(path.topic, sizedPayload(t, path.topic, bound)), id); err != nil {
				t.Fatalf("a copy that leaves exactly %d bytes free: %v, want it taken", path.room, err)
			}
			err := path.send(sizeEnvelope(path.topic, sizedPayload(t, path.topic, bound+1)), strings.ToUpper(id))
			var large *MessageTooLargeError
			if !errors.Is(err, ErrTooLarge) || !errors.As(err, &large) || int(large.Room) != path.room {
				t.Fatalf("a copy that leaves one byte less than %d free: %v, want ErrTooLarge that names that room", path.room, err)
			}
		})
	}
}

func TestASessionsCopyPastTheServersProtocolLineIsRefusedOnALiveConnection(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithInboxPrefix("_INBOX_envoy.dispatch.host-1.outbox"))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	const longest = 4020
	publish := func(size int) error {
		subject := contracts.LegacyAgentSubject(strings.Repeat("s", size-len(contracts.AgentTopicPrefix)))
		_, err := client.PublishSessionCopy(testnats.Context(t), subject, sizeEnvelope(subject, "p"), "m")
		return err
	}
	if err := publish(longest + 1); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a session's copy on a subject of %d bytes = %v, want it refused too large", longest+1, err)
	}
	if reconnects := client.Conn.Stats().Reconnects; !client.Conn.IsConnected() || reconnects != 0 {
		t.Errorf("the refusal left the connection %v after %d reconnects, want it up with none", client.Conn.Status(), reconnects)
	}
	if err := publish(longest); err != nil {
		t.Errorf("a session's copy on a subject of %d bytes = %v, want it stored", longest, err)
	}
}

// TestARequestRefusesASubjectThatFitsNoLine: a request whose subject and reply subject fit no protocol
// line together is refused before anything goes out. The server would close the connection for it.
func TestARequestRefusesASubjectThatFitsNoLine(t *testing.T) {
	t.Parallel()
	client, err := Connect([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	session := strings.Repeat("a", 3000)
	probe := nats.Header{ConnectionProbeHeader: []string{"1"}}
	for _, row := range []struct {
		name string
		ask  func(ctx context.Context, session string) error
	}{
		{"a core request", func(ctx context.Context, session string) error {
			_, err := client.RequestCore(ctx, DeliverSubject(session), SessionReplySubject(client.Connection().NewInbox(), session), probe)
			return err
		}},
		{"a confirmed request", func(ctx context.Context, session string) error {
			_, err := RequestConfirmedOnConn(ctx, client.Connection(), DeliverSubject(session+session), nil)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := row.ask(testwait.Context(t), session); !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) {
				t.Errorf("the request = %v, want %v, an ErrRefused", err, ErrTooLarge)
			}
			if err := row.ask(testwait.Context(t), "ses_nobody"); !errors.Is(err, nats.ErrNoResponders) {
				t.Errorf("the next request = %v, want %v", err, nats.ErrNoResponders)
			}
			if reconnects := client.Conn.Stats().Reconnects; reconnects != 0 {
				t.Errorf("the client connected %d more times, want the connection kept", reconnects)
			}
		})
	}
}
