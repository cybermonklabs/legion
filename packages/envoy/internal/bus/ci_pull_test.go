package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testforeigndelivery"
)

const ciPullTestDurable = "ci-pull-test"

const ciPullTestFilter = "notifications.github.*.*.ci.check_run.>"

const ciPullTestSubject = "notifications.github.octo-org.octo-repo.ci.check_run.completed"

// ciPullTestAckWait is ciPullTestDurable's ack wait, past every row's give-up, so no row reads a
// redelivery it did not ask for, however long a loaded runner takes between a pull and its ack.
const ciPullTestAckWait = time.Hour

func ciPullClient(t *testing.T, withDurable bool, options ...ConnectOption) *Client {
	t.Helper()
	client, _ := ciPullClientWithMargins(t, withDurable, options...)
	return client
}

func ciPullClientWithMargins(t *testing.T, withDurable bool, options ...ConnectOption) (*Client, *pullMargins) {
	t.Helper()
	held := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	margins := &pullMargins{Fake: held}
	// The bus's ten-second request wait, its 36 s start guard, PublishBound's five seconds and
	// FetchCI's wait past a pull's expiry are margins a loaded runner can pass, so each waits until
	// the give-up: the requests and the start's guard by answered, the rest on the held clock. On it
	// the start also arms each read's limit (WithClock, limitedRead), so no read of the start is
	// given up and sent again: each has had its answer (Bounded) when the client is returned.
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, append(options, WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour),
		WithClock(held), WithPublishAcknowledgementClock(held), WithPullClock(margins))...)...)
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

type pullMargins struct {
	*clocktest.Fake
	conn   func() *nats.Conn
	mu     sync.Mutex
	counts []uint64
}

func (m *pullMargins) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	bounded, cancel := m.Fake.WithTimeout(ctx, d)
	conn := m.conn()
	return bounded, func() {
		read := conn.Stats().InMsgs
		m.mu.Lock()
		m.counts = append(m.counts, read)
		m.mu.Unlock()
		cancel()
	}
}

func (m *pullMargins) released() []uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.counts)
}

func publishCIRuns(t *testing.T, client *Client, n int) []uint64 {
	t.Helper()
	var seqs []uint64
	for i := range n {
		seqs = append(seqs, publishCIRun(t, client, i))
	}
	return seqs
}

func publishCIRun(t *testing.T, client *Client, i int) uint64 {
	t.Helper()
	item := contracts.Envelope{
		EventID: fmt.Sprintf("event-%d", i), Source: "github", SourceEventID: fmt.Sprintf("delivery-%d", i),
		Topic: ciPullTestSubject, DedupeKey: fmt.Sprintf("github.delivery-%d", i),
		IssuedAt: 1, PayloadSummary: "check_run completed", Payload: `{"action":"completed"}`, TraceID: "trace",
	}
	ack, err := client.PublishAckWithin(rowWait(t), item)
	if err != nil {
		t.Fatalf("publish check run %d: %v", i, err)
	}
	return ack.Sequence
}

type pullWatch struct {
	expiries testwait.Stream[time.Duration]
	ends     testwait.Stream[string]
}

