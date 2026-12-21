package githubevents

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// A completed job reaches the reader through its own stream consumer, never a CI-lane subscription.
func TestCipherReadsWorkflowJobThroughCIStream(t *testing.T) {
	r := startRig(t, 5*time.Minute)
	r.publish(t, lane(t, contracts.GithubWorkflowJob, jobBody("acme/a", 23, 7, 1, "completed", base, base)))
	testwait.Until(t, "the completed job to reach the reader", func() (bool, bool) {
		done := r.reader.JobCompleted("acme/a", 23)
		return done, done
	})
	js, err := r.admin.JetStream()
	require.NoError(t, err)
	info, err := js.StreamInfo(topology.CIEventsStream)
	require.NoError(t, err)
	require.Positive(t, info.State.Consumers, "the reader used no consumer of the CI events stream")
	_, subjects := r.connection(t)
	for _, subject := range subjects {
		require.False(t, strings.HasPrefix(subject, contracts.CITopicPrefix), "the reader subscribed directly to %s", subject)
	}
}

// Delete the second stored event while the first is being processed. The third then proves the
// missing stream sequence was detected; neither an old stamp nor a stamp taken during catch-up
// may become fresh. The test first proves the same old stamp was fresh with no gap.
func TestCIConsumerGapInvalidatesUntilCaughtUp(t *testing.T) {
	r := startRig(t, 5*time.Minute)
	r.cover(t)
	stamp := r.reader.Begin(run7)
	require.True(t, r.reader.Fresh(run7, stamp, stamp.At.Add(time.Minute)), "control before the gap")
	unstall := r.stall(t, stalledRun)
	blocked, allow := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(allow) }) }
	t.Cleanup(release)
	r.reader.OnChange(func(o Object) {
		if o == (Object{Repo: "acme/a", Kind: KindRun, ID: "10"}) {
			close(blocked)
			<-allow
		}
	})
	js, err := r.admin.JetStream()
	require.NoError(t, err)
	publish := func(e event) uint64 {
		t.Helper()
		data, err := json.Marshal(e.item)
		require.NoError(t, err)
		ack, err := js.Publish(e.subject, data)
		require.NoError(t, err)
		return ack.Sequence
	}
	missing := publish(lane(t, contracts.GithubWorkflowRun, runBody("acme/a", 9, 1, "requested", base)))
	publish(lane(t, contracts.GithubWorkflowRun, runBody("acme/a", 10, 1, "requested", base)))
	require.NoError(t, js.DeleteMsg(topology.CIEventsStream, missing))
	unstall()
	testwait.Receive(t, "the event after the gap to start processing", blocked)
	require.False(t, r.reader.Fresh(run7, stamp, stamp.At.Add(time.Minute)), "a stamp from before a stream gap")
	during := r.reader.Begin(run7)
	require.False(t, r.reader.Fresh(run7, during, during.At.Add(time.Minute)), "a stamp during catch-up")
	release()
	testwait.Until(t, "the consumer to finish catch-up", func() (bool, bool) {
		connected := r.reader.connected.Load()
		return connected, connected
	})
	after := r.reader.Begin(run7)
	require.True(t, r.reader.Fresh(run7, after, after.At.Add(time.Minute)), "control after catch-up")
}

// The stream can lose its final delivery without a later sequence exposing the gap. Once the
// reader sees that its consumed position is behind the stream tail, both old and new stamps
// must remain unusable; the controls prove that the old stamp was fresh and the tail advanced.
func TestCIConsumerMissingFinalDeliveryHoldsFreshness(t *testing.T) {
	r := startRig(t, 5*time.Minute)
	r.cover(t)
	before := r.reader.Begin(run7)
	require.True(t, r.reader.Fresh(run7, before, before.At.Add(time.Minute)), "control before the gap")
	unstall := r.stall(t, stalledRun)
	js, err := r.admin.JetStream()
	require.NoError(t, err)
	missing := lane(t, contracts.GithubWorkflowRun, runBody("acme/a", 9, 1, "requested", base))
	data, err := json.Marshal(missing.item)
	require.NoError(t, err)
	ack, err := js.Publish(missing.subject, data)
	require.NoError(t, err)
	require.NoError(t, js.DeleteMsg(topology.CIEventsStream, ack.Sequence))
	info, err := js.StreamInfo(topology.CIEventsStream)
	require.NoError(t, err)
	require.Equal(t, ack.Sequence, info.State.LastSeq, "control: the deleted message remains the stream tail")
	unstall()
	testwait.Until(t, "the reader to hold freshness after the final delivery is missing", func() (bool, bool) {
		held := !r.reader.connected.Load()
		return held, held
	})
	require.False(t, r.reader.Fresh(run7, before, before.At.Add(time.Minute)), "the old stamp after the gap")
	during := r.reader.Begin(run7)
	require.False(t, r.reader.Fresh(run7, during, during.At.Add(time.Minute)), "a new stamp while the tail is missing")
	testwait.Span(t, 2*ciPullWait, "the consumer has no event after the missing tail to signal another pull")
	require.False(t, r.reader.connected.Load(), "freshness resumed without the missing delivery")
	after := r.reader.Begin(run7)
	require.False(t, r.reader.Fresh(run7, after, after.At.Add(time.Minute)), "a later stamp while the tail is missing")
}

