package streams_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/envoy/topology"
)

// census is a hub set for a census: the declared streams made, a listener's durable and its
// convert form, a session consumer the records name, and the barrier stream standing.
type census struct {
	*hub
	barrierAt, recordsAt, freshAt atomic.Int64
	calls                         atomic.Int64
	// listenerFresh is the listener's durable in its fresh form, which the selection records name.
	listenerFresh string
}

// listenerShape is the durable a listener of machineID creates (cmd/listener, durable.go).
func listenerConsumer(name string) *natsgo.ConsumerConfig {
	return &natsgo.ConsumerConfig{
		Durable: name, DeliverSubject: natsgo.NewInbox(), FilterSubject: bus.ListenerDurableFilter,
		AckPolicy: natsgo.AckExplicitPolicy,
	}
}

const sessionConsumer = "s-ses_a"

func startCensus(t *testing.T, grant natsgrant.Permissions) *census {
	t.Helper()
	c := &census{hub: startHub(t, 1, grant), listenerFresh: bus.ListenerDurable("hub") + "~" + nuid.Next()}
	c.makeDeclared(t, streamset.Settings{})
	for _, name := range []string{bus.ListenerDurable("hub"), c.listenerFresh} {
		_, err := c.js.AddConsumer(bus.Stream, listenerConsumer(name))
		require.NoError(t, err)
	}
	_, err := c.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: sessionConsumer, FilterSubjects: []string{"notifications.envoy.agent.ses_a"}, AckPolicy: natsgo.AckExplicitPolicy,
	})
	require.NoError(t, err)
	_, err = c.js.AddStream(&natsgo.StreamConfig{Name: natsgrant.HoldBarrierStream, Subjects: []string{"_ENVOY_HOLD_BARRIER.x"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	return c
}

// input is the census's input on c: held, every family converted, the barrier and the records' and
// fresh names' reads each counted in the order they came, a meta barrier that runs the listing and
// answers one meta leader, the listener machine ids hub and x, and the listener's fresh durable
// recorded under the session family.
func (c *census) input() streams.CensusInput {
	return streams.CensusInput{
		Phase:    phase(natsgrant.OperatorPhaseHeld),
		Families: []string{"session", "dispatch"},
		Cutovers: func(context.Context) (map[string]string, error) {
			return map[string]string{"session": streams.CutoverDone, "dispatch": streams.CutoverDone}, nil
		},
		Barrier: func(_ context.Context, bucket string) error {
			if bucket == bus.SessionConsumersBucket {
				c.barrierAt.Store(c.calls.Add(1))
			}
			return nil
		},
		MetaBarrier: oneMetaLeader,
		Consumers:   streams.DeclaredConsumers(streams.ConsumerSet{ListenerMachineIDs: []string{"hub", "x"}}),
		RecordedFreshNames: func(context.Context) (map[string][]string, map[string]string, error) {
			c.freshAt.Store(c.calls.Add(1))
			return map[string][]string{"session": {c.listenerFresh}}, nil, nil
		},
		RecordedSessionConsumers: func(context.Context) ([]streams.ConsumerShape, error) {
			c.recordsAt.Store(c.calls.Add(1))
			return []streams.ConsumerShape{{
				Stream: bus.Stream, Name: sessionConsumer, FilterSubjects: []string{"notifications.envoy.agent.ses_a"},
				AckPolicy: natsgo.AckExplicitPolicy,
			}}, nil
		},
	}
}

func (c *census) consumers(t *testing.T, stream string) []string {
	t.Helper()
	var names []string
	for name := range c.js.ConsumerNames(stream) {
		names = append(names, name)
	}
	return names
}

// requireConsumerKept fails unless before, a consumer of stream read before the census, is there
// as it was: not made again, with its configuration and its delivery state.
func (c *census) requireConsumerKept(t *testing.T, stream string, before *natsgo.ConsumerInfo) {
	t.Helper()
	after, err := c.js.ConsumerInfo(stream, before.Name)
	require.NoError(t, err, "the census removed %s", before.Name)
	require.Equal(t, before.Created, after.Created, "the census made %s again", before.Name)
	require.Equal(t, before.Config, after.Config)
	require.Equal(t, before.Delivered, after.Delivered)
	require.Equal(t, before.AckFloor, after.AckFloor)
	require.Equal(t, before.NumPending, after.NumPending)
	require.Equal(t, before.NumAckPending, after.NumAckPending)
}

// oneMetaLeader is a census's meta barrier that runs the listing and answers that one meta leader
// answered the barrier and the listing.
func oneMetaLeader(ctx context.Context, listing func(context.Context) error) error {
	return listing(ctx)
}

// The census, under the held operator's grant without the denies the auth service adds to it
// (natsgrant.ProtectedConsumers.Deny), fails naming and removes a stream PLANT
// that sources ENVOY_NOTIFICATIONS, a durable filtered to every private issue event that delivers to
// _INBOX.plant, and a consumer named for listener x whose filter is a private project's. It fails
// naming and puts back to the build's configuration, without its republish, ENVOY_MEASURE and the
// Legion task bucket, a declared bucket no listener copies, which the Legion daemon writes, here
// republishing to the literal subject plant.tasks: neither is a stream the hold's preflight reads.
// A stream the preflight reads that republishes, the declared interest bucket, it fails naming and
// leaves as it is: the preflight refuses such a stream before any held command runs, so the census
// updates none. A second run fails on that bucket alone. The listener's own durable, its convert
// form <name>~<nuid>, the recorded session consumer, the barrier stream and the Legion task bucket
// survive, the bucket neither named undeclared nor removed, and the census read the records only
// after its barrier on their bucket.
func TestStreamsCensusRemovesWhatIsNotDeclared(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	_, err := c.js.AddStream(&natsgo.StreamConfig{Name: "PLANT", Sources: []*natsgo.StreamSource{{Name: bus.Stream}}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	_, err = c.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: "plant", DeliverSubject: "_INBOX.plant", FilterSubject: "notifications.dispatch.issue.*.>", AckPolicy: natsgo.AckNonePolicy,
	})
	require.NoError(t, err)
	planted := listenerConsumer(bus.ListenerDurable("x"))
	planted.FilterSubject = "notifications.dispatch.issue.PRIV.>"
	_, err = c.js.AddConsumer(bus.Stream, planted)
	require.NoError(t, err)
	interests := "KV_" + bus.InterestBucket
	info, err := c.js.StreamInfo(interests)
	require.NoError(t, err)
	republishing := info.Config
	republishing.RePublish = &natsgo.RePublish{Source: ">", Destination: "_INBOX.plant.>"}
	_, err = c.js.UpdateStream(&republishing)
	require.NoError(t, err)
	measure, ok := streamset.Find(streamset.Declared(streamset.Settings{}), streamset.MeasureStream)
	require.True(t, ok)
	measureConfig := measure.Config
	measureConfig.RePublish = &natsgo.RePublish{Source: ">", Destination: "plant.measure.>"}
	_, err = c.js.AddStream(&measureConfig)
	require.NoError(t, err)
	tasks, ok := streamset.Find(streamset.Declared(streamset.Settings{}), "KV_"+legiontasks.Bucket)
	require.True(t, ok)
	_, err = c.js.CreateKeyValue(tasks.Bucket)
	require.NoError(t, err)
	info, err = c.js.StreamInfo("KV_" + legiontasks.Bucket)
	require.NoError(t, err)
	tasksRepublishing := info.Config
	tasksRepublishing.RePublish = &natsgo.RePublish{Source: "$KV." + legiontasks.Bucket + ".k", Destination: "plant.tasks"}
	_, err = c.js.UpdateStream(&tasksRepublishing)
	require.NoError(t, err)

	conn := c.connect(t, operatorInbox, nil)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	report, err := streams.Census(ctx, conn, c.input())
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	requireFinding(t, report.Failures, "PLANT", "", "undeclared")
	requireFinding(t, report.Failures, bus.Stream, "plant", "matches no declared consumer")
	requireFinding(t, report.Failures, bus.Stream, bus.ListenerDurable("x"), "filter subjects")
	requireFinding(t, report.Failures, interests, "", "republish")
	requireFinding(t, report.Failures, streamset.MeasureStream, "", "republish")
	require.Contains(t, report.Lines(), "CHANGED "+streamset.MeasureStream+": updated back to the build's configuration, without republish")
	requireFinding(t, report.Failures, "KV_"+legiontasks.Bucket, "", "republish")
	require.Contains(t, report.Lines(), "CHANGED KV_"+legiontasks.Bucket+": updated back to the build's configuration, without republish")
	for _, change := range report.Changes {
		require.NotEqual(t, interests, change.Stream, "the census changed the protected stream %s: %v", interests, report.Lines())
		if change.Stream == "KV_"+legiontasks.Bucket {
			require.Equal(t, "updated back to the build's configuration, without republish", change.What, "the census changed the Legion task bucket otherwise: %v", report.Lines())
		}
	}
	for _, failure := range report.Failures {
		if failure.Stream == "KV_"+legiontasks.Bucket {
			require.Equal(t, "republish", failure.What, "the census named the Legion task bucket otherwise: %v", report.Lines())
		}
	}
	require.Less(t, c.barrierAt.Load(), c.recordsAt.Load(), "the census read the records before its barrier")
	require.Less(t, c.barrierAt.Load(), c.freshAt.Load(), "the census read the fresh names before its barrier")

	_, err = c.js.StreamInfo("PLANT")
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "the census left PLANT")
	info, err = c.js.StreamInfo("KV_" + legiontasks.Bucket)
	require.NoError(t, err, "the census removed the Legion task bucket")
	require.Nil(t, info.Config.RePublish, "the census left KV_%s's republish", legiontasks.Bucket)
	left := c.consumers(t, bus.Stream)
	require.NotContains(t, left, "plant")
	require.NotContains(t, left, bus.ListenerDurable("x"))
	require.Contains(t, left, bus.ListenerDurable("hub"))
	require.Contains(t, left, sessionConsumer)
	converted := 0
	for _, name := range left {
		if strings.HasPrefix(name, bus.ListenerDurable("hub")+"~") {
			converted++
		}
	}
	require.Equal(t, 1, converted, "the convert form of the listener's durable did not survive: %v", left)
	info, err = c.js.StreamInfo(interests)
	require.NoError(t, err)
	require.NotNil(t, info.Config.RePublish, "the census updated the protected stream %s", interests)
	info, err = c.js.StreamInfo(streamset.MeasureStream)
	require.NoError(t, err)
	require.Nil(t, info.Config.RePublish, "the census left %s's republish", streamset.MeasureStream)
	_, err = c.js.StreamInfo(natsgrant.HoldBarrierStream)
	require.NoError(t, err, "the census removed the hold's barrier")

	report, err = streams.Census(ctx, conn, c.input())
	require.NoError(t, err)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	require.Empty(t, report.Changes, "the second census changed something: %v", report.Lines())
	require.Len(t, report.Failures, 1, "the second census: %v", report.Lines())
	requireFinding(t, report.Failures, interests, "", "republish")
}

// The census keeps the intake's stores (stores.Declared), rows of the topology table that the
// declared set holds and the census hub makes with it: the delivery stream with its two route
// durables, and the body store with a reader's ordered consumer. A census that removed them would
// take every delivery and body the receiver acknowledged. Two censuses change nothing, and every
// store, durable and body stays.
func TestTheCensusKeepsTheIntakeStores(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	durables := map[string][]string{}
	var bodiesStream string
	var body natsgo.ObjectStore
	for _, store := range stores.Declared(1) {
		switch {
		case store.Stream != nil:
			name := store.Stream.Name
			for _, durable := range store.Consumers {
				_, err := c.js.AddConsumer(name, &durable, natsgo.Context(ctx))
				require.NoError(t, err)
				durables[name] = append(durables[name], durable.Durable)
			}
		case store.Object != nil:
			var err error
			body, err = c.js.ObjectStore(store.Object.Bucket)
			require.NoError(t, err, "the census hub did not make the declared body store")
			_, err = body.PutBytes("body", []byte("a stored body"))
			require.NoError(t, err)
			bodiesStream = "OBJ_" + store.Object.Bucket
		}
	}
	require.Len(t, durables, 1, "stores.Declared names no delivery stream with durables")
	require.NotEmpty(t, bodiesStream, "stores.Declared names no body store")
	watcher, err := body.Watch()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, watcher.Stop()) })
	readers := c.consumers(t, bodiesStream)
	require.NotEmpty(t, readers, "the body store's watcher made no ordered consumer")

	conn := c.connect(t, operatorInbox, nil)
	for range 2 {
		report, err := streams.Census(ctx, conn, c.input())
		require.NoError(t, err)
		require.Equal(t, []string{"CLEAN"}, report.Lines())
	}
	for stream, names := range durables {
		left := c.consumers(t, stream)
		for _, name := range names {
			require.Contains(t, left, name, "the census removed the intake's durable %s", name)
		}
	}
	require.ElementsMatch(t, readers, c.consumers(t, bodiesStream), "the census removed the body store's reader")
	got, err := body.GetBytes("body")
	require.NoError(t, err, "the census removed the intake's body store")
	require.Equal(t, "a stored body", string(got))
}

