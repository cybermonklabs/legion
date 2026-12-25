//go:build natslive

// What a client reads of a stream or a durable it names from the stream's leader (stream_status.go),
// against the in-process nats-server v2.15.1 packages/envoy/go.mod links. The catch-up service
// checks its stores at its start and reads a stream's identity and tail on each read this way, and
// Verification checks of that service rely on it, so the file sits behind the natslive tag, and the
// envoy-go CI job runs the tests that tag adds to this package, their names read off the source by
// .github/scripts/go-tagged-tests.sh (.github/workflows/ci-job-envoy-go.yaml, "Test the
// container-backed NATS matrix (natslive)").

package bus

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// StreamStatus answers a stream's identity, configuration metadata, stored bytes, creation,
// first and last sequences, largest message, age limit, per-message TTL setting and whether it
// denies deletes, as the leader's STREAM.INFO says them, with no subjects for an empty filter and
// the message count of each subject under a filter (wildcards allowed), the subjects outside it
// left out; a stream that does not exist is ErrNoStream, and a filter a read cannot filter on is
// refused before anything is sent.
func TestStreamStatusAnswersTheStreamsStateAndItsSubjectsUnderAFilter(t *testing.T) {
	t.Parallel()
	const stream = "STATUS_MAILBOXES"
	client, js := streamOn(t, testnats.URL(t), jetstream.StreamConfig{
		Name: stream, Subjects: []string{"mailbox.>"}, Storage: jetstream.MemoryStorage,
		MaxMsgSize: 4096, MaxAge: 72 * time.Hour, AllowMsgTTL: true, DenyDelete: true,
		Metadata: map[string]string{StreamIDMetadataKey: "stream-id-1", "owner": "catchup.internal.example"},
	})
	ctx := testwait.Context(t)
	first := storeMessage(t, js, "mailbox.ses_a.ctx_1", nil, "a1")
	storeMessage(t, js, "mailbox.ses_a.ctx_1", nil, "a2")
	storeMessage(t, js, "mailbox.ses_a.ctx_2", nil, "a3")
	last := storeMessage(t, js, "mailbox.ses_b.ctx_1", nil, "b1")
	handle, err := js.Stream(ctx, stream)
	if err != nil {
		t.Fatalf("open stream %s: %v", stream, err)
	}
	info := handle.CachedInfo()
	created := info.Created
	if info.State.Bytes == 0 || info.State.FirstSeq != first || info.State.LastSeq != last {
		t.Fatalf("the leader's state = %+v, want stored bytes and sequences %d through %d", info.State, first, last)
	}

	status, err := client.StreamStatus(ctx, stream, "")
	if err != nil {
		t.Fatalf("StreamStatus(%s): %v", stream, err)
	}
	want := StreamStatus{
		ID: info.Config.Metadata[StreamIDMetadataKey], FirstSequence: first, LastSequence: last,
		Bytes: info.State.Bytes, Metadata: info.Config.Metadata, MaxMessageSize: 4096, MaxAge: 72 * time.Hour, AllowsMessageTTL: true, DeniesDeletes: true,
	}
	if status.ID != want.ID || status.FirstSequence != want.FirstSequence || status.LastSequence != want.LastSequence ||
		status.Bytes != want.Bytes || !maps.Equal(status.Metadata, want.Metadata) ||
		status.MaxMessageSize != want.MaxMessageSize || status.MaxAge != want.MaxAge || status.AllowsMessageTTL != want.AllowsMessageTTL || status.DeniesDeletes != want.DeniesDeletes || status.Subjects != nil ||
		!status.Created.Equal(created) {
		t.Errorf("StreamStatus(%s) = %+v, want %+v created %s with no subjects", stream, status, want, created)
	}

	status, err = client.StreamStatus(ctx, stream, "mailbox.ses_a.*")
	if err != nil {
		t.Fatalf("StreamStatus(%s, mailbox.ses_a.*): %v", stream, err)
	}
	if subjects := map[string]uint64{"mailbox.ses_a.ctx_1": 2, "mailbox.ses_a.ctx_2": 1}; !maps.Equal(status.Subjects, subjects) {
		t.Errorf("StreamStatus(%s, mailbox.ses_a.*) lists %v, want %v", stream, status.Subjects, subjects)
	}
	if status.ID != want.ID || status.LastSequence != last || status.Bytes != want.Bytes || !maps.Equal(status.Metadata, want.Metadata) {
		t.Errorf("StreamStatus(%s, mailbox.ses_a.*) = %+v, want the stream's identity, last sequence, bytes and metadata as well", stream, status)
	}
	if status, err := client.StreamStatus(ctx, stream, "mailbox.ses_c.*"); err != nil || status.Subjects == nil || len(status.Subjects) != 0 {
		t.Errorf("StreamStatus under a filter that matches nothing = %+v, %v; want no subject, listed", status, err)
	}

	plain, _ := streamOn(t, testnats.URL(t), jetstream.StreamConfig{Name: "STATUS_PLAIN", Subjects: []string{"plain.>"}, Storage: jetstream.MemoryStorage})
	if status, err := plain.StreamStatus(ctx, "STATUS_PLAIN", ""); err != nil || status.ID != "" || status.AllowsMessageTTL || status.DeniesDeletes || status.MaxMessageSize > 0 || status.MaxAge != 0 || status.LastSequence != 0 || status.Bytes != 0 {
		t.Errorf("StreamStatus of a stream with no identity, no TTLs, deletes allowed, no message size, no age limit and no stored bytes = %+v, %v", status, err)
	}
	if status, err := client.StreamStatus(ctx, "STATUS_NONE", ""); !errors.Is(err, ErrNoStream) {
		t.Errorf("StreamStatus of a stream that does not exist = %+v, %v; want ErrNoStream", status, err)
	}
	if status, err := client.StreamStatus(ctx, "STATUS_NONE", "mailbox.>.x"); !errors.Is(err, ErrInvalidSubject) {
		t.Errorf("StreamStatus under a filter with > before its last token = %+v, %v; want ErrInvalidSubject", status, err)
	}
}

