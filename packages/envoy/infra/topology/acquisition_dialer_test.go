//go:build unix

package topology

import (
	"context"
	"io"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTopologyAcquisitionDetachesFromOtherServerReconnect(t *testing.T) {
	t.Parallel()
	_, server := testnats.Start(t)
	first := testnats.StartProxy(t, server)
	second := testnats.StartProxy(t, server)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	start := time.Unix(0, 0).UTC()
	clk := clocktest.New(start)
	acquired, err := awaitAdmission(ctx, clk, strings.Join([]string{first.URL(), second.URL()}, ","), "",
		func(context.Context, bool) (string, error) { return "", nil },
		11*time.Second, start.Add(11*time.Second), io.Discard,
		nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}), true)
	require.NoError(t, err)
	conn := acquired.conn
	t.Cleanup(conn.Close)
	connected := conn.ConnectedUrlRedacted()
	clk.Advance(12 * time.Second)
	cancel()
	require.NoError(t, conn.FlushWithContext(testwait.Context(t)))
	if connected == first.URL() {
		first.Cut()
	} else {
		require.Equal(t, second.URL(), connected)
		second.Cut()
	}
	testwait.Eventually(t, "the admitted connection to reconnect to its other server", func() bool {
		return conn.IsConnected() && conn.ConnectedUrlRedacted() != connected
	})
	require.NoError(t, conn.FlushWithContext(testwait.Context(t)))
}

type acquisitionAcceptanceClock struct {
	*clocktest.Fake
	before func()
}

func (c *acquisitionAcceptanceClock) Now() time.Time {
	if c.before != nil {
		before := c.before
		c.before = nil
		before()
	}
	return c.Fake.Now()
}

func TestTopologyAcquisitionRejectsOtherServerReconnectAtSharedBound(t *testing.T) {
	t.Parallel()
	_, server := testnats.Start(t)
	first := testnats.StartProxy(t, server)
	second := testnats.StartHandshakeHold(t, server)
	second.Hold()
	defer second.Release()
	start := time.Unix(0, 0).UTC()
	clk := &acquisitionAcceptanceClock{Fake: clocktest.New(start)}
	connected := make(chan *nats.Conn, 1)
	ready := make(chan *nats.Conn, 1)
	resume := make(chan struct{})
	clk.before = func() {
		conn := testwait.Receive(t, "the pending acquisition to connect", connected)
		testnats.OwnConnectTimeout(t, conn)
		first.Cut()
		second.AwaitAttempt(t, conn, 0)
		ready <- conn
		<-resume
	}
	type result struct {
		conn *nats.Conn
		err  error
	}
	returned := make(chan result, 1)
	go func() {
		acquired, err := awaitAdmission(testwait.Context(t), clk, first.URL()+","+second.URL(), "",
			func(context.Context, bool) (string, error) { return "", nil },
			11*time.Second, start.Add(11*time.Second), io.Discard, func(options *nats.Options) error {
				options.NoRandomize = true
				options.ConnectedCB = func(conn *nats.Conn) { connected <- conn }
				return nil
			}, true)
		returned <- result{conn: acquired.conn, err: err}
	}()
	pending := testwait.Receive(t, "the pending connection to hold an other-server reconnect", ready)
	clk.Advance(11 * time.Second)
	close(resume)
	answer := testwait.Receive(t, "the expired acquisition to be rejected while the other-server handshake is held", returned)
	assert.Nil(t, answer.conn)
	assert.ErrorIs(t, answer.err, errAcquisitionBoundEnded)
	second.Release()
	testwait.Receive(t, "the other-server handshake fixture to join", second.Ended())
	testwait.Eventually(t, "the rejected connection to close", pending.IsClosed)
}

func TestTopologyRefusedGrantDisposesConnectionOutsideReturn(t *testing.T) {
	t.Parallel()
	_, server := testnats.Start(t)
	relay := testnats.StartHandshakeHold(t, server)
	conn := testnats.Connect(t, relay.URL())
	ctx, cancel := context.WithCancelCause(testwait.Context(t))
	release := relay.HoldWriteLock(t, conn)
	owner := newAcquisition(ctx)
	owner.finish(conn, nil)
	wait := &grantWait{held: &attempt{conn: conn, owner: owner, work: ctx, cancel: cancel}}
	returned := make(chan struct{})
	go func() {
		wait.close()
		close(returned)
	}()
	testwait.Receive(t, "the refused grant's disposal to return while the connection's lock is held", returned)
	assert.Nil(t, wait.held)
	assert.ErrorIs(t, ctx.Err(), context.Canceled)
	release()
	testwait.Eventually(t, "the refused-grant connection to close", conn.IsClosed)
}

func TestTopologyFirstConnectEndsATLSHandshakeTheServerNeverAnswers(t *testing.T) {
	t.Parallel()
	listener, err := testport.ListenLoopback()
	require.NoError(t, err)
	defer listener.Close()
	dialer := newAcquisition(testwait.Context(t)).dialer(net.Dialer{Timeout: 100 * time.Millisecond})
	returned := make(chan error, 1)
	go func() {
		_, err := nats.Connect("wss://"+listener.Addr().String(), nats.SetCustomDialer(dialer), nats.SkipHostLookup())
		returned <- err
	}()
	var timeout net.Error
	require.ErrorAs(t, testwait.Receive(t, "the connect to give up on a server that never answers the handshake", returned), &timeout)
	assert.True(t, timeout.Timeout())
}

func TestTopologyHoldsNoFailedConnectionWhileItDialsTheNextServer(t *testing.T) {
	t.Parallel()
	first, err := testport.ListenLoopback()
	require.NoError(t, err)
	defer first.Close()
	second, err := testport.ListenLoopback()
	require.NoError(t, err)
	defer second.Close()
	var sockets []syscall.RawConn
	var open []int
	dialer := newAcquisition(testwait.Context(t)).dialer(net.Dialer{Timeout: 100 * time.Millisecond, Control: func(_, _ string, socket syscall.RawConn) error {
		held := 0
		for _, earlier := range sockets {
			if earlier.Control(func(uintptr) {}) == nil {
				held++
			}
		}
		sockets, open = append(sockets, socket), append(open, held)
		return nil
	}})
	_, err = nats.Connect("wss://"+first.Addr().String()+",wss://"+second.Addr().String(), nats.SetCustomDialer(dialer), nats.SkipHostLookup())
	require.Error(t, err)
	assert.Equal(t, []int{0, 0}, open, "the earlier connections that are open at each dial")
}
