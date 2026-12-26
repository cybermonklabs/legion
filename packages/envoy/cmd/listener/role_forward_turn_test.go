package main

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

func TestProtectedRoleForwarderPreservesHolderOrder(t *testing.T) {
	harness := newListenerDeliveryHarness(t)
	cfg := harness.config
	cfg.roleTurns = &roleturn.Runner{
		Mailbox:   listenerRoleMailbox{client: harness.client},
		Writer:    "ordered-forwarder",
		Duration:  3 * time.Second,
		ReadLease: func(context.Context, string) (*rolelease.Lease, error) { return nil, nil },
	}
	var mu sync.Mutex
	var got []string
	cfg.forwardRole = func(ctx context.Context, _ string, item contracts.Envelope, _ string, _ time.Duration, _ bus.Keep) (func() (bus.StoredAck, error), error) {
		if step, _ := ctx.Value(rolePayloadStepKey{}).(*rolePayloadStep); step == nil {
			return nil, fmt.Errorf("forward has no protected turn")
		}
		mu.Lock()
		got = append(got, item.DedupeKey)
		mu.Unlock()
		return func() (bus.StoredAck, error) { return bus.StoredAck{Sequence: 1}, nil }, nil
	}
	f := newRoleForwarder(cfg)
	const count = 8
	want := make([]string, 0, count)
	for i := range count {
		key := fmt.Sprintf("ordered-%d", i)
		item := listenerTestEnvelope("notifications.role.INFRA.ordered", key)
		want = append(want, "envoy.role.forward."+key)
		f.enqueue(roleForward{item: item, sessionID: "ses_ordered_holder"})
	}
	if !f.wait(testwait.Context(t)) {
		t.Fatal("protected forwards did not finish")
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(got, want) {
		t.Fatalf("protected forward order = %v, want %v", got, want)
	}
}
