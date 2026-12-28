package cistore_test

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func openListener(t *testing.T, conn *natsgo.Conn, options ...cistore.Option) *cistore.Store {
	t.Helper()
	defaults := []cistore.Option{cistore.WithReplicas(1), cistore.WithTTL(time.Hour), cistore.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real()))}
	store, err := cistore.Open(t.Context(), bustest.Fixture(conn), logging.New("listener"), append(defaults, options...)...)
	if err != nil {
		t.Fatalf("open the listener's cistore: %v", err)
	}
	if err := store.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the listener's cache is not ready: %v", err)
	}
	return store
}
