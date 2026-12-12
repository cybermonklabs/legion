//go:build natslive

// The ordered read of a stream a client names (reader.go), against the in-process nats-server
// v2.15.1 packages/envoy/go.mod links. The catch-up service reads a session's mailbox this way, and
// Verification checks of that service rely on it, so the file sits behind the natslive tag, and the
// envoy-go CI job runs the tests that tag adds to this package, their names read off the source by
// .github/scripts/go-tagged-tests.sh (.github/workflows/ci-job-envoy-go.yaml, "Test the
// container-backed NATS matrix (natslive)").

package bus

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testwait"
)

// readAll reads r to its tail, max messages a call, and answers the sequences it read in order and
// the pending count of each call.
func readAll(t *testing.T, r *Reader, max int) ([]SubjectMessage, []uint64) {
	t.Helper()
	var (
		read    []SubjectMessage
		pending []uint64
	)
	for {
		messages, left, err := r.Next(testwait.Context(t), max)
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		if len(messages) > max {
			t.Fatalf("Next(%d) answered %d messages", max, len(messages))
		}
		read = append(read, messages...)
		pending = append(pending, left)
		if left == 0 {
			return read, pending
		}
		if len(read) > 64 {
			t.Fatalf("read %d messages, more than the stream holds", len(read))
		}
	}
}

// sequencesOf is the stream sequence of each of messages.
func sequencesOf(messages []SubjectMessage) []uint64 {
	seqs := make([]uint64, len(messages))
	for index, message := range messages {
		seqs[index] = message.Sequence
	}
	return seqs
}

// A reader opened from a sequence under a filter answers the messages under the filter from that
// sequence on, in stream order, up to the count asked each call, each whole with its headers and
// stored time, and the count still to come after them, 0 at the tail; a call at the tail answers
// none. A reader from 0 starts at the stream's first message.
func TestReaderReadsInOrderToTheTail(t *testing.T) {
	t.Parallel()
	const stream = "READER_ORDER"
	client, js := subjectStream(t, stream, "mailbox.>")
	var mine []uint64
	for index := range 7 {
		if index == 2 || index == 5 {
			storeMessage(t, js, "mailbox.ses_b.ctx_1", nil, "another session's")
		}
		mine = append(mine, storeMessage(t, js, "mailbox.ses_a.ctx_1", nats.Header{"Envoy-Index": {string(rune('0' + index))}}, "mine"))
	}

	reader, err := client.OpenReader(testwait.Context(t), stream, "mailbox.ses_a.*", mine[1])
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	t.Cleanup(func() { _ = reader.Close(testwait.Context(t)) })
	read, pending := readAll(t, reader, 2)
	if got := sequencesOf(read); !slices.Equal(got, mine[1:]) {
		t.Errorf("the reader read %v, want %v in order", got, mine[1:])
	}
	if want := []uint64{4, 2, 0}; !slices.Equal(pending, want) {
		t.Errorf("the reader answered the pending counts %v, want %v", pending, want)
	}
	for index, message := range read {
		if message.Subject != "mailbox.ses_a.ctx_1" || string(message.Data) != "mine" || message.Time.IsZero() ||
			!slices.Equal(message.Header["Envoy-Index"], []string{string(rune('1' + index))}) {
			t.Errorf("the reader's message %d = %+v, want mailbox.ses_a.ctx_1 holding \"mine\" with its header and stored time", index, message)
		}
	}
	if messages, left, err := reader.Next(testwait.Context(t), 2); err != nil || len(messages) != 0 || left != 0 {
		t.Errorf("Next at the tail = %v, %d, %v; want no message and none pending", messages, left, err)
	}

	whole, err := client.OpenReader(testwait.Context(t), stream, "mailbox.>", 0)
	if err != nil {
		t.Fatalf("OpenReader from 0: %v", err)
	}
	t.Cleanup(func() { _ = whole.Close(testwait.Context(t)) })
	if read, _ := readAll(t, whole, 16); len(read) != 9 || read[0].Sequence != 1 {
		t.Errorf("the reader from 0 read %v, want the stream's nine messages from 1", sequencesOf(read))
	}
}

// A reader that loses a delivery, here one a pull of another's took from its consumer, sees the gap
// in its consumer's delivery sequence, makes a new consumer from just after the last message it
// answered, and goes on: it answers every message under the filter, none skipped, in order.
func TestReaderStartsAgainAfterALostDelivery(t *testing.T) {
	t.Parallel()
	const stream = "READER_GAP"
	client, js := subjectStream(t, stream, "mailbox.>")
	var seqs []uint64
	for range 6 {
		seqs = append(seqs, storeMessage(t, js, "mailbox.ses_a.ctx_1", nil, "copy"))
	}
	reader, err := client.OpenReader(testwait.Context(t), stream, "mailbox.ses_a.*", 0)
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	t.Cleanup(func() { _ = reader.Close(testwait.Context(t)) })
	first, _, err := reader.Next(testwait.Context(t), 2)
	if err != nil || !slices.Equal(sequencesOf(first), seqs[:2]) {
		t.Fatalf("the first Next = %v, %v; want %v", sequencesOf(first), err, seqs[:2])
	}
	lost := reader.name

	// A pull of the test's own takes the next delivery of the reader's consumer, as a delivery lost
	// on its way to the reader is.
	stolen := pullOnce(t, js.Conn(), stream, lost)
	if stolen != seqs[2] {
		t.Fatalf("the pull of the test's own took %d, want %d", stolen, seqs[2])
	}

	rest, _ := readAll(t, reader, 2)
	if got := sequencesOf(rest); !slices.Equal(got, seqs[2:]) {
		t.Errorf("after the lost delivery the reader read %v, want %v, none skipped", got, seqs[2:])
	}
	if reader.name == lost {
		t.Errorf("the reader still reads with the consumer %s that lost a delivery, want a new one", lost)
	}
	if _, err := js.Consumer(testwait.Context(t), stream, lost); !errors.Is(err, jetstream.ErrConsumerNotFound) {
		t.Errorf("the consumer %s that lost a delivery is still there (%v), want it deleted", lost, err)
	}
}

