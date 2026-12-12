//go:build natslive

// The leader-answered reads and the conditional write without a Nats-Msg-Id of one subject of any
// stream (subject_messages.go), against the in-process nats-server v2.15.1 packages/envoy/go.mod
// links, a lone server for most rows and a three-member cluster for the replicated stream's
// refusal. The catch-up service makes these calls against its three streams, and Verification
// checks of that service rely on them, so the file sits behind the natslive tag, and the envoy-go
// CI job runs the tests that tag adds to this package, their names read off the source by
// .github/scripts/go-tagged-tests.sh (.github/workflows/ci-job-envoy-go.yaml, "Test the
// container-backed NATS matrix (natslive)").

package bus

import (
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// subjectStream creates the stream named name over subjects in the test's own account of the
// shared server (testnats.URL), and answers a JetStream handle on a connection of the test's own.
// The stream is AllowDirect, so nats.go's own reads of it (Stream.GetMsg, GetLastMsgForSubject)
// would be direct gets, which the reads under test must not send.
func subjectStream(t *testing.T, name string, subjects ...string) jetstream.JetStream {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	config := jetstream.StreamConfig{Name: name, Subjects: subjects, Storage: jetstream.MemoryStorage, AllowDirect: true}
	if _, err := js.CreateStream(testwait.Context(t), config); err != nil {
		t.Fatalf("create stream %s: %v", name, err)
	}
	return js
}

// storeMessage publishes data with header on subject, with no condition and no Nats-Msg-Id, and
// answers the sequence the stream stored it at.
func storeMessage(t *testing.T, js jetstream.JetStream, subject string, header nats.Header, data string) uint64 {
	t.Helper()
	ack, err := js.PublishMsg(testwait.Context(t), &nats.Msg{Subject: subject, Header: header, Data: []byte(data)})
	if err != nil {
		t.Fatalf("store %q on %s: %v", data, subject, err)
	}
	return ack.Sequence
}

// apiRequests holds every direct get and every stream message get a connection sends, read by a
// subscription of that same connection to each API subject. The server hands a connection the
// messages it publishes in the order it took them, so a sentinel the connection publishes once a
// read has answered comes back after every request the connection sent before it, and both
// subscriptions hold those requests by then, with no wait on a clock (testnats.LeaderReadsBefore).
type apiRequests struct {
	conn        *nats.Conn
	directGets  *nats.Subscription
	messageGets *nats.Subscription
}

func watchAPIRequests(t *testing.T, conn *nats.Conn) apiRequests {
	t.Helper()
	directGets, err := conn.SubscribeSync("$JS.API.DIRECT.GET.>")
	if err != nil {
		t.Fatalf("subscribe to the direct gets: %v", err)
	}
	messageGets, err := conn.SubscribeSync("$JS.API.STREAM.MSG.GET.>")
	if err != nil {
		t.Fatalf("subscribe to the stream message gets: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscriptions: %v", err)
	}
	return apiRequests{conn: conn, directGets: directGets, messageGets: messageGets}
}

// sent answers the direct gets and the stream message gets the connection sent since the last call.
func (w apiRequests) sent(t *testing.T) (directGets, messageGets []*nats.Msg) {
	t.Helper()
	sentinels := make(chan *nats.Msg, 1)
	sentinel, err := w.conn.ChanSubscribe(nats.NewInbox(), sentinels)
	if err != nil {
		t.Fatalf("subscribe to the sentinel: %v", err)
	}
	defer func() { _ = sentinel.Unsubscribe() }()
	if err := w.conn.Publish(sentinel.Subject, nil); err != nil {
		t.Fatalf("publish the sentinel: %v", err)
	}
	testwait.Receive(t, "the sentinel published once the read answered", sentinels)
	return heldRequests(t, w.directGets), heldRequests(t, w.messageGets)
}

// heldRequests takes every request sub holds.
func heldRequests(t *testing.T, sub *nats.Subscription) []*nats.Msg {
	t.Helper()
	pending, _, err := sub.Pending()
	if err != nil {
		t.Fatalf("count the requests on %s: %v", sub.Subject, err)
	}
	requests := make([]*nats.Msg, 0, pending)
	for range pending {
		// Each is held already (Pending), so the read takes it at once.
		request, err := sub.NextMsg(0)
		if err != nil {
			t.Fatalf("read a request on %s: %v", sub.Subject, err)
		}
		requests = append(requests, request)
	}
	return requests
}

// requireOneMessageGet fails the test unless the connection sent, since the last call, no direct
// get and one stream message get of stream, whose body is want.
func (w apiRequests) requireOneMessageGet(t *testing.T, stream string, want map[string]any) {
	t.Helper()
	directGets, messageGets := w.sent(t)
	for _, request := range directGets {
		t.Errorf("the read sent the direct get %s %s, which any copy of the stream may answer", request.Subject, request.Data)
	}
	if len(messageGets) != 1 {
		t.Fatalf("the read sent %d stream message gets, want 1", len(messageGets))
	}
	request := messageGets[0]
	if subject := "$JS.API.STREAM.MSG.GET." + stream; request.Subject != subject {
		t.Errorf("the read was sent to %s, want %s, which the stream's leader alone answers", request.Subject, subject)
	}
	var body map[string]any
	if err := json.Unmarshal(request.Data, &body); err != nil {
		t.Fatalf("decode the stream message get %s: %v", request.Data, err)
	}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("the read asked %s, want %v", request.Data, want)
	}
}

