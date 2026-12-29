//go:build unix

package topology

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"runtime"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func topologyRequestStacks() (native, callers, slotWaiters int) {
	buffer := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buffer, true)
		if n < len(buffer) {
			buffer = buffer[:n]
			break
		}
		buffer = make([]byte, 2*len(buffer))
	}
	for _, stack := range bytes.Split(buffer, []byte("\n\n")) {
		if bytes.Contains(stack, []byte(".(*Conn).requestWithContext(")) {
			native++
		}
		if bytes.Contains(stack, []byte("topology.(*attempt).RequestWithContext(")) {
			callers++
			if bytes.Contains(stack, []byte("[select]")) && !bytes.Contains(stack, []byte("bus.Bounded[")) {
				slotWaiters++
			}
		}
	}
	return native, callers, slotWaiters
}

func TestTopologyCanceledReadsKeepOneNativeRequestDuringReconnect(t *testing.T) {
	_, server := testnats.Start(t)
	first := testnats.StartProxy(t, server)
	second := testnats.StartHandshakeHold(t, server)
	second.Hold()
	defer second.Release()
	start := time.Unix(0, 0).UTC()
	acquired, err := awaitAdmission(testwait.Context(t), clocktest.New(start), first.URL()+","+second.URL(), "",
		func(context.Context, bool) (string, error) { return "", nil }, 0, start, io.Discard,
		func(options *nats.Options) error {
			options.NoRandomize = true
			options.IgnoreDiscoveredServers = true
			return nil
		}, false)
	require.NoError(t, err)
	work, stop := context.WithCancelCause(testwait.Context(t))
	held := &attempt{conn: acquired.conn, owner: acquired.owner, work: work, cancel: stop}
	defer held.close()
	testnats.OwnConnectTimeout(t, held.conn)
	first.Cut()
	second.AwaitAttempt(t, held.conn, 0)
	for i := range 5 {
		ctx, cancel := context.WithCancel(work)
		returned := make(chan error, 1)
		go func() {
			_, err := held.RequestWithContext(ctx, "$JS.API.STREAM.INFO.slot-proof", nil)
			returned <- err
		}()
		testwait.Until(t, fmt.Sprintf("request %d to enter its bounded native call or slot wait", i+1), func() (int, bool) {
			native, _, slotWaiters := topologyRequestStacks()
			return native, i == 0 && native == 1 || i > 0 && (native > 1 || slotWaiters > 0)
		})
		cancel()
		assert.ErrorIs(t, testwait.Receive(t, "the canceled read to return while the reconnect is held", returned), context.Canceled)
		native, _, _ := topologyRequestStacks()
		assert.Equal(t, 1, native, "request %d accumulated native work behind reconnect", i+1)
	}
	testnats.RequireLockHeld(t, held.conn)
	second.Release()
	testwait.Eventually(t, "the released native request to end without a canceled-request backlog", func() bool {
		native, callers, _ := topologyRequestStacks()
		return native == 0 && callers == 0
	})
	require.NoError(t, held.conn.FlushWithContext(testwait.Context(t)))
	_, err = held.RequestWithContext(work, "$JS.API.STREAM.INFO.slot-proof", nil)
	require.NoError(t, err)
}

type canceledOnceReserved struct {
	context.Context
	cancel    context.CancelFunc
	doneReads int
}

func (c *canceledOnceReserved) Done() <-chan struct{} {
	c.doneReads++
	if c.doneReads == 2 {
		c.cancel()
	}
	return c.Context.Done()
}

func TestTopologyImmediateRequestCancellationLeavesSlotReusable(t *testing.T) {
	_, server := testnats.Start(t)
	held, err := admitted(testwait.Context(t), clocktest.New(time.Unix(0, 0).UTC()), server, "",
		func(context.Context, bool) (string, error) { return "", nil }, 0, time.Unix(0, 0).UTC(), io.Discard, false)
	require.NoError(t, err)
	defer held.close()
	canceled, cancel := context.WithCancel(held.work)
	cancel()
	_, err = held.RequestWithContext(canceled, "$JS.API.STREAM.INFO.slot-proof", nil)
	require.ErrorIs(t, err, context.Canceled)
	reserved := &canceledOnceReserved{}
	reserved.Context, reserved.cancel = context.WithCancel(held.work)
	_, err = held.RequestWithContext(reserved, "$JS.API.STREAM.INFO.slot-proof", nil)
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, held.requestSlot, "the request canceled between its reservation and its launch must give the slot back")
	_, err = held.RequestWithContext(held.work, "$JS.API.STREAM.INFO.slot-proof", nil)
	require.NoError(t, err, "a canceled request must not retain an unlaunched slot reservation")
}
