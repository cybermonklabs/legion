package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
)

// ciTestEnvelope is a completed workflow_job's CI-lane envelope, keyed on a delivery GUID.
var ciTestEnvelope = contracts.Envelope{
	EventID: "event-ci", Source: "github", SourceEventID: "72d3162e-cc78-11e3-81ab-4c9367dc0958",
	Topic: "notifications.ci.example-org.example-repo.workflow_job", DedupeKey: "github.72d3162e-cc78-11e3-81ab-4c9367dc0958",
	IssuedAt: 1, PayloadSummary: "workflow_job completed", TraceID: "trace-ci",
}

// ciCountedClient is countedClient with the CI events stream on the test's server, at one copy,
// with its publisher's off switch on: each send goes where no stream captures it, so it draws
// "no response from stream" while topology.CIEventsStream is there and captures the publish's subject, as
// a stream whose leader does not serve yet answers.
func ciCountedClient(t *testing.T) (*Client, *countedPublisher) {
	t.Helper()
	client, counted := countedClient(t)
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			config := store.Config()
			config.Replicas, config.MaxBytes = 1, 1<<20
			if _, err := client.JS().AddStream(&config); err != nil {
				t.Fatalf("make %s: %v", topology.CIEventsStream, err)
			}
		}
	}
	counted.off.Store(true)
	return client, counted
}

// A CI publish the server answers "no response from stream" while topology.CIEventsStream is there and
// captures its subject, as during a leader change of that stream, is sent again and stored: here
// the first send draws that answer and the publisher then sends to the publish's own subject.
func TestACIPublishNoStreamTookDuringALeaderChangeIsSentAgainAndStored(t *testing.T) {
	t.Parallel()
	client, counted := ciCountedClient(t)
	counted.after = func(n int, err error) {
		if n == 1 && errors.Is(err, nats.ErrNoStreamResponse) {
			counted.off.Store(false)
		}
	}
	ack, err := client.PublishCI(rowWait(t), ciTestEnvelope)
	sent := counted.messages()
	if err != nil {
		t.Fatalf("a CI publish no stream took, then sent to its own subject = %v (messages a send %v)", err, sent)
	}
	if ack.Sequence == 0 || ack.Duplicate || len(sent) < 2 {
		t.Fatalf("the publish was acknowledged %+v after %d sends, want a new message stored by a send after the first", ack, len(sent))
	}
}

// A CI publish that no stream takes however often it is sent ends within ciPublishBound, well
// inside the 10 s GitHub waits for a delivery's answer, with "no response from stream" and without
// ErrUnacknowledged, after a few sends.
func TestACIPublishNoStreamTakesEndsWithinItsBound(t *testing.T) {
	t.Parallel()
	client, counted := ciCountedClient(t)
	began := time.Now()
	_, err := client.PublishCI(context.Background(), ciTestEnvelope)
	took, sent := time.Since(began), counted.messages()
	if !errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("a CI publish no stream takes = %v, want nats.ErrNoStreamResponse without ErrUnacknowledged", err)
	}
	if took > ciPublishBound+500*time.Millisecond || len(sent) < 2 || len(sent) > 5 {
		t.Fatalf("the publish took %s and %d sends, want at most %s and two to five sends", took, len(sent), ciPublishBound)
	}
}

// A CI envelope whose payload alone is past the connected server's max payload is refused as too
// large by the payload's own check, which names the payload's size where the check of the encoded
// envelope names the envelope's; the route then stores its marker, as it does for any envelope too
// large to publish whole.
func TestACIPublishWhosePayloadIsPastTheMaxPayloadIsRefusedByItsPayloadCheck(t *testing.T) {
	t.Parallel()
	client, _ := ciCountedClient(t)
	item := ciTestEnvelope
	item.Payload = strings.Repeat("x", int(client.Connection().MaxPayload())+1)
	_, err := client.PublishCI(context.Background(), item)
	if !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), fmt.Sprintf("a payload of %d bytes", len(item.Payload))) {
		t.Fatalf("a CI publish of a %d-byte payload = %v, want ErrTooLarge naming the payload's size", len(item.Payload), err)
	}
}

