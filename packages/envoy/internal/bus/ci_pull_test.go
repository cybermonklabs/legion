package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ciPullTestDurable is the pull durable these rows make on the notification stream, filtered to
// check_run copies as Dispatch's durable filters each of its kinds.
const ciPullTestDurable = "ci-pull-test"

// ciPullTestFilter is ciPullTestDurable's one filter: every repository's check_run copy on GitHub's
// lane.
const ciPullTestFilter = "notifications.github.*.*.ci.check_run.>"

// ciPullTestSubject is the subject every row publishes its check_run copies on.
const ciPullTestSubject = "notifications.github.octo-org.octo-repo.ci.check_run.completed"

// ciPullTestAckWait is ciPullTestDurable's ack wait, past every row's give-up, so no row reads a
// redelivery it did not ask for, however long a loaded runner takes between a pull and its ack.
const ciPullTestAckWait = time.Hour

// ciPullClient is a client on the test's own server that made the notification stream as the
// listener makes it (ConnectOwningStream), at one copy, and, when withDurable, ciPullTestDurable on
// it: explicit acknowledgement and an ack wait of ciPullTestAckWait. Its JetStream requests and its
// start's hang guard wait until the test's give-up (answered), and so does each stored publish,
// whose acknowledgement clock moves only then (movedAtTheGiveUp): the bus's ten-second request wait,
// its 36 s start guard and publishBound's five seconds on the wall clock are margins a loaded runner
// can pass. FetchCI's margin past a pull's expiry runs on the same held clock (WithPullClock), so a
// pull returns only once the server ended it, its batch came, or the give-up came. So do the limit
// of each read of the start's stream ensure and its hang guard (WithClock, hangGuard, limitedRead):
// no read of the start is given up and read again, so each has had its answer when the client is
// returned (Bounded), and no reply to the start comes after it.
func ciPullClient(t *testing.T, withDurable bool) *Client {
	t.Helper()
	client, _ := ciPullClientWithMargins(t, withDurable)
	return client
}

// ciPullClientWithMargins is ciPullClient and its pull clock, which records each margin FetchCI
// arms on it (pullMargins).
func ciPullClientWithMargins(t *testing.T, withDurable bool) (*Client, *pullMargins) {
	t.Helper()
	held := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	margins := &pullMargins{Fake: held}
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour),
		WithClock(held), WithPublishAcknowledgementClock(held), WithPullClock(margins))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	margins.conn = client.Connection
	if withDurable {
		if _, err := client.JS().AddConsumer(Stream, &nats.ConsumerConfig{
			Durable: ciPullTestDurable, AckPolicy: nats.AckExplicitPolicy, AckWait: ciPullTestAckWait,
			FilterSubject: ciPullTestFilter, MaxDeliver: -1,
		}); err != nil {
			t.Fatalf("make %s: %v", ciPullTestDurable, err)
		}
	}
	return client, margins
}

// pullMargins is a client's pull clock (WithPullClock): a held clock that records, for each margin
// FetchCI arms on it (ciPullMargin), how many messages the client's connection had read when FetchCI
// let it go. FetchCI lets it go (its deferred cancel) just before it returns, so a pull that returns
// on the server's status has read that status by then.
type pullMargins struct {
	*clocktest.Fake
	conn     func() *nats.Conn
	mu       sync.Mutex
	released []uint64
}

func (m *pullMargins) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	bounded, cancel := m.Fake.WithTimeout(ctx, d)
	conn := m.conn()
	return bounded, func() {
		read := conn.Stats().InMsgs
		m.mu.Lock()
		m.released = append(m.released, read)
		m.mu.Unlock()
		cancel()
	}
}

// taken is the message count of every margin m recorded so far.
func (m *pullMargins) taken() []uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.released)
}

