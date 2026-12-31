package writerhold

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
)

// A census that fails stops, and its stop names the one thing the census wrote: this hold's barrier
// key in each bucket the census put it in, which nothing the census does deletes. So `hold release`
// is refused over that stop, and `hold abort` ends the hold. The census here fails on the republish
// of ENVOY_MEASURE, and prints an undeclared consumer LEFT, which the stop does not name since the
// census did not change it. With the republish taken out by hand the census passes over that
// consumer, and `hold release` ends the hold. An exit after an UNKNOWN records `unknown: read …;
// unread …; <what the run changed>`, never `unchanged`: TestHoldReleaseAfterAStreamsCensus (no reader) and
// TestHoldTheCensusReportsGoneAndUnreconciledStores (a store unreconciled) show it. The control:
// with stops that record no unknown reading, those two UNKNOWN stops record `unchanged`.
func TestHoldACensusStopNamesEveryChangeItLeft(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	ctx := context.Background()
	stub := func(context.Context, *nats.Conn) ([]streams.ConsumerShape, error) { return nil, nil }

	const stray = "stray-consumer"
	listener, err := nats.Connect(h.s.Cluster.URL(), h.s.ListenerCredential(holdtest.ListenerMachines[0]), nats.NoReconnect(), nats.Timeout(10*time.Second))
	require.NoError(t, err)
	ljs, err := listener.JetStream()
	require.NoError(t, err)
	_, err = ljs.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: stray, FilterSubject: "notifications.stray.>", AckPolicy: nats.AckExplicitPolicy})
	require.NoError(t, err, "setup: the stray consumer")
	listener.Close()
	measure, ok := streamset.Find(streamset.Declared(streamset.Settings{Replicas: 3}), streamset.MeasureStream)
	require.True(t, ok)
	h.asOperatorWithoutTheSteps(func(ctx context.Context, nc *nats.Conn) {
		config := measure.Config
		config.RePublish = &nats.RePublish{Source: "envoy-measure.k", Destination: "plant.measure"}
		require.NoError(t, streams.Request(ctx, nc, "$JS.API.STREAM.CREATE."+streamset.MeasureStream, config, nil), "setup: %s republishing", streamset.MeasureStream)
	})

	id := h.s.Prepare(t, holdrecord.WorkflowStreamsCensus)
	h.s.HoldWithoutTheSteps(t, id)
	_, err = h.s.Records.PutCutover(ctx, "session", "done", id)
	require.NoError(t, err)
	names := func(context.Context, *nats.Conn, DaemonDeployments, []string, string, []string) (FreshNamesRead, error) {
		return FreshNamesRead{Names: map[string][]string{"session": {}}}, nil
	}
	readers := CensusReaders{Recorded: stub, FreshNames: names, Stores: noStores}
	code, stdout, stderr := h.streamsRunReaders(readers, "census", "--hold", id)
	require.Equal(t, 1, code, "the census over a republish its declaration does not have: %s%s", stdout, stderr)
	require.Contains(t, stdout, "LEFT "+bus.Stream+" consumer "+stray+": ")

	last := h.lastEntry(id)
	require.Equal(t, CommandStreamsCensus+" "+holdrecord.StateStop, last.Command+" "+last.State)
	left := last.Outputs["left"]
	require.False(t, strings.HasPrefix(left, "unknown: "), "a refusal's stop read as an UNKNOWN's: %q", left)
	require.Contains(t, left, kvrecords.HoldBarrierKey+" (hold "+id+") in KV_"+bus.SessionConsumersBucket)
	require.NotContains(t, left, stray, "the stop names a consumer that the census did not change")

	code, _, stderr = h.run(actionRelease, "--hold", id, "--reason", "over a census that failed")
	require.Equal(t, 1, code, "release over the census's stop: %s", stderr)
	code, _, stderr = h.run(actionAbort, "--hold", id, "--reason", "the way out")
	require.Zero(t, code, "abort over the census's stop: %s", stderr)
	require.Equal(t, natsgrant.OperatorPhaseReleased, h.row().Phase)

	h.asOperatorWithoutTheSteps(func(ctx context.Context, nc *nats.Conn) {
		require.NoError(t, streams.Request(ctx, nc, "$JS.API.STREAM.UPDATE."+streamset.MeasureStream, measure.Config, nil), "take %s's republish out by hand", streamset.MeasureStream)
	})
	id = h.s.Prepare(t, holdrecord.WorkflowStreamsCensus)
	h.s.HoldWithoutTheSteps(t, id)
	code, stdout, stderr = h.streamsRunReaders(readers, "census", "--hold", id)
	require.Zero(t, code, "the census over an undeclared consumer alone: %s%s", stdout, stderr)
	require.Contains(t, stdout, "LEFT "+bus.Stream+" consumer "+stray+": ")
	code, _, stderr = h.run(actionRelease, "--hold", id, "--reason", "over a census that passed")
	require.Zero(t, code, "release over the census that passed: %s", stderr)
	require.Contains(t, h.consumerNames(bus.Stream), stray, "the hold removed the consumer")
}