// LastBySubject answers the newest of several messages on a subject, whole, as the stream stored
// it, with one stream message get naming last_by_subj and no direct get, although the stream is
// AllowDirect; a later message on another subject is not the subject's newest; and a subject that
// holds no message is jetstream.ErrMsgNotFound.
func TestLastBySubjectReadsTheNewestMessageOfASubjectFromTheStreamLeader(t *testing.T) {
	t.Parallel()
	const stream = "SUBJECT_LAST"
	const subject = "catchup.context.ses_a.ctx_1"
	js := subjectStream(t, stream, "catchup.>")
	ctx := testwait.Context(t)
	storeMessage(t, js, subject, nil, "first")
	storeMessage(t, js, subject, nats.Header{"Envoy-Record": []string{"second"}}, "second")
	newest := storeMessage(t, js, subject, nats.Header{"Envoy-Record": []string{"third"}}, "third")
	storeMessage(t, js, "catchup.context.ses_a.ctx_2", nil, "another subject's, stored later")
	// nats.go's own read of the message by its sequence, as a direct get answers it, for the time
	// the stream stored it: read before the watch, which counts direct gets.
	handle, err := js.Stream(ctx, stream)
	if err != nil {
		t.Fatalf("open stream %s: %v", stream, err)
	}
	stored, err := handle.GetMsg(ctx, newest)
	if err != nil {
		t.Fatalf("read the message at %d: %v", newest, err)
	}
	requests := watchAPIRequests(t, js.Conn())

	message, err := LastBySubject(ctx, js, stream, subject)
	if err != nil {
		t.Fatalf("LastBySubject(%s): %v", subject, err)
	}
	if message.Subject != subject || message.Sequence != newest || string(message.Data) != "third" {
		t.Errorf("LastBySubject(%s) = %s at %d holding %q; want %s at %d holding \"third\"", subject, message.Subject, message.Sequence, message.Data, subject, newest)
	}
	if got := message.Header.Values("Envoy-Record"); !slices.Equal(got, []string{"third"}) {
		t.Errorf("LastBySubject(%s) answers the header Envoy-Record %q, want [third]: the stored message's own headers", subject, got)
	}
	if !message.Time.Equal(stored.Time) {
		t.Errorf("LastBySubject(%s) answers the time %s, want %s, the time the stream stored it", subject, message.Time, stored.Time)
	}
	requests.requireOneMessageGet(t, stream, map[string]any{"last_by_subj": subject})

	const empty = "catchup.context.ses_a.ctx_3"
	if message, err := LastBySubject(ctx, js, stream, empty); !errors.Is(err, jetstream.ErrMsgNotFound) {
		t.Fatalf("LastBySubject(%s) of a subject that holds no message = %v, %v; want jetstream.ErrMsgNotFound", empty, message, err)
	}
	requests.requireOneMessageGet(t, stream, map[string]any{"last_by_subj": empty})
}