// ciStreamClient is countedClient with the CI events stream on the test's server as its topology
// row declares it, at one copy and a byte limit the test server holds, its publisher sending each
// publish to the publish's own subject.
func ciStreamClient(t *testing.T) *Client {
	t.Helper()
	client, counted := ciCountedClient(t)
	counted.off.Store(false)
	return client
}

// A republish stores the envelope a second time, under the message id that names its source event
// and the sequence of the copy found in its place (contracts.CIRepublishMsgID), so the copy the
// first publish was answered a duplicate of does not hold it back. A republish under the same id
// again is a duplicate of that second copy.
func TestARepublishedCIEnvelopeIsStoredUnderItsRepublishID(t *testing.T) {
	t.Parallel()
	client := ciStreamClient(t)
	first, err := client.PublishCI(rowWait(t), ciTestEnvelope)
	if err != nil || first.Duplicate {
		t.Fatalf("the first publish = %+v, %v, want a new copy", first, err)
	}
	again, err := client.RepublishCI(rowWait(t), ciTestEnvelope, first.Sequence)
	if err != nil || again.Duplicate || again.Sequence <= first.Sequence {
		t.Fatalf("the republish = %+v, %v, want a new copy after %d", again, err, first.Sequence)
	}
	stored, err := client.StoredCI(rowWait(t), again.Sequence)
	if err != nil {
		t.Fatalf("read the republished copy at %d: %v", again.Sequence, err)
	}
	want := contracts.CIRepublishMsgID(ciTestEnvelope.SourceEventID, first.Sequence)
	if stored.MsgID != want || stored.Header.Get(nats.MsgIdHdr) != want || stored.Subject != ciTestEnvelope.Topic {
		t.Fatalf("the republished copy is on %s under id %q (header %q), want %s under %q", stored.Subject, stored.MsgID, stored.Header.Get(nats.MsgIdHdr), ciTestEnvelope.Topic, want)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil || !reflect.DeepEqual(item, ciTestEnvelope) {
		t.Fatalf("the republished copy holds %+v (%v), want the envelope as published", item, err)
	}
	repeat, err := client.RepublishCI(rowWait(t), ciTestEnvelope, first.Sequence)
	if err != nil || !repeat.Duplicate || repeat.Sequence != again.Sequence {
		t.Fatalf("the same republish again = %+v, %v, want a duplicate of %d", repeat, err, again.Sequence)
	}
}

// StoredCI reads the message the CI events stream holds at a sequence with every header it was
// stored with, the headers its publisher wrote among them, and a sequence the stream holds no
// message at is nats.ErrMsgNotFound.
func TestStoredCIReadsTheCopyAtItsSequenceWithEveryHeader(t *testing.T) {
	t.Parallel()
	client := ciStreamClient(t)
	msg := nats.NewMsg(ciTestEnvelope.Topic)
	msg.Header.Set(nats.MsgIdHdr, ciTestEnvelope.SourceEventID)
	msg.Header.Set(nats.JSStream, "KV_example")
	msg.Data = []byte("not an envelope")
	ack, err := client.JS().PublishMsg(msg, nats.Context(rowWait(t)))
	if err != nil {
		t.Fatalf("publish the copy: %v", err)
	}
	stored, err := client.StoredCI(rowWait(t), ack.Sequence)
	if err != nil {
		t.Fatalf("read the copy at %d: %v", ack.Sequence, err)
	}
	if stored.Sequence != ack.Sequence || stored.Subject != ciTestEnvelope.Topic || string(stored.Data) != "not an envelope" ||
		stored.MsgID != ciTestEnvelope.SourceEventID || stored.Header.Get(nats.JSStream) != "KV_example" {
		t.Fatalf("the copy read back = %+v, want the message as published, its headers included", stored)
	}
	if _, err := client.StoredCI(rowWait(t), ack.Sequence+1); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("a read past the last sequence = %v, want nats.ErrMsgNotFound", err)
	}
}