// A status carries, as its source's Progress, the origin sequence of the last message the stream
// stored from it, a message past one the source's filter leaves out, and keeps it once no message of
// the source is held.
func TestStreamStatusCarriesItsSourcesProgress(t *testing.T) {
	t.Parallel()
	const origin, sourced = "STATUS_ORIGIN", "STATUS_SOURCED"
	client, js := streamOn(t, testnats.URL(t), jetstream.StreamConfig{Name: origin, Subjects: []string{"origin.>"}, Storage: jetstream.MemoryStorage})
	ctx := testwait.Context(t)
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name: sourced, Storage: jetstream.MemoryStorage, Sources: []*jetstream.StreamSource{{Name: origin, FilterSubject: "origin.kept.>"}},
	})
	if err != nil {
		t.Fatalf("create stream %s: %v", sourced, err)
	}
	storeMessage(t, js, "origin.kept.a", nil, "a")
	storeMessage(t, js, "origin.left", nil, "b")
	last := storeMessage(t, js, "origin.kept.c", nil, "c")
	progress := func() (uint64, bool) {
		status, err := client.StreamStatus(ctx, sourced, "")
		if err != nil || len(status.Sources) != 1 || status.Sources[0].Name != origin {
			t.Fatalf("StreamStatus(%s) = %+v, %v; want the one source %s", sourced, status, err, origin)
		}
		return status.Sources[0].Progress, status.Sources[0].Progress >= last
	}
	if got := testwait.Until(t, "the source to store its last message", progress); got != last {
		t.Fatalf("the source's progress is %d, want its last message's sequence %d", got, last)
	}
	if err := stream.Purge(ctx); err != nil {
		t.Fatalf("purge %s: %v", sourced, err)
	}
	if got, _ := progress(); got != last {
		t.Errorf("the source's progress once the stream holds none of its messages is %d, want %d", got, last)
	}
}

