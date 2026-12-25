package writerhold

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// StreamInfo sends a STREAM.INFO again while nothing answers it: a clustered stream's info is
// answered by its group's leader alone, so a read sent while the group elects one draws no answer,
// and a preflight that read it once would stop UNKNOWN. Scripted on a plain server: the first read
// unanswered, the second answered,
// so StreamInfo returns the stream at its second read. The control is the one read
// (streams.StreamInfo) of the same unanswered group, which fails. A group that never answers is the
// error at the bound.
func TestStreamInfoIsSentAgainUntilAnswered(t *testing.T) {
	_, url := testnats.StartConfig(t, "", nil, true)
	nc, err := testnats.ConnectSeed(t, url, "", nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	// The control: one read of a group that answers nothing.
	interests := kvStreamPrefix + bus.InterestBucket
	newLedResponder(t, url, interests, "")
	once, cancelOnce := context.WithTimeout(ctx, time.Second)
	defer cancelOnce()
	_, _, err = streams.StreamInfo(once, nc, interests)
	require.ErrorIs(t, err, context.DeadlineExceeded, "control: the one read of a group that answers nothing")

	sessions := kvStreamPrefix + bus.SessionBucket
	led := newLedResponder(t, url, sessions, "", ledInfo(t, sessions, "n1"))
	info, found, err := StreamInfo(ctx, briefly{nc, 2 * time.Second}, sessions)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, sessions, info.Config.Name)
	require.Equal(t, 2, led.count(), "StreamInfo did not send the read again after its unanswered first")

	// A group that never answers is the error when the caller's bound ends.
	roles := kvStreamPrefix + bus.RoleClaimBucket
	newLedResponder(t, url, roles, "")
	limited, cancelLimited := context.WithTimeout(ctx, 2*time.Second)
	defer cancelLimited()
	_, _, err = StreamInfo(limited, nc, roles)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

// The replies to one STREAM.INFO are read until the window's own deadline, and only that deadline
// ends the reading cleanly: a reading the connection's close cuts short is an error, so the census
// that asked is UNKNOWN, and never takes the replies it got before the close as every member's.
// Scripted on a plain server: one member answers the leftover absent (10059), then the census's
// connection closes inside the window, once the census has taken that reply. absentAssignments,
// which accepts a declared-absent missing entry only when no member finds it, is UNKNOWN. The
// control is streamInfoReplies taking any error as the window's end, under which the one 10059
// reply read as every reply and the missing stream was accepted as absent.
//
// The census takes the reply before the close: the member answers only once the census's goroutine
// is parked waiting for a reply (waitingForAReply), so nc's read of the reply hands it to that wait
// on the spot, and the close comes only after nc's flush has returned, which is after that read. A
// reply still queued when the close came would be dropped, and the control would then fail on no
// reply at all, as the code under test does, and pass.
func TestTheRepliesWindowEndsCleanlyOnlyAtItsDeadline(t *testing.T) {
	_, url := testnats.StartConfig(t, "", nil, true)
	nc, err := testnats.ConnectSeed(t, url, "", nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	leftover := kvStreamPrefix + bus.SessionConsumersBucket
	census, ended := goroutinetest.ID(), t.Context()
	answered := make(chan struct{})
	responder, err := testnats.ConnectSeed(t, url, "")
	require.NoError(t, err)
	t.Cleanup(responder.Close)
	_, err = responder.Subscribe(fmt.Sprintf(natsserver.JSApiStreamInfoT, leftover), func(msg *nats.Msg) {
		// The wait ends with the test too, so a census never seen waiting gets no reply and the
		// test fails on its own reading, below, rather than this goroutine failing a test that ended.
		_ = testwait.InHelper("the responder", "the census parked waiting for a reply in nats.go's NextMsgWithContext", func() bool {
			return waitingForAReply(census) || ended.Err() != nil
		})
		if ended.Err() != nil {
			return
		}
		_ = msg.Respond([]byte(streamNotFound))
		// The flush returns once the server has taken the reply, and so holds it for nc.
		_ = responder.Flush()
		close(answered)
	})
	require.NoError(t, err)
	require.NoError(t, responder.Flush())
	go func() {
		select {
		case <-answered:
		case <-ended.Done():
			return
		}
		// The close comes after the census has taken the reply, inside the window: nc's flush
		// returns once nc has read the server's pong, which the server sent after the reply it held
		// for nc, and nc's read of the reply handed it to the census's parked wait.
		_ = nc.Flush()
		nc.Close()
	}()
	start := time.Now()
	err = absentAssignments(t.Context(), nc, StepCensus, streams.RequestWait, []string{leftover}, []string{leftover})
	select {
	case <-answered:
	default:
		t.Fatalf("the member never answered: the census was not seen parked waiting for a reply in nats.go's NextMsgWithContext (census = %v)", err)
	}
	requireUnknown(t, err, StepCensus, leftover)
	require.Less(t, time.Since(start), streams.RequestWait, "the reading waited the whole window after its connection closed")
}

// waitingForAReply reports whether the goroutine whose id is id (goroutinetest.ID) is parked in the
// select of nats.go's NextMsgWithContext. The goroutine that reads nc hands the next message it reads
// to a wait parked there at once, so a close that comes after that read finds the message taken.
// A trace writes the dot of the import path's last element escaped: github.com/nats-io/nats%2ego.
func waitingForAReply(id uint64) bool {
	parked := fmt.Sprintf("goroutine %d [select", id)
	for _, trace := range goroutinetest.Traces() {
		if strings.HasPrefix(trace, parked) {
			return strings.Contains(trace, "github.com/nats-io/nats%2ego.(*Subscription).nextMsgWithContext(")
		}
	}
	return false
}
