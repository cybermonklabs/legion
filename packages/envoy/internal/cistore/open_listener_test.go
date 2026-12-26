package cistore_test

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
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