// ConsumerState answers a durable's acknowledgement wait, the count it has yet to deliver, and the
// stream sequences of its last delivery and of its ack floor, beside how it delivers (pulled, with
// an explicit acknowledgement, from the first message and with no filter here); a durable the
// stream does not hold is ErrNoConsumer, and a stream that does not exist ErrNoStream.
func TestConsumerStateAnswersTheDurablesWaitAndPositions(t *testing.T) {
	t.Parallel()
	const stream = "STATE_QUEUE"
	client, js := subjectStream(t, stream, "queue.>")
	ctx := testwait.Context(t)
	consumer, err := js.CreateOrUpdateConsumer(ctx, stream, jetstream.ConsumerConfig{Durable: "worker", AckPolicy: jetstream.AckExplicitPolicy, AckWait: 7 * time.Second, MaxAckPending: 9, MaxDeliver: 5})
	if err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	first := storeMessage(t, js, "queue.a", nil, "1")
	second := storeMessage(t, js, "queue.b", nil, "2")
	storeMessage(t, js, "queue.c", nil, "3")
	batch, err := consumer.Fetch(2, jetstream.FetchMaxWait(time.Until(testwaitDeadline(t))))
	if err != nil {
		t.Fatalf("pull two messages: %v", err)
	}
	var pulled []jetstream.Msg
	for msg := range batch.Messages() {
		pulled = append(pulled, msg)
	}
	if len(pulled) != 2 {
		t.Fatalf("pulled %d messages, want 2", len(pulled))
	}
	if err := pulled[0].DoubleAck(ctx); err != nil {
		t.Fatalf("acknowledge the message at %d: %v", first, err)
	}

	// The server counts a stored message as pending once its signal reaches the durable, which can
	// come after the publish's acknowledgement, so the read is asked until it counts the third.
	want := ConsumerState{
		ConsumerSettings: ConsumerSettings{AckWait: 7 * time.Second, MaxAckPending: 9, MaxDeliver: 5, Pull: true, AckExplicit: true, DeliverAll: true},
		Pending:          1,
		Delivered:        second,
		AckFloor:         first,
	}
	testwait.Until(t, "ConsumerState to answer the durable's wait and positions", func() (string, bool) {
		state, err := client.ConsumerState(ctx, stream, "worker")
		if err != nil {
			t.Fatalf("ConsumerState: %v", err)
		}
		return fmt.Sprintf("%+v, want %+v", state, want), reflect.DeepEqual(state, want)
	})
	if state, err := client.ConsumerState(ctx, stream, "nobody"); !errors.Is(err, ErrNoConsumer) {
		t.Errorf("ConsumerState of a durable the stream does not hold = %+v, %v; want ErrNoConsumer", state, err)
	}
	if state, err := client.ConsumerState(ctx, "STATE_NONE", "worker"); !errors.Is(err, ErrNoStream) {
		t.Errorf("ConsumerState of a stream that does not exist = %+v, %v; want ErrNoStream", state, err)
	}
	if state, err := client.ConsumerState(ctx, stream, "a.b"); !errors.Is(err, ErrInvalidSubject) {
		t.Errorf("ConsumerState of a durable named a.b = %+v, %v; want ErrInvalidSubject", state, err)
	}
}

// ConsumerState answers how a durable delivers, as its leader's one CONSUMER.INFO says: whether its
// readers pull from it, which they do from a durable with no deliver subject; whether it takes an
// explicit acknowledgement of each message; and its filters, its one filter_subject or each of its
// filter_subjects in the order its configuration lists them, and none for a durable of no filter.
func TestConsumerStateAnswersHowTheDurableDelivers(t *testing.T) {
	t.Parallel()
	const stream = "STATE_DELIVERY"
	client, js := subjectStream(t, stream, "delivery.>")
	ctx := testwait.Context(t)
	pulled := func(config jetstream.ConsumerConfig) func() error {
		return func() error {
			_, err := js.CreateOrUpdateConsumer(ctx, stream, config)
			return err
		}
	}
	for _, row := range []struct {
		durable     string
		create      func() error
		pull        bool
		ackExplicit bool
		filters     []string
	}{
		{"pulled", pulled(jetstream.ConsumerConfig{Durable: "pulled", AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: "delivery.retire.*"}),
			true, true, []string{"delivery.retire.*"}},
		{"filters", pulled(jetstream.ConsumerConfig{Durable: "filters", AckPolicy: jetstream.AckAllPolicy, FilterSubjects: []string{"delivery.b", "delivery.a"}}),
			true, false, []string{"delivery.b", "delivery.a"}},
		{"unfiltered", pulled(jetstream.ConsumerConfig{Durable: "unfiltered", AckPolicy: jetstream.AckNonePolicy}),
			true, false, nil},
		{"pushed", func() error {
			_, err := js.CreatePushConsumer(ctx, stream, jetstream.ConsumerConfig{Durable: "pushed", DeliverSubject: "deliver.pushed", AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: "delivery.c"})
			return err
		}, false, true, []string{"delivery.c"}},
	} {
		if err := row.create(); err != nil {
			t.Fatalf("create the durable %s: %v", row.durable, err)
		}
		state, err := client.ConsumerState(ctx, stream, row.durable)
		if err != nil {
			t.Fatalf("ConsumerState of %s: %v", row.durable, err)
		}
		if state.Pull != row.pull || state.AckExplicit != row.ackExplicit || !slices.Equal(state.FilterSubjects, row.filters) {
			t.Errorf("ConsumerState of %s answers pulled %t, explicit acknowledgement %t and the filters %q; want %t, %t and %q",
				row.durable, state.Pull, state.AckExplicit, state.FilterSubjects, row.pull, row.ackExplicit, row.filters)
		}
	}
}

// testwaitDeadline is the test's own give-up (testwait.GiveUpAt), or an hour from now under
// -timeout 0, for a nats.go wait that takes a span rather than a context.
func testwaitDeadline(t *testing.T) time.Time {
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return end
	}
	return time.Now().Add(time.Hour)
}