// The server can apply an acknowledgement whose reply the reader never receives. Reconnect must
// not hold freshness forever for a delivery the reader processed and the server acknowledged.
func TestCIConsumerReconnectAfterAcknowledgementReplyIsLost(t *testing.T) {
	r := startRigWithNetwork(t, 5*time.Minute, false, true)
	r.cover(t)
	before := r.reader.Begin(run7)
	require.True(t, r.reader.Fresh(run7, before, before.At.Add(time.Minute)), "control before disconnect")
	sub := r.reader.ciSub.Load()
	require.NotNil(t, sub)
	consumer, err := sub.ConsumerInfo()
	require.NoError(t, err)
	js, err := r.admin.JetStream()
	require.NoError(t, err)
	unstall := r.stall(t, stalledRun)
	stream, err := js.StreamInfo(topology.CIEventsStream)
	require.NoError(t, err)
	sequence := stream.State.LastSeq
	r.network.FreezeServerReplies()
	unstall()
	testwait.Until(t, "the server to apply the acknowledgement while its reply is held", func() (uint64, bool) {
		info, infoErr := js.ConsumerInfo(topology.CIEventsStream, consumer.Name)
		if infoErr != nil {
			return 0, false
		}
		return info.AckFloor.Stream, info.AckFloor.Stream >= sequence
	})
	epoch := r.reader.epoch.Load()
	r.network.Cut()
	r.awaitEpoch(t, "the disconnect after the acknowledged delivery", epoch+1)
	r.network.Restore()
	r.awaitConnected(t)
	after := r.reader.Begin(run7)
	require.True(t, r.reader.Fresh(run7, after, after.At.Add(time.Minute)), "control after the acknowledged delivery")
}

// A delivery made during a disconnect is processed before the reader may serve fresh answers.
func TestCIConsumerReconnectWaitsForCatchUp(t *testing.T) {
	r := startRigOn(t, 5*time.Minute, true)
	r.cover(t)
	before := r.reader.Begin(run7)
	require.True(t, r.reader.Fresh(run7, before, before.At.Add(time.Minute)), "control before disconnect")
	r.hold.HoldReconnectUntilEnded(t, r.reader.nc)
	r.awaitEpoch(t, "the disconnect", before.Epoch+1)
	blocked, allow := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(allow) }) }
	t.Cleanup(release)
	r.reader.OnChange(func(o Object) {
		if o == run7 {
			close(blocked)
			<-allow
		}
	})
	r.publish(t, lane(t, contracts.GithubWorkflowRun, runBody("acme/a", 7, 1, "completed", base)))
	r.hold.Release()
	settled := r.clock.Now().Add(interestSettle)
	r.clock.AwaitArmedAt(t, "the reconnect settle", settled)
	r.clock.Set(settled)
	caught := testwait.Until(t, "replay to start or the reader to become fresh", func() (bool, bool) {
		select {
		case <-blocked:
			return true, true
		default:
			return false, r.reader.connected.Load()
		}
	})
	require.True(t, caught, "the reader became connected before replaying the delivery")
	require.False(t, r.reader.connected.Load(), "the reader became connected while replay is blocked")
	during := r.reader.Begin(run7)
	require.False(t, r.reader.Fresh(run7, during, during.At.Add(time.Minute)), "a stamp during replay")
	release()
	testwait.Until(t, "the reader to finish replay", func() (bool, bool) {
		connected := r.reader.connected.Load()
		return connected, connected
	})
	require.False(t, r.reader.Fresh(run7, before, before.At.Add(time.Minute)), "the old stamp after reconnect")
	after := r.reader.Begin(run7)
	require.True(t, r.reader.Fresh(run7, after, after.At.Add(time.Minute)), "control after replay")
}
