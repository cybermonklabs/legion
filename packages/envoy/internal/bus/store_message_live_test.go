//go:build natslive

// The stored write of one message under a publication id to a stream the caller names
// (store_message.go), against the in-process nats-server v2.15.1 packages/envoy/go.mod links. The
// catch-up service stores its queued requests this way, and Verification checks of that service
// rely on it, so the file sits behind the natslive tag, and the
// envoy-go CI job runs the tests that tag adds to this package, their names read off the source by
// .github/scripts/go-tagged-tests.sh (.github/workflows/ci-job-envoy-go.yaml, "Test the
// container-backed NATS matrix (natslive)").

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Store stores an envelope on ENVOY_NOTIFICATIONS on its subject under the publication id it is
// given, as its Nats-Msg-Id, and answers the sequence; the same id stored again is answered
// Duplicate, naming the first copy; an empty id is refused before anything is sent.
func TestStoreStoresAnEnvelopeOnTheNotificationStreamUnderItsID(t *testing.T) {
	t.Parallel()
	const subject = "notifications.agent.ses_a"
	uri := testnats.URL(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	legacy, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	config := *streamCfg
	config.Storage = nats.MemoryStorage
	if _, err := legacy.AddStream(&config); err != nil {
		t.Fatalf("create %s: %v", Stream, err)
	}
	client := serverClient(t, uri)
	ctx := testwait.Context(t)
	envelope := contracts.Envelope{EventID: "evt-1", Source: "agent", SourceEventID: "src-1", Topic: subject, DedupeKey: "key-1", IssuedAt: contracts.NowMillis(), PayloadSummary: "a notice", TraceID: "trace-1"}

	ack, err := client.Store(ctx, subject, "notice-1", envelope)
	if err != nil {
		t.Fatalf("Store: %v", err)
	}
	if ack.Sequence == 0 || ack.Duplicate {
		t.Fatalf("Store = %+v, want a new copy", ack)
	}
	stored, err := client.MessageAt(ctx, Stream, ack.Sequence)
	if err != nil {
		t.Fatalf("read the copy at %d: %v", ack.Sequence, err)
	}
	var decoded contracts.Envelope
	if err := json.Unmarshal(stored.Data, &decoded); err != nil || decoded.EventID != "evt-1" || stored.Subject != subject ||
		!slices.Equal(stored.Header[jetstream.MsgIDHeader], []string{"notice-1"}) {
		t.Errorf("the copy at %d = %s %s with %v (%v), want the envelope on %s under Nats-Msg-Id notice-1", ack.Sequence, stored.Subject, stored.Data, stored.Header, err, subject)
	}
	again, err := client.Store(ctx, subject, "notice-1", envelope)
	if err != nil || !again.Duplicate || again.Sequence != ack.Sequence {
		t.Errorf("Store under the same id = %+v, %v; want a duplicate naming the copy at %d", again, err, ack.Sequence)
	}
	if _, err := client.Store(ctx, subject, "", envelope); !errors.Is(err, ErrNoPublicationID) || !errors.Is(err, ErrRefused) {
		t.Errorf("Store with no id = %v, want ErrNoPublicationID, an ErrRefused", err)
	}
	if message, err := client.MessageAt(ctx, Stream, ack.Sequence+1); !errors.Is(err, ErrNoMessage) {
		t.Errorf("the stream holds %+v (%v) past the first copy, want nothing", message, err)
	}
}

// A Store the stream refuses for a reason no other error value names, here an envelope past the
// stream's max_msg_size, which the server's max payload admits, is ErrStreamRefused, with the
// server's own answer still matched beside it, and is no ErrUnacknowledged: the stream stores
// nothing.
func TestStoreIsStreamRefusedForAnEnvelopePastTheStreamsMaxMessageSize(t *testing.T) {
	t.Parallel()
	const subject = "notifications.agent.ses_a"
	uri := testnats.URL(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	legacy, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	config := *streamCfg
	config.Storage = nats.MemoryStorage
	config.MaxMsgSize = 256
	if _, err := legacy.AddStream(&config); err != nil {
		t.Fatalf("create %s: %v", Stream, err)
	}
	client := serverClient(t, uri)
	ctx := testwait.Context(t)
	envelope := contracts.Envelope{EventID: "evt-1", Source: "agent", SourceEventID: "src-1", Topic: subject, DedupeKey: "key-1", IssuedAt: contracts.NowMillis(),
		PayloadSummary: "a notice", Payload: string(make([]byte, 512)), TraceID: "trace-1"}

	_, err = client.Store(ctx, subject, "notice-1", envelope)
	var answer *nats.APIError
	if !errors.Is(err, ErrStreamRefused) || !errors.As(err, &answer) || answer.ErrorCode != nats.ErrorCode(jetstream.JSErrCodeStreamMessageExceedsMaximum) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("Store of an envelope past the stream's max_msg_size = %v, want ErrStreamRefused beside the stream's answer %d and no ErrUnacknowledged", err, jetstream.JSErrCodeStreamMessageExceedsMaximum)
	}
	if message, err := client.MessageAt(ctx, Stream, 1); !errors.Is(err, ErrNoMessage) {
		t.Errorf("the stream holds %+v (%v) after the refused Store, want nothing", message, err)
	}
}

// StoreMessage stores a message under its publication id, with the caller's other headers, on the
// stream it names, and answers the sequence; the same id sent again stores nothing and is answered
// Duplicate, naming the first copy's sequence, which MessageAt reads back.
func TestStoreMessageStoresUnderItsIDAndNamesTheFirstCopyOfADuplicate(t *testing.T) {
	t.Parallel()
	const stream = "STORE_REQUESTS"
	const subject = "catchup.request.ses_a"
	client, _ := subjectStream(t, stream, "catchup.>")
	ctx := testwait.Context(t)
	msg := SubjectWrite{Subject: subject, Header: map[string][]string{"Envoy-Record": {"request"}}, Data: []byte("first")}

	ack, err := client.StoreMessage(ctx, stream, msg, "req-1")
	if err != nil {
		t.Fatalf("StoreMessage: %v", err)
	}
	if ack.Sequence == 0 || ack.Duplicate || ack.Resent {
		t.Fatalf("StoreMessage = %+v, want a new copy", ack)
	}
	if !slices.Equal(msg.Header["Envoy-Record"], []string{"request"}) || len(msg.Header) != 1 {
		t.Errorf("the caller's header after the write = %v, want it as it came", msg.Header)
	}
	stored, err := client.MessageAt(ctx, stream, ack.Sequence)
	if err != nil {
		t.Fatalf("read the copy at %d: %v", ack.Sequence, err)
	}
	if stored.Subject != subject || string(stored.Data) != "first" || !slices.Equal(stored.Header[jetstream.MsgIDHeader], []string{"req-1"}) ||
		!slices.Equal(stored.Header["Envoy-Record"], []string{"request"}) {
		t.Errorf("the copy at %d = %+v, want %s holding \"first\" under Nats-Msg-Id req-1 with Envoy-Record request", ack.Sequence, stored, subject)
	}

	again, err := client.StoreMessage(ctx, stream, SubjectWrite{Subject: subject, Data: []byte("second")}, "req-1")
	if err != nil {
		t.Fatalf("StoreMessage under the same id: %v", err)
	}
	if !again.Duplicate || again.Sequence != ack.Sequence {
		t.Fatalf("StoreMessage under the same id = %+v, want a duplicate naming the first copy at %d", again, ack.Sequence)
	}
	if message, err := client.MessageAt(ctx, stream, ack.Sequence+1); !errors.Is(err, ErrNoMessage) {
		t.Errorf("the stream holds %+v (%v) past the first copy, want nothing: a duplicate stores nothing", message, err)
	}
}

// A stored write with an empty publication id, or whose header carries a Nats-Msg-Id beside the id,
// or on a subject NATS does not accept, is refused before anything is sent: the client's connection
// publishes nothing on the subject, and the stream stores nothing.
func TestStoreMessageRefusesAWriteWithNoIDOrAMsgIDHeaderBeforeAnySend(t *testing.T) {
	t.Parallel()
	const stream = "STORE_REFUSED"
	const subject = "catchup.request.ses_a"
	client, _ := subjectStream(t, stream, "catchup.>")
	ctx := testwait.Context(t)
	sent := watchSubject(t, client.Connection(), subject)

	if _, err := client.StoreMessage(ctx, stream, SubjectWrite{Subject: subject, Data: []byte("no id")}, ""); !errors.Is(err, ErrNoPublicationID) || !errors.Is(err, ErrRefused) {
		t.Errorf("StoreMessage with no id = %v, want ErrNoPublicationID, an ErrRefused", err)
	}
	for _, id := range []string{"req-2", ""} {
		withID := SubjectWrite{Subject: subject, Header: map[string][]string{jetstream.MsgIDHeader: {id}}, Data: []byte("an id beside the id")}
		if _, err := client.StoreMessage(ctx, stream, withID, "req-1"); !errors.Is(err, ErrPublishCarriesMsgID) {
			t.Errorf("StoreMessage whose header carries Nats-Msg-Id %q beside the id = %v, want ErrPublishCarriesMsgID", id, err)
		}
	}
	if _, err := client.StoreMessage(ctx, stream, SubjectWrite{Subject: "catchup..request", Data: []byte("bad subject")}, "req-1"); !errors.Is(err, ErrInvalidSubject) {
		t.Errorf("StoreMessage on an empty token = %v, want ErrInvalidSubject", err)
	}
	if messages := heldBefore(t, client.Connection(), sent); len(messages) != 0 {
		t.Errorf("the refused writes sent %d messages on %s, want none", len(messages), subject)
	}
	status, err := client.StreamStatus(ctx, stream, "")
	if err != nil {
		t.Fatalf("read the stream's state: %v", err)
	}
	if status.LastSequence != 0 {
		t.Errorf("the stream's last sequence after the refusals = %d, want 0: nothing stored", status.LastSequence)
	}
}

// A refusal of the stream that no other error value names is ErrStreamRefused, beside the stream's
// own answer, and stores nothing: a subject that already holds its one message on a stream that
// discards a new one (MaxMsgsPerSubject 1, DiscardNewPerSubject), as ENVOY_CATCHUP_REQUESTS holds a
// context's request, and a subject another stream captures than the one the write names.
func TestStoreMessageIsStreamRefusedForASubjectThatHoldsItsOneMessage(t *testing.T) {
	t.Parallel()
	const stream = "STORE_ONE_EACH"
	const subject = "catchup.request.ses_a"
	client, js := streamOn(t, testnats.URL(t), jetstream.StreamConfig{
		Name: stream, Subjects: []string{"catchup.>"}, Storage: jetstream.MemoryStorage,
		MaxMsgsPerSubject: 1, Discard: jetstream.DiscardNew, DiscardNewPerSubject: true,
	})
	ctx := testwait.Context(t)
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "STORE_ELSEWHERE", Subjects: []string{"elsewhere.>"}, Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatalf("create stream STORE_ELSEWHERE: %v", err)
	}
	first, err := client.StoreMessage(ctx, stream, SubjectWrite{Subject: subject, Data: []byte("first")}, "req-1")
	if err != nil {
		t.Fatalf("the first request on %s: %v", subject, err)
	}

	for _, row := range []struct {
		what, stream, subject string
	}{
		{"a second request on a subject that holds one", stream, subject},
		{"a write naming a stream that does not capture its subject", stream, "elsewhere.request.ses_a"},
	} {
		_, err := client.StoreMessage(ctx, row.stream, SubjectWrite{Subject: row.subject, Data: []byte("second")}, "req-2")
		var refusal *jetstream.APIError
		if !errors.Is(err, ErrStreamRefused) || !errors.As(err, &refusal) || errors.Is(err, ErrUnacknowledged) || errors.Is(err, ErrRefused) {
			t.Errorf("%s = %v, want ErrStreamRefused beside the stream's own answer", row.what, err)
		}
	}
	message, err := client.LastBySubject(ctx, stream, subject)
	if err != nil || message.Sequence != first.Sequence {
		t.Errorf("%s holds %+v (%v), want the first request at %d alone", subject, message, err, first.Sequence)
	}
	if message, err := client.LastBySubject(ctx, "STORE_ELSEWHERE", "elsewhere.request.ses_a"); !errors.Is(err, ErrNoMessage) {
		t.Errorf("STORE_ELSEWHERE holds %+v (%v) after the refusal, want nothing", message, err)
	}
}

