//go:build natslive

// The leader-answered reads and the conditional write without a Nats-Msg-Id of one subject, or one
// sequence, of any stream (subject_messages.go), made by a Client on its connection, against the
// in-process nats-server v2.15.1 packages/envoy/go.mod links, a lone server for most rows and a
// three-member cluster for the replicated stream's refusal. The catch-up service makes these calls
// against its three streams, and Verification checks of that service rely on them, so the file
// sits behind the natslive tag, and the envoy-go CI job runs the tests that tag adds to this
// package, their names read off the source by .github/scripts/go-tagged-tests.sh
// (.github/workflows/ci-job-envoy-go.yaml, "Test the container-backed NATS matrix (natslive)").

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// subjectStream creates the stream named name over subjects in the test's own account of the
// shared server (testnats.URL), and answers a client of that account (serverClient), whose
// connection the operations under test go out on, and a JetStream handle on a connection of the
// test's own, which the test's own writes and reads go out on. The stream is AllowDirect, so
// nats.go's own reads of it (Stream.GetMsg, GetLastMsgForSubject) would be direct gets, which the
// reads under test must not send.
func subjectStream(t *testing.T, name string, subjects ...string) (*Client, jetstream.JetStream) {
	t.Helper()
	return streamOn(t, testnats.URL(t), jetstream.StreamConfig{Name: name, Subjects: subjects, Storage: jetstream.MemoryStorage, AllowDirect: true})
}

// streamOn creates the stream config names on the server at uri, and answers a client of that
// server (serverClient) and a JetStream handle on a connection of the test's own.
func streamOn(t *testing.T, uri string, config jetstream.StreamConfig) (*Client, jetstream.JetStream) {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.CreateStream(testwait.Context(t), config); err != nil {
		t.Fatalf("create stream %s: %v", config.Name, err)
	}
	return serverClient(t, uri), js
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
	return heldBefore(t, w.conn, w.directGets), heldRequests(t, w.messageGets)
}

// heldBefore takes every message sub, a subscription of conn, holds once a sentinel conn publishes
// now has come back: every message conn published before it.
func heldBefore(t *testing.T, conn *nats.Conn, sub *nats.Subscription) []*nats.Msg {
	t.Helper()
	sentinels := make(chan *nats.Msg, 1)
	sentinel, err := conn.ChanSubscribe(nats.NewInbox(), sentinels)
	if err != nil {
		t.Fatalf("subscribe to the sentinel: %v", err)
	}
	defer func() { _ = sentinel.Unsubscribe() }()
	if err := conn.Publish(sentinel.Subject, nil); err != nil {
		t.Fatalf("publish the sentinel: %v", err)
	}
	testwait.Receive(t, "the sentinel published once the call answered", sentinels)
	return heldRequests(t, sub)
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
	w.requireMessageGets(t, stream, want)
}

// requireMessageGets fails the test unless the connection sent, since the last call, no direct get
// and one stream message get of stream for each of want, in order, whose body is that one.
func (w apiRequests) requireMessageGets(t *testing.T, stream string, want ...map[string]any) {
	t.Helper()
	directGets, messageGets := w.sent(t)
	for _, request := range directGets {
		t.Errorf("the read sent the direct get %s %s, which any copy of the stream may answer", request.Subject, request.Data)
	}
	if len(messageGets) != len(want) {
		t.Fatalf("the read sent %d stream message gets, want %d", len(messageGets), len(want))
	}
	for i, request := range messageGets {
		if subject := "$JS.API.STREAM.MSG.GET." + stream; request.Subject != subject {
			t.Errorf("the read was sent to %s, want %s, which the stream's leader alone answers", request.Subject, subject)
		}
		var body map[string]any
		if err := json.Unmarshal(request.Data, &body); err != nil {
			t.Fatalf("decode the stream message get %s: %v", request.Data, err)
		}
		if !reflect.DeepEqual(body, want[i]) {
			t.Errorf("the read asked %s, want %v", request.Data, want[i])
		}
	}
}

// requireNoneSent fails the test unless the connection sent, since the last call, no direct get and
// no stream message get.
func (w apiRequests) requireNoneSent(t *testing.T, what string) {
	t.Helper()
	if directGets, messageGets := w.sent(t); len(directGets)+len(messageGets) != 0 {
		t.Errorf("%s sent %d requests, want none", what, len(directGets)+len(messageGets))
	}
}

