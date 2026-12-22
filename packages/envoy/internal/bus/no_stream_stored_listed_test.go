package bus

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
)

// storedListedJS is the JetStream context under a countedPublisher that answers only the first
// STREAM.INFO read of the notification stream after one completed publish with "stream not
// found", as a member that lags behind the meta leader's assignment answers. Publishes and
// StreamNameBySubject still reach the test's own server through offSubjectClient's
// countedPublisher, and one server answers every other read, so no member really lags. It
// records each event and each STREAM.NAMES answer in the order they happen.
type storedListedJS struct {
	nats.JetStreamContext
	counted *countedPublisher
	mu      sync.Mutex
	missing bool
	events  []string
	names   []storedListedName
}

type storedListedName struct {
	subject string
	name    string
	err     error
}

func (p *storedListedJS) record(event string) {
	p.mu.Lock()
	p.events = append(p.events, event)
	p.mu.Unlock()
}

func (p *storedListedJS) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	p.mu.Lock()
	force := stream == Stream && !p.missing && len(p.counted.messages()) == 1
	if force {
		p.missing = true
		p.events = append(p.events, "STREAM.INFO: synthetic not found")
	}
	p.mu.Unlock()
	if force {
		return nil, nats.ErrStreamNotFound
	}
	return p.JetStreamContext.StreamInfo(stream, opts...)
}

func (p *storedListedJS) StreamNameBySubject(subject string, opts ...nats.JSOpt) (string, error) {
	// The listing is the server's own: nats.go sends the subject-filtered STREAM.NAMES request,
	// and this returns the embedded server's answer unchanged.
	name, err := p.JetStreamContext.StreamNameBySubject(subject, opts...)
	p.mu.Lock()
	p.names = append(p.names, storedListedName{subject: subject, name: name, err: err})
	p.events = append(p.events, "STREAM.NAMES: answered")
	p.mu.Unlock()
	return name, err
}

// A stored publish whose first send draws "no response from stream", and whose read of the stream
// after it answers "stream not found", is sent again and stored once while the meta leader's
// STREAM.NAMES read still lists the stream (streamAssigned). offSubjectClient sends the first
// publish where no stream captures it, so the server answers no-stream and stores nothing;
// storedListedJS answers the STREAM.INFO read after it with not found, which sends the stored path
// to its assignment read; and the server's own STREAM.NAMES listing must let the publish be sent
// again and store the exact envelope once.
func TestAStoredPublishRecoversWhenNotFoundInfoStillListsItsStream(t *testing.T) {
	t.Parallel()
	client, counted := offSubjectClient(t, acknowledgementsUntilTheGiveUp(t))
	// The row counts the publish's STREAM.NAMES reads (names), so each read of the run waits the
	// row's whole wait rather than its read limit (countedReads).
	ctx := countedReads(rowWait(t))
	realJS := counted.JetStreamContext
	before, err := realJS.StreamInfo(Stream, nats.Context(ctx))
	if err != nil {
		t.Fatalf("read notification stream before forcing: %v", err)
	}
	if before.Config.Name != Stream || before.State.Msgs != 0 {
		t.Fatalf("the isolated notification stream is not empty: name=%q state=%+v", before.Config.Name, before.State)
	}

	item := offSubjectEnvelope
	item.EventID = "event-stored-listed-recover"
	item.DedupeKey = "dispatch.event.stored_listed_recover"
	wantData, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("encode the expected envelope: %v", err)
	}

	observed := &storedListedJS{JetStreamContext: realJS, counted: counted}
	counted.JetStreamContext = observed
	counted.after = func(n int, err error) {
		switch {
		case n == 1 && errors.Is(err, nats.ErrNoStreamResponse):
			observed.record("publish 1: no stream")
			counted.off.Store(false)
		case n == 2 && err == nil:
			observed.record("publish 2: stored")
		default:
			observed.record(fmt.Sprintf("unexpected publish %d: %v", n, err))
		}
	}

	// No message ID: a duplicate store cannot be hidden by deduplication.
	ack, publishErr := client.PublishStoredAck(ctx, item.Topic, item, "")
	sent := counted.messages()
	observed.mu.Lock()
	missing := observed.missing
	events := slices.Clone(observed.events)
	names := slices.Clone(observed.names)
	observed.mu.Unlock()

	prefix := []string{"publish 1: no stream", "STREAM.INFO: synthetic not found", "STREAM.NAMES: answered"}
	if !missing || len(names) != 1 || names[0].subject != item.Topic || names[0].name != Stream || names[0].err != nil ||
		len(events) < len(prefix) || !slices.Equal(events[:len(prefix)], prefix) {
		t.Fatalf("stored listed forcing did not observe no-stream, synthetic not-found, and one real %s listing: missing=%t names=%+v events=%v", Stream, missing, names, events)
	}
	wantEvents := append(prefix, "publish 2: stored")
	if publishErr != nil || ack.Sequence != before.State.LastSeq+1 || ack.Duplicate || ack.Resent ||
		!slices.Equal(sent, []uint64{1, 1}) || !slices.Equal(events, wantEvents) {
		t.Fatalf("stored listed-assignment recovery did not store the envelope after one retry: err=%v ack=%+v messages=%v events=%v", publishErr, ack, sent, events)
	}

	stored, err := realJS.GetMsg(Stream, ack.Sequence, nats.Context(ctx))
	if err != nil {
		t.Fatalf("read the recovered envelope at sequence %d: %v", ack.Sequence, err)
	}
	if stored.Subject != item.Topic || stored.Sequence != ack.Sequence || !bytes.Equal(stored.Data, wantData) {
		t.Fatalf("recovered stored envelope differs: subject=%q sequence=%d data=%s; want subject=%q sequence=%d data=%s", stored.Subject, stored.Sequence, stored.Data, item.Topic, ack.Sequence, wantData)
	}
	after, err := realJS.StreamInfo(Stream, nats.Context(ctx))
	if err != nil {
		t.Fatalf("read notification stream after recovery: %v", err)
	}
	if after.State.Msgs != 1 || after.State.FirstSeq != ack.Sequence || after.State.LastSeq != ack.Sequence {
		t.Fatalf("stored listed-assignment recovery did not leave exactly one stored envelope: state=%+v ack=%+v", after.State, ack)
	}
}