// A store on a subject that holds its one message, of a stream that discards a new message per
// subject (MaxMsgsPerSubject 1, DiscardNewPerSubject), as ENVOY_CATCHUP_REQUESTS holds a context's
// request, is ErrSubjectHeld beside ErrStreamRefused and the stream's own answer, and stores
// nothing; a store the stream refuses for another reason, a subject another stream captures, is no
// ErrSubjectHeld.
func TestAPerSubjectRefusalIsErrSubjectHeld(t *testing.T) {
	t.Parallel()
	const stream = "STORE_HELD"
	const subject = "catchup.request.ses_held"
	client, js := streamOn(t, testnats.URL(t), jetstream.StreamConfig{
		Name: stream, Subjects: []string{"catchup.>"}, Storage: jetstream.MemoryStorage,
		MaxMsgsPerSubject: 1, Discard: jetstream.DiscardNew, DiscardNewPerSubject: true,
	})
	ctx := testwait.Context(t)
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "STORE_HELD_ELSEWHERE", Subjects: []string{"elsewhere.>"}, Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatalf("create stream STORE_HELD_ELSEWHERE: %v", err)
	}
	first, err := client.StoreMessage(ctx, stream, SubjectWrite{Subject: subject, Data: []byte("first")}, "held-1")
	if err != nil {
		t.Fatalf("the first request on %s: %v", subject, err)
	}
	_, err = client.StoreMessage(ctx, stream, SubjectWrite{Subject: subject, Data: []byte("second")}, "held-2")
	var refusal *jetstream.APIError
	if !errors.Is(err, ErrSubjectHeld) || !errors.Is(err, ErrStreamRefused) || !errors.As(err, &refusal) || errors.Is(err, ErrUnacknowledged) {
		t.Errorf("a second request on a subject that holds one = %v, want ErrSubjectHeld beside ErrStreamRefused and the stream's own answer", err)
	}
	if _, err := client.StoreMessage(ctx, stream, SubjectWrite{Subject: "elsewhere.request.ses_held", Data: []byte("elsewhere")}, "held-3"); !errors.Is(err, ErrStreamRefused) || errors.Is(err, ErrSubjectHeld) {
		t.Errorf("a write naming a stream that does not capture its subject = %v, want ErrStreamRefused and no ErrSubjectHeld", err)
	}
	if message, err := client.LastBySubject(ctx, stream, subject); err != nil || message.Sequence != first.Sequence {
		t.Errorf("%s holds %+v (%v), want the first request at %d alone", subject, message, err, first.Sequence)
	}
}