// LastBySubject answers the newest of several messages on a subject, whole, as the stream stored
// it, with one stream message get naming last_by_subj and no direct get, although the stream is
// AllowDirect; a later message on another subject is not the subject's newest; a subject that
// holds no message is ErrNoMessage, beside the leader's own answer; a stream that does not exist
// is ErrNoStream; and an empty subject is refused before anything is sent.
func TestLastBySubjectReadsTheNewestMessageOfASubjectFromTheStreamLeader(t *testing.T) {
	t.Parallel()
	const stream = "SUBJECT_LAST"
	const subject = "catchup.context.ses_a.ctx_1"
	client, js := subjectStream(t, stream, "catchup.>")
	ctx := testwait.Context(t)
	storeMessage(t, js, subject, nil, "first")
	storeMessage(t, js, subject, nats.Header{"Envoy-Record": []string{"second"}}, "second")
	newest := storeMessage(t, js, subject, nats.Header{"Envoy-Record": []string{"third"}}, "third")
	storeMessage(t, js, "catchup.context.ses_a.ctx_2", nil, "another subject's, stored later")
	// nats.go's own read of the message by its sequence, as a direct get answers it, for the time
	// the stream stored it.
	handle, err := js.Stream(ctx, stream)
	if err != nil {
		t.Fatalf("open stream %s: %v", stream, err)
	}
	stored, err := handle.GetMsg(ctx, newest)
	if err != nil {
		t.Fatalf("read the message at %d: %v", newest, err)
	}
	requests := watchAPIRequests(t, client.Connection())

	message, err := client.LastBySubject(ctx, stream, subject)
	if err != nil {
		t.Fatalf("LastBySubject(%s): %v", subject, err)
	}
	if message.Subject != subject || message.Sequence != newest || string(message.Data) != "third" {
		t.Errorf("LastBySubject(%s) = %s at %d holding %q; want %s at %d holding \"third\"", subject, message.Subject, message.Sequence, message.Data, subject, newest)
	}
	if got := message.Header["Envoy-Record"]; !slices.Equal(got, []string{"third"}) {
		t.Errorf("LastBySubject(%s) answers the header Envoy-Record %q, want [third]: the stored message's own headers", subject, got)
	}
	if !message.Time.Equal(stored.Time) {
		t.Errorf("LastBySubject(%s) answers the time %s, want %s, the time the stream stored it", subject, message.Time, stored.Time)
	}
	requests.requireOneMessageGet(t, stream, map[string]any{"last_by_subj": subject})

	const empty = "catchup.context.ses_a.ctx_3"
	message, err = client.LastBySubject(ctx, stream, empty)
	if !errors.Is(err, ErrNoMessage) {
		t.Fatalf("LastBySubject(%s) of a subject that holds no message = %v, %v; want ErrNoMessage", empty, message, err)
	}
	if !errors.Is(err, jetstream.ErrMsgNotFound) {
		t.Errorf("LastBySubject(%s) = %v, want the leader's own answer, no message found, beside ErrNoMessage", empty, err)
	}
	requests.requireOneMessageGet(t, stream, map[string]any{"last_by_subj": empty})

	if message, err := client.LastBySubject(ctx, "SUBJECT_NONE", subject); !errors.Is(err, ErrNoStream) || errors.Is(err, ErrNoMessage) {
		t.Fatalf("LastBySubject of a stream that does not exist = %v, %v; want ErrNoStream", message, err)
	}
	requests.requireOneMessageGet(t, "SUBJECT_NONE", map[string]any{"last_by_subj": subject})

	if message, err := client.LastBySubject(ctx, stream, ""); !errors.Is(err, ErrInvalidSubject) {
		t.Fatalf("LastBySubject(\"\") = %v, %v; want ErrInvalidSubject", message, err)
	}
	requests.requireNoneSent(t, "LastBySubject with an empty subject")
}

// NextBySubject answers the first message at or after a sequence on a wildcard filter, passing
// over the messages of other subjects between, with one stream message get naming seq and
// next_by_subj and no direct get; past the filter's last message it is ErrNoMessage, once a second
// one naming last_by_subj has answered that message; and an empty filter, which the stream would
// answer with the message at the sequence whatever its subject, is refused before anything is sent.
func TestNextBySubjectReadsTheFirstMessageAtOrAfterASequenceOnAFilter(t *testing.T) {
	t.Parallel()
	const stream = "SUBJECT_NEXT"
	const filter = "catchup.context.ses_a.*"
	client, js := subjectStream(t, stream, "catchup.>")
	ctx := testwait.Context(t)
	first := storeMessage(t, js, "catchup.context.ses_a.ctx_1", nil, "a1")
	deadLetter := storeMessage(t, js, "catchup.deadletter.ses_a.ctx_1", nil, "another family")
	second := storeMessage(t, js, "catchup.context.ses_a.ctx_2", nil, "a2")
	storeMessage(t, js, "catchup.context.ses_b.ctx_1", nil, "another session")
	third := storeMessage(t, js, "catchup.context.ses_a.ctx_1", nil, "a3")
	requests := watchAPIRequests(t, client.Connection())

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
		message, err := client.NextBySubject(ctx, stream, filter, row.from)
		if err != nil {
			t.Fatalf("NextBySubject(%s, %d): %v", filter, row.from, err)
		}
		if message.Sequence != row.want || message.Subject != row.subject || string(message.Data) != row.data || message.Time.IsZero() {
			t.Errorf("NextBySubject(%s, %d) = %s at %d holding %q stored %s; want %s at %d holding %q and its stored time",
				filter, row.from, message.Subject, message.Sequence, message.Data, message.Time, row.subject, row.want, row.data)
		}
		requests.requireOneMessageGet(t, stream, map[string]any{"seq": float64(row.from), "next_by_subj": filter})
	}

	if message, err := client.NextBySubject(ctx, stream, filter, third+1); !errors.Is(err, ErrNoMessage) {
		t.Fatalf("NextBySubject(%s, %d) past the filter's last message = %v, %v; want ErrNoMessage", filter, third+1, message, err)
	}
	requests.requireMessageGets(t, stream, map[string]any{"seq": float64(third + 1), "next_by_subj": filter}, map[string]any{"last_by_subj": filter})

	if message, err := client.NextBySubject(ctx, stream, "", deadLetter); !errors.Is(err, ErrInvalidSubject) {
		t.Fatalf("NextBySubject(\"\", %d) = %v, %v; want ErrInvalidSubject, not the message at %d", deadLetter, message, err, deadLetter)
	}
	requests.requireNoneSent(t, "NextBySubject with an empty filter")
}