// NextBySubject answers the first message at or after a sequence on a wildcard filter, passing
// over the messages of other subjects between, with one stream message get naming seq and
// next_by_subj and no direct get; past the filter's last message it is jetstream.ErrMsgNotFound;
// and an empty filter, which the stream would answer with the message at the sequence whatever
// its subject, is refused before anything is sent.
func TestNextBySubjectReadsTheFirstMessageAtOrAfterASequenceOnAFilter(t *testing.T) {
	t.Parallel()
	const stream = "SUBJECT_NEXT"
	const filter = "catchup.context.ses_a.*"
	js := subjectStream(t, stream, "catchup.>")
	ctx := testwait.Context(t)
	first := storeMessage(t, js, "catchup.context.ses_a.ctx_1", nil, "a1")
	deadLetter := storeMessage(t, js, "catchup.deadletter.ses_a.ctx_1", nil, "another family")
	second := storeMessage(t, js, "catchup.context.ses_a.ctx_2", nil, "a2")
	storeMessage(t, js, "catchup.context.ses_b.ctx_1", nil, "another session")
	third := storeMessage(t, js, "catchup.context.ses_a.ctx_1", nil, "a3")
	requests := watchAPIRequests(t, js.Conn())

	for _, row := range []struct {
		from, want uint64
		subject    string
		data       string
	}{
		{0, first, "catchup.context.ses_a.ctx_1", "a1"},
		{first, first, "catchup.context.ses_a.ctx_1", "a1"},
		{first + 1, second, "catchup.context.ses_a.ctx_2", "a2"},
		{second + 1, third, "catchup.context.ses_a.ctx_1", "a3"},
		{third, third, "catchup.context.ses_a.ctx_1", "a3"},
	} {
		message, err := NextBySubject(ctx, js, stream, filter, row.from)
		if err != nil {
			t.Fatalf("NextBySubject(%s, %d): %v", filter, row.from, err)
		}
		if message.Sequence != row.want || message.Subject != row.subject || string(message.Data) != row.data || message.Time.IsZero() {
			t.Errorf("NextBySubject(%s, %d) = %s at %d holding %q stored %s; want %s at %d holding %q and its stored time",
				filter, row.from, message.Subject, message.Sequence, message.Data, message.Time, row.subject, row.want, row.data)
		}
		requests.requireOneMessageGet(t, stream, map[string]any{"seq": float64(row.from), "next_by_subj": filter})
	}

	if message, err := NextBySubject(ctx, js, stream, filter, third+1); !errors.Is(err, jetstream.ErrMsgNotFound) {
		t.Fatalf("NextBySubject(%s, %d) past the filter's last message = %v, %v; want jetstream.ErrMsgNotFound", filter, third+1, message, err)
	}
	requests.requireOneMessageGet(t, stream, map[string]any{"seq": float64(third + 1), "next_by_subj": filter})

	if message, err := NextBySubject(ctx, js, stream, "", deadLetter); !errors.Is(err, ErrInvalidSubject) {
		t.Fatalf("NextBySubject(\"\", %d) = %v, %v; want ErrInvalidSubject, not the message at %d", deadLetter, message, err, deadLetter)
	}
	if directGets, messageGets := requests.sent(t); len(directGets)+len(messageGets) != 0 {
		t.Errorf("NextBySubject with an empty filter sent %d requests, want none", len(directGets)+len(messageGets))
	}
}