func watchPulls(t *testing.T, client *Client) *pullWatch {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	watch := new(pullWatch)
	requests := consumerAPI("MSG.NEXT", ciPullTestDurable)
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
	inboxes := replyInboxPrefix(client) + ">"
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

func TestACIPullDeliversEachMessageWithItsMetadataAndItsAcknowledgementMovesTheFloor(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, true)
	seqs := publishCIRuns(t, client, 3)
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
	testwait.Until(t, fmt.Sprintf("the durable to count every ack: nothing pending, floor and delivered at %d", seqs[2]), func() (CIConsumerState, bool) {
		state, err := client.CIConsumerInfo(rowWait(t), ciPullTestDurable)
		if err != nil {
			t.Fatalf("read the info of %s: %v", ciPullTestDurable, err)
		}
		return state, state.NumPending == 0 && state.NumAckPending == 0 && state.AckFloorStreamSeq == seqs[2] && state.DeliveredStreamSeq == seqs[2]
	})
	empty, err := client.FetchCI(rowWait(t), ciPullTestDurable, 10, 200*time.Millisecond)
	if err != nil || len(empty) != 0 {
		t.Fatalf("a pull of a durable with nothing pending = %d messages, %v; want none and no error", len(empty), err)
	}
}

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
	// before is read ahead of the pull's request, and each release is recorded in FetchCI's own
	// deferred cancel, before FetchCI returns and drops the pull's subscription. nats.go counts each
	// message it reads on client's connection, and in between the pull's status is the only one:
	// every request of the start and the durable's create had its answer by the time before is read
	// (ciPullClientWithMargins), the keeper's and the subjects' first reads come only after an hour
	// (WithKeepInterval, WithStreamSubjectsRefresh), and watchPulls reads on a connection of its own.
	if released := margins.released(); len(released) != 1 || released[0] != before+1 {
		t.Fatalf("FetchCI armed and released %d margins for the quiet pull, %v (messages its connection had read at each release, %d before the pull); want one, released once the pull's status, and only it, had come",
			len(released), released, before)
	}
	if expires := testwait.Next(t, "the quiet pull's request", &watch.expiries, anything[time.Duration]); expires != quietWait {
		t.Fatalf("the quiet pull asked the server for an expiry of %s, want %s", expires, quietWait)
	}
	if status := testwait.Next(t, "the status with which the server ends the quiet pull", &watch.ends, anything[string]); status != "408" {
		t.Fatalf("the server ended the quiet pull with status %s, want 408, at the end of its %s expiry", status, quietWait)
	}
	done := fetchBeside(t, client, 100)
	seqs := publishCIRuns(t, client, 1)
	got := testwait.Receive(t, "the pull of up to 100 beside one delivery", done)
	if got.err != nil || len(got.messages) != 1 || got.messages[0].StreamSeq != seqs[0] {
		t.Fatalf("a pull of up to 100 beside one delivery = %d messages, %v; want the one at %d, before the pull's expiry at the give-up",
			len(got.messages), got.err, seqs[0])
	}
}

func addPullConsumer(t *testing.T, client *Client, durable string, from nats.DeliverPolicy) {
	t.Helper()
	if _, err := client.JS().AddConsumer(Stream, &nats.ConsumerConfig{
		Durable: durable, AckPolicy: nats.AckExplicitPolicy, AckWait: ciPullTestAckWait, FilterSubject: ciPullTestFilter, DeliverPolicy: from,
	}); err != nil {
		t.Fatalf("make %s: %v", durable, err)
	}
}

type fetched struct {
	messages []CIMessage
	err      error
}

func fetchBeside(t *testing.T, client *Client, most int) <-chan fetched {
	t.Helper()
	answer := make(chan fetched, 1)
	ctx, wait := rowWait(t), testwait.UntilGiveUp(t)
	go func() {
		messages, err := client.FetchCI(ctx, ciPullTestDurable, most, wait)
		answer <- fetched{messages, err}
	}()
	return answer
}

func requireOwn(t *testing.T, got fetched, own uint64) {
	t.Helper()
	if got.err != nil || len(got.messages) != 1 || got.messages[0].StreamSeq != own {
		t.Fatalf("a pull of 1 = %+v, %v; want the durable's own message %d", got.messages, got.err, own)
	}
	if err := got.messages[0].Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
}

func fetchPastAnothers(t *testing.T, client *Client, watcher *nats.Conn, other string, nth int) *testforeigndelivery.Handed {
	t.Helper()
	handed := testforeigndelivery.OnNextPull(t, watcher, Stream, ciPullTestDurable, other)
	answer := fetchBeside(t, client, 1)
	handed.Await(t)
	own := publishCIRun(t, client, nth)
	requireOwn(t, testwait.Receive(t, "the pull's answer", answer), own)
	handed.RequireLeft(t)
	return handed
}