// MessageAt answers the message at a sequence, whole, as the stream stored it, with one stream
// message get naming seq alone and no direct get; a sequence the stream deleted, or one past its
// last, is ErrNoMessage; and a stream that does not exist is ErrNoStream.
func TestMessageAtReadsTheMessageAtASequenceFromTheStreamLeader(t *testing.T) {
	t.Parallel()
	const stream = "SUBJECT_AT"
	client, js := subjectStream(t, stream, "notifications.>")
	ctx := testwait.Context(t)
	first := storeMessage(t, js, "notifications.agent.ses_a", nats.Header{"Envoy-Record": []string{"first"}}, "first")
	deleted := storeMessage(t, js, "notifications.agent.ses_b", nil, "deleted")
	last := storeMessage(t, js, "notifications.agent.ses_a", nil, "last")
	handle, err := js.Stream(ctx, stream)
	if err != nil {
		t.Fatalf("open stream %s: %v", stream, err)
	}
	stored, err := handle.GetMsg(ctx, first)
	if err != nil {
		t.Fatalf("read the message at %d: %v", first, err)
	}
	if err := handle.DeleteMsg(ctx, deleted); err != nil {
		t.Fatalf("delete the message at %d: %v", deleted, err)
	}
	requests := watchAPIRequests(t, client.Connection())

	message, err := client.MessageAt(ctx, stream, first)
	if err != nil {
		t.Fatalf("MessageAt(%d): %v", first, err)
	}
	if message.Subject != "notifications.agent.ses_a" || message.Sequence != first || string(message.Data) != "first" ||
		!slices.Equal(message.Header["Envoy-Record"], []string{"first"}) || !message.Time.Equal(stored.Time) {
		t.Errorf("MessageAt(%d) = %+v, want the message notifications.agent.ses_a holding \"first\" with its header, stored at %s", first, message, stored.Time)
	}
	requests.requireOneMessageGet(t, stream, map[string]any{"seq": float64(first)})

	for _, seq := range []uint64{deleted, last + 1} {
		if message, err := client.MessageAt(ctx, stream, seq); !errors.Is(err, ErrNoMessage) {
			t.Errorf("MessageAt(%d), which holds no message, = %+v, %v; want ErrNoMessage", seq, message, err)
		}
		requests.requireOneMessageGet(t, stream, map[string]any{"seq": float64(seq)})
	}
	if message, err := client.MessageAt(ctx, "SUBJECT_NONE", first); !errors.Is(err, ErrNoStream) {
		t.Fatalf("MessageAt of a stream that does not exist = %+v, %v; want ErrNoStream", message, err)
	}
}