// A stored write the stream stored but whose acknowledgement never reaches the client
// (testnats.Server.FreezeReplies) is ErrUnacknowledged once its context ends, and it was sent once:
// the stream holds one copy. Sent again under the same id once the answers flow, it is answered
// Duplicate, naming that copy.
func TestStoreMessageIsUnacknowledgedWhenItsAnswerIsLostAndSentAgainIsADuplicate(t *testing.T) {
	t.Parallel()
	const stream = "STORE_LOST"
	const subject = "catchup.request.ses_a"
	server, uri := testnats.Start(t)
	client, _ := streamOn(t, uri, jetstream.StreamConfig{Name: stream, Subjects: []string{"catchup.>"}, Storage: jetstream.MemoryStorage, Duplicates: time.Hour})
	msg := SubjectWrite{Subject: subject, Data: []byte("request")}

	thaw := server.FreezeReplies(t)
	// The send is expected to go unanswered, so its own short bound ends it.
	attempt, cancel := context.WithTimeout(testwait.Context(t), 500*time.Millisecond)
	_, err := client.StoreMessage(attempt, stream, msg, "req-lost")
	cancel()
	if !errors.Is(err, ErrUnacknowledged) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the write whose acknowledgement was lost = %v, want ErrUnacknowledged beside the context's end", err)
	}
	testwait.Until(t, "the stream to hold the write whose acknowledgement was lost", func() (uint64, bool) {
		held := server.StoredOn(t, testnats.Context(t), stream, subject)
		return held, held == 1
	})
	thaw()
	again, err := client.StoreMessage(testwait.Context(t), stream, msg, "req-lost")
	if err != nil {
		t.Fatalf("the write sent again under the same id: %v", err)
	}
	if !again.Duplicate || again.Sequence != 1 {
		t.Fatalf("the write sent again under the same id = %+v, want a duplicate naming the copy at 1", again)
	}
	if held := server.StoredOn(t, testnats.Context(t), stream, subject); held != 1 {
		t.Errorf("the stream holds %d copies, want 1", held)
	}
}

