package bus_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// A receipt the store refuses at its message or byte limit under DiscardNew is named
// ErrControllerFeedReceiptsFull, with the server's refusal kept inside. A receipt already stored
// still answers nil on a full store, and a write that fails for another reason is not named full.
func TestAReceiptTheFullStoreRefusesIsNamedErrControllerFeedReceiptsFull(t *testing.T) {
	t.Parallel()
	receipt := bus.ControllerFeedReceipt{Recipient: "ses_receipt_holder", StreamID: "stream", Sequence: 1}
	feed := func(event int64) bus.ControllerFeedID {
		return bus.ControllerFeedID{Role: "legion-tt-controller", Project: "TT", EventID: event, IssuedAt: 1, Digest: strings.Repeat("0", 64)}
	}
	connect := func(t *testing.T) *bus.Client {
		t.Helper()
		_, uri := testnats.Start(t)
		client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		return client
	}
	provision := func(t *testing.T, client *bus.Client, limit func(*nats.StreamConfig)) {
		t.Helper()
		config := nats.StreamConfig{Name: topology.ControllerFeedReceiptsStream, Subjects: []string{topology.ControllerFeedReceiptSubjects},
			MaxMsgsPerSubject: 1, Storage: nats.FileStorage, Replicas: 1, Discard: nats.DiscardNew}
		limit(&config)
		if _, err := client.JS().AddStream(&config); err != nil {
			t.Fatalf("provision the receipt store: %v", err)
		}
	}
	requireFull := func(t *testing.T, err error, description string) {
		t.Helper()
		var refusal *nats.APIError
		if !errors.Is(err, bus.ErrControllerFeedReceiptsFull) || !errors.As(err, &refusal) || refusal.ErrorCode != 10077 || refusal.Description != description {
			t.Fatalf("the write answered %v, want ErrControllerFeedReceiptsFull around the server's 10077 %q", err, description)
		}
	}
	t.Run("at the message limit, where a receipt already stored still answers nil", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		client := connect(t)
		provision(t, client, func(config *nats.StreamConfig) { config.MaxMsgs = 1 })
		if err := client.StoreControllerFeedReceipt(ctx, feed(1), receipt); err != nil {
			t.Fatalf("store the first receipt: %v", err)
		}
		requireFull(t, client.StoreControllerFeedReceipt(ctx, feed(2), receipt), "maximum messages exceeded")
		if err := client.StoreControllerFeedReceipt(ctx, feed(1), receipt); err != nil {
			t.Fatalf("the retry of a stored receipt on the full store answered %v, want nil", err)
		}
	})
	t.Run("at the byte limit", func(t *testing.T) {
		t.Parallel()
		client := connect(t)
		provision(t, client, func(config *nats.StreamConfig) { config.MaxBytes = 16 << 10 })
		testnats.FillStream(t, client.JS(), topology.ControllerFeedReceiptsStream, topology.ControllerFeedReceiptPrefix+"fill")
		requireFull(t, client.StoreControllerFeedReceipt(testwait.Context(t), feed(1), receipt), "maximum bytes exceeded")
	})
	t.Run("control: a write no receipt store answers is not named full", func(t *testing.T) {
		t.Parallel()
		client := connect(t)
		if err := client.StoreControllerFeedReceipt(testwait.Context(t), feed(1), receipt); err == nil || errors.Is(err, bus.ErrControllerFeedReceiptsFull) {
			t.Fatalf("a write with no receipt store answered %v, want an error not named full", err)
		}
	})
}

// A receipt write with no receipt store answers an error that carries the server's
// nats.ErrStreamNotFound, so the listener can tell a missing store from a write the store refused. A
// write that the store refuses for another reason (here its message size limit) carries neither
// that nor ErrControllerFeedReceiptsFull.
func TestAReceiptWriteWithNoReceiptStoreSaysTheStreamIsNotFound(t *testing.T) {
	t.Parallel()
	receipt := bus.ControllerFeedReceipt{Recipient: "ses_receipt_holder", StreamID: "stream", Sequence: 1}
	feed := bus.ControllerFeedID{Role: "legion-tt-controller", Project: "TT", EventID: 1, IssuedAt: 1, Digest: strings.Repeat("0", 64)}
	connect := func(t *testing.T) *bus.Client {
		t.Helper()
		_, uri := testnats.Start(t)
		client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		return client
	}
	t.Run("no receipt store", func(t *testing.T) {
		t.Parallel()
		client := connect(t)
		err := client.StoreControllerFeedReceipt(testwait.Context(t), feed, receipt)
		if !errors.Is(err, nats.ErrStreamNotFound) || errors.Is(err, bus.ErrControllerFeedReceiptsFull) {
			t.Fatalf("a write with no receipt store answered %v, want the server's stream not found and not a full store", err)
		}
	})
	t.Run("control: a store that refuses the write for another reason", func(t *testing.T) {
		t.Parallel()
		client := connect(t)
		if _, err := client.JS().AddStream(&nats.StreamConfig{Name: topology.ControllerFeedReceiptsStream, Subjects: []string{topology.ControllerFeedReceiptSubjects},
			MaxMsgsPerSubject: 1, Storage: nats.FileStorage, Replicas: 1, MaxMsgSize: 1}); err != nil {
			t.Fatalf("provision the receipt store: %v", err)
		}
		err := client.StoreControllerFeedReceipt(testwait.Context(t), feed, receipt)
		var refusal *nats.APIError
		if !errors.As(err, &refusal) || errors.Is(err, nats.ErrStreamNotFound) || errors.Is(err, bus.ErrControllerFeedReceiptsFull) {
			t.Fatalf("a write the store refused as too large answered %v, want the store's refusal, named neither a missing nor a full store", err)
		}
	})
}
