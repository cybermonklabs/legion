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
	"github.com/sjawhar/envoy/topology"
)

// A full ENVOY_CI_EVENTS answers a CI-lane publish ErrCIStreamFull, named from the server's error
// code: a stream of one message with discard new stores the first publish, under its dedupe key
// alone and in that stream, and refuses the second, which is no
// ErrRefused, no ErrStreamFull of the notification stream, and still the server's own
// *nats.APIError. One single server on an account of the test's own.
func TestAFullCIStreamIsErrCIStreamFull(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	admin := testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	testnats.CreateStreamOn(t, admin, nats.StreamConfig{
		Name: CIEventsStream, Subjects: []string{CISubjects + ".>"}, Storage: nats.MemoryStorage,
		MaxMsgs: 1, Discard: nats.DiscardNew, Duplicates: time.Minute,
	})
	client, err := ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	observation := func(guid string) contracts.Envelope {
		return contracts.Envelope{
			EventID: "event-" + guid, Source: githubSource, SourceEventID: guid, Topic: CISubjects + ".owner.repo.workflow_job",
			DedupeKey: githubSource + "." + guid, IssuedAt: 1, PayloadSummary: "workflow_job completed", Payload: `{"schema_version":1}`, TraceID: "trace",
		}
	}
	first := observation("guid-first")
	ack, err := client.PublishCIObservation(testwait.Context(t), first)
	if err != nil || ack.Sequence != 1 || ack.Duplicate {
		t.Fatalf("the first publish into the empty stream = %+v, %v, want sequence 1", ack, err)
	}
	stored, err := client.JS().GetMsg(CIEventsStream, 1)
	if err != nil {
		t.Fatalf("read the stored publication: %v", err)
	}
	if got, want := stored.Header.Get(nats.MsgIdHdr), first.DedupeKey; got != want {
		t.Fatalf("the publication's message id = %q, want %q", got, want)
	}
	_, err = client.PublishCIObservation(testwait.Context(t), observation("guid-second"))
	var apiErr *nats.APIError
	if !errors.Is(err, ErrCIStreamFull) || !errors.As(err, &apiErr) || apiErr.ErrorCode != jsStreamStoreFailed {
		t.Fatalf("the second publish into the full stream = %v, want ErrCIStreamFull carrying the server's code %d", err, jsStreamStoreFailed)
	}
	if errors.Is(err, ErrRefused) || errors.Is(err, ErrStreamFull) {
		t.Fatalf("the full CI stream's refusal %v is an ErrRefused or the notification stream's ErrStreamFull", err)
	}
	t.Run("control: another code is no full stream", func(t *testing.T) {
		// nats-server's JSStreamNotMatchErr, "expected stream does not match", which nats.go does not name.
		wrongStream := &nats.APIError{Code: 400, ErrorCode: 10060, Description: maxBytesExceeded}
		if named := ciRefusal(wrongStream); errors.Is(named, ErrCIStreamFull) {
			t.Fatalf("%v, of another code with a full stream's text, is named ErrCIStreamFull", named)
		}
	})
	t.Run("an unanswered send whose resend is refused stays ambiguous", func(t *testing.T) {
		for _, row := range []struct {
			code nats.ErrorCode
			want error
		}{
			{jsStreamStoreFailed, ErrCIStreamFull},
			{jsStreamMessageExceedsMaximum, ErrTooLarge},
		} {
			t.Run(fmt.Sprint(row.code), func(t *testing.T) {
				api := &nats.APIError{Code: 400, ErrorCode: row.code, Description: maxBytesExceeded}
				// This is sendStored's error after an unanswered first send and a refused resend.
				named := ciRefusal(unacknowledged(storedRefusal(api), true))
				var got *nats.APIError
				if !errors.Is(named, ErrUnacknowledged) || !errors.Is(named, row.want) ||
					!errors.As(named, &got) || got != api || errors.Is(named, ErrStreamFull) {
					t.Fatalf("the CI resend's refusal = %v, want ErrUnacknowledged and %v carrying the same APIError, not ErrStreamFull", named, row.want)
				}
				if row.want == ErrCIStreamFull && errors.Is(named, ErrRefused) {
					t.Fatalf("the full CI stream's refusal %v is an ErrRefused", named)
				}
			})
		}
	})
	t.Run("the message id uses the whole header block", func(t *testing.T) {
		info, err := client.JS().StreamInfo(CIEventsStream)
		if err != nil {
			t.Fatalf("read the CI stream's limit: %v", err)
		}
		config := info.Config
		config.MaxMsgs = -1
		if _, err := client.JS().UpdateStream(&config); err != nil {
			t.Fatalf("give the CI stream room for the boundary cases: %v", err)
		}
		header := nats.Header{nats.ExpectedStreamHdr: []string{CIEventsStream}}
		for _, block := range []int{maxHeaderBlock, maxHeaderBlock + 1} {
			t.Run(fmt.Sprint(block), func(t *testing.T) {
				guid := strings.Repeat("g", block-headerBlock(header, "github."))
				item := observation(guid)
				if got := headerBlock(header, item.DedupeKey); got != block {
					t.Fatalf("the case's header block = %d bytes, want %d", got, block)
				}
				ack, err := client.PublishCIObservation(testwait.Context(t), item)
				if err != nil || ack.Duplicate {
					t.Fatalf("publish the boundary case = %+v, %v", ack, err)
				}
				stored, err := client.JS().GetMsg(CIEventsStream, ack.Sequence)
				if err != nil {
					t.Fatalf("read the boundary case: %v", err)
				}
				want := item.DedupeKey
				if block > maxHeaderBlock {
					want = "github:token:" + SenderToken(guid)
				}
				if got := stored.Header.Get(nats.MsgIdHdr); got != want {
					t.Fatalf("the stored message id = %.80q (%d bytes), want %.80q (%d bytes)", got, len(got), want, len(want))
				}
				if got := stored.Header.Get(nats.ExpectedStreamHdr); got != CIEventsStream {
					t.Fatalf("the stored expected stream = %q, want %q", got, CIEventsStream)
				}
				var held contracts.Envelope
				if err := json.Unmarshal(stored.Data, &held); err != nil {
					t.Fatalf("decode the boundary case: %v", err)
				}
				if held.SourceEventID != guid || held.DedupeKey != item.DedupeKey {
					t.Fatal("the boundary case did not retain the raw GUID and dedupe key")
				}
			})
		}
	})
}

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