// publishCIRuns publishes n check_run copies on GitHub's lane through the stored publish path, each
// under its own delivery, and answers their stream sequences.
func publishCIRuns(t *testing.T, client *Client, n int) []uint64 {
	t.Helper()
	var seqs []uint64
	for i := range n {
		item := contracts.Envelope{
			EventID: fmt.Sprintf("event-%d", i), Source: "github", SourceEventID: fmt.Sprintf("delivery-%d", i),
			Topic: ciPullTestSubject, DedupeKey: fmt.Sprintf("github.delivery-%d", i),
			IssuedAt: 1, PayloadSummary: "check_run completed", Payload: `{"action":"completed"}`, TraceID: "trace",
		}
		ack, err := client.PublishAckWithin(rowWait(t), item)
		if err != nil {
			t.Fatalf("publish check run %d: %v", i, err)
		}
		seqs = append(seqs, ack.Sequence)
	}
	return seqs
}

// pullWatch is what a connection of its own to the test's server (testnats.URL, client's) reads of
// the pulls client makes of ciPullTestDurable: the expiry each pull request asked the server for,
// read off the request on its way to the server, and the status the server ended each pull with
// that it ended with one (a message with a Status header and no body on an inbox of client's).
// FetchCI hands neither to its caller. The subscription to client's inboxes also keeps a pull at the
// server after FetchCI has left it, until the server ends it.
type pullWatch struct {
	expiries testwait.Stream[time.Duration]
	ends     testwait.Stream[string]
}

func watchPulls(t *testing.T, client *Client) *pullWatch {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	watch := new(pullWatch)
	requests := "$JS.API.CONSUMER.MSG.NEXT." + Stream + "." + ciPullTestDurable
	if _, err := conn.Subscribe(requests, func(msg *nats.Msg) {
		var request struct {
			Expires time.Duration `json:"expires"`
		}
		if err := json.Unmarshal(msg.Data, &request); err == nil {
			watch.expiries.Add(request.Expires)
		}
	}); err != nil {
		t.Fatalf("subscribe %s: %v", requests, err)
	}
	inboxes := client.replyInboxPrefix() + ">"
	if _, err := conn.Subscribe(inboxes, func(msg *nats.Msg) {
		if status := msg.Header.Get("Status"); status != "" && len(msg.Data) == 0 {
			watch.ends.Add(status)
		}
	}); err != nil {
		t.Fatalf("subscribe %s: %v", inboxes, err)
	}
	if err := conn.FlushWithContext(rowWait(t)); err != nil {
		t.Fatalf("flush the subscriptions to %s and %s: %v", requests, inboxes, err)
	}
	return watch
}

func anything[T any](T) bool { return true }

// A durable the server does not hold reads as absent, with no error, on a stream that is there; a
// stream the server does not hold reads as absent too, and says so.
func TestACIConsumerInfoOfAnAbsentDurableReadsNotExisting(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, false)
	state, err := client.CIConsumerInfo(rowWait(t), ciPullTestDurable)
	if err != nil || state.Exists || state.StreamAbsent {
		t.Fatalf("CIConsumerInfo of a durable the server does not hold = %+v, %v; want not existing, the stream there, and no error", state, err)
	}
	if err := client.JS().DeleteStream(Stream); err != nil {
		t.Fatalf("delete %s: %v", Stream, err)
	}
	state, err = client.CIConsumerInfo(rowWait(t), ciPullTestDurable)
	if err != nil || state.Exists || !state.StreamAbsent {
		t.Fatalf("CIConsumerInfo with no stream = %+v, %v; want not existing, the stream absent, and no error", state, err)
	}
}