// A conditional write on its own subject stores only at the subject's last sequence, 0 while the
// subject holds nothing, whatever other subjects of the stream store meanwhile; at a sequence
// another write has moved past it is refused with ErrWrongLastSequence, beside the stream's own
// 10071, and stores nothing. Only a write at a sequence above 0 on a subject that holds nothing,
// which the stream refuses as "wrong last sequence: 0", carries ErrLastSequenceZero beside it.
func TestPublishIfLastSubjectSequenceIsRefusedAtAStaleSequenceOfItsSubject(t *testing.T) {
	t.Parallel()
	const stream = "SUBJECT_WRITE"
	const subject = "catchup.deadletter.ses_a.ctx_1"
	client, js := subjectStream(t, stream, "catchup.>")
	ctx := testwait.Context(t)
	write := func(data string, last uint64) (uint64, error) {
		return client.PublishIfLastSubjectSequence(ctx, stream, SubjectWrite{Subject: subject, Data: []byte(data)}, "", last)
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
		if errors.Is(err, ErrStreamRefused) || errors.Is(err, ErrUnacknowledged) || errors.Is(err, ErrLastSequenceZero) {
			t.Errorf("the write at the stale sequence %d, where %s holds %d, = %v; want ErrWrongLastSequence alone", stale, subject, second, err)
		}
	}
	const empty = "catchup.deadletter.ses_a.ctx_3"
	_, err = client.PublishIfLastSubjectSequence(ctx, stream, SubjectWrite{Subject: empty, Data: []byte("past")}, "", second)
	if !errors.Is(err, ErrWrongLastSequence) || !errors.Is(err, ErrLastSequenceZero) {
		t.Errorf("the write at %d on %s, which holds nothing, = %v; want ErrWrongLastSequence and ErrLastSequenceZero", second, empty, err)
	}
	if refusal := (*jetstream.APIError)(nil); !errors.As(err, &refusal) || refusal.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequence {
		t.Errorf("the write at %d on %s = %v, want the stream's own refusal %d beside it", second, empty, err, jetstream.JSErrCodeStreamWrongLastSequence)
	}
	if stored, err := client.LastBySubject(ctx, stream, empty); !errors.Is(err, ErrNoMessage) {
		t.Errorf("%s holds %+v (%v) after the refused write, want nothing", empty, stored, err)
	}
	newest, err := client.LastBySubject(ctx, stream, subject)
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
	client, _ := subjectStream(t, stream, "catchup.>")
	ctx := testwait.Context(t)
	write := func(subject, filter string, last uint64) (uint64, error) {
		return client.PublishIfLastSubjectSequence(ctx, stream, SubjectWrite{Subject: subject, Data: []byte("record")}, filter, last)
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
	newest, err := client.LastBySubject(ctx, stream, filter)
	if err != nil {
		t.Fatalf("read %s back: %v", filter, err)
	}
	if newest.Sequence != own || newest.Subject != subject {
		t.Errorf("%s's newest message is %s at %d, want %s at %d: a refused write stores nothing", filter, newest.Subject, newest.Sequence, subject, own)
	}
}

// The conditional write stores its message with the caller's headers and no Nats-Msg-Id, and
// leaves the caller's message as it came; headers that carry a Nats-Msg-Id, with a value or
// without, are refused with ErrPublishCarriesMsgID before anything is sent, even at the subject's
// right last sequence.
func TestPublishIfLastSubjectSequenceStoresNoMsgIDAndRefusesHeadersCarryingOne(t *testing.T) {
	t.Parallel()
	const stream = "SUBJECT_NO_ID"
	const subject = "catchup.deadletter.ses_a.ctx_1"
	client, _ := subjectStream(t, stream, "catchup.>")
	ctx := testwait.Context(t)
	header := map[string][]string{"Envoy-Record": {"deadletter"}}
	msg := SubjectWrite{Subject: subject, Header: header, Data: []byte("record")}

	stored, err := client.PublishIfLastSubjectSequence(ctx, stream, msg, "catchup.deadletter.ses_a.*", 0)
	if err != nil {
		t.Fatalf("the write at 0: %v", err)
	}
	if want := (map[string][]string{"Envoy-Record": {"deadletter"}}); !maps.EqualFunc(msg.Header, want, slices.Equal) {
		t.Errorf("the caller's header after the write = %v, want %v as it came, so a retry sends its own condition alone", msg.Header, want)
	}
	message, err := client.LastBySubject(ctx, stream, subject)
	if err != nil {
		t.Fatalf("read %s back: %v", subject, err)
	}
	if message.Sequence != stored || string(message.Data) != "record" || !slices.Equal(message.Header["Envoy-Record"], []string{"deadletter"}) {
		t.Errorf("%s holds %q with headers %v at %d, want \"record\" with Envoy-Record deadletter at %d", subject, message.Data, message.Header, message.Sequence, stored)
	}
	if ids, ok := message.Header[jetstream.MsgIDHeader]; ok {
		t.Errorf("the stored message carries %s %q, want none", jetstream.MsgIDHeader, ids)
	}

	writes := watchSubject(t, client.Connection(), subject)
	for _, id := range []string{"ses_a.ctx_1.deadletter", ""} {
		withID := SubjectWrite{Subject: subject, Header: map[string][]string{jetstream.MsgIDHeader: {id}}, Data: []byte("under an id")}
		if _, err := client.PublishIfLastSubjectSequence(ctx, stream, withID, "", stored); !errors.Is(err, ErrPublishCarriesMsgID) {
			t.Fatalf("the write whose headers carry %s %q = %v, want ErrPublishCarriesMsgID", jetstream.MsgIDHeader, id, err)
		}
	}
	if sent := heldBefore(t, client.Connection(), writes); len(sent) != 0 {
		t.Errorf("the refused writes sent %d messages on %s, want none", len(sent), subject)
	}
	message, err = client.LastBySubject(ctx, stream, subject)
	if err != nil {
		t.Fatalf("read %s back after the refusals: %v", subject, err)
	}
	if message.Sequence != stored {
		t.Errorf("%s's newest message is at %d after the refusals, want %d: a refused write stores nothing", subject, message.Sequence, stored)
	}
}

// watchSubject is a subscription of conn to subject, which holds every message conn publishes on
// it from here on (heldBefore takes them).
func watchSubject(t *testing.T, conn *nats.Conn, subject string) *nats.Subscription {
	t.Helper()
	sub, err := conn.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", subject, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription to %s: %v", subject, err)
	}
	return sub
}