func TestANotificationPullReturnsItsOwnSettlementAfterForeignDelivery(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, false)
	const other, reader = "ci-pull-other", "ci-wait-reader"
	addPullConsumer(t, client, other, nats.DeliverAllPolicy)
	publishCIRun(t, client, 1)

	const subject = "notifications.github.octo-org.octo-repo.pr.42.checks"
	const payload = `{"kind":"checks","repo":"octo-org/octo-repo","number":"42","sha":"1234567890abcdef1234567890abcdef12345678","check_runs":[{"name":"test","id":12,"conclusion":"success"}]}`
	ctx := rowWait(t)
	pull, err := client.CreateNotificationPull(ctx, jetstream.ConsumerConfig{
		Name: reader, FilterSubject: subject, DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy: jetstream.AckNonePolicy, MemoryStorage: true, InactiveThreshold: time.Minute,
	})
	if err != nil {
		t.Fatalf("create the notification consumer: %v", err)
	}
	if err := pull.CheckInfo(ctx); err != nil {
		t.Fatalf("read the notification consumer: %v", err)
	}
	watcher := testnats.Connect(t, testnats.URL(t))
	handed := testforeigndelivery.OthersOnNextPull(t, watcher, Stream, reader, other)
	type answer struct {
		msg *nats.Msg
		err error
	}
	replies := make(chan answer, 1)
	expires := testwait.UntilGiveUp(t)
	go func() {
		msg, err := pull.Next(ctx, expires)
		replies <- answer{msg, err}
	}()
	handed.Await(t)
	ack, err := client.PublishAckWithin(ctx, contracts.Envelope{
		EventID: "evt-check-settlement", Source: "github", SourceEventID: "check-settlement",
		Topic: subject, DedupeKey: "github.check-settlement", IssuedAt: 1,
		PayloadSummary: "checks settled", Payload: payload, TraceID: "trace",
	})
	if err != nil {
		t.Fatalf("publish the settlement: %v", err)
	}
	reply := testwait.Receive(t, "the notification pull to return its own settlement", replies)
	if reply.err != nil {
		t.Fatalf("notification pull: %v", reply.err)
	}
	meta, err := reply.msg.Metadata()
	if err != nil || meta.Consumer != reader || meta.Sequence.Stream != ack.Sequence {
		t.Fatalf("notification pull returned metadata %+v (%v), want %s at stream sequence %d", meta, err, reader, ack.Sequence)
	}
	var event contracts.Envelope
	if err := json.Unmarshal(reply.msg.Data, &event); err != nil || event.Payload != payload {
		t.Fatalf("notification pull returned payload %q (%v), want %q", event.Payload, err, payload)
	}
}

func TestACIPullLeavesWhatAnotherConsumerDelivered(t *testing.T) {
	t.Parallel()
	var log logtest.Buffer
	client := ciPullClient(t, false, WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
	addPullConsumer(t, client, "ci-pull-other", nats.DeliverAllPolicy)
	addPullConsumer(t, client, "ci-pull-third", nats.DeliverAllPolicy)
	publishCIRuns(t, client, 1)
	addPullConsumer(t, client, ciPullTestDurable, nats.DeliverNewPolicy)
	watcher := testnats.Connect(t, testnats.URL(t))
	first := fetchPastAnothers(t, client, watcher, "ci-pull-other", 1)
	fetchPastAnothers(t, client, watcher, "ci-pull-third", 2)
	first.RequireOneLine(t, log.String())
}

func requireNothingOn(t *testing.T, client *Client, subject string) func() {
	t.Helper()
	conn := client.ConnectedConn()
	sub, err := conn.SubscribeSync(subject)
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := conn.FlushWithContext(rowWait(t)); err != nil {
			t.Error(err)
		}
		if arrived, _, err := sub.Pending(); err != nil || arrived != 0 {
			t.Errorf("%d messages arrived on %s, %v; want none", arrived, subject, err)
		}
	}
}

