package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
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

// sizeRig is a client owning the stream on a server of the package's shared ones, and that
// server's max payload, which the size tests below share.
type sizeRig struct {
	client     *Client
	url        string
	maxPayload int
}

func newSizeRig(t *testing.T) sizeRig {
	t.Helper()
	url := testnats.URL(t)
	client, err := ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	return sizeRig{client: client, url: url, maxPayload: int(client.Conn.MaxPayload())}
}

// smallMaxPayload is the max payload of the server startSmallMaxPayloadServer starts, which the
// size rows and the lock rows send to: far under the 1 MiB default, so a message one byte past it
// is about 64 KiB. It is kvchunktest.MaxPayload's value, written out because that package imports
// this one.
const smallMaxPayload = 64 << 10

// startSmallMaxPayloadServer starts a server of the test's own, with JetStream, whose max payload
// is smallMaxPayload, and returns it and its URL.
func startSmallMaxPayloadServer(t *testing.T) (*testnats.Server, string) {
	t.Helper()
	return testnats.StartConfig(t, "max_payload: "+strconv.Itoa(smallMaxPayload)+"\njetstream {}\n", []string{"-js"}, true)
}

// sizeDedupeKey is the dedupe key of every envelope the size tests measure (sizeEnvelope), and of
// the message ids they store those envelopes under.
const sizeDedupeKey = "dispatch-size"

// sizeEnvelope is an envelope on topic carrying payload, of source dispatch, so its publish stores
// it under a message id (storedMsgID) whose Nats-Msg-Id header counts against the max payload.
// Every other field has a fixed width, so its encoding grows by one byte for each byte of a payload
// of 'p'.
func sizeEnvelope(topic, payload string) contracts.Envelope {
	return contracts.Envelope{
		EventID:        "event",
		Source:         "dispatch",
		SourceEventID:  "source-event",
		Topic:          topic,
		DedupeKey:      sizeDedupeKey,
		IssuedAt:       1_800_000_000_000,
		PayloadSummary: "a message measured against the max payload",
		Payload:        payload,
		TraceID:        "trace",
	}
}

// encodedSize is the size of item as a publish encodes it.
func encodedSize(t *testing.T, item contracts.Envelope) int {
	t.Helper()
	encoded, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("encode the envelope: %v", err)
	}
	return len(encoded)
}

// sizedPayload is the payload of 'p' that makes sizeEnvelope(topic, payload) encode to exactly
// size bytes.
func sizedPayload(t *testing.T, topic string, size int) string {
	t.Helper()
	fixed := encodedSize(t, sizeEnvelope(topic, "p")) - 1
	if size <= fixed {
		t.Fatalf("UNKNOWN: an envelope of %d bytes is smaller than its fixed fields, %d bytes", size, fixed)
	}
	payload := strings.Repeat("p", size-fixed)
	if got := encodedSize(t, sizeEnvelope(topic, payload)); got != size {
		t.Fatalf("UNKNOWN: the payload makes an envelope of %d bytes, want %d", got, size)
	}
	return payload
}

// sizeText is the text every size refusal of a message of size bytes, headers included, against
// maxPayload carries.
func sizeText(size, maxPayload int) string {
	return fmt.Sprintf("a message of %d bytes, its headers included, against the server's max payload of %d bytes", size, maxPayload)
}

