package bus

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type expiryReaderRig struct {
	*KeptExpiryReader
	reads    *clocktest.Fake
	sequence uint64
}

func storedExpiryNotice(t *testing.T) (url string, sequence uint64) {
	t.Helper()
	_, url = testnats.Start(t)
	js, err := testnats.Connect(t, url).JetStream()
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: Stream, Subjects: []string{KeptExpiredSubjectPrefix + ">"}})
	require.NoError(t, err)
	stored, err := js.Publish(KeptExpiredSubject("silent"), []byte("{}"))
	require.NoError(t, err)
	return url, stored.Sequence
}

func connectExpiryReader(t *testing.T, url string, sequence uint64, options ...ConnectOption) expiryReaderRig {
	t.Helper()
	reader, err := ConnectKeptExpiryReader([]string{url}, options...)
	require.NoError(t, err)
	t.Cleanup(reader.Close)
	reads := clocktest.New(time.Time{})
	reader.clock = reads
	rig := expiryReaderRig{reader, reads, sequence}
	rig.requireRead(t)
	return rig
}

func (r expiryReaderRig) requireRead(t *testing.T) {
	t.Helper()
	read, err := r.Next(testwait.Context(t), 1)
	require.NoError(t, err)
	require.Equal(t, r.sequence, read.Sequence)
}

func (r expiryReaderRig) startRead(t *testing.T) (bound *clocktest.Fake, ended <-chan error) {
	t.Helper()
	bound = clocktest.New(time.Time{})
	bounded, cancel := bound.WithTimeout(testwait.Context(t), time.Second)
	t.Cleanup(cancel)
	unanswered := make(chan error, 1)
	go func() {
		_, err := r.Next(bounded, 1)
		unanswered <- err
	}()
	return bound, unanswered
}

func (r expiryReaderRig) awaitConnected(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the reader's new connection", func() (string, bool) {
		return "not connected", r.client.Connected()
	})
}

// A read that has no answer is followed by unansweredReadRest in which each read answers at once that
// there is no connection, also on a new connection that would answer. Then the reader asks again.
func TestAKeptExpiryReaderAsksASilentConnectionOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		end  func(bound *clocktest.Fake, proxy *testnats.Proxy)
		want error
	}{
		{"past its deadline", func(bound *clocktest.Fake, _ *testnats.Proxy) { bound.Advance(time.Second) }, context.DeadlineExceeded},
		{"lost with its connection", func(_ *clocktest.Fake, proxy *testnats.Proxy) { proxy.Cut() }, nats.ErrDisconnected},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url, sequence := storedExpiryNotice(t)
			proxy := testnats.StartProxy(t, url)
			reader := connectExpiryReader(t, proxy.URL(), sequence)

			withheld := proxy.Withhold(storedMessageAPI, "")
			changed := reader.client.ConnectionChanged()
			bound, ended := reader.startRead(t)
			testwait.Receive(t, "the read reaching the proxy", withheld.Held())
			row.end(bound, proxy)
			require.ErrorIs(t, testwait.Receive(t, "the unanswered read", ended), row.want)

			proxy.Cut()
			testwait.Receive(t, "the loss of the silent connection", changed)
			withheld.Release()
			proxy.Restore()
			reader.awaitConnected(t)
			reader.reads.Advance(unansweredReadRest - 1)
			_, err := reader.Next(testwait.Context(t), 1)
			require.ErrorIs(t, err, nats.ErrDisconnected, "a read on the new connection before the rest is over")
			reader.reads.Advance(1)
			reader.requireRead(t)
		})
	}
}

// The next server accepts the reader's connection and stays silent, so nats.go holds the connection's
// lock. The test's hook waits for that lock inside the read, in place of a call of the read's own.
// Next ends at its deadline all the same. It starts no second read beside the one it left behind, and
// reads the notice again once that one has ended.
func TestAKeptExpiryReaderLeavesAReadThatWaitsForTheConnectionsLock(t *testing.T) {
	t.Parallel()
	url, sequence := storedExpiryNotice(t)
	hold := testnats.StartHandshakeHold(t, url)
	var (
		conn                   atomic.Pointer[nats.Conn]
		armed                  atomic.Bool
		asked                  atomic.Int64
		sending, locked, leave = make(chan struct{}), make(chan struct{}), make(chan struct{})
	)
	await := func(event <-chan struct{}) {
		select {
		case <-event:
		case <-t.Context().Done():
		}
	}
	reader := connectExpiryReader(t, hold.URL(), sequence, withBeforeRequestSend(func() {
		asked.Add(1)
		if !armed.CompareAndSwap(true, false) {
			return
		}
		close(sending)
		await(locked)
		conn.Load().Status()
		await(leave)
	}))
	t.Cleanup(hold.Release)
	conn.Store(reader.client.Connection())
	armed.Store(true)

	changed := reader.client.ConnectionChanged()
	bound, ended := reader.startRead(t)
	testwait.Receive(t, "the read about to be sent", sending)
	hold.HoldReconnectUntilEnded(t, conn.Load())
	close(locked)
	bound.Advance(time.Second)
	require.ErrorIs(t, testwait.Receive(t, "the read that waits for the lock", ended), context.DeadlineExceeded)
	testnats.RequireLockHeld(t, conn.Load())

	hold.Release()
	testwait.Receive(t, "the loss of the connection", changed)
	reader.awaitConnected(t)
	reader.reads.Advance(unansweredReadRest)
	before := asked.Load()
	short, cancel := context.WithTimeout(testwait.Context(t), 100*time.Millisecond)
	defer cancel()
	_, err := reader.Next(short, 1)
	require.ErrorIs(t, err, context.DeadlineExceeded, "a read beside the one left behind")
	require.Equal(t, before, asked.Load(), "the reads sent beside the one left behind")

	close(leave)
	reader.reads.Advance(unansweredReadRest)
	reader.requireRead(t)
}