func TestACIPullTakesNoStoredMessageForAnAnswerOfTheServer(t *testing.T) {
	t.Parallel()
	const stalled = "ci.pull.stalled"
	for _, row := range []struct {
		name   string
		header nats.Header
	}{
		{"503", nats.Header{"Status": {"503"}}},
		{"a stalled heartbeat", nats.Header{"Status": {"100"}, "Description": {"Idle Heartbeat"}, "Nats-Consumer-Stalled": {stalled}}},
	} {
		store := func(t *testing.T, client *Client) uint64 {
			t.Helper()
			stored, err := client.JS().PublishMsg(&nats.Msg{Subject: ciPullTestSubject, Header: row.header})
			if err != nil {
				t.Fatalf("publish: %v", err)
			}
			return stored.Sequence
		}
		t.Run(row.name+", the durable's own", func(t *testing.T) {
			t.Parallel()
			client := ciPullClient(t, true)
			defer requireNothingOn(t, client, stalled)()
			for _, own := range []uint64{store(t, client), publishCIRun(t, client, 1)} {
				requireOwn(t, testwait.Receive(t, "the pull's answer", fetchBeside(t, client, 1)), own)
			}
			testwait.Until(t, "both messages to be confirmed", func() (CIConsumerState, bool) {
				info, err := client.CIConsumerInfo(rowWait(t), ciPullTestDurable)
				return info, err == nil && info.NumPending == 0 && info.NumAckPending == 0
			})
		})
		t.Run(row.name+", another consumer's", func(t *testing.T) {
			t.Parallel()
			client := ciPullClient(t, false)
			defer requireNothingOn(t, client, stalled)()
			addPullConsumer(t, client, "ci-pull-other", nats.DeliverAllPolicy)
			store(t, client)
			addPullConsumer(t, client, ciPullTestDurable, nats.DeliverNewPolicy)
			fetchPastAnothers(t, client, testnats.Connect(t, testnats.URL(t)), "ci-pull-other", 1)
		})
	}
}

// While one message is in flight and another waits, more pulls can wait than messages. The server
// refuses a no_wait pull then at once.
func TestAPullForOneMessageWaitsBesideThePullsOfOthers(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, false)
	if _, err := client.JS().AddConsumer(Stream, &nats.ConsumerConfig{
		Durable: ciPullTestDurable, AckPolicy: nats.AckExplicitPolicy, AckWait: ciPullTestAckWait,
		FilterSubject: ciPullTestFilter, MaxAckPending: 1,
	}); err != nil {
		t.Fatalf("make %s: %v", ciPullTestDurable, err)
	}
	publishCIRuns(t, client, 2)
	if held, err := client.FetchCI(rowWait(t), ciPullTestDurable, 1, testwait.UntilGiveUp(t)); err != nil || len(held) != 1 {
		t.Fatalf("the pull of the message in flight = %+v, %v; want one message", held, err)
	}
	conn := client.Connection()
	others := conn.NewInbox()
	if _, err := conn.SubscribeSync(others); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+Stream+"."+ciPullTestDurable, others, []byte(`{"batch":1,"expires":3600000000000}`)); err != nil {
			t.Fatal(err)
		}
	}
	read := fetchBeside(t, client, 1)
	testwait.Until(t, "the pull to wait beside the two others", func() (int, bool) {
		select {
		case got := <-read:
			t.Fatalf("the pull ended beside two waiting pulls: %+v, %v", got.messages, got.err)
		default:
		}
		info, err := client.JS().ConsumerInfo(Stream, ciPullTestDurable)
		if err != nil {
			t.Fatal(err)
		}
		return info.NumWaiting, info.NumWaiting == 3
	})
}