// A conditional write on its own subject stores only at the subject's last sequence, 0 while the
// subject holds nothing, whatever other subjects of the stream store meanwhile; at a sequence
// another write has moved past it is refused with ErrWrongLastSequence, beside the stream's own
// 10071, and stores nothing.
func TestPublishIfLastSubjectSequenceIsRefusedAtAStaleSequenceOfItsSubject(t *testing.T) {
	t.Parallel()
	const stream = "SUBJECT_WRITE"
	const subject = "catchup.deadletter.ses_a.ctx_1"
	js := subjectStream(t, stream, "catchup.>")
	ctx := testwait.Context(t)
	write := func(data string, last uint64) (uint64, error) {
		return PublishIfLastSubjectSequence(ctx, js, stream, &nats.Msg{Subject: subject, Data: []byte(data)}, "", last)
	}

	first, err := write("first", 0)
	if err != nil {
		t.Fatalf("the first write at 0: %v", err)
	}
	storeMessage(t, js, "catchup.deadletter.ses_a.ctx_2", nil, "a sibling subject's")
	second, err := write("second", first)
	if err != nil {
		t.Fatalf("the write at the subject's last sequence %d, behind a sibling subject's write: %v", first, err)
	}
	if second <= first {
		t.Fatalf("the second write stored at %d, want a sequence past %d", second, first)
	}
	for _, stale := range []uint64{0, first} {
		_, err := write("stale", stale)
		if !errors.Is(err, ErrWrongLastSequence) {
			t.Fatalf("the write at the stale sequence %d = %v, want ErrWrongLastSequence", stale, err)
		}
		var refusal *jetstream.APIError
		if !errors.As(err, &refusal) || refusal.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequence {
			t.Errorf("the write at the stale sequence %d = %v, want the stream's own refusal %d beside it", stale, err, jetstream.JSErrCodeStreamWrongLastSequence)
		}
	}
	newest, err := LastBySubject(ctx, js, stream, subject)
	if err != nil {
		t.Fatalf("read %s back: %v", subject, err)
	}
	if newest.Sequence != second || string(newest.Data) != "second" {
		t.Errorf("%s holds %q at %d, want \"second\" at %d: a refused write stores nothing", subject, newest.Data, newest.Sequence, second)
	}
}

// A conditional write under a filter is judged on the filter's last sequence, which nats-server
// v2.15.1 reads from Nats-Expected-Last-Subject-Sequence-Subject: once a write to a sibling
// subject under the filter has stored, a write at the sequence the subject itself still holds is
// refused with ErrWrongLastSequence, and the same write fenced on its own subject alone stores, so
// the refusal is the filter's. A filter of another session is untouched by either.
func TestPublishIfLastSubjectSequenceIsRefusedOnceASiblingUnderItsFilterStored(t *testing.T) {
	t.Parallel()
	const stream = "SUBJECT_FILTER"
	const filter = "catchup.context.ses_a.*"
	const subject = "catchup.context.ses_a.ctx_1"
	js := subjectStream(t, stream, "catchup.>")
	ctx := testwait.Context(t)
	write := func(subject, filter string, last uint64) (uint64, error) {
		return PublishIfLastSubjectSequence(ctx, js, stream, &nats.Msg{Subject: subject, Data: []byte("record")}, filter, last)
	}

	registered, err := write(subject, filter, 0)
	if err != nil {
		t.Fatalf("the first write under %s at 0: %v", filter, err)
	}
	sibling, err := write("catchup.context.ses_a.ctx_2", filter, registered)
	if err != nil {
		t.Fatalf("the sibling's write under %s at its last sequence %d: %v", filter, registered, err)
	}
	if _, err := write(subject, filter, registered); !errors.Is(err, ErrWrongLastSequence) {
		t.Fatalf("the write under %s at %d, past which the sibling stored %d, = %v; want ErrWrongLastSequence", filter, registered, sibling, err)
	}
	if _, err := write("catchup.context.ses_a.ctx_3", filter, 0); !errors.Is(err, ErrWrongLastSequence) {
		t.Fatalf("a new subject's write under %s at 0, which holds %d, = %v; want ErrWrongLastSequence", filter, sibling, err)
	}
	own, err := write(subject, "", registered)
	if err != nil {
		t.Fatalf("the same write fenced on %s alone at its last sequence %d: %v", subject, registered, err)
	}
	if _, err := write(subject, filter, sibling); !errors.Is(err, ErrWrongLastSequence) {
		t.Fatalf("the write under %s at %d, past which %s stored %d, = %v; want ErrWrongLastSequence", filter, sibling, subject, own, err)
	}
	if _, err := write("catchup.context.ses_b.ctx_1", "catchup.context.ses_b.*", 0); err != nil {
		t.Fatalf("the first write under another session's filter at 0: %v", err)
	}
	newest, err := LastBySubject(ctx, js, stream, filter)
	if err != nil {
		t.Fatalf("read %s back: %v", filter, err)
	}
	if newest.Sequence != own || newest.Subject != subject {
		t.Errorf("%s's newest message is %s at %d, want %s at %d: a refused write stores nothing", filter, newest.Subject, newest.Sequence, subject, own)
	}
}

