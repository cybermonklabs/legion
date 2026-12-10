package bus

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A full ENVOY_CI_EVENTS answers a CI-lane publish ErrCIStreamFull, named from the server's error
// code: a stream of one message with discard new stores the first publish, under the GitHub lane's
// key of its dedupe key and topic and in that stream, and refuses the second, which is no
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
	if got, want := stored.Header.Get(nats.MsgIdHdr), ForwardMsgID(first.DedupeKey, first.Topic); got != want {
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
}