// Removing the task bucket from the active declarations must not turn its existing physical
// stream into an undeclared-stream deletion. The actual census keeps its whole configuration,
// creation time, state and exact stored sentinel. PLANT is still removed, so retention is not
// a blanket exemption.
func TestStreamsCensusRetainsTaskStreamOutsideActiveDeclarations(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	const taskStream = "KV_legion_tasks"
	active := slices.DeleteFunc(streamset.Declared(streamset.Settings{}), func(stream streamset.Stream) bool {
		return stream.Name == taskStream
	})
	_, found := streamset.Find(active, taskStream)
	require.False(t, found, "the regression must run without an active task declaration")

	info, err := c.js.StreamInfo(taskStream)
	require.NoError(t, err)
	config := info.Config
	config.Description = "retained task data"
	_, err = c.js.UpdateStream(&config)
	require.NoError(t, err)
	payload := []byte("task sentinel: keep these exact bytes\n")
	ack, err := c.js.Publish("$KV.legion_tasks.sentinel", payload)
	require.NoError(t, err)
	before, err := c.js.StreamInfo(taskStream)
	require.NoError(t, err)
	require.Equal(t, uint64(1), before.State.Msgs)
	stored, err := c.js.GetMsg(taskStream, ack.Sequence)
	require.NoError(t, err)
	require.Equal(t, ack.Sequence, stored.Sequence)
	require.Equal(t, payload, stored.Data)
	_, err = c.js.AddStream(&natsgo.StreamConfig{Name: "PLANT", Subjects: []string{"plant.>"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	writes := testnats.WatchStreamWrites(t, c.url, "DELETE", "PURGE")
	conn := c.connect(t, operatorInbox, nil)

	report, err := streams.CensusWithDeclared(t.Context(), conn, c.input(), active)
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	require.Equal(t, []streams.Finding{{Stream: "PLANT", What: "undeclared"}}, report.Failures)
	require.Equal(t, []streams.Finding{{Stream: "PLANT", What: "removed"}}, report.Changes)
	require.Equal(t, []string{"$JS.API.STREAM.DELETE.PLANT"}, writes.Take(t))
	_, err = c.js.StreamInfo("PLANT")
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound)

	after, err := c.js.StreamInfo(taskStream)
	require.NoError(t, err)
	require.Equal(t, before.Config, after.Config, "the census changed the retained configuration")
	require.Equal(t, before.Created, after.Created, "the census recreated the retained stream")
	require.Equal(t, before.State, after.State, "the census changed the retained stream's state")
	left, err := c.js.GetMsg(taskStream, ack.Sequence)
	require.NoError(t, err)
	require.Equal(t, stored, left, "the census changed the sentinel's sequence, subject, headers, time or payload")
	require.Equal(t, ack.Sequence, left.Sequence)
	require.Equal(t, payload, left.Data)
}

// Retention exempts only undeclared-stream deletion. Without an active task row, a republish is
// still removed and an undeclared consumer is still reconciled, without losing the stored task.
func TestStreamsCensusRetainedTaskStreamStillReconciles(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	const taskStream = "KV_legion_tasks"
	active := slices.DeleteFunc(streamset.Declared(streamset.Settings{}), func(stream streamset.Stream) bool {
		return stream.Name == taskStream
	})
	info, err := c.js.StreamInfo(taskStream)
	require.NoError(t, err)
	config := info.Config
	config.RePublish = &natsgo.RePublish{Source: "$KV.legion_tasks.sentinel", Destination: "plant.tasks"}
	_, err = c.js.UpdateStream(&config)
	require.NoError(t, err)
	payload := []byte("retained through republish repair")
	ack, err := c.js.Publish("$KV.legion_tasks.sentinel", payload)
	require.NoError(t, err)
	_, err = c.js.AddConsumer(taskStream, &natsgo.ConsumerConfig{
		Durable: "plant", FilterSubject: "$KV.legion_tasks.>", AckPolicy: natsgo.AckExplicitPolicy,
	})
	require.NoError(t, err)
	writes := testnats.WatchStreamWrites(t, c.url, "DELETE", "PURGE")
	conn := c.connect(t, operatorInbox, nil)

	report, err := streams.CensusWithDeclared(t.Context(), conn, c.input(), active)
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	requireFinding(t, report.Failures, taskStream, "", "republish")
	require.Contains(t, report.Changes, streams.Finding{Stream: taskStream, What: "updated back to the build's configuration, without republish"})
	requireFinding(t, report.Failures, taskStream, "plant", "matches no declared consumer")
	require.Contains(t, report.Changes, streams.Finding{Stream: taskStream, Consumer: "plant", What: "removed"})
	require.Equal(t, []string{"$JS.API.STREAM.UPDATE." + taskStream}, writes.Take(t))
	after, err := c.js.StreamInfo(taskStream)
	require.NoError(t, err)
	require.Nil(t, after.Config.RePublish)
	require.Equal(t, info.Created, after.Created, "the repair recreated the retained stream")
	require.Equal(t, uint64(1), after.State.Msgs)
	left, err := c.js.GetMsg(taskStream, ack.Sequence)
	require.NoError(t, err)
	require.Equal(t, ack.Sequence, left.Sequence)
	require.Equal(t, payload, left.Data)
	require.NotContains(t, c.consumers(t, taskStream), "plant")

	report, err = streams.CensusWithDeclared(t.Context(), conn, c.input(), active)
	require.NoError(t, err)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	require.Empty(t, report.Changes)
	require.Empty(t, writes.Take(t), "the second census sent a stream write")
}

// A retired task stream is still subject to the stop for a setting the server cannot turn off.
func TestStreamsCensusRetainedTaskStreamStillRefusesSealed(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	const taskStream = "KV_legion_tasks"
	active := slices.DeleteFunc(streamset.Declared(streamset.Settings{}), func(stream streamset.Stream) bool {
		return stream.Name == taskStream
	})
	info, err := c.js.StreamInfo(taskStream)
	require.NoError(t, err)
	config := info.Config
	config.Sealed = true
	_, err = c.js.UpdateStream(&config)
	require.NoError(t, err)
	writes := testnats.WatchStreamWrites(t, c.url, "DELETE", "PURGE")

	report, err := streams.CensusWithDeclared(t.Context(), c.connect(t, operatorInbox, nil), c.input(), active)
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	requireFinding(t, report.Failures, taskStream, "", "sealed")
	require.Empty(t, report.Changes)
	require.Empty(t, writes.Take(t))
	after, err := c.js.StreamInfo(taskStream)
	require.NoError(t, err)
	require.True(t, after.Config.Sealed)
	require.Equal(t, info.Created, after.Created)
}

// The census takes its listings inside the meta barrier, and decides and changes nothing until the
// barrier answers that one meta leader answered it and the listings: with a barrier that runs the
// listings and then answers that the meta group moved to another term, the census is UNKNOWN,
// naming that, and PLANT, an undeclared stream, stays. A census given no meta barrier is UNKNOWN
// too, and PLANT stays. Then a barrier that answers one meta leader makes an undeclared stream
// BEFORE and an undeclared consumer before on the notification stream just before it runs the
// listing, and another pair, AFTER and after, just after the listing returns: the census names and
// removes PLANT and the first pair, which only a listing inside the barrier sees, and neither of
// the second, which a listing after the barrier would see. It fails when the census lists streams
// or consumers outside the barrier, before it or after it.
func TestStreamsCensusListsInsideTheMetaBarrier(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	_, err := c.js.AddStream(&natsgo.StreamConfig{Name: "PLANT", Subjects: []string{"plant.>"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	conn := c.connect(t, operatorInbox, nil)

	in := c.input()
	listed := false
	in.MetaBarrier = func(ctx context.Context, listing func(context.Context) error) error {
		if err := listing(ctx); err != nil {
			return err
		}
		listed = true
		return errors.New("the meta group was at term 4, leader n1, before the barrier, and at term 5, leader n2, after the listing")
	}
	report, err := streams.Census(t.Context(), conn, in)
	require.NoError(t, err)
	require.True(t, listed, "the census gave its barrier no listing: %v", report.Lines())
	require.Equal(t, 2, report.ExitCode(), "%v", report.Lines())
	require.Contains(t, strings.Join(report.Unknown, "\n"), "term 5, leader n2")
	require.Empty(t, report.Changes, "a census whose barrier answered another term changed something")
	_, err = c.js.StreamInfo("PLANT")
	require.NoError(t, err, "a census whose barrier answered another term removed PLANT")

	in.MetaBarrier = nil
	report, err = streams.Census(t.Context(), conn, in)
	require.NoError(t, err)
	require.Equal(t, 2, report.ExitCode(), "%v", report.Lines())
	require.Empty(t, report.Changes, "a census with no meta barrier changed something")
	_, err = c.js.StreamInfo("PLANT")
	require.NoError(t, err, "a census with no meta barrier removed PLANT")

	plant := func(stream, consumer string) {
		_, err := c.js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{consumer + ".>"}, Storage: natsgo.MemoryStorage})
		require.NoError(t, err, "make %s", stream)
		_, err = c.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: consumer, AckPolicy: natsgo.AckExplicitPolicy})
		require.NoError(t, err, "make consumer %s", consumer)
	}
	in = c.input()
	in.MetaBarrier = func(ctx context.Context, listing func(context.Context) error) error {
		plant("BEFORE", "before")
		if err := listing(ctx); err != nil {
			return err
		}
		plant("AFTER", "after")
		return nil
	}
	report, err = streams.Census(t.Context(), conn, in)
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	requireFinding(t, report.Failures, "PLANT", "", "undeclared")
	requireFinding(t, report.Failures, "BEFORE", "", "undeclared")
	requireFinding(t, report.Failures, bus.Stream, "before", "matches no declared consumer")
	for _, finding := range slices.Concat(report.Failures, report.Changes, report.Left) {
		require.False(t, finding.Stream == "AFTER" || finding.Consumer == "after", "the census named %v, made after its barrier's listing: %v", finding, report.Lines())
	}
	for _, stream := range []string{"PLANT", "BEFORE"} {
		_, err = c.js.StreamInfo(stream)
		require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "the census inside one meta leader's barrier left %s", stream)
	}
	_, err = c.js.StreamInfo("AFTER")
	require.NoError(t, err, "the census removed AFTER, made after its barrier's listing")
	left := c.consumers(t, bus.Stream)
	require.NotContains(t, left, "before", "the census inside one meta leader's barrier left the consumer before")
	require.Contains(t, left, "after", "the census removed the consumer after, made after its barrier's listing")
}