// The conditional write stores its message with the caller's headers and no Nats-Msg-Id, and
// leaves the caller's message as it came; headers that carry a Nats-Msg-Id, with a value or
// without, are refused with ErrPublishCarriesMsgID before anything is stored, even at the
// subject's right last sequence.
func TestPublishIfLastSubjectSequenceStoresNoMsgIDAndRefusesHeadersCarryingOne(t *testing.T) {
	t.Parallel()
	const stream = "SUBJECT_NO_ID"
	const subject = "catchup.deadletter.ses_a.ctx_1"
	js := subjectStream(t, stream, "catchup.>")
	ctx := testwait.Context(t)
	header := nats.Header{"Envoy-Record": []string{"deadletter"}}
	msg := &nats.Msg{Subject: subject, Header: header, Data: []byte("record")}

	stored, err := PublishIfLastSubjectSequence(ctx, js, stream, msg, "catchup.deadletter.ses_a.*", 0)
	if err != nil {
		t.Fatalf("the write at 0: %v", err)
	}
	if want := (nats.Header{"Envoy-Record": []string{"deadletter"}}); !maps.EqualFunc(msg.Header, want, slices.Equal) {
		t.Errorf("the caller's header after the write = %v, want %v as it came, so a retry sends its own condition alone", msg.Header, want)
	}
	message, err := LastBySubject(ctx, js, stream, subject)
	if err != nil {
		t.Fatalf("read %s back: %v", subject, err)
	}
	if message.Sequence != stored || string(message.Data) != "record" || message.Header.Get("Envoy-Record") != "deadletter" {
		t.Errorf("%s holds %q with headers %v at %d, want \"record\" with Envoy-Record deadletter at %d", subject, message.Data, message.Header, message.Sequence, stored)
	}
	if ids, ok := message.Header[jetstream.MsgIDHeader]; ok {
		t.Errorf("the stored message carries %s %q, want none", jetstream.MsgIDHeader, ids)
	}

	for _, id := range []string{"ses_a.ctx_1.deadletter", ""} {
		withID := &nats.Msg{Subject: subject, Header: nats.Header{jetstream.MsgIDHeader: []string{id}}, Data: []byte("under an id")}
		if _, err := PublishIfLastSubjectSequence(ctx, js, stream, withID, "", stored); !errors.Is(err, ErrPublishCarriesMsgID) {
			t.Fatalf("the write whose headers carry %s %q = %v, want ErrPublishCarriesMsgID", jetstream.MsgIDHeader, id, err)
		}
	}
	message, err = LastBySubject(ctx, js, stream, subject)
	if err != nil {
		t.Fatalf("read %s back after the refusals: %v", subject, err)
	}
	if message.Sequence != stored {
		t.Errorf("%s's newest message is at %d after the refusals, want %d: a refused write stores nothing", subject, message.Sequence, stored)
	}
}