// A write on a subject no stream captures is ErrNoStreamResponder beside nats.ErrNoResponders,
// not an uncertain store or a room's ErrNoResponders. Once a stream captures the subject, the same
// write stores one message at its first sequence.
func TestStoredWritesNameNoStreamResponderAndStoreOnceAfterAStreamCapturesTheSubject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		write func(context.Context, *Client, string, SubjectWrite) (uint64, error)
	}{
		{"StoreMessage", func(ctx context.Context, client *Client, stream string, msg SubjectWrite) (uint64, error) {
			ack, err := client.StoreMessage(ctx, stream, msg, "req-1")
			if err == nil && (ack.Duplicate || ack.Resent) {
				return 0, errors.New("the first stored copy was answered as a duplicate or a resend")
			}
			return ack.Sequence, err
		}},
		{"PublishIfLastSubjectSequence", func(ctx context.Context, client *Client, stream string, msg SubjectWrite) (uint64, error) {
			return client.PublishIfLastSubjectSequence(ctx, stream, msg, "", 0)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const stream, subject = "STORE_LATER", "uncaptured.request"
			client, js := subjectStream(t, "UNRELATED", "elsewhere.>")
			ctx := testwait.Context(t)
			msg := SubjectWrite{Subject: subject, Data: []byte("request")}
			seq, err := row.write(ctx, client, stream, msg)
			if seq != 0 || !errors.Is(err, ErrNoStreamResponder) || !errors.Is(err, nats.ErrNoResponders) {
				t.Errorf("the write with no capturing stream = %d, %v; want ErrNoStreamResponder beside nats.ErrNoResponders and no sequence", seq, err)
			}
			for _, other := range []error{ErrUnacknowledged, ErrStreamRefused, ErrRefused, ErrNoResponders} {
				if errors.Is(err, other) {
					t.Errorf("the write with no capturing stream = %v, want no %v", err, other)
				}
			}
			handle, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: jetstream.MemoryStorage})
			if err != nil {
				t.Fatalf("create the capturing stream: %v", err)
			}
			seq, err = row.write(ctx, client, stream, msg)
			if err != nil || seq != 1 {
				t.Fatalf("the same write after the stream captures the subject = %d, %v; want the first sequence", seq, err)
			}
			stored, err := client.MessageAt(ctx, stream, seq)
			if err != nil || stored.Subject != subject || string(stored.Data) != string(msg.Data) {
				t.Errorf("the stored message = %+v, %v; want %s holding %q", stored, err, subject, msg.Data)
			}
			info, err := handle.Info(ctx)
			if err != nil {
				t.Fatalf("read the capturing stream's state: %v", err)
			}
			if info.State.Msgs != 1 || info.State.LastSeq != 1 {
				t.Errorf("the capturing stream's state = %+v, want one stored message at sequence 1", info.State)
			}
		})
	}
}