// With nothing planted the census is clean and removes nothing.
func TestStreamsCensusOfNothingPlantedIsClean(t *testing.T) {
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	c.writes.Take(t)
	report, err := streams.Census(t.Context(), c.connect(t, operatorInbox, nil), c.input())
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	require.Empty(t, report.Changes)
}

// A notification stream that allows per-message TTL, which nats-server cannot turn off, passes the
// census when the deployment allows it (ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL), and the census changes
// nothing. Control: under settings that leave it off, the same stream stops the census, naming
// allow_msg_ttl; and with the setting on, a bucket's stream that allows TTL stops it too, since
// only the notification stream may carry it.
func TestStreamsCensusKeepsTheNotificationStreamsTTLOnlyUnderTheSetting(t *testing.T) {
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	allowTTL := func(stream string) {
		t.Helper()
		info, err := c.js.StreamInfo(stream)
		require.NoError(t, err)
		config := info.Config
		config.AllowMsgTTL = true
		_, err = c.js.UpdateStream(&config)
		require.NoError(t, err)
	}
	allowTTL(bus.Stream)
	conn := c.connect(t, operatorInbox, nil)
	on := c.input()
	on.Settings.NotificationsAllowMsgTTL = true
	c.writes.Take(t)

	report, err := streams.Census(t.Context(), conn, on)
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	require.Empty(t, report.Changes)
	require.Empty(t, c.writes.Take(t), "the census wrote a stream")

	report, err = streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	requireFinding(t, report.Failures, bus.Stream, "", "allow_msg_ttl, which nats-server cannot turn off")
	require.Empty(t, report.Changes)

	allowTTL("KV_" + bus.LegionAgentBucket)
	c.writes.Take(t)
	report, err = streams.Census(t.Context(), conn, on)
	require.NoError(t, err)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	requireFinding(t, report.Failures, "KV_"+bus.LegionAgentBucket, "", "allow_msg_ttl, which nats-server cannot turn off")
	require.Empty(t, report.Changes)
	require.Empty(t, c.writes.Take(t), "the census wrote a stream")
}