// expectedStreamMismatch is nats-server's refusal of a publish whose Nats-Expected-Stream names
// another stream than the one that captures its subject (v2.15.1 JSStreamNotMatchErr).
const expectedStreamMismatch = jetstream.ErrorCode(10060)

// The conditional write names the stream whose subject sequence it is fenced on: a subject
// another stream captures is refused, and that stream stores nothing.
func TestPublishIfLastSubjectSequenceRefusesASubjectAnotherStreamCaptures(t *testing.T) {
	t.Parallel()
	const named, other = "SUBJECT_NAMED", "SUBJECT_OTHER"
	const subject = "other.deadletter.ses_a.ctx_1"
	js := subjectStream(t, named, "catchup.>")
	ctx := testwait.Context(t)
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: other, Subjects: []string{"other.>"}, Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatalf("create stream %s: %v", other, err)
	}
	_, err := PublishIfLastSubjectSequence(ctx, js, named, &nats.Msg{Subject: subject, Data: []byte("record")}, "", 0)
	var refusal *jetstream.APIError
	if !errors.As(err, &refusal) || refusal.ErrorCode != expectedStreamMismatch || errors.Is(err, ErrWrongLastSequence) {
		t.Fatalf("the write naming %s on a subject %s captures = %v, want the stream's refusal %d", named, other, err, expectedStreamMismatch)
	}
	if message, err := LastBySubject(ctx, js, other, subject); !errors.Is(err, jetstream.ErrMsgNotFound) {
		t.Fatalf("%s's read of %s after the refusal = %v, %v; want jetstream.ErrMsgNotFound", other, subject, message, err)
	}
}

// On a stream of three copies, a conditional write that loses to a write of its subject still
// being replicated is answered 10164, not the 10071 a stream of one copy answers
// (testnats.Cluster.HoldReplicatingWrite), and it is ErrWrongLastSequence all the same, so the
// caller reads again and retries on the replicated streams the catch-up service writes as on one
// copy.
func TestPublishIfLastSubjectSequenceIsRefusedOnAReplicatedStreamWhileTheWriteItLostToReplicates(t *testing.T) {
	t.Parallel()
	const stream = "SUBJECT_REPLICATED"
	const subject = "catchup.deadletter.ses_a.ctx_1"
	cluster := testnats.StartCluster(t, 3)
	cluster.CreateStream(t, nats.StreamConfig{Name: stream, Subjects: []string{"catchup.>"}, Storage: nats.FileStorage, Replicas: 3})
	cluster.MoveStreamLeader(t, stream, 0)
	conn := testnats.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream on member %s: %v", cluster.Name(0), err)
	}
	ctx := testwait.Context(t)
	last, err := PublishIfLastSubjectSequence(ctx, js, stream, &nats.Msg{Subject: subject, Data: []byte("record")}, "", 0)
	if err != nil {
		t.Fatalf("the first write at 0: %v", err)
	}

	release := cluster.HoldReplicatingWrite(t, stream, subject)
	_, err = PublishIfLastSubjectSequence(ctx, js, stream, &nats.Msg{Subject: subject, Data: []byte("record")}, "", last)
	release()
	var refusal *jetstream.APIError
	if !errors.As(err, &refusal) || refusal.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequenceConstant {
		t.Fatalf("the write at %d beside a replicating write of %s = %v, want the replicated stream's refusal %d", last, subject, err, jetstream.JSErrCodeStreamWrongLastSequenceConstant)
	}
	if !errors.Is(err, ErrWrongLastSequence) {
		t.Fatalf("the write at %d beside a replicating write of %s = %v, want ErrWrongLastSequence", last, subject, err)
	}
}