// The conditional write under a publication id stores the message with its Nats-Msg-Id the id, and
// a resend under that id, at the subject's last sequence the first send made, stores nothing and is
// answered Duplicate with the first copy's sequence. A send under another id at a stale sequence is
// ErrWrongLastSequence and stores nothing, and one under a filter is judged on the filter's last
// sequence. Headers that carry a Nats-Msg-Id beside the id, and an empty id, are refused before
// anything is sent. A send into ENVOY_NOTIFICATIONS at its byte limit is ErrStreamFull, which a
// caller sends again once room frees, and no ErrStreamRefused.
func TestPublishIfLastSubjectSequenceWithIDAnswersADuplicateAndRefusesAStaleSequence(t *testing.T) {
	t.Parallel()
	const stream = "SUBJECT_WITH_ID"
	const subject = "catchup.notice.ses_a"
	const filter = "catchup.notice.*"
	client, js := subjectStream(t, stream, "catchup.>")
	ctx := testwait.Context(t)
	write := func(data, filter string, last uint64, id PublicationID) (StoredAck, error) {
		return client.PublishIfLastSubjectSequenceWithID(ctx, stream, SubjectWrite{Subject: subject, Data: []byte(data)}, filter, last, id)
	}

	first, err := write("first", "", 0, "notice-1")
	if err != nil {
		t.Fatalf("the first send at 0: %v", err)
	}
	if first.Sequence == 0 || first.Duplicate {
		t.Fatalf("the first send = %+v, want a new copy", first)
	}
	again, err := write("again", "", first.Sequence, "notice-1")
	if err != nil || !again.Duplicate || again.Sequence != first.Sequence {
		t.Fatalf("the resend under the same id at %d = %+v, %v; want a duplicate naming the first copy at %d", first.Sequence, again, err, first.Sequence)
	}
	if _, err := write("stale", "", 0, "notice-2"); !errors.Is(err, ErrWrongLastSequence) {
		t.Fatalf("the send under a new id at the stale sequence 0 = %v, want ErrWrongLastSequence", err)
	}
	newest, err := client.LastBySubject(ctx, stream, subject)
	if err != nil {
		t.Fatalf("read %s back: %v", subject, err)
	}
	if newest.Sequence != first.Sequence || string(newest.Data) != "first" || !slices.Equal(newest.Header[jetstream.MsgIDHeader], []string{"notice-1"}) {
		t.Errorf("%s holds %q with headers %v at %d, want \"first\" under Nats-Msg-Id notice-1 at %d: a duplicate and a refused send store nothing", subject, newest.Data, newest.Header, newest.Sequence, first.Sequence)
	}

	sibling := storeMessage(t, js, "catchup.notice.ses_b", nil, "a sibling's")
	if _, err := write("behind the sibling", filter, first.Sequence, "notice-3"); !errors.Is(err, ErrWrongLastSequence) {
		t.Fatalf("the send under %s at %d, past which a sibling stored %d, = %v; want ErrWrongLastSequence", filter, first.Sequence, sibling, err)
	}
	fenced, err := write("at the filter's last", filter, sibling, "notice-3")
	if err != nil || fenced.Duplicate || fenced.Sequence <= sibling {
		t.Fatalf("the send under %s at its last sequence %d = %+v, %v; want a new copy past it", filter, sibling, fenced, err)
	}

	writes := watchSubject(t, client.Connection(), subject)
	withID := SubjectWrite{Subject: subject, Header: map[string][]string{jetstream.MsgIDHeader: {"notice-4"}}, Data: []byte("under two ids")}
	if _, err := client.PublishIfLastSubjectSequenceWithID(ctx, stream, withID, "", fenced.Sequence, "notice-4"); !errors.Is(err, ErrPublishCarriesMsgID) {
		t.Errorf("the send whose headers carry %s beside the id = %v, want ErrPublishCarriesMsgID", jetstream.MsgIDHeader, err)
	}
	if _, err := write("under no id", "", fenced.Sequence, ""); !errors.Is(err, ErrNoPublicationID) {
		t.Errorf("the send under no id = %v, want ErrNoPublicationID", err)
	}
	if sent := heldBefore(t, client.Connection(), writes); len(sent) != 0 {
		t.Errorf("the refused sends sent %d messages on %s, want none", len(sent), subject)
	}

	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: Stream, Subjects: []string{"notifications.>"}, Storage: jetstream.MemoryStorage, MaxBytes: 16 << 10, Discard: jetstream.DiscardNew}); err != nil {
		t.Fatalf("create %s: %v", Stream, err)
	}
	legacy, err := js.Conn().JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.FillStream(t, legacy, Stream, "notifications.github.fill")
	const notice = "notifications.agent.ses_a"
	_, err = client.PublishIfLastSubjectSequenceWithID(ctx, Stream, SubjectWrite{Subject: notice, Data: []byte("a notice at the byte limit")}, "", 0, "notice-5")
	if !errors.Is(err, ErrStreamFull) || errors.Is(err, ErrStreamRefused) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("the send into the full %s = %v, want ErrStreamFull alone", Stream, err)
	}
	if message, err := client.LastBySubject(ctx, Stream, notice); !errors.Is(err, ErrNoMessage) {
		t.Errorf("%s holds %+v (%v) after the refused send, want nothing", notice, message, err)
	}
}

// The conditional write sends every header of the caller's message but the ones its condition
// sets, Nats-TTL among them: a key-value write that must carry a per-message TTL is this write on
// the key's own subject. A stream that allows per-message TTLs stores the message with its TTL and
// expires it; one that does not refuses it with ErrStreamRefused, beside the stream's own answer,
// which no other error value names, and stores nothing.
func TestPublishIfLastSubjectSequenceKeepsEveryOtherHeaderNatsTTLAmongThem(t *testing.T) {
	t.Parallel()
	const subject = "$KV.budget.ses_a"
	uri := testnats.URL(t)
	client, js := streamOn(t, uri, jetstream.StreamConfig{Name: "KV_budget", Subjects: []string{"$KV.budget.>"}, Storage: jetstream.MemoryStorage, AllowMsgTTL: true})
	if _, err := js.CreateStream(testwait.Context(t), jetstream.StreamConfig{Name: "KV_nottl", Subjects: []string{"$KV.nottl.>"}, Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatalf("create stream KV_nottl: %v", err)
	}
	ctx := testwait.Context(t)
	header := map[string][]string{
		jetstream.MsgTTLHeader: {"1s"},
		"Envoy-Record":         {"budget"},
		// A condition the caller's message carries gives way to the one the arguments name: the
		// subject holds nothing, so a write sent at 99 would be refused.
		jetstream.ExpectedLastSubjSeqHeader: {"99"},
	}

	stored, err := client.PublishIfLastSubjectSequence(ctx, "KV_budget", SubjectWrite{Subject: subject, Header: header, Data: []byte("record")}, "", 0)
	if err != nil {
		t.Fatalf("the write with a Nats-TTL at 0, its header naming the sequence 99: %v", err)
	}
	message, err := client.LastBySubject(ctx, "KV_budget", subject)
	if err != nil {
		t.Fatalf("read %s back: %v", subject, err)
	}
	if message.Sequence != stored || !slices.Equal(message.Header[jetstream.MsgTTLHeader], []string{"1s"}) || !slices.Equal(message.Header["Envoy-Record"], []string{"budget"}) {
		t.Fatalf("%s holds %v at %d, want Nats-TTL 1s and Envoy-Record budget at %d", subject, message.Header, message.Sequence, stored)
	}
	testwait.Until(t, "the stream to expire the message at its Nats-TTL", func() (error, bool) {
		_, err := client.LastBySubject(ctx, "KV_budget", subject)
		return err, errors.Is(err, ErrNoMessage)
	})

	_, err = client.PublishIfLastSubjectSequence(ctx, "KV_nottl", SubjectWrite{Subject: "$KV.nottl.ses_a", Header: header, Data: []byte("record")}, "", 0)
	var refusal *jetstream.APIError
	if !errors.Is(err, ErrStreamRefused) || !errors.As(err, &refusal) || errors.Is(err, ErrWrongLastSequence) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("the write with a Nats-TTL to a stream that allows none = %v, want ErrStreamRefused beside the stream's answer", err)
	}
	if message, err := client.LastBySubject(ctx, "KV_nottl", "$KV.nottl.ses_a"); !errors.Is(err, ErrNoMessage) {
		t.Fatalf("KV_nottl's read of the refused key = %+v, %v; want ErrNoMessage", message, err)
	}
}