// Dispatch's Legion state intake's durable, made as the intake makes it (its shape,
// bus.DispatchLegionStateConsumer, with a reply inbox of its own), survives the census, as
// Dispatch's delivery and job durables do. Control: a census whose declared consumers leave that
// shape out removes the durable, naming it, as every census did before DeclaredConsumers listed it.
// It fails when the declared set lacks the shape, or when the intake builds its durable on another.
func TestStreamsCensusKeepsDispatchsLegionStateDurable(t *testing.T) {
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	state := bus.DispatchLegionStateConsumer()
	state.DeliverSubject = natsgo.NewInbox()
	_, err := c.js.AddConsumer(bus.Stream, &state)
	require.NoError(t, err)
	conn := c.connect(t, operatorInbox, nil)

	report, err := streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	require.Contains(t, c.consumers(t, bus.Stream), bus.DispatchLegionStateDurable, "the census removed the Legion state durable")

	in := c.input()
	in.Consumers = slices.DeleteFunc(in.Consumers, func(shape streams.ConsumerShape) bool { return shape.Name == bus.DispatchLegionStateDurable })
	report, err = streams.Census(t.Context(), conn, in)
	require.NoError(t, err)
	requireFinding(t, report.Failures, bus.Stream, bus.DispatchLegionStateDurable, "matches no declared consumer")
	require.NotContains(t, c.consumers(t, bus.Stream), bus.DispatchLegionStateDurable, "control: a census without the shape kept the durable")
}

