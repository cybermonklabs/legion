//go:build unix

package envoybus_test

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARoomRequestOnAFrozenConnectionEndsAtTheWriteDeadline(t *testing.T) {
	t.Parallel()
	const guard = nats.DefaultFlusherTimeout / 2
	link := testnats.StartProxy(t, testnats.URL(t), testnats.ProxySmallClientWindow())
	rooms := dialRooms(t, "rooms", link.URL(), "")
	waitRoomConnection(t, rooms)
	t.Cleanup(link.Restore)

	type ending struct {
		err    error
		lasted time.Duration
	}
	publisher, frozen := make(chan uint64, 1), make(chan ending, 1)
	data := make([]byte, rooms.MaxPayload())
	link.Freeze()
	go func() {
		publisher <- goroutinetest.ID()
		for {
			began := time.Now()
			if err := rooms.Publish(relaySubject, data); err != nil {
				frozen <- ending{err, time.Since(began)}
				return
			}
		}
	}()
	id := testwait.Receive(t, "the publisher to start", publisher)
	testwait.UntilBeforeAnswer(t, "a publish to wait in its write to the frozen socket", "the publish", frozen, func() (string, bool) {
		trace, _ := goroutinetest.Trace(id)
		return trace, strings.Contains(trace, "[IO wait") && strings.Contains(trace, "internal/poll.(*FD).Write(")
	})

	request := func() error {
		return requestRoom(t, rooms, querySubject, nil, normalBound, atOnce, finishReply).err
	}
	require.Error(t, testnats.AnswersWithin(t, guard, "a room request on the frozen connection", request)[0])
	write := testwait.Receive(t, "the frozen write to end", frozen)
	require.ErrorIs(t, write.err, os.ErrDeadlineExceeded, "something other than the write deadline ended the write after %s", write.lasted)
	require.Less(t, write.lasted, guard)

	link.Restore()
	testwait.Eventually(t, "the server to answer a request once the link thawed", func() bool {
		return errors.Is(request(), envoybus.ErrNoResponders)
	})
}