// expectedStreamMismatchCode is nats-server's refusal of a publish whose Nats-Expected-Stream names
// another stream than the one that captures its subject (v2.15.1 JSStreamNotMatchErr).
const expectedStreamMismatchCode = jetstream.ErrorCode(10060)

// The conditional write names the stream whose subject sequence it is fenced on: a subject
// another stream captures is refused with ErrStreamRefused, beside the stream's own answer, and
// that stream stores nothing.
func TestPublishIfLastSubjectSequenceRefusesASubjectAnotherStreamCaptures(t *testing.T) {
	t.Parallel()
	const named, other = "SUBJECT_NAMED", "SUBJECT_OTHER"
	const subject = "other.deadletter.ses_a.ctx_1"
	client, js := subjectStream(t, named, "catchup.>")
	ctx := testwait.Context(t)
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: other, Subjects: []string{"other.>"}, Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatalf("create stream %s: %v", other, err)
	}
	_, err := client.PublishIfLastSubjectSequence(ctx, named, SubjectWrite{Subject: subject, Data: []byte("record")}, "", 0)
	var refusal *jetstream.APIError
	if !errors.As(err, &refusal) || refusal.ErrorCode != expectedStreamMismatchCode || errors.Is(err, ErrWrongLastSequence) || !errors.Is(err, ErrStreamRefused) {
		t.Fatalf("the write naming %s on a subject %s captures = %v, want ErrStreamRefused beside the stream's refusal %d", named, other, err, expectedStreamMismatchCode)
	}
	if message, err := client.LastBySubject(ctx, other, subject); !errors.Is(err, ErrNoMessage) {
		t.Fatalf("%s's read of %s after the refusal = %v, %v; want ErrNoMessage", other, subject, message, err)
	}
}

// A conditional write the stream stored but whose acknowledgement never reaches the client
// (testnats.Server.FreezeReplies) is ErrUnacknowledged once its context ends, since the stream may
// hold the message, and it is sent once: the read back finds the one copy it stored.
func TestPublishIfLastSubjectSequenceIsUnacknowledgedWhenItsAnswerIsLost(t *testing.T) {
	t.Parallel()
	const stream = "SUBJECT_LOST"
	const subject = "catchup.context.ses_a.ctx_1"
	server, uri := testnats.Start(t)
	client, _ := streamOn(t, uri, jetstream.StreamConfig{Name: stream, Subjects: []string{"catchup.>"}, Storage: jetstream.MemoryStorage})

	thaw := server.FreezeReplies(t)
	// The send is expected to go unanswered, so its own short bound ends it.
	attempt, cancel := context.WithTimeout(testwait.Context(t), 500*time.Millisecond)
	_, err := client.PublishIfLastSubjectSequence(attempt, stream, SubjectWrite{Subject: subject, Data: []byte("record")}, "", 0)
	cancel()
	if !errors.Is(err, ErrUnacknowledged) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the write whose acknowledgement was lost = %v, want ErrUnacknowledged beside the context's end", err)
	}
	testwait.Until(t, "the stream to hold the write whose acknowledgement was lost", func() (uint64, bool) {
		held := server.StoredOn(t, testnats.Context(t), stream, subject)
		return held, held == 1
	})
	thaw()
	message, err := client.LastBySubject(testwait.Context(t), stream, subject)
	if err != nil || message.Sequence != 1 {
		t.Fatalf("the read back of %s = %+v, %v; want the one copy at 1", subject, message, err)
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
	client := serverClient(t, cluster.Servers[0].URL())
	ctx := testwait.Context(t)
	last, err := client.PublishIfLastSubjectSequence(ctx, stream, SubjectWrite{Subject: subject, Data: []byte("record")}, "", 0)
	if err != nil {
		t.Fatalf("the first write at 0: %v", err)
	}

	release := cluster.HoldReplicatingWrite(t, stream, subject)
	_, err = client.PublishIfLastSubjectSequence(ctx, stream, SubjectWrite{Subject: subject, Data: []byte("record")}, "", last)
	release()
	var refusal *jetstream.APIError
	if !errors.As(err, &refusal) || refusal.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequenceConstant {
		t.Fatalf("the write at %d beside a replicating write of %s = %v, want the replicated stream's refusal %d", last, subject, err, jetstream.JSErrCodeStreamWrongLastSequenceConstant)
	}
	if !errors.Is(err, ErrWrongLastSequence) {
		t.Fatalf("the write at %d beside a replicating write of %s = %v, want ErrWrongLastSequence", last, subject, err)
	}
}