// Dispatch's delivery durable in the fallback form its intake creates while its grant refuses the
// shape's several filters (bus.DispatchDeliveryConsumer with the one filter
// bus.DispatchDeliveryFallbackFilter, and a reply inbox of its own) survives the census. Control:
// a census whose declared consumers leave that form out removes the durable, naming its filter
// subjects. It fails when the declared set lacks the fallback form, or when the intake's fallback
// takes another filter.
func TestStreamsCensusKeepsTheDeliveryDurablesFallbackForm(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	fallback := bus.DispatchDeliveryConsumer()
	fallback.FilterSubject, fallback.FilterSubjects = bus.DispatchDeliveryFallbackFilter, nil
	fallback.DeliverSubject = natsgo.NewInbox()
	_, err := c.js.AddConsumer(bus.Stream, &fallback)
	require.NoError(t, err)
	conn := c.connect(t, operatorInbox, nil)

	report, err := streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	require.Contains(t, c.consumers(t, bus.Stream), bus.DispatchDeliveryDurable, "the census removed the delivery durable's fallback form")

	in := c.input()
	in.Consumers = slices.DeleteFunc(in.Consumers, func(shape streams.ConsumerShape) bool {
		return shape.Name == bus.DispatchDeliveryDurable && slices.Equal(shape.FilterSubjects, []string{bus.DispatchDeliveryFallbackFilter})
	})
	report, err = streams.Census(t.Context(), conn, in)
	require.NoError(t, err)
	requireFinding(t, report.Failures, bus.Stream, bus.DispatchDeliveryDurable, "its filter subjects are")
	require.NotContains(t, c.consumers(t, bus.Stream), bus.DispatchDeliveryDurable, "control: a census without the fallback form kept the durable")
}

// The session listener's retention durable, made as a listener's start makes it
// (bus.RetentionDurableConfig, named bus.RetentionDurable), survives the census on a notification
// stream that runs interest retention, with the events only it keeps: two events stored on a
// subject no other consumer covers are still stored, and still pending on the durable, after the
// census, which changes nothing. Control: a census whose declared consumers leave that shape out
// removes the durable, naming it, as every census did before DeclaredConsumers listed it. It fails
// when the declared set lacks the shape, or when a listener's start builds the durable on another.
func TestStreamsCensusKeepsTheRetentionDurable(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	for _, name := range []string{bus.ListenerDurable("hub"), c.listenerFresh, sessionConsumer} {
		require.NoError(t, c.js.DeleteConsumer(bus.Stream, name))
	}
	retention := bus.RetentionDurableConfig()
	_, err := c.js.AddConsumer(bus.Stream, &retention)
	require.NoError(t, err)
	info, err := c.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	interest := info.Config
	interest.Retention = natsgo.InterestPolicy
	_, err = c.js.UpdateStream(&interest)
	require.NoError(t, err)
	for range 2 {
		_, err := c.js.Publish("notifications.dispatch.issue.EXAMPLE.EXAMPLE-1.updated", []byte("event"))
		require.NoError(t, err)
	}
	before := testwait.Until(t, "the retention durable to count both events", func() (*natsgo.ConsumerInfo, bool) {
		info, err := c.js.ConsumerInfo(bus.Stream, bus.RetentionDurable)
		require.NoError(t, err)
		return info, info.NumPending >= 2
	})
	require.Equal(t, uint64(2), before.NumPending, "the retention durable keeps neither event")
	conn := c.connect(t, operatorInbox, nil)

	report, err := streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	require.Empty(t, report.Changes)
	c.requireConsumerKept(t, bus.Stream, before)
	after, err := c.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.Equal(t, natsgo.InterestPolicy, after.Config.Retention)
	require.Equal(t, uint64(2), after.State.Msgs, "the stream dropped the events the retention durable keeps")

	in := c.input()
	in.Consumers = slices.DeleteFunc(in.Consumers, func(shape streams.ConsumerShape) bool { return shape.Name == bus.RetentionDurable })
	report, err = streams.Census(t.Context(), conn, in)
	require.NoError(t, err)
	requireFinding(t, report.Failures, bus.Stream, bus.RetentionDurable, "matches no declared consumer")
	require.NotContains(t, c.consumers(t, bus.Stream), bus.RetentionDurable, "control: a census without the shape kept the retention durable")
}

// pullWithAFloor makes name a pull durable of the notification stream with explicit
// acknowledgement and the one filter, stores three events on subject, which filter admits, and
// acknowledges the first, so the durable holds an ack floor, and returns its info.
func (c *census) pullWithAFloor(t *testing.T, name, filter, subject string) *natsgo.ConsumerInfo {
	t.Helper()
	_, err := c.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: name, FilterSubject: filter, AckPolicy: natsgo.AckExplicitPolicy})
	require.NoError(t, err)
	for range 3 {
		_, err := c.js.Publish(subject, []byte("event"))
		require.NoError(t, err)
	}
	sub, err := c.js.PullSubscribe(filter, name, natsgo.Bind(bus.Stream, name))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sub.Unsubscribe()) })
	delivered, err := sub.Fetch(1)
	require.NoError(t, err)
	require.Len(t, delivered, 1)
	require.NoError(t, delivered[0].AckSync())
	info := testwait.Until(t, name+" to count the two events that it has not delivered", func() (*natsgo.ConsumerInfo, bool) {
		info, err := c.js.ConsumerInfo(bus.Stream, name)
		require.NoError(t, err)
		return info, info.NumPending >= 2
	})
	require.Equal(t, uint64(1), info.AckFloor.Consumer, "%s holds no ack floor", name)
	require.Equal(t, uint64(2), info.NumPending, "%s", name)
	return info
}