func TestTheServerEndsACIPullBeforeItsContextDoes(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, true)
	watch := watchPulls(t, client)
	publishCIRuns(t, client, 1)
	const left = 10 * time.Second
	ctx, cancel := context.WithTimeout(rowWait(t), left)
	defer cancel()
	if got, err := client.FetchCI(ctx, ciPullTestDurable, 1, time.Hour); err != nil || len(got) != 1 {
		t.Fatalf("a pull of 1 = %+v, %v; want one message", got, err)
	}
	if asked := testwait.Next(t, "the pull's request", &watch.expiries, anything[time.Duration]); asked > left-pullMargin || asked < left/2 {
		t.Fatalf("under a context that ends in %s the pull asks the server for %s, want %s less", left, asked, pullMargin)
	}
}

func TestACIPullAnswersWhatEndedIt(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, true)
	if got, err := client.FetchCI(rowWait(t), "ci-pull-absent", 1, testwait.UntilGiveUp(t)); !errors.Is(err, nats.ErrNoResponders) || len(got) != 0 {
		t.Errorf("a pull of an absent durable = %+v, %v; want %v, the server's 503", got, err, nats.ErrNoResponders)
	}
	watch := watchPulls(t, client)
	ended := fetchBeside(t, client, 1)
	testwait.Next(t, "the quiet pull's request", &watch.expiries, anything[time.Duration])
	client.Connection().Close()
	if got := testwait.Receive(t, "the pull to end with its connection", ended); !errors.Is(got.err, nats.ErrConnectionClosed) {
		t.Errorf("a pull whose connection closed = %v, want %v", got.err, nats.ErrConnectionClosed)
	}
}

func TestTwoDurablesOnTwoStreamsAreReadThroughOneClient(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, true)
	const copies, copied = "CI_PULL_COPIES", "ci.pull.copies"
	if _, err := client.JS().AddStream(&nats.StreamConfig{Name: copies, Subjects: []string{copied}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("make %s: %v", copies, err)
	}
	if _, err := client.JS().AddConsumer(copies, &nats.ConsumerConfig{Durable: ciPullTestDurable, AckPolicy: nats.AckExplicitPolicy}); err != nil {
		t.Fatalf("make %s on %s: %v", ciPullTestDurable, copies, err)
	}
	seqs := publishCIRuns(t, client, 2)
	if _, err := client.JS().Publish(copied, []byte("copy")); err != nil {
		t.Fatalf("publish on %s: %v", copies, err)
	}
	for _, pull := range []struct {
		stream, subject string
		seq             uint64
	}{{Stream, ciPullTestSubject, seqs[0]}, {copies, copied, 1}, {Stream, ciPullTestSubject, seqs[1]}} {
		got, err := client.FetchCIFrom(rowWait(t), pull.stream, ciPullTestDurable, 1, testwait.UntilGiveUp(t))
		if err != nil || len(got) != 1 || got[0].Subject != pull.subject || got[0].StreamSeq != pull.seq {
			t.Fatalf("a pull of %s on %s = %+v, %v; want its message %d on %s", ciPullTestDurable, pull.stream, got, err, pull.seq, pull.subject)
		}
	}
}

func TestAnEndedContextSendsNoCIPull(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, true)
	conn := client.ConnectedConn()
	pulls, err := conn.SubscribeSync("$JS.API.CONSUMER.MSG.NEXT.>")
	if err != nil {
		t.Fatal(err)
	}
	ended, cancel := context.WithCancel(rowWait(t))
	cancel()
	for _, ctx := range []context.Context{ended, rowWait(t)} {
		if _, err := client.FetchCI(ctx, ciPullTestDurable, 1, time.Millisecond); !errors.Is(err, ctx.Err()) {
			t.Fatalf("a pull whose context's error is %v = %v", ctx.Err(), err)
		}
	}
	if err := conn.FlushWithContext(rowWait(t)); err != nil {
		t.Fatal(err)
	}
	if sent, _, err := pulls.Pending(); err != nil || sent != 1 {
		t.Fatalf("a pull under a cancelled context and one under a standing one sent %d requests, %v; want the second alone", sent, err)
	}
}

