package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// bucketListedStreams is the jetstream context a bucket handle reads its stream through
// (kv.streams), which answers only the first STREAM.INFO read of the bucket's stream after the
// handle's first put with "stream not found", as a member that lags behind the meta leader's
// assignment answers. The puts still reach the test's own server through countedLegacy, and one
// server answers every other read, so no member really lags. It records each event and each
// STREAM.NAMES answer in the order they happen.
type bucketListedStreams struct {
	jetstream.JetStream
	counted *countedLegacy
	stream  string
	mu      sync.Mutex
	missing bool
	events  []string
	names   []listedStreamNames
}

// listedStreamNames is one STREAM.NAMES answer as the server gave it: the names it listed, in
// order, and the lister's error. It hands that answer on as nats.go's lister does: every name on a
// channel that then closes, and the error once the names are spent.
type listedStreamNames struct {
	names []string
	err   error
}

func (l listedStreamNames) Name() <-chan string {
	names := make(chan string, len(l.names))
	for _, name := range l.names {
		names <- name
	}
	close(names)
	return names
}

func (l listedStreamNames) Err() error {
	return l.err
}

func (s *bucketListedStreams) record(event string) {
	s.mu.Lock()
	s.events = append(s.events, event)
	s.mu.Unlock()
}

func (s *bucketListedStreams) Stream(ctx context.Context, stream string) (jetstream.Stream, error) {
	s.mu.Lock()
	force := stream == s.stream && !s.missing && s.counted.sends.Load() == 1
	if force {
		s.missing = true
		s.events = append(s.events, "STREAM.INFO: synthetic not found")
	}
	s.mu.Unlock()
	if force {
		return nil, jetstream.ErrStreamNotFound
	}
	return s.JetStream.Stream(ctx, stream)
}

func (s *bucketListedStreams) StreamNames(ctx context.Context, opts ...jetstream.StreamListOpt) jetstream.StreamNameLister {
	// The listing is the server's own: nats.go sends the subject-filtered STREAM.NAMES request, and
	// this hands on every name the embedded server listed, and the lister's error, unchanged.
	lister := s.JetStream.StreamNames(ctx, opts...)
	var answer listedStreamNames
	for name := range lister.Name() {
		answer.names = append(answer.names, name)
	}
	answer.err = lister.Err()
	s.mu.Lock()
	s.names = append(s.names, answer)
	s.events = append(s.events, "STREAM.NAMES: answered")
	s.mu.Unlock()
	return answer
}

// A bucket write whose first send draws "no response from stream", and whose read of the bucket's
// stream after it answers "stream not found", is sent again and stored once while the meta
// leader's STREAM.NAMES read, filtered by the bucket's subjects, still lists the stream
// (streamGone, streamAssigned). keyUnserved moves the bucket's stream off the key, so the server
// answers the first put no-stream and stores nothing, and that put's hook moves the stream back;
// bucketListedStreams answers the STREAM.INFO read after it with not found, which sends the bucket
// path to its assignment read; and the server's own STREAM.NAMES listing, which names the bucket's
// stream and not the account's other stream, must let the put be sent again and store it once, at
// the revision after the stream's last.
func TestABucketWriteRecoversWhenNotFoundInfoStillListsItsStream(t *testing.T) {
	t.Parallel()
	kv, counted, js, config := countedBucket(t, "envoy_no_stream_listed_test")
	ctx := rowWait(t)
	stream := "KV_" + config.Bucket
	// A stream of the same account outside $KV.<bucket>.>: a listing that is not filtered by the
	// bucket's subjects names it too.
	other := &nats.StreamConfig{Name: "envoy_no_stream_listed_other", Subjects: []string{"envoy.no_stream_listed.other"}, Storage: nats.MemoryStorage}
	if _, err := js.AddStream(other, nats.Context(ctx)); err != nil {
		t.Fatalf("create the account's other stream: %v", err)
	}
	before, err := js.StreamInfo(stream, nats.Context(ctx))
	if err != nil {
		t.Fatalf("read the bucket's stream before forcing: %v", err)
	}
	if before.State.Msgs != 0 {
		t.Fatalf("the bucket's stream is not empty: state=%+v", before.State)
	}
	serve := keyUnserved(t, js, config)

	observed := &bucketListedStreams{JetStream: kv.streams, counted: counted, stream: stream}
	kv.streams = observed
	counted.put = func(n int32, key string, value []byte) (uint64, error) {
		revision, err := counted.KeyValue.Put(key, value)
		switch {
		case n == 1 && errors.Is(err, nats.ErrNoStreamResponse):
			observed.record("put 1: no stream")
			if serveErr := serve(); serveErr != nil {
				observed.record(fmt.Sprintf("move the bucket's stream back onto its keys: %v", serveErr))
			}
		case n == 2 && err == nil:
			observed.record("put 2: stored")
		default:
			observed.record(fmt.Sprintf("unexpected put %d: %v", n, err))
		}
		return revision, err
	}

	kv.noStreamReadWait = RequestTimeout
	revision, putErr := kv.Put("key", []byte("value"))
	observed.mu.Lock()
	missing := observed.missing
	events := slices.Clone(observed.events)
	names := slices.Clone(observed.names)
	observed.mu.Unlock()

	prefix := []string{"put 1: no stream", "STREAM.INFO: synthetic not found", "STREAM.NAMES: answered"}
	if !missing || len(names) != 1 || !slices.Equal(names[0].names, []string{stream}) || names[0].err != nil ||
		len(events) < len(prefix) || !slices.Equal(events[:len(prefix)], prefix) {
		t.Fatalf("bucket listed forcing did not observe no-stream, synthetic not-found, and one real listing of only %s: missing=%t names=%+v events=%v", stream, missing, names, events)
	}
	wantEvents := append(prefix, "put 2: stored")
	if putErr != nil || revision != before.State.LastSeq+1 || counted.sends.Load() != 2 || !slices.Equal(events, wantEvents) {
		t.Fatalf("bucket listed-assignment recovery did not store the put after one send again: err=%v revision=%d sends=%d events=%v", putErr, revision, counted.sends.Load(), events)
	}

	entry, err := kv.Get("key")
	if err != nil || entry.Revision() != revision || string(entry.Value()) != "value" {
		t.Fatalf("read the recovered key = %v, %v; want value at revision %d", entry, err, revision)
	}
	after, err := js.StreamInfo(stream, nats.Context(ctx))
	if err != nil {
		t.Fatalf("read the bucket's stream after recovery: %v", err)
	}
	if after.State.Msgs != 1 || after.State.LastSeq != revision {
		t.Fatalf("bucket listed-assignment recovery did not leave exactly one stored put: state=%+v revision=%d", after.State, revision)
	}
}
