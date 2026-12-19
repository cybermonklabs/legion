package bus

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

// ciPullTestDurable is the pull durable these rows make on the CI events stream, filtered to
// check_run as Dispatch's durable filters each of its kinds.
const ciPullTestDurable = "ci-pull-test"

// ciPullClient is a client on the test's own server with topology.CIEventsStream on it at one copy,
// and, when withDurable, ciPullTestDurable on it: explicit acknowledgement, an ack wait of a
// minute, so no row reads a redelivery it did not ask for.
func ciPullClient(t *testing.T, withDurable bool) *Client {
	t.Helper()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			config := store.Config()
			config.Replicas, config.MaxBytes = 1, 1<<20
			if _, err := client.JS().AddStream(&config); err != nil {
				t.Fatalf("make %s: %v", topology.CIEventsStream, err)
			}
		}
	}
	if withDurable {
		if _, err := client.JS().AddConsumer(topology.CIEventsStream, &nats.ConsumerConfig{
			Durable: ciPullTestDurable, AckPolicy: nats.AckExplicitPolicy, AckWait: time.Minute,
			FilterSubject: "notifications.ci.*.*.check_run", MaxDeliver: -1,
		}); err != nil {
			t.Fatalf("make %s: %v", ciPullTestDurable, err)
		}
	}
	return client
}

// publishCIRuns publishes n check_run envelopes on the CI lane, each under its own delivery.
func publishCIRuns(t *testing.T, client *Client, n int) {
	t.Helper()
	for i := range n {
		item := contracts.Envelope{
			EventID: fmt.Sprintf("event-%d", i), Source: "github", SourceEventID: fmt.Sprintf("delivery-%d", i),
			Topic: "notifications.ci.octo-org.octo-repo.check_run", DedupeKey: fmt.Sprintf("github.delivery-%d", i),
			IssuedAt: 1, PayloadSummary: "check_run completed", Payload: `{"action":"completed"}`, TraceID: "trace",
		}
		if _, err := client.PublishCI(rowWait(t), item); err != nil {
			t.Fatalf("publish check run %d: %v", i, err)
		}
	}
}

// A durable the server does not hold reads as absent, with no error: Dispatch's intake waits for the
// webhook listener to create it.
func TestACIConsumerInfoOfAnAbsentDurableReadsNotExisting(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, false)
	state, err := client.CIConsumerInfo(rowWait(t), ciPullTestDurable)
	if err != nil || state.Exists {
		t.Fatalf("CIConsumerInfo of a durable the server does not hold = %+v, %v; want not existing and no error", state, err)
	}
}

// A pull delivers each message with its subject, its stored envelope, its stream sequence, its publish
// time and its delivery count; a handed-back message comes again counted twice; and the consumer's
// info reads the pending count, the delivered sequence and the acknowledgement floor that follow.
func TestACIPullDeliversEachMessageWithItsMetadataAndItsAcknowledgementMovesTheFloor(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, true)
	publishCIRuns(t, client, 3)
	state, err := client.CIConsumerInfo(rowWait(t), ciPullTestDurable)
	if err != nil || !state.Exists || state.NumPending != 3 || state.DeliveredStreamSeq != 0 {
		t.Fatalf("the durable before any pull = %+v, %v; want existing, 3 pending, nothing delivered", state, err)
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
		if msg.Subject != "notifications.ci.octo-org.octo-repo.check_run" || msg.StreamSeq != uint64(i+1) || msg.NumDelivered != 1 || msg.Published.IsZero() {
			t.Errorf("message %d = subject %q, sequence %d, delivered %d times, published %s; want check_run's subject, sequence %d, once, a publish time",
				i, msg.Subject, msg.StreamSeq, msg.NumDelivered, msg.Published, i+1)
		}
	}
	if err := first[0].Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	if err := first[1].Nak(); err != nil {
		t.Fatalf("nak: %v", err)
	}
	// The server may deliver sequence 3 before the redelivery of 2, and in pulls of their own.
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
	if len(delivered) != 2 || delivered[2] != 2 || delivered[3] != 1 {
		t.Fatalf("the pulls after a nak delivered %v (sequence to delivery count), want sequence 2 delivered twice and 3 once", delivered)
	}
	// An acknowledgement is a publish the server takes in order with the next request on the same
	// connection, so the info after a flush reads every one of them.
	if err := client.Connection().Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	state, err = client.CIConsumerInfo(rowWait(t), ciPullTestDurable)
	if err != nil || state.NumPending != 0 || state.NumAckPending != 0 || state.AckFloorStreamSeq != 3 || state.DeliveredStreamSeq != 3 {
		t.Fatalf("the durable after every ack = %+v, %v; want nothing pending, floor and delivered at 3", state, err)
	}
	began := time.Now()
	empty, err := client.FetchCI(rowWait(t), ciPullTestDurable, 10, 200*time.Millisecond)
	if err != nil || len(empty) != 0 || time.Since(began) > 200*time.Millisecond+ciPullMargin {
		t.Fatalf("a pull of a durable with nothing pending = %d messages, %v after %s; want none, no error, within its wait and margin",
			len(empty), err, time.Since(began))
	}
}
