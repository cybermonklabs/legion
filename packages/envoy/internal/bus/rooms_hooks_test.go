//go:build testhooks

package bus

import (
	"context"
	"encoding/binary"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/chacha20poly1305"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestARoomSubscriptionIsBoundAgainOnAReplacedConnection(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	publisher := testnats.Connect(t, url)
	t.Cleanup(publisher.Close)
	closed, replace := make(chan struct{}), make(chan struct{})
	client, err := ConnectOwningStream([]string{url}, answered(t, WithClosedHook(func() {
		select {
		case <-closed:
		default:
			close(closed)
			select {
			case <-replace:
			case <-t.Context().Done():
			}
		}
	}))...)
	require.NoError(t, err)
	t.Cleanup(client.Close)
	rooms, err := NewRooms(client, [][]byte{make([]byte, chacha20poly1305.KeySize)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = rooms.Close() })

	const subject, stoppedSubject = "dispatch.rooms.doc-1.relay", "dispatch.rooms.doc-2.relay"
	var published, last atomic.Uint64
	started, publisherDone := make(chan error, 1), make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		data := make([]byte, 1024)
		for number := uint64(1); ; number++ {
			binary.BigEndian.PutUint64(data, number)
			if err := publisher.Publish(subject, SealRoomForTest(rooms, subject, data)); err != nil {
				if number == 1 {
					started <- err
				}
				publisherDone <- err
				return
			}
			published.Store(number)
			if number == 1 {
				started <- publisher.FlushWithContext(testnats.Context(t))
			}
			select {
			case <-ctx.Done():
				publisherDone <- nil
				return
			case <-ticker.C:
			}
		}
	}()
	require.NoError(t, testwait.Receive(t, "a message published before the bind", started))

	bound := RoomQueueBound{Messages: 8, Bytes: 1 << 20}
	sub, err := rooms.Subscribe(subject, bound, func(message RoomMessage) {
		number := binary.BigEndian.Uint64(message.Data)
		if previous := last.Swap(number); previous >= number {
			t.Errorf("message %d followed %d; want strictly increasing numbers", number, previous)
		}
		time.Sleep(5 * time.Millisecond)
	}, nil)
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, sub.Close())
		testwait.Receive(t, "the room handler to stop", sub.Done())
	})
	stopped, err := rooms.Subscribe(stoppedSubject, bound, func(RoomMessage) {}, nil)
	require.NoError(t, err)
	checkBound := func() {
		t.Helper()
		require.LessOrEqual(t, sub.PeakRetained().QueueMessages, bound.Messages)
		require.LessOrEqual(t, sub.PeakRetained().QueueBytes, bound.Bytes)
		require.LessOrEqual(t, sub.Retained().ChannelMessages, bound.Messages)
	}
	testwait.Until(t, "room deliveries on the original connection", func() (uint64, bool) {
		checkBound()
		got := last.Load()
		return got, got >= 20
	})
	old := client.Connection()
	old.Close()
	testwait.Receive(t, "the closed connection before recovery", closed)
	require.NoError(t, stopped.Close())
	checkBound()
	close(replace)
	next := testwait.Until(t, "a replacement room connection", func() (*nats.Conn, bool) {
		checkBound()
		conn := client.Connection()
		return conn, conn != nil && conn != old
	})
	require.NoError(t, next.FlushWithContext(testnats.Context(t)))
	after := published.Load()
	testwait.Until(t, "room deliveries published after replacement", func() (uint64, bool) {
		checkBound()
		got := last.Load()
		return got, got > after
	})
	cancel()
	require.NoError(t, testwait.Receive(t, "the publisher to stop", publisherDone))
	_, err = publisher.RequestWithContext(testnats.Context(t), stoppedSubject, nil)
	require.ErrorIs(t, err, nats.ErrNoResponders)
}