// A pull delivers each message with its subject, its stored envelope, its stream sequence, its publish
// time and its delivery count; a handed-back message comes again counted twice; and the consumer's
// info reads the pending count, the delivered sequence and the acknowledgement floor that follow,
// with the durable's created time and its configuration.
func TestACIPullDeliversEachMessageWithItsMetadataAndItsAcknowledgementMovesTheFloor(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, true)
	seqs := publishCIRuns(t, client, 3)
	// The server answers a publish before it counts the message into a durable's pending count, so
	// the first read waits for the count of the three messages.
	state := testwait.Until(t, "the durable's pending count of the 3 published messages", func() (CIConsumerState, bool) {
		state, err := client.CIConsumerInfo(rowWait(t), ciPullTestDurable)
		if err != nil {
			t.Fatalf("read the info of %s: %v", ciPullTestDurable, err)
		}
		return state, state.NumPending == 3
	})
	if !state.Exists || state.DeliveredStreamSeq != 0 {
		t.Fatalf("the durable before any pull = %+v; want existing, 3 pending, nothing delivered", state)
	}
	info, err := client.JS().ConsumerInfo(Stream, ciPullTestDurable)
	if err != nil {
		t.Fatalf("read %s: %v", ciPullTestDurable, err)
	}
	if state.Created != info.Created.UnixMicro() || state.Config.FilterSubject != ciPullTestFilter || state.Config.AckWait != ciPullTestAckWait {
		t.Fatalf("the durable's created time and configuration = %d, %+v; want %d (microseconds) and the filter %s with an ack wait of %s",
			state.Created, state.Config, info.Created.UnixMicro(), ciPullTestFilter, ciPullTestAckWait)
	}
	// The durable holds the three, so the server fills the batch of two at once; the pull's expiry
	// is the give-up, so no expiry of its own ends it with fewer.
	first, err := client.FetchCI(rowWait(t), ciPullTestDurable, 2, testwait.UntilGiveUp(t))
	if err != nil || len(first) != 2 {
		t.Fatalf("a pull of 2 = %d messages, %v; want 2", len(first), err)
	}
	for i, msg := range first {
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil || item.SourceEventID != fmt.Sprintf("delivery-%d", i) {
			t.Errorf("message %d holds %q (%v), want the envelope of delivery-%d", i, msg.Data, err, i)
		}
		if msg.Subject != ciPullTestSubject || msg.StreamSeq != seqs[i] || msg.NumDelivered != 1 || msg.Published.IsZero() {
			t.Errorf("message %d = subject %q, sequence %d, delivered %d times, published %s; want %s, sequence %d, once, a publish time",
				i, msg.Subject, msg.StreamSeq, msg.NumDelivered, msg.Published, ciPullTestSubject, seqs[i])
		}
	}
	if err := first[0].Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	if err := first[1].Nak(); err != nil {
		t.Fatalf("nak: %v", err)
	}
	// The server may deliver the third before the redelivery of the second, and in pulls of their
	// own. Each pull ends once the server has delivered what the durable holds, and waits for its
	// first message until the give-up.
	delivered := map[uint64]uint64{}
	for len(delivered) < 2 {
		second, err := client.FetchCI(rowWait(t), ciPullTestDurable, 10, testwait.UntilGiveUp(t))
		if err != nil || len(second) == 0 {
			t.Fatalf("the pull after a nak = %d messages, %v, after %v (sequence to delivery count); want %d again or %d",
				len(second), err, delivered, seqs[1], seqs[2])
		}
		for _, msg := range second {
			delivered[msg.StreamSeq] = msg.NumDelivered
			if err := msg.Ack(); err != nil {
				t.Fatalf("ack: %v", err)
			}
		}
	}
	if len(delivered) != 2 || delivered[seqs[1]] != 2 || delivered[seqs[2]] != 1 {
		t.Fatalf("the pulls after a nak delivered %v (sequence to delivery count), want %d delivered twice and %d once", delivered, seqs[1], seqs[2])
	}
	// An acknowledgement is a publish the server takes in order with the next request on the same
	// connection, so the info after a flush reads every one of them.
	if err := client.Connection().FlushWithContext(rowWait(t)); err != nil {
		t.Fatalf("flush: %v", err)
	}
	state, err = client.CIConsumerInfo(rowWait(t), ciPullTestDurable)
	if err != nil || state.NumPending != 0 || state.NumAckPending != 0 || state.AckFloorStreamSeq != seqs[2] || state.DeliveredStreamSeq != seqs[2] {
		t.Fatalf("the durable after every ack = %+v, %v; want nothing pending, floor and delivered at %d", state, err, seqs[2])
	}
	watch := watchPulls(t, client)
	empty, err := client.FetchCI(rowWait(t), ciPullTestDurable, 10, 200*time.Millisecond)
	if err != nil || len(empty) != 0 {
		t.Fatalf("a pull of a durable with nothing pending = %d messages, %v; want none and no error", len(empty), err)
	}
	testwait.Next(t, "the status with which the server ends the pull of a durable with nothing pending", &watch.ends, anything[string])
}