// pullOnce takes one message from the consumer named consumer of stream with a pull of conn's own,
// and answers its stream sequence.
func pullOnce(t *testing.T, conn *nats.Conn, stream, consumer string) uint64 {
	t.Helper()
	inbox := nats.NewInbox()
	sub, err := conn.SubscribeSync(inbox)
	if err != nil {
		t.Fatalf("subscribe to the pull's inbox: %v", err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	body, err := json.Marshal(map[string]any{"batch": 1, "no_wait": true})
	if err != nil {
		t.Fatalf("encode the pull: %v", err)
	}
	if err := conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+stream+"."+consumer, inbox, body); err != nil {
		t.Fatalf("send the pull: %v", err)
	}
	msg, err := sub.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the pulled message: %v", err)
	}
	return ackedSequence(t, msg.Reply)
}

// The reader's consumer takes no acknowledgement, is kept in memory with one replica, is removed
// by the server once no pull reaches it for the reader's idle limit (WithReaderIdle), and is named
// with the reader's prefix (WithReaderName) and a suffix of its own; Close deletes it. A reader of
// a stream that does not exist is ErrNoStream, and one under a filter a read cannot filter on is
// refused before anything is sent.
func TestReaderConsumerCarriesItsIdleLimitAndNameAndCloseDeletesIt(t *testing.T) {
	t.Parallel()
	const stream = "READER_CONFIG"
	client, js := subjectStream(t, stream, "mailbox.>")
	ctx := testwait.Context(t)
	storeMessage(t, js, "mailbox.ses_a.ctx_1", nil, "copy")

	reader, err := client.OpenReader(ctx, stream, "mailbox.ses_a.*", 1, WithReaderIdle(90*time.Second), WithReaderName("envoy-catchup-read-"))
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	other, err := client.OpenReader(ctx, stream, "mailbox.ses_a.*", 1, WithReaderName("envoy-catchup-read-"))
	if err != nil {
		t.Fatalf("OpenReader of a second reader: %v", err)
	}
	t.Cleanup(func() { _ = other.Close(testwait.Context(t)) })
	consumer, err := js.Consumer(ctx, stream, reader.name)
	if err != nil {
		t.Fatalf("read the reader's consumer %s: %v", reader.name, err)
	}
	config := consumer.CachedInfo().Config
	if !strings.HasPrefix(config.Name, "envoy-catchup-read-") || len(config.Name) <= len("envoy-catchup-read-") || config.Name == other.name {
		t.Errorf("the reader's consumer is named %s beside the other reader's %s, want the prefix envoy-catchup-read- and a suffix of its own", config.Name, other.name)
	}
	if config.InactiveThreshold != 90*time.Second || config.AckPolicy != jetstream.AckNonePolicy || !config.MemoryStorage || config.Replicas != 1 ||
		config.FilterSubject != "mailbox.ses_a.*" || config.Durable != "" {
		t.Errorf("the reader's consumer = %+v, want idle 90s, no acknowledgement, memory, one replica, the filter, no durable", config)
	}
	otherConsumer, err := js.Consumer(ctx, stream, other.name)
	if err != nil {
		t.Fatalf("read the second reader's consumer: %v", err)
	}
	if idle := otherConsumer.CachedInfo().Config.InactiveThreshold; idle != defaultReaderIdle {
		t.Errorf("a reader opened with no idle limit carries %s, want %s", idle, defaultReaderIdle)
	}

	if err := reader.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := js.Consumer(ctx, stream, reader.name); !errors.Is(err, jetstream.ErrConsumerNotFound) {
		t.Errorf("the reader's consumer after Close = %v, want it deleted", err)
	}
	if err := reader.Close(ctx); err != nil {
		t.Errorf("a second Close of a consumer already deleted = %v, want nil", err)
	}
	if _, err := client.OpenReader(ctx, "READER_NONE", "mailbox.>", 0); !errors.Is(err, ErrNoStream) {
		t.Errorf("OpenReader of a stream that does not exist = %v, want ErrNoStream", err)
	}
	if _, err := client.OpenReader(ctx, stream, "", 0); !errors.Is(err, ErrInvalidSubject) {
		t.Errorf("OpenReader under an empty filter = %v, want ErrInvalidSubject", err)
	}
}
