package writerhold

import (
	"context"
	"fmt"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// StreamInfo sends a STREAM.INFO again while nothing answers it: a clustered stream's info is
// answered by its group's leader alone, so a read sent while the group elects one draws no answer.
// TestHoldPreflightAnInterruptedRestore's buckets-create preflight once read KV_envoy_roles once,
// drew no answer at a load average near 800, and stopped UNKNOWN ("read KV_envoy_roles: context
// deadline exceeded"). Scripted on a plain server: the first read unanswered, the second answered,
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
	info, found, err := StreamInfo(ctx, nc, sessions)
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
// connection closes inside the window. absentAssignments, which accepts a declared-absent missing
// entry only when no member finds it, is UNKNOWN. The control is streamInfoReplies taking any error
// as the window's end, under which the one 10059 reply read as every reply and the missing stream
// was accepted as absent.
func TestTheRepliesWindowEndsCleanlyOnlyAtItsDeadline(t *testing.T) {
	_, url := testnats.StartConfig(t, "", nil, true)
	nc, err := testnats.ConnectSeed(t, url, "", nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	leftover := kvStreamPrefix + bus.SessionConsumersBucket
	answered := make(chan struct{})
	responder, err := testnats.ConnectSeed(t, url, "")
	require.NoError(t, err)
	t.Cleanup(responder.Close)
	_, err = responder.Subscribe(fmt.Sprintf(natsserver.JSApiStreamInfoT, leftover), func(msg *nats.Msg) {
		_ = msg.Respond([]byte(streamNotFound))
		close(answered)
	})
	require.NoError(t, err)
	require.NoError(t, responder.Flush())
	go func() {
		<-answered
		// The reply is on its way; the close comes after it, inside the window.
		time.Sleep(500 * time.Millisecond)
		nc.Close()
	}()
	start := time.Now()
	err = absentAssignments(t.Context(), nc, StepCensus, []string{leftover}, []string{leftover})
	requireUnknown(t, err, StepCensus, leftover)
	require.Less(t, time.Since(start), streams.RequestWait, "the reading waited the whole window after its connection closed")
}
