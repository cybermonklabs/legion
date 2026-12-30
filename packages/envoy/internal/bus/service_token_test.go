package bus_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// countingKeeper counts the connections that it runs beside, each until it closes.
type countingKeeper struct{ started, running atomic.Int64 }

func (k *countingKeeper) Keep(_ context.Context, nc *nats.Conn) {
	k.started.Add(1)
	k.running.Add(1)
	defer k.running.Add(-1)
	closed := nc.StatusChanged(nats.CLOSED)
	if !nc.IsClosed() {
		<-closed
	}
}

//nolint:paralleltest // it reads every goroutine of the process (callbackDispatchersIdle).
func TestADiscardedReplacementConnectionLeavesNoKeeperRunning(t *testing.T) {
	_, url := testnats.Start(t)
	keeper := &countingKeeper{}
	given := bus.WithCredential(nats.UserInfo("a-service", "a-token"), keeper)
	nc, err := bus.Dial("keeper-count", []string{url}, lookupOf(nil), given)
	require.NoError(t, err)
	testwait.Eventually(t, "the live connection's keeper to run", func() bool { return keeper.running.Load() == 1 })
	nc.Close()
	testwait.Eventually(t, "the keeper to end with its connection", func() bool { return keeper.running.Load() == 0 })

	closedConnectionIsReplacedOnce(t, func(string) []bus.ConnectOption {
		return []bus.ConnectOption{bus.WithEnvironment(lookupOf(nil)), given}
	})
	require.GreaterOrEqual(t, keeper.started.Load(), int64(3), "the client's connections ran no keeper of their own")
	testwait.Eventually(t, "every keeper to end after the discard and the client's Close", func() bool { return keeper.running.Load() == 0 })
}
