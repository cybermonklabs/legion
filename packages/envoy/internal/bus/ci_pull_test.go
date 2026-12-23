package bus

import (
	"encoding/json"
	"fmt"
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

// ciPullClient is a client on the test's own server that made the notification stream as the
// listener makes it (ConnectOwningStream), at one copy, and, when withDurable, ciPullTestDurable on
// it: explicit acknowledgement, an ack wait of a minute, so no row reads a redelivery it did not ask
// for. Its JetStream requests and its start's hang guard wait until the test's give-up (answered),
// and so does each stored publish, whose acknowledgement clock moves only then (movedAtTheGiveUp):
// the bus's ten-second request wait, its 36 s start guard and publishBound's five seconds on the
// wall clock are margins a loaded runner can pass.
func ciPullClient(t *testing.T, withDurable bool) *Client {
	t.Helper()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour),
		WithPublishAcknowledgementClock(movedAtTheGiveUp(t, clocktest.New(time.Now()))))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	if withDurable {
		if _, err := client.JS().AddConsumer(Stream, &nats.ConsumerConfig{
			Durable: ciPullTestDurable, AckPolicy: nats.AckExplicitPolicy, AckWait: time.Minute,
			FilterSubject: ciPullTestFilter, MaxDeliver: -1,
		}); err != nil {
			t.Fatalf("make %s: %v", ciPullTestDurable, err)
		}
	}
	return client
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

// pullEnds is the status of each pull of client's that the server ends with one (a message with a
// Status header and no body on an inbox of client's), read on a connection of its own to the test's
// server (testnats.URL, client's), subscribed to every inbox of client's: FetchCI returns none for
// such a status, and none at its own margin past the pull's expiry too. The subscription's interest
// also keeps a pull at the server after FetchCI has left it, until the server ends it.
func pullEnds(t *testing.T, client *Client) *testwait.Stream[string] {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	ends := new(testwait.Stream[string])
	inboxes := client.replyInboxPrefix() + ">"
	if _, err := conn.Subscribe(inboxes, func(msg *nats.Msg) {
		if status := msg.Header.Get("Status"); status != "" && len(msg.Data) == 0 {
			ends.Add(status)
		}
	}); err != nil {
		t.Fatalf("subscribe %s: %v", inboxes, err)
	}
	if err := conn.FlushWithContext(rowWait(t)); err != nil {
		t.Fatalf("flush the subscription to %s: %v", inboxes, err)
	}
	return ends
}

// anyEnd matches every status pullEnds reads.
func anyEnd(string) bool { return true }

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
	if state.Created != info.Created.UnixMicro() || state.Config.FilterSubject != ciPullTestFilter || state.Config.AckWait != time.Minute {
		t.Fatalf("the durable's created time and configuration = %d, %+v; want %d (microseconds) and the filter %s with a minute's ack wait",
			state.Created, state.Config, info.Created.UnixMicro(), ciPullTestFilter)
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
	ends := pullEnds(t, client)
	empty, err := client.FetchCI(rowWait(t), ciPullTestDurable, 10, 200*time.Millisecond)
	if err != nil || len(empty) != 0 {
		t.Fatalf("a pull of a durable with nothing pending = %d messages, %v; want none and no error", len(empty), err)
	}
	testwait.Next(t, "the status with which the server ends the pull of a durable with nothing pending", ends, anyEnd)
}

// A pull returns as soon as a message is there, not at its expiry: one delivery, published beside a
// pull of up to 100 whose expiry is the test's give-up, comes back before it, so the intake applies a
// lone CI delivery at once. A pull of a durable with nothing pending still waits out its expiry and
// returns none, so an idle intake does not spin: the server ends it with 408, the status of a pull
// whose expiry passed, and not with 404, its answer at once to a no_wait pull with no expiry.
// Mutant: the pull without no_wait (the lone delivery waits for the expiry; fails).
func TestAPullReturnsOnceAMessageIsThereAndAQuietPullWaitsOutItsExpiry(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, true)
	ends := pullEnds(t, client)
	const quietWait = 300 * time.Millisecond
	quiet, err := client.FetchCI(rowWait(t), ciPullTestDurable, 100, quietWait)
	if err != nil || len(quiet) != 0 {
		t.Fatalf("a pull of a durable with nothing pending = %d messages, %v; want none and no error", len(quiet), err)
	}
	if status := testwait.Next(t, "the status with which the server ends the quiet pull", ends, anyEnd); status != "408" {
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