// The census keeps the durables of the notification stream that natsgrant's grants read and that
// no other row here holds, each with its ack floor, delivery and pending count: the OSS Verify
// runner's ossv-find-builder, the consumer drill's clickhouse-drill and the merge bot's
// merge-bot-runner-events, each a pull consumer with explicit acknowledgement under the filter its
// maker chose; the listener's listener-ci-repairs, under the filter its listener declares;
// proof-frontier-dispatch-EXAMPLE, a pull consumer with explicit acknowledgement and its project's
// one filter; and each of fan-out's readers of the log, as provisioning makes it. Under the proof-frontier prefix it removes, naming why, a durable
// of any other shape: one filtered to another project's events, one with two filters, a push one,
// and one whose suffix is no project key. A second census changes nothing.
func TestStreamsCensusKeepsTheDurablesTheGrantsRead(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	frontier := natsgrant.ProofFrontierDurablePrefix + "EXAMPLE"
	kept := []*natsgo.ConsumerInfo{
		c.pullWithAFloor(t, natsgrant.OSSVFindDurable, "notifications.github.example.>", "notifications.github.example.push"),
		c.pullWithAFloor(t, natsgrant.ConsumerDrillDurable, "notifications.github.drill.>", "notifications.github.drill.push"),
		c.pullWithAFloor(t, bus.DispatchMergeBotRunnerDurable, "notifications.legion.EXAMPLE.mergebot.run.>", "notifications.legion.EXAMPLE.mergebot.run.started"),
		c.pullWithAFloor(t, bus.ListenerCIRepairsDurable, bus.ListenerCIRepairsDurableConfig().FilterSubject, "notifications.github.example-org.example-repo.ci.repair"),
		c.pullWithAFloor(t, frontier, natsgrant.ProofFrontierFilter("EXAMPLE"), "notifications.dispatch.issue.EXAMPLE.EXAMPLE-1.updated"),
	}
	readers := topology.FanoutLogReaders()
	_, absent, err := reconcile.ApplyReaders(testwait.Context(t), c.admin, readers)
	require.NoError(t, err)
	require.Empty(t, absent)
	for _, reader := range readers {
		info, err := c.js.ConsumerInfo(reader.Stream, reader.Consumer.Config.Durable)
		require.NoError(t, err)
		kept = append(kept, info)
	}
	removed := map[string]struct {
		config natsgo.ConsumerConfig
		why    string
	}{
		"OTHER":   {natsgo.ConsumerConfig{FilterSubject: natsgrant.ProofFrontierFilter("EXAMPLE")}, "its filter subjects are"},
		"TWO":     {natsgo.ConsumerConfig{FilterSubjects: []string{natsgrant.ProofFrontierFilter("TWO"), "notifications.github.>"}}, "its filter subjects are"},
		"PUSH":    {natsgo.ConsumerConfig{FilterSubject: natsgrant.ProofFrontierFilter("PUSH"), DeliverSubject: natsgo.NewInbox()}, "its deliver subject is"},
		"example": {natsgo.ConsumerConfig{FilterSubject: "notifications.dispatch.issue.example.>"}, "matches no declared consumer"},
	}
	for suffix, planted := range removed {
		config := planted.config
		config.Durable, config.AckPolicy = natsgrant.ProofFrontierDurablePrefix+suffix, natsgo.AckExplicitPolicy
		_, err := c.js.AddConsumer(bus.Stream, &config)
		require.NoError(t, err)
	}
	conn := c.connect(t, operatorInbox, nil)

	report, err := streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	left := c.consumers(t, bus.Stream)
	for suffix, planted := range removed {
		name := natsgrant.ProofFrontierDurablePrefix + suffix
		requireFinding(t, report.Failures, bus.Stream, name, planted.why)
		require.NotContains(t, left, name, "the census kept %s", name)
	}
	for _, before := range kept {
		c.requireConsumerKept(t, bus.Stream, before)
	}

	report, err = streams.Census(t.Context(), conn, c.input())
	require.NoError(t, err)
	require.Equal(t, []string{"CLEAN"}, report.Lines())
}

// A push consumer under the OSS Verify runner's name the census removes, naming its deliver
// subject: its creator chooses where a push consumer delivers (natsgrant.OSSVFindConsumers), and
// the runner reads a pull durable.
func TestStreamsCensusRemovesAPushOSSVFindDurable(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	_, err := c.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: natsgrant.OSSVFindDurable, FilterSubject: "notifications.github.>", DeliverSubject: natsgo.NewInbox(), AckPolicy: natsgo.AckExplicitPolicy,
	})
	require.NoError(t, err)

	report, err := streams.Census(t.Context(), c.connect(t, operatorInbox, nil), c.input())
	require.NoError(t, err)
	requireFinding(t, report.Failures, bus.Stream, natsgrant.OSSVFindDurable, "its deliver subject is")
	require.NotContains(t, c.consumers(t, bus.Stream), natsgrant.OSSVFindDurable)
}

// Behind the auth service the held operator may delete no protected consumer but dispatch-ci and the
// retention generations before the build's (natsgrant.ProtectedConsumers.Deny). So a census that
// finds Dispatch's delivery durable in another shape fails naming it, stops there and leaves it; the
// other rows' operator holds its grant without those denies, and there such a durable is removed.
// Control: the same connection removes a consumer whose name is not protected.
func TestStreamsCensusLeavesAProtectedConsumerBehindTheAuthService(t *testing.T) {
	t.Parallel()
	url, admin := serviceHub(t, "operator/-/*", "operator-token", testnatscallout.Held())
	js, err := admin.JetStream(natsgo.MaxWait(30 * time.Second))
	require.NoError(t, err)
	c := &census{hub: &hub{url: url, admin: admin, js: js}}
	c.makeDeclared(t, streamset.Settings{})
	// The server answers a refused request with an asynchronous error alone, which ends the census's
	// wait for an answer here.
	ctx, refuse := context.WithCancelCause(t.Context())
	defer refuse(nil)
	operator, err := natsgo.Connect(url, natsgo.UserInfo(natscred.ServiceUser, "operator-token"), natsgo.CustomInboxPrefix(operatorInbox), natsgo.Timeout(10*time.Second),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { refuse(err) }))
	require.NoError(t, err)
	t.Cleanup(operator.Close)
	censusOf := func(planted string) streams.Report {
		t.Helper()
		_, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: planted, FilterSubject: "notifications.github.>", AckPolicy: natsgo.AckExplicitPolicy})
		require.NoError(t, err)
		report, err := streams.Census(ctx, operator, c.input())
		require.NoError(t, err)
		require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
		return report
	}

	requireFinding(t, censusOf("stray").Changes, bus.Stream, "stray", "removed")
	require.NoError(t, context.Cause(ctx), "the hub refused the census a request")
	report := censusOf(bus.DispatchDeliveryDurable)
	requireFinding(t, report.Failures, bus.Stream, bus.DispatchDeliveryDurable, "its delete failed")
	require.ErrorContains(t, context.Cause(ctx), `Publish to "$JS.API.CONSUMER.DELETE.`+bus.Stream+"."+bus.DispatchDeliveryDurable+`"`)
	require.Empty(t, report.Changes)
	require.Contains(t, c.consumers(t, bus.Stream), bus.DispatchDeliveryDurable)
}

