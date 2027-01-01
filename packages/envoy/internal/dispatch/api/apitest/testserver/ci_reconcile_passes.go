//go:build testhooks

package testserver

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func HoldCIReconcileLease(t *testing.T, database *store.Store) {
	t.Helper()
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("the lease pool: %v", err)
	}
	leases, err := callers.For("CI reconcile test hold")
	if err != nil {
		t.Fatalf("reserve a caller of the lease pool: %v", err)
	}
	held := make(chan struct{})
	let := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		duty.Exclusive(t.Context(), nil, leases, delivery.CiReconcileLeaseForTest, time.Time{}, 0, func(context.Context) {
			close(held)
			<-let
		})
	}()
	testcleanup.Add(t, func() { close(let); <-done })
	<-held
}
