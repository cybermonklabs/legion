package streams_test

import (
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// nativeProfiles are test profiles, not production rows: a no-rollup bucket and a work-queue
// stream with one pull durable. They copy the table's bucket and revisions rows for their topology
// stamps, with names, subjects, limits and retention of their own. The work queue's owner chooses
// its age; work-queue retention imposes none. streamset.Row is the same conversion Declared uses.
func nativeProfiles(t *testing.T) ([]topology.Store, []streamset.Stream) {
	t.Helper()
	var bucket, queue *topology.Store
	table := topology.DeclaredFor(topology.Inputs{Replicas: 1})
	for index := range table {
		row := &table[index]
		if bucket == nil && row.Bucket != nil {
			bucket = row
		}
		if row.Name() == topology.CIRevisionsStream {
			queue = row
		}
	}
	require.NotNil(t, bucket, "the table holds no bucket row")
	require.NotNil(t, queue, "the table holds no revisions row")
	bucket.Bucket = &nats.KeyValueConfig{Bucket: "no_rollup_profile", Storage: nats.FileStorage, MaxBytes: 1 << 20, Replicas: 1}
	bucket.Consumers, bucket.AllowMsgTTL, bucket.AllowAtomic, bucket.NoRollup = nil, false, false, true
	queue.Stream = &nats.StreamConfig{
		Name: "WORK_QUEUE_PROFILE", Subjects: []string{"work.queue.profile.>"}, Storage: nats.FileStorage,
		Retention: nats.WorkQueuePolicy, Discard: nats.DiscardNew, MaxBytes: 1 << 20, Replicas: 1, MaxAge: time.Hour,
	}
	require.Len(t, queue.Consumers, 1, "the revisions row holds no single durable to copy")
	queue.Consumers[0].Config.Durable = "work-queue-profile"
	queue.Consumers[0].Config.FilterSubject = queue.Stream.Subjects[0]
	stores := []topology.Store{*bucket, *queue}
	var rows []streamset.Stream
	for _, row := range stores {
		rows = append(rows, streamset.Row(row, streamset.Settings{Replicas: 1}))
	}
	return stores, rows
}

// The operator's update creates a no-rollup bucket by one STREAM.CREATE. The topology apply route
// can make the same bucket, and makes the work-queue stream and its declared durable. KV puts and
// gets work, roll-up publishes are refused, and an acknowledged work-queue message leaves. A
// second update, apply and census send no configuration write and keep both profiles unchanged.
func TestStreamsProvisionNoRollupAndWorkQueueProfiles(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"streams update", "topology apply"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			stores, rows := nativeProfiles(t)
			bucket, queue := rows[0], rows[1]
			c := startCensus(t, atomicGrant(rows))
			ctx := testwait.Context(t)
			nc := c.connect(t, operatorInbox, nil)
			held := phase(natsgrant.OperatorPhaseHeld)
			c.writes.Take(t)
			if route == "streams update" {
				report, err := streams.UpdateRows(ctx, nc, rows[:1], held)
				require.NoError(t, err)
				require.Zero(t, report.ExitCode(), "%v", report.Lines())
				require.Equal(t, []streams.Finding{{Stream: bucket.Name, What: "made"}}, report.Changes)
			} else {
				changes, err := reconcile.Apply(ctx, c.admin, stores[:1], reconcile.FixedNames)
				require.NoError(t, err)
				require.Equal(t, []reconcile.Change{{Stream: bucket.Name}}, changes)
			}
			require.Equal(t, []string{"$JS.API.STREAM.CREATE." + bucket.Name}, c.writes.Take(t))
			info, err := c.js.StreamInfo(bucket.Name)
			require.NoError(t, err)
			require.False(t, info.Config.AllowRollup, "the no-rollup bucket was made with allow_rollup_hdrs")

			kv, err := c.js.KeyValue(bucket.Bucket.Bucket)
			require.NoError(t, err)
			_, err = kv.Put("key", []byte("kept value"))
			require.NoError(t, err)
			entry, err := kv.Get("key")
			require.NoError(t, err)
			require.Equal(t, []byte("kept value"), entry.Value())
			rollup := nats.NewMsg("$KV." + bucket.Bucket.Bucket + ".key")
			rollup.Header.Set("Nats-Rollup", "sub")
			rollup.Data = []byte("replacement")
			_, err = c.js.PublishMsg(rollup, nats.Context(ctx))
			var refusal *nats.APIError
			require.ErrorAs(t, err, &refusal, "the server must refuse the roll-up publish")
			require.ErrorContains(t, err, "rollup")
			entry, err = kv.Get("key")
			require.NoError(t, err)
			require.Equal(t, []byte("kept value"), entry.Value(), "the refused roll-up changed the key")

			consumerWrites := testnats.FollowConsumerCreates(t, c.admin, queue.Name)
			changes, err := reconcile.Apply(ctx, c.admin, stores[1:], reconcile.FixedNames)
			require.NoError(t, err)
			durable := stores[1].Consumers[0].Config.Durable
			require.Equal(t, []reconcile.Change{{Stream: queue.Name}, {Stream: queue.Name, Consumer: durable}}, changes)
			require.Len(t, consumerWrites.Take(t), 1, "apply did not create the declared durable")
			info, err = c.js.StreamInfo(queue.Name)
			require.NoError(t, err)
			require.Equal(t, nats.WorkQueuePolicy, info.Config.Retention)
			require.Equal(t, 1, info.State.Consumers)
			_, err = c.js.Publish("work.queue.profile.one", []byte("work"), nats.Context(ctx))
			require.NoError(t, err)
			info, err = c.js.StreamInfo(queue.Name)
			require.NoError(t, err)
			require.EqualValues(t, 1, info.State.Msgs, "the work queue kept no pending message")
			js, err := jetstream.New(c.admin, testnats.RequestTimeout(t))
			require.NoError(t, err)
			consumer, err := js.Consumer(ctx, queue.Name, durable)
			require.NoError(t, err)
			batch, err := consumer.Fetch(1, jetstream.FetchContext(ctx))
			require.NoError(t, err)
			var messages []jetstream.Msg
			for msg := range batch.Messages() {
				messages = append(messages, msg)
			}
			require.NoError(t, batch.Error())
			require.Len(t, messages, 1)
			require.Equal(t, []byte("work"), messages[0].Data())
			require.NoError(t, messages[0].DoubleAck(ctx))
			testwait.Until(t, "the acknowledged work-queue message to leave the stream", func() (uint64, bool) {
				info, err := c.js.StreamInfo(queue.Name, nats.Context(ctx))
				require.NoError(t, err)
				return info.State.Msgs, info.State.Msgs == 0
			})

			c.writes.Take(t)
			changes, err = reconcile.Apply(ctx, c.admin, stores, reconcile.FixedNames)
			require.NoError(t, err)
			require.Empty(t, changes, "a second apply changed a profile")
			require.Empty(t, consumerWrites.Take(t), "a second apply sent a consumer create or update")
			differences, owed, err := reconcile.Check(ctx, c.admin, stores, reconcile.FixedNames)
			require.NoError(t, err)
			require.Empty(t, differences, "check disagrees with the no-rollup or work-queue declaration")
			require.Empty(t, owed)
			report, err := streams.UpdateRows(ctx, nc, rows, held)
			require.NoError(t, err)
			require.Equal(t, []string{"CLEAN"}, report.Lines())
			input := c.input()
			input.Consumers = append(input.Consumers, streams.ConsumerShape{
				Stream: queue.Name, Name: durable, FilterSubjects: stores[1].Stream.Subjects, AckPolicy: nats.AckExplicitPolicy,
			})
			report, err = streams.CensusWithDeclared(ctx, nc, input, slices.Concat(streamset.Declared(streamset.Settings{}), rows))
			require.NoError(t, err)
			require.Equal(t, []string{"CLEAN"}, report.Lines())
			require.Empty(t, c.writes.Take(t), "the second apply, update or census sent a stream write")
			require.Empty(t, consumerWrites.Take(t), "the update or census changed the durable")
			info, err = c.js.StreamInfo(bucket.Name)
			require.NoError(t, err)
			require.False(t, info.Config.AllowRollup)
			info, err = c.js.StreamInfo(queue.Name)
			require.NoError(t, err)
			require.Equal(t, nats.WorkQueuePolicy, info.Config.Retention)
			require.Equal(t, 1, info.State.Consumers)
			require.Zero(t, info.State.Msgs)
		})
	}
}