// A listener that runs an earlier build still reads its durable, which filters on that build's
// notification subjects (bus.StreamSubjects), so the census leaves such a durable as it is: one on
// this build's whole list, and one on a list without the lanes the stream does not carry. A
// listener's durable that names any other subject is removed, and so is one on that list that
// delivers to no reply inbox.
func TestStreamsCensusKeepsAnEarlierListenersDurable(t *testing.T) {
	t.Parallel()
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	leave := func(machineID, deliver string, filters []string) *natsgo.ConsumerInfo {
		t.Helper()
		config := listenerConsumer(bus.ListenerDurable(machineID))
		config.DeliverSubject, config.FilterSubject, config.FilterSubjects = deliver, "", filters
		_, err := c.js.AddConsumer(bus.Stream, config)
		require.NoError(t, err)
		info, err := c.js.ConsumerInfo(bus.Stream, config.Durable)
		require.NoError(t, err)
		return info
	}
	whole := leave("whole", natsgo.NewInbox(), bus.StreamSubjects())
	fewer := leave("fewer", natsgo.NewInbox(), slices.DeleteFunc(bus.StreamSubjects(), func(subject string) bool { return !slices.Contains(bus.StreamCarriedSubjects(), subject) }))
	other := leave("other", natsgo.NewInbox(), []string{"notifications.agent.>", "notifications.dispatch.issue.PRIV.>"})
	plant := leave("plant", "_INBOX.plant", bus.StreamSubjects())
	in := c.input()
	in.Consumers = streams.DeclaredConsumers(streams.ConsumerSet{ListenerMachineIDs: []string{"hub", "whole", "fewer", "other", "plant"}})

	report, err := streams.Census(t.Context(), c.connect(t, operatorInbox, nil), in)
	require.NoError(t, err)
	for _, kept := range []*natsgo.ConsumerInfo{whole, fewer} {
		t.Run("keeps "+kept.Name, func(t *testing.T) { c.requireConsumerKept(t, bus.Stream, kept) })
	}
	for _, removed := range []*natsgo.ConsumerInfo{other, plant} {
		t.Run("removes "+removed.Name, func(t *testing.T) {
			requireFinding(t, report.Changes, bus.Stream, removed.Name, "removed")
			require.NotContains(t, c.consumers(t, bus.Stream), removed.Name)
		})
	}
	require.Len(t, report.Changes, 2, "%v", report.Lines())
}

// Every durable of the notification stream that natsgrant's grants name
// (natsgrant.NotificationDurables) has a declared consumer shape that takes its name, a family's
// through a member, so a hold's census keeps the durable a grant reads; natscallout's
// TestEveryNotificationDurableAGrantNamesIsListed holds every grant to that list.
func TestTheCensusDeclaresEveryDurableTheGrantsName(t *testing.T) {
	t.Parallel()
	members := map[string]string{
		bus.ListenerDurable(""):              bus.ListenerDurable("hub"),
		natsgrant.ProofFrontierDurablePrefix: natsgrant.ProofFrontierDurablePrefix + "EXAMPLE",
	}
	shapes := streams.DeclaredConsumers(streams.ConsumerSet{ListenerMachineIDs: []string{"hub"}})
	for _, durable := range natsgrant.NotificationDurables() {
		name := durable.Name
		if durable.Family {
			member, ok := members[durable.Name]
			require.True(t, ok, "no member of the family %q is named here to look for: name one", durable.Name)
			name = member
		}
		require.True(t, slices.ContainsFunc(shapes, func(shape streams.ConsumerShape) bool {
			_, takes := shape.For(name)
			return shape.Stream == bus.Stream && takes
		}), "no declared consumer shape takes the durable %s, so a hold's census deletes it", name)
	}
}

// An edge listener's consumers deliver under its machine's own inbox prefix
// (natsgrant.EdgeInboxPrefix, cmd/listener in edge mode), not nats.go's _INBOX: the census keeps
// the durable of listener x, a declared machine, delivering to _INBOX_envoy_edge_x.<nuid>, and a
// watcher's ordered consumer on a declared bucket delivering there too, and removes a watcher that
// delivers under the prefix of a machine the deployment does not declare. Control: a census that
// took only _INBOX.<nuid> for a reply inbox, which removed the edge listener's durable and watcher.
func TestStreamsCensusKeepsAnEdgeListenersConsumers(t *testing.T) {
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	durable := listenerConsumer(bus.ListenerDurable("x"))
	durable.DeliverSubject = natsgrant.EdgeInboxPrefix("x") + "." + nuid.Next()
	_, err := c.js.AddConsumer(bus.Stream, durable)
	require.NoError(t, err)
	interests := "KV_" + bus.InterestBucket
	watcher := func(machine string) string {
		info, err := c.js.AddConsumer(interests, &natsgo.ConsumerConfig{
			DeliverSubject: natsgrant.EdgeInboxPrefix(machine) + "." + nuid.Next(), AckPolicy: natsgo.AckNonePolicy,
			FilterSubject: "$KV." + bus.InterestBucket + ".>", InactiveThreshold: 5 * time.Minute,
		})
		require.NoError(t, err)
		return info.Name
	}
	kept, planted := watcher("x"), watcher("y")

	report, err := streams.Census(t.Context(), c.connect(t, operatorInbox, nil), c.input())
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	requireFinding(t, report.Failures, interests, planted, "matches no declared consumer")
	require.Contains(t, c.consumers(t, bus.Stream), bus.ListenerDurable("x"), "the census removed the edge listener's durable: %v", report.Lines())
	left := c.consumers(t, interests)
	require.Contains(t, left, kept, "the census removed the edge listener's watcher: %v", report.Lines())
	require.NotContains(t, left, planted, "the census kept a watcher delivering under an undeclared machine's prefix")
}