// TooLargeToPublish measures a message as its publish on its own topic sends it - the envelope as
// encoded and the Nats-Msg-Id header it is stored under - and refuses it past the server's max
// payload in the words of the publish's own refusal, sending nothing. The bound is exact: a
// message of the max payload to the byte, its header included, is not refused, and the publish
// stores it, so the count is no stricter than the server's; one byte more is refused, and so is
// its publish, in the same words. The encoding is what counts, not the payload's length: a payload
// of '<', which the encoding writes as six bytes each (\u003c), is refused though the payload
// alone is a quarter of the bound. A client that knows no max payload is
// TestAClientThatHasNotConnectedRefusesNoMessageForItsSize's.
func TestTooLargeToPublishRefusesWhatThePublishWouldWithoutSendingIt(t *testing.T) {
	t.Parallel()
	rig := newSizeRig(t)
	const topic = "notifications.team.too-large"
	header := messageBytes(&nats.Msg{Header: msgIDHeader(storedMsgID(sizeEnvelope(topic, "")))})
	if header == 0 {
		t.Fatal("UNKNOWN: the envelope earns no message id, so its publish carries no header to count")
	}
	atBound := sizeEnvelope(topic, sizedPayload(t, topic, rig.maxPayload-header))
	pastBound := sizeEnvelope(topic, sizedPayload(t, topic, rig.maxPayload-header+1))
	escaped := sizeEnvelope(topic, strings.Repeat("<", rig.maxPayload/4))

	sentBefore := rig.client.Conn.Stats().OutMsgs
	if err := rig.client.TooLargeToPublish(atBound); err != nil {
		t.Fatalf("a message of exactly the max payload, %d bytes with its header, was refused: %v", rig.maxPayload, err)
	}
	for _, refused := range []struct {
		name string
		item contracts.Envelope
	}{
		{"a message one byte past the max payload with its header", pastBound},
		{"a payload a quarter of the bound that encodes past it", escaped},
	} {
		err := rig.client.TooLargeToPublish(refused.item)
		if !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) {
			t.Fatalf("%s: %v, want an ErrRefused naming ErrTooLarge", refused.name, err)
		}
		if says := sizeText(encodedSize(t, refused.item)+header, rig.maxPayload); !strings.Contains(err.Error(), says) {
			t.Fatalf("%s: %q, want it to say %q", refused.name, err, says)
		}
	}
	if sent := rig.client.Conn.Stats().OutMsgs - sentBefore; sent != 0 {
		t.Fatalf("the size checks sent %d messages, want none", sent)
	}

	if err := rig.client.Publish(atBound); err != nil {
		t.Fatalf("the publish of a message of exactly the max payload with its header: %v, want it stored", err)
	}
	checked := rig.client.TooLargeToPublish(pastBound)
	if published := rig.client.Publish(pastBound); published == nil || published.Error() != checked.Error() {
		t.Fatalf("the publish of a message one byte past the bound answered %v, want the check's own refusal %q", published, checked)
	}
}

// A send whose own size check let it through meets nats.go's own refusal of the message, which
// refused names the same ErrTooLarge in the same words, its headers included: the size of the
// message nats.go measured, its data and header together. The client here is one built around a
// connection of its own, which keeps no max payload of that connection's server, as a client
// reconnected to a server that takes less keeps none of that server's for the moment before the
// connection's connect event reads it (noteConnection). refused reads no state of nats.go's
// (Client.maxPayload), so it names the bound only where the client keeps one the message is past,
// and here it names none. The row is a forward within the bound that its Nats-Msg-Id header takes
// one byte past it. The client that has read the max payload refuses the same forward before it
// sends it, in the same words with the bound.
func TestARefusalNatsGoMakesIsTheSameErrTooLargeHeadersIncluded(t *testing.T) {
	t.Parallel()
	rig := newSizeRig(t)
	const topic = contracts.RoleTopicPrefix + "unread"
	holder := contracts.LegacyAgentSubject("ses_size_unread")
	msgID := ForwardMsgID(sizeDedupeKey, holder)
	header := messageBytes(&nats.Msg{Header: msgIDHeader(msgID)})
	item := sizeEnvelope(topic, sizedPayload(t, topic, rig.maxPayload+1-header))
	unbound := fmt.Sprintf("a message of %d bytes, its headers included, exceeds the server's max payload", rig.maxPayload+1)
	says := sizeText(rig.maxPayload+1, rig.maxPayload)

	unread := &Client{Conn: rig.client.Conn}
	if known := unread.maxPayload.Load(); known != 0 {
		t.Fatalf("UNKNOWN: a client built around a connection reads a max payload of %d, want none, so its own check lets the forward through", known)
	}
	if _, err := unread.StartRequestStoredTo(holder, item, msgID, 5*time.Second); !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), unbound) {
		t.Fatalf("nats.go's refusal of a forward one byte past the bound with its header, on a client that keeps no bound = %v, want ErrTooLarge saying %q", err, unbound)
	}
	if _, err := rig.client.StartRequestStoredTo(holder, item, msgID, 5*time.Second); !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), says) {
		t.Fatalf("the size check's refusal of the same forward = %v, want ErrTooLarge saying %q", err, says)
	}
}

// A client whose first connection has not connected keeps no max payload, as nats.go itself keeps
// none until the server's INFO arrives, and sends an unconnected connection's message without
// measuring it (!nc.initc). So the size checks refuse nothing on it, whatever the message's size:
// a publish of a body twice any server's default bound is answered by the wait for that
// connection, here a deadline already past, and never as too large. A max payload of 0 refuses
// nothing at any size, so 2 MiB proves the row.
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