// A pull returns as soon as a message is there, not at its expiry: one delivery, published beside a
// pull of up to 100 whose expiry is the test's give-up, comes back before it, so the intake applies a
// lone CI delivery at once. A pull of a durable with nothing pending still waits out its expiry and
// returns none, so an idle intake does not spin: the pull asks the server for its whole expiry, the
// server ends it with 408, the status of a pull whose expiry passed, and not with 404, its answer at
// once to a no_wait pull with no expiry, and FetchCI returns only on that status.
// Mutant: the pull without no_wait (the lone delivery waits for the expiry; fails).
func TestAPullReturnsOnceAMessageIsThereAndAQuietPullWaitsOutItsExpiry(t *testing.T) {
	t.Parallel()
	client, margins := ciPullClientWithMargins(t, true)
	watch := watchPulls(t, client)
	const quietWait = 300 * time.Millisecond
	before := client.Connection().Stats().InMsgs
	quiet, err := client.FetchCI(rowWait(t), ciPullTestDurable, 100, quietWait)
	if err != nil || len(quiet) != 0 {
		t.Fatalf("the quiet pull, of a durable with nothing pending, = %d messages, %v; want none and no error", len(quiet), err)
	}
	// before is read ahead of the pull's request, and each record in FetchCI's own deferred cancel,
	// before FetchCI returns and drops the pull's subscription. nats.go counts each message it reads
	// on client's connection, and in between the pull's status is the only one: every request of
	// the start and the durable's create had its answer by the time before is read (ciPullClient),
	// the keeper's and the subjects' first reads come only after an hour (WithKeepInterval,
	// WithStreamSubjectsRefresh), and watchPulls reads on a connection of its own. So a count above
	// before shows that FetchCI let its held margin go only once that status had come.
	if released := margins.taken(); len(released) != 1 || released[0] == before {
		t.Fatalf("FetchCI armed and let go %d margins for the quiet pull, %v (messages its connection had read then, %d before the pull); want one, let go only once the pull's status had come",
			len(released), released, before)
	}
	if expires := testwait.Next(t, "the quiet pull's request", &watch.expiries, anything[time.Duration]); expires != quietWait {
		t.Fatalf("the quiet pull asked the server for an expiry of %s, want %s", expires, quietWait)
	}
	if status := testwait.Next(t, "the status with which the server ends the quiet pull", &watch.ends, anything[string]); status != "408" {
		t.Fatalf("the server ended the quiet pull with status %s, want 408, at the end of its %s expiry", status, quietWait)
	}
	type fetched struct {
		messages []CIMessage
		err      error
	}
	done := make(chan fetched, 1)
	ctx, expiry := rowWait(t), testwait.UntilGiveUp(t)
	go func() {
		messages, err := client.FetchCI(ctx, ciPullTestDurable, 100, expiry)
		done <- fetched{messages, err}
	}()
	seqs := publishCIRuns(t, client, 1)
	got := testwait.Receive(t, "the pull of up to 100 beside one delivery", done)
	if got.err != nil || len(got.messages) != 1 || got.messages[0].StreamSeq != seqs[0] {
		t.Fatalf("a pull of up to 100 beside one delivery = %d messages, %v; want the one at %d, before the pull's expiry at the give-up",
			len(got.messages), got.err, seqs[0])
	}
}
