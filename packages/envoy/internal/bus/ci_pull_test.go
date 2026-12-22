package bus

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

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
// for.
func ciPullClient(t *testing.T, withDurable bool) *Client {
	t.Helper()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))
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
	first, err := client.FetchCI(rowWait(t), ciPullTestDurable, 2, 5*time.Second)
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
	// The server may deliver the third before the redelivery of the second, and in pulls of their own.
	delivered := map[uint64]uint64{}
	for range 5 {
		if len(delivered) == 2 {
			break
		}
		second, err := client.FetchCI(rowWait(t), ciPullTestDurable, 10, time.Second)
		if err != nil {
			t.Fatalf("the pull after a nak: %v", err)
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
	if err := client.Connection().Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	state, err = client.CIConsumerInfo(rowWait(t), ciPullTestDurable)
	if err != nil || state.NumPending != 0 || state.NumAckPending != 0 || state.AckFloorStreamSeq != seqs[2] || state.DeliveredStreamSeq != seqs[2] {
		t.Fatalf("the durable after every ack = %+v, %v; want nothing pending, floor and delivered at %d", state, err, seqs[2])
	}
	began := time.Now()
	empty, err := client.FetchCI(rowWait(t), ciPullTestDurable, 10, 200*time.Millisecond)
	if err != nil || len(empty) != 0 || time.Since(began) > 200*time.Millisecond+ciPullMargin {
		t.Fatalf("a pull of a durable with nothing pending = %d messages, %v after %s; want none, no error, within its wait and margin",
			len(empty), err, time.Since(began))
	}
}

// A pull returns as soon as a message is there, not at its expiry: one delivery, published beside a
// pull of up to 100 that may wait 5 seconds, comes back within a second, so the intake applies a lone
// CI delivery at once. A pull of a durable with nothing pending still waits out its expiry and
// returns none, so an idle intake does not spin. Mutant: the pull without no_wait (the lone delivery
// waits for the expiry; fails).
func TestAPullReturnsOnceAMessageIsThereAndAQuietPullWaitsOutItsExpiry(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, true)
	const quietWait = 300 * time.Millisecond
	began := time.Now()
	quiet, err := client.FetchCI(rowWait(t), ciPullTestDurable, 100, quietWait)
	if took := time.Since(began); err != nil || len(quiet) != 0 || took < quietWait-50*time.Millisecond || took > quietWait+ciPullMargin {
		t.Fatalf("a pull of a durable with nothing pending = %d messages, %v after %s; want none, no error, after its %s wait",
			len(quiet), err, took, quietWait)
	}
	type fetched struct {
		messages []CIMessage
		err      error
		took     time.Duration
	}
	done := make(chan fetched, 1)
	ctx := rowWait(t)
	go func() {
		began := time.Now()
		messages, err := client.FetchCI(ctx, ciPullTestDurable, 100, 5*time.Second)
		done <- fetched{messages, err, time.Since(began)}
	}()
	seqs := publishCIRuns(t, client, 1)
	got := <-done
	if got.err != nil || len(got.messages) != 1 || got.messages[0].StreamSeq != seqs[0] || got.took > time.Second {
		t.Fatalf("a pull of up to 100 beside one delivery = %d messages, %v after %s; want the one at %d within a second, not at the pull's 5-second expiry",
			len(got.messages), got.err, got.took, seqs[0])
	}
}