// A conditional write of a message past the server's max payload is ErrTooLarge, an ErrRefused, as
// StoreMessage's and Send's are, and never ErrUnacknowledged: nats.go refuses it before anything
// is sent, and the stream stores nothing.
func TestAConditionalWritePastTheServersMaxPayloadIsTooLarge(t *testing.T) {
	t.Parallel()
	const stream = "SUBJECT_TOO_LARGE"
	const subject = "catchup.context.ses_a.ctx_1"
	client, _ := subjectStream(t, stream, "catchup.>")
	ctx := testwait.Context(t)
	limit := client.ObservedMaxPayload()
	if limit <= 0 {
		t.Fatalf("control: the client reads the server's max payload as %d, want a limit", limit)
	}
	msg := SubjectWrite{Subject: subject, Data: make([]byte, limit+1)}
	writes := []struct {
		what  string
		write func() (uint64, error)
	}{
		{"PublishIfLastSubjectSequence", func() (uint64, error) {
			return client.PublishIfLastSubjectSequence(ctx, stream, msg, "", 0)
		}},
	}
	for _, write := range writes {
		if seq, err := write.write(); seq != 0 || !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) || errors.Is(err, ErrUnacknowledged) {
			t.Errorf("%s of %d bytes against a max payload of %d = %d, %v; want ErrTooLarge, an ErrRefused, and no ErrUnacknowledged", write.what, len(msg.Data), limit, seq, err)
		}
	}
	if message, err := client.LastBySubject(ctx, stream, subject); !errors.Is(err, ErrNoMessage) {
		t.Errorf("%s holds %+v (%v) after the refused writes, want nothing", subject, message, err)
	}
}

// A stream message get, a stream status read, a consumer state read and a conditional write answer
// at their caller's bound while nats.go holds its connection lock through a reconnect's handshake:
// nats.go waits for that lock with nothing of ctx's to end the wait, so each request runs beside
// the caller's wait (Bounded). The reads answer ctx's end. The write answers ErrUnacknowledged
// beside it, since its send goes out once nats.go lets the lock go: once the hold is released, the
// stream holds it. A StoreMessage reads the connection under nats.go's lock within ctx before it
// sends, so it too answers at the bound, and since ctx has ended by then it sends nothing and
// answers no ErrUnacknowledged.
//
// The controls: the read answers the stored message before the hold, and each answer comes while
// the lock is still held (testnats.RequireLockHeld). The negative control is each request but
// StoreMessage made on the caller's goroutine: none answers until the hold is released.
func TestASubjectReadAndAConditionalWriteAnswerAtTheirBoundDuringAHeldHandshake(t *testing.T) {
	// Not parallel: each answer has a wall-clock bound, heldBound and heldMargin.
	const stream = "SUBJECT_HELD"
	const subject = "catchup.context.ses_a.ctx_1"
	client, hold := heldHandshakeClient(t, answered(t)...)
	conn := client.Connection()
	own := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(own.Close)
	js, err := jetstream.New(own, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.CreateStream(testwait.Context(t), jetstream.StreamConfig{Name: stream, Subjects: []string{"catchup.>"}, Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatalf("create stream %s: %v", stream, err)
	}
	first := storeMessage(t, js, subject, nil, "first")
	if message, err := client.LastBySubject(testwait.Context(t), stream, subject); err != nil || message.Sequence != first {
		t.Fatalf("control: LastBySubject before the hold = %+v, %v; want the message at %d", message, err, first)
	}

	hold.HoldReconnectUntilEnded(t, conn)
	bounded := func(call func(context.Context) error) func() error {
		return func() error {
			ctx, cancel := context.WithTimeout(context.Background(), heldBound)
			defer cancel()
			return call(ctx)
		}
	}
	answers := testnats.AnswersWithin(t, heldBound+heldMargin, "a subject call during the held handshake",
		bounded(func(ctx context.Context) error {
			_, err := client.LastBySubject(ctx, stream, subject)
			return err
		}),
		bounded(func(ctx context.Context) error {
			_, err := client.PublishIfLastSubjectSequence(ctx, stream, SubjectWrite{Subject: subject, Data: []byte("second")}, "", first)
			return err
		}),
		bounded(func(ctx context.Context) error {
			_, err := client.StoreMessage(ctx, stream, SubjectWrite{Subject: "catchup.request.ses_a", Data: []byte("request")}, "held-request")
			return err
		}),
		bounded(func(ctx context.Context) error {
			_, err := client.StreamStatus(ctx, stream, subject)
			return err
		}),
		bounded(func(ctx context.Context) error {
			_, err := client.ConsumerState(ctx, stream, "held_durable")
			return err
		}),
	)
	testnats.RequireLockHeld(t, conn)
	if err := answers[0]; !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrNoMessage) {
		t.Errorf("LastBySubject during the held handshake = %v, want its context's end", err)
	}
	if err := answers[1]; !errors.Is(err, ErrUnacknowledged) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("PublishIfLastSubjectSequence during the held handshake = %v, want ErrUnacknowledged beside its context's end", err)
	}
	if err := answers[2]; !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrUnacknowledged) {
		t.Errorf("StoreMessage during the held handshake = %v, want its context's end with nothing sent", err)
	}
	if err := answers[3]; !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("StreamStatus during the held handshake = %v, want its context's end", err)
	}
	if err := answers[4]; !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrNoConsumer) {
		t.Errorf("ConsumerState during the held handshake = %v, want its context's end", err)
	}

	releaseUntilConnected(t, hold, conn)
	testwait.Until(t, "the write its context ended in its lock wait to land once the lock is let go (the last read is the subject's newest message)", func() (string, bool) {
		message, err := client.LastBySubject(testwait.Context(t), stream, subject)
		return fmt.Sprintf("%q at %d (%v)", message.Data, message.Sequence, err), err == nil && string(message.Data) == "second"
	})
}