func replyInboxPrefix(c *Client) string {
	if prefix := c.Connection().Opts.InboxPrefix; prefix != "" {
		return prefix + "."
	}
	return nats.InboxPrefix
}

func TestANotificationPullWhoseNextTheServerRefusesEndsBeforeItsExpiry(t *testing.T) {
	t.Parallel()
	const expires = 8 * time.Second
	grant := testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}, Deny: []string{"$JS.API.CONSUMER.MSG.NEXT.>"}},
		Subscribe: testnats.GrantRules{Allow: []string{">"}},
	}
	client, err := ConnectOwningStream([]string{testnats.StartGrantedAnonymously(t, grant).URL()})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx, cancel := context.WithTimeout(t.Context(), expires+10*time.Second)
	defer cancel()
	pull, err := client.CreateNotificationPull(ctx, jetstream.ConsumerConfig{
		Name: "ci-pull-refused-next", FilterSubject: "notifications.github.octo-org.octo-repo.pr.42.checks",
		DeliverPolicy: jetstream.DeliverAllPolicy, AckPolicy: jetstream.AckNonePolicy, MemoryStorage: true, InactiveThreshold: time.Minute,
	})
	if err != nil {
		t.Fatalf("create the notification consumer: %v", err)
	}
	began := time.Now()
	_, err = pull.Next(ctx, expires)
	took := time.Since(began)
	if !errors.Is(err, ErrPublishDenied) && !errors.Is(err, ErrPublishUncertain) {
		t.Fatalf("a pull whose MSG.NEXT the server refuses ended after %s with %v, want the refusal", took, err)
	}
	if took >= expires/2 {
		t.Fatalf("a pull whose MSG.NEXT the server refuses ended after %s, want its refusal well before the pull's %s expiry", took, expires)
	}
}

func TestANotificationPullCreateTheGrantRefusesIsDenied(t *testing.T) {
	t.Parallel()
	const name = "ci-pull-refused-create"
	subject := consumerAPI("CREATE", name)
	grant := testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}, Deny: []string{subject}},
		Subscribe: testnats.GrantRules{Allow: []string{">"}},
	}
	client, err := ConnectOwningStream([]string{testnats.StartGrantedAnonymously(t, grant).URL()})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	_, err = client.CreateNotificationPull(testwait.Context(t), jetstream.ConsumerConfig{
		Name: name, FilterSubject: "notifications.github.octo-org.octo-repo.pr.42.checks",
		DeliverPolicy: jetstream.DeliverAllPolicy, AckPolicy: jetstream.AckNonePolicy, MemoryStorage: true, InactiveThreshold: time.Minute,
	})
	if !errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrPublishUncertain) {
		t.Fatalf("the create of a notification consumer the grant refuses = %v, want ErrPublishDenied from its repeat on a connection of its own, and not ErrPublishUncertain", err)
	}
	if want := `Permissions Violation for Publish to "` + subject + `"`; !strings.Contains(err.Error(), want) {
		t.Fatalf("the refused create = %v, want it to name %q", err, want)
	}
}

func TestANotificationReplyQueuedWhenItsSendEndedIsRead(t *testing.T) {
	t.Parallel()
	for _, heartbeat := range []time.Duration{0, time.Hour} {
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(errors.New("the send's context ended"))
		replies := &notificationReplies{arrived: make(chan *nats.Msg, 2), kept: func(*nats.Msg) bool { return true }}
		replies.arrived <- &nats.Msg{Subject: ciPullTestSubject, Header: nats.Header{"Status": {pullStatusHeartbeat}}}
		replies.arrived <- &nats.Msg{Subject: ciPullTestSubject, Data: []byte("notification")}
		msg, err := nextNotificationReply(ctx, replies, heartbeat)
		if err != nil || msg == nil || string(msg.Data) != "notification" {
			t.Fatalf("a notification reply queued behind a heartbeat when its send's context ended (heartbeat %s) was read as %v, %v, want the queued notification", heartbeat, msg, err)
		}
	}
}