// A census that cannot list every stream is UNKNOWN, exit 2, and changes nothing: under a held
// grant without STREAM.NAMES, as the held lists were before the census needed it, the names never
// agree with the list. A census outside a hold, or before every family is converted, refuses by
// name.
func TestStreamsCensusThatCannotListIsUnknown(t *testing.T) {
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	var withoutNames natsgrant.Permissions
	withoutNames.Subscribe = held.Subscribe
	for _, entry := range held.Publish {
		if entry != "$JS.API.STREAM.NAMES" {
			withoutNames.Publish = append(withoutNames.Publish, entry)
		}
	}
	c := startCensus(t, withoutNames)
	_, err := c.js.AddStream(&natsgo.StreamConfig{Name: "PLANT", Subjects: []string{"plant.>"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	conn := c.connect(t, operatorInbox, nil)
	report, err := streams.Census(t.Context(), briefly{conn, 2 * time.Second}, c.input())
	require.NoError(t, err)
	require.Equal(t, 2, report.ExitCode(), "%v", report.Lines())
	require.Contains(t, report.Unknown[0], "$JS.API.STREAM.NAMES")
	require.Empty(t, report.Changes)
	_, err = c.js.StreamInfo("PLANT")
	require.NoError(t, err, "an UNKNOWN census removed a stream")

	in := c.input()
	in.Phase = phase(natsgrant.OperatorPhasePrepare)
	_, err = streams.Census(t.Context(), conn, in)
	require.ErrorIs(t, err, streams.ErrWrongPhase)
	in = c.input()
	in.Cutovers = func(context.Context) (map[string]string, error) {
		return map[string]string{"session": streams.CutoverDone}, nil
	}
	_, err = streams.Census(t.Context(), conn, in)
	require.ErrorIs(t, err, streams.ErrNotConverted)
	require.ErrorContains(t, err, "dispatch (no row)")
}

// Under a hold no creator runs, so a consumer in a family's fresh form, <base>~<nuid>, that no
// selection record names is the orphan of a crashed create: for each family, a listener's durable,
// Dispatch's delivery durable and a daemon's, the census removes the unrecorded fresh name, naming
// it, and keeps the recorded one.
func TestStreamsCensusRemovesAnUnrecordedFreshName(t *testing.T) {
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	daemon := streams.ConsumerShape{
		Stream: bus.Stream, Name: "legion-go-PUB-github", FilterSubjects: []string{"notifications.github.>"}, AckPolicy: natsgo.AckExplicitPolicy,
	}
	create := map[string]func(name string) *natsgo.ConsumerConfig{
		"session": listenerConsumer,
		"dispatch": func(name string) *natsgo.ConsumerConfig {
			config := bus.DispatchDeliveryConsumer()
			config.Durable = name
			config.DeliverSubject = natsgo.NewInbox()
			return &config
		},
		"daemon/PUB": func(name string) *natsgo.ConsumerConfig {
			return &natsgo.ConsumerConfig{Durable: name, FilterSubjects: daemon.FilterSubjects, AckPolicy: natsgo.AckExplicitPolicy}
		},
	}
	bases := map[string]string{"session": bus.ListenerDurable("hub"), "dispatch": bus.DispatchDeliveryDurable, "daemon/PUB": daemon.Name}
	in := c.input()
	freshNames := map[string][]string{"session": {c.listenerFresh}}
	in.RecordedFreshNames = func(context.Context) (map[string][]string, map[string]string, error) { return freshNames, nil, nil }
	in.Consumers = streams.DeclaredConsumers(streams.ConsumerSet{ListenerMachineIDs: []string{"hub", "x"}, Daemons: []streams.ConsumerShape{daemon}})
	unrecorded := map[string]string{}
	var recorded []string
	for family, base := range bases {
		kept, orphan := base+"~"+nuid.Next(), base+"~"+nuid.Next()
		if family == "session" {
			kept = c.listenerFresh
		} else {
			_, err := c.js.AddConsumer(bus.Stream, create[family](kept))
			require.NoError(t, err)
			freshNames[family] = append(freshNames[family], kept)
		}
		_, err := c.js.AddConsumer(bus.Stream, create[family](orphan))
		require.NoError(t, err)
		unrecorded[family] = orphan
		recorded = append(recorded, kept)
	}

	report, err := streams.Census(t.Context(), c.connect(t, operatorInbox, nil), in)
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	left := c.consumers(t, bus.Stream)
	for family, orphan := range unrecorded {
		requireFinding(t, report.Failures, bus.Stream, orphan, "no selection record names")
		require.NotContains(t, left, orphan, "the census kept %s's unrecorded fresh name", family)
	}
	for _, kept := range recorded {
		require.Contains(t, left, kept, "the census removed a recorded fresh name")
	}
}

// A consumer of a family whose store is gone (the gone names CensusInput.RecordedFreshNames
// reads) is left as it is and named, whatever its configuration, in its own name or its fresh form:
// the records that alone tell an orphan from a selected name went with the store, which is no
// evidence to delete anything. Each is printed LEFT with why, and counted as neither a change nor a
// failure, so a census that finds only those is clean.
func TestStreamsCensusLeavesAGoneStoresConsumers(t *testing.T) {
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	const gone, why = "legion-go-GONE-github", "the project's store is gone"
	fresh := gone + "~" + nuid.Next()
	for _, name := range []string{gone, fresh} {
		_, err := c.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
			Durable: name, FilterSubject: "notifications.dispatch.issue.*.>", AckPolicy: natsgo.AckNonePolicy,
		})
		require.NoError(t, err)
	}
	in := c.input()
	in.RecordedFreshNames = func(context.Context) (map[string][]string, map[string]string, error) {
		return map[string][]string{"session": {c.listenerFresh}}, map[string]string{gone: why}, nil
	}

	report, err := streams.Census(t.Context(), c.connect(t, operatorInbox, nil), in)
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	require.Empty(t, report.Changes)
	left := c.consumers(t, bus.Stream)
	for _, name := range []string{gone, fresh} {
		require.Contains(t, left, name, "the census removed a gone store's consumer")
		require.Contains(t, report.Lines(), "LEFT "+bus.Stream+" consumer "+name+": "+why)
	}
}

// The census reads the recorded fresh names after its barrier on their bucket: a record committed
// just before the barrier, as one the leader had not yet applied after the hold's restart, is read,
// and its durable kept. The probe writes the listener's second fresh name into the records from the
// barrier callback itself, so a census that read the names before its barrier would miss it and
// remove that durable as an unrecorded fresh name.
func TestStreamsCensusReadsFreshNamesAfterItsBarrier(t *testing.T) {
	c := startCensus(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	late := bus.ListenerDurable("hub") + "~" + nuid.Next()
	_, err := c.js.AddConsumer(bus.Stream, listenerConsumer(late))
	require.NoError(t, err)
	records := map[string][]string{"session": {c.listenerFresh}}
	in := c.input()
	barrier := in.Barrier
	in.Barrier = func(ctx context.Context, bucket string) error {
		if bucket == bus.SessionConsumersBucket {
			records["session"] = append(records["session"], late)
		}
		return barrier(ctx, bucket)
	}
	in.RecordedFreshNames = func(context.Context) (map[string][]string, map[string]string, error) {
		c.freshAt.Store(c.calls.Add(1))
		return map[string][]string{"session": slices.Clone(records["session"])}, nil, nil
	}

	report, err := streams.Census(t.Context(), c.connect(t, operatorInbox, nil), in)
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	require.Contains(t, c.consumers(t, bus.Stream), late, "the census removed a durable whose record was written before its barrier")
	require.Less(t, c.barrierAt.Load(), c.freshAt.Load(), "the census read the fresh names before its barrier")
}