// The sent observer of a conditional write runs once for each request handed to nats.go, a refused
// one among them, never for a write refused before that: a client whose connection has ended answers
// ErrConnectionEnded with no observation. A message past the server's max payload is observed and
// answered ErrTooLarge, which proves nothing went out, and a send whose answer the frozen link holds
// is observed and answered ErrUnacknowledged, which may have reached the stream.
func TestAConditionalWriteObservesOnlyItsActualSend(t *testing.T) {
	t.Parallel()
	client, proxy := withoutReconnectClient(t, "OBSERVED_SEND", "observed")
	ctx := testwait.Context(t)
	var sent int
	seq, err := client.PublishIfLastSubjectSequenceSent(ctx, "OBSERVED_SEND", SubjectWrite{Subject: "observed.a", Data: []byte("a")}, "", 0, func() { sent++ })
	if err != nil || seq == 0 || sent != 1 {
		t.Fatalf("first write = %d, %v with %d observations; want one stored send", seq, err, sent)
	}
	if _, err := client.PublishIfLastSubjectSequenceSent(ctx, "OBSERVED_SEND", SubjectWrite{Subject: "observed.a", Data: []byte("b")}, "", 0, func() { sent++ }); !errors.Is(err, ErrWrongLastSequence) || sent != 2 {
		t.Fatalf("refused write = %v with %d observations; want a refusal observed as sent", err, sent)
	}
	if _, err := client.PublishIfLastSubjectSequenceSent(ctx, "OBSERVED_SEND", SubjectWrite{Subject: "observed.big", Data: make([]byte, 2<<20)}, "", 0, func() { sent++ }); !errors.Is(err, ErrTooLarge) || sent != 3 {
		t.Fatalf("oversized write = %v with %d observations; want ErrTooLarge after its observation", err, sent)
	}
	proxy.Freeze()
	frozen, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	_, err = client.PublishIfLastSubjectSequenceSent(frozen, "OBSERVED_SEND", SubjectWrite{Subject: "observed.frozen", Data: []byte("f")}, "", 0, func() { sent++ })
	cancel()
	if !errors.Is(err, ErrUnacknowledged) || sent != 4 {
		t.Fatalf("frozen write = %v with %d observations; want ErrUnacknowledged after its observation", err, sent)
	}
	proxy.Restore()
	changed := client.ConnectionChanged()
	proxy.Cut()
	testwait.Receive(t, "the client to read its connection ended", changed)
	testwait.Until(t, "the client to report its connection down", func() (bool, bool) { return client.Connected(), !client.Connected() })
	if _, err := client.PublishIfLastSubjectSequenceSent(ctx, "OBSERVED_SEND", SubjectWrite{Subject: "observed.c", Data: []byte("c")}, "", 0, func() { sent++ }); !errors.Is(err, ErrConnectionEnded) || sent != 4 {
		t.Fatalf("ended client's write = %v with %d observations; want ErrConnectionEnded unobserved", err, sent)
	}
}

// A conditional write sent within a context (PublishIfLastSubjectSequenceSentWithin) goes out only
// while that context lives, read on the goroutine that hands the write to the connection: a write
// whose sending ends after its send began, here by a hold on that goroutine, answers ErrStoreUnsent,
// not ErrUnacknowledged, and stores nothing, though its ctx still lives. While its sending lives, it
// stores at the sequence it names and is refused at a stale one. The same hold leaves the write that
// ctx alone bounds as it is: it stores.
func TestAConditionalWriteWhoseSendingEndsBeforeItsDispatchSendsNothing(t *testing.T) {
	t.Parallel()
	const stream = "SENT_WITHIN"
	const subject = "within.a"
	client, _ := streamOn(t, testnats.URL(t), jetstream.StreamConfig{Name: stream, Subjects: []string{"within.>"}, Storage: jetstream.MemoryStorage, AllowDirect: true})
	ctx := testwait.Context(t)
	sending, stop := context.WithCancel(ctx)
	defer stop()
	first, err := client.PublishIfLastSubjectSequenceSentWithin(ctx, sending, stream, SubjectWrite{Subject: subject, Data: []byte("first")}, "", 0)
	if err != nil || first == 0 {
		t.Fatalf("the write while its sending lives = %d, %v; want it stored", first, err)
	}
	if seq, err := client.PublishIfLastSubjectSequenceSentWithin(ctx, sending, stream, SubjectWrite{Subject: subject, Data: []byte("stale")}, "", 0); !errors.Is(err, ErrWrongLastSequence) || errors.Is(err, ErrStoreUnsent) {
		t.Fatalf("the write at a stale sequence while its sending lives = %d, %v; want ErrWrongLastSequence", seq, err)
	}
	restore := client.HoldStoresForTest(func(StoredWrite) { stop() })
	defer restore()
	seq, err := client.PublishIfLastSubjectSequenceSentWithin(ctx, sending, stream, SubjectWrite{Subject: subject, Data: []byte("late")}, "", first)
	if !errors.Is(err, ErrStoreUnsent) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("the write whose sending ended before its dispatch = %d, %v; want ErrStoreUnsent", seq, err)
	}
	if last := streamLast(t, client, stream); last != first {
		t.Fatalf("the unsent write moved the stream's last sequence from %d to %d", first, last)
	}
	if seq, err := client.PublishIfLastSubjectSequence(ctx, stream, SubjectWrite{Subject: subject, Data: []byte("second")}, "", first); err != nil || seq <= first {
		t.Fatalf("the write that names no sending = %d, %v; want it stored past %d", seq, err, first)
	}
}
