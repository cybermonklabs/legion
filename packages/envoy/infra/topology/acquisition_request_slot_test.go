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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
		timer := time.NewTimer(time.Second)
		select {
		case err := <-returned:
			assert.ErrorIs(t, err, context.Canceled)
		case <-timer.C:
			t.Error("a canceled read waited for reconnect or the unfinished native request")
			second.Release()
			testwait.Receive(t, "the released canceled read to return", returned)
		}
		timer.Stop()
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
	for range 32 {
		ctx, cancel := context.WithCancel(held.work)
		returned := make(chan error, 1)
		go func() {
			_, err := held.RequestWithContext(ctx, "$JS.API.STREAM.INFO.slot-proof", nil)
			returned <- err
		}()
		cancel()
		if err := testwait.Receive(t, "the immediately canceled request to return", returned); err != nil {
			require.ErrorIs(t, err, context.Canceled)
		}
	}
	ctx, cancel := context.WithTimeout(held.work, time.Second)
	defer cancel()
	_, err = held.RequestWithContext(ctx, "$JS.API.STREAM.INFO.slot-proof", nil)
	require.NoError(t, err, "a canceled request must not retain an unlaunched slot reservation")
}
