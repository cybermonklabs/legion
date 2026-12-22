package bus_test

import (
	"context"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

// operatorMade is a program's environment beside the auth service: ENVOY_STREAMS_OPERATOR_MADE=1,
// and nothing else set.
func operatorMade(name string) (string, bool) {
	if name == bus.StreamsOperatorMadeEnvVar {
		return "1", true
	}
	return "", false
}

// makeNotificationStream makes ENVOY_NOTIFICATIONS on js as the operator would: the stream's own
// subjects, on file, at one copy.
func makeNotificationStream(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	_, err := js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: bus.StreamSubjects(), Storage: natsgo.FileStorage, MaxAge: time.Hour})
	require.NoError(t, err)
}

// requireNotMade fails t unless err is a *bus.StoreNotMadeError of stream, which reads as
// bus.ErrStreamNotMade, whose repair is repair, and returns it.
func requireNotMade(t *testing.T, err error, stream string, repair bus.Repair) *bus.StoreNotMadeError {
	t.Helper()
	require.ErrorIs(t, err, bus.ErrStreamNotMade)
	var notMade *bus.StoreNotMadeError
	require.ErrorAs(t, err, &notMade)
	require.Equal(t, stream, notMade.Stream)
	require.Equal(t, repair, notMade.Repair(), "the repair of %s", stream)
	return notMade
}

// Each missing store's error names its maker's repair (bus.MissingStoreRepair): the topology Job
// for a store of its table, ENVOY_CI_EVENTS and the merge-state, webhook redelivery and presence
// buckets among them, a restart of the hub's session listener for every other store, and
// ErrBucketMissing, with no *bus.StoreNotMadeError, for a copied bucket.
// Where the process makes the store with the variable unset, as an owning start makes the stream
// and an open-or-create bucket open its bucket, the session listener's repair also names the
// variable's removal; an open that does not make the store, and a store with a row, never do. Each
// error keeps the server's answer.
func TestEachMissingStoreNamesItsMakersRepair(t *testing.T) {
	t.Parallel()
	removal := "remove " + bus.StreamsOperatorMadeEnvVar + " from this process"
	for stream, want := range map[string]bus.Repair{
		topology.CIEventsStream:             bus.RepairTopologyJob,
		"KV_" + bus.MergeStateBucket:        bus.RepairTopologyJob,
		"KV_" + bus.WebhookRedeliveryBucket: bus.RepairTopologyJob,
		"KV_envoy_presence":                 bus.RepairTopologyJob,
		bus.Stream:                          bus.RepairSessionListener,
		"KV_" + bus.LegionAgentBucket:       bus.RepairSessionListener,
		"KV_" + bus.RoleClaimBucket:         bus.RepairBucketsCreate,
		"KV_" + bus.KnownSessionBucket:      bus.RepairBucketsCreate,
	} {
		require.Equal(t, want, bus.MissingStoreRepair(stream), "the repair of %s", stream)
	}
	ciEvents := bus.StoreNotMade(topology.CIEventsStream, true, nil)
	requireNotMade(t, ciEvents, topology.CIEventsStream, bus.RepairTopologyJob)
	require.ErrorContains(t, ciEvents, bus.RepairTopologyJob.String())
	require.NotContains(t, ciEvents.Error(), removal, "a store with a row named the variable's removal")
	mergeState := bus.StoreNotMade("KV_"+bus.MergeStateBucket, true, nil)
	require.ErrorContains(t, mergeState, bus.RepairTopologyJob.String())
	require.NotContains(t, mergeState.Error(), removal, "a bucket with a row named the variable's removal")
	notMaking := bus.StoreNotMade(bus.Stream, false, nil)
	require.ErrorContains(t, notMaking, bus.RepairSessionListener.String())
	require.NotContains(t, notMaking.Error(), removal, "a process that never makes the store named the variable's removal")

	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream()
	require.NoError(t, err)
	_, err = bus.ConnectOwningStream([]string{uri}, bus.WithEnvironment(operatorMade))
	started := requireNotMade(t, err, bus.Stream, bus.RepairSessionListener)
	require.True(t, started.ProcessMakesIt, "an owning start makes the stream with the variable unset")
	require.ErrorContains(t, err, bus.RepairSessionListener.String()+", or "+removal)
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "the start's error lost the server's answer")

	makeNotificationStream(t, adminJS)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithEnvironment(operatorMade))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	_, err = bus.EnsureKeyValue(t.Context(), client.Conn, client.JS(), &natsgo.KeyValueConfig{Bucket: bus.LegionAgentBucket, Storage: natsgo.FileStorage})
	opened := requireNotMade(t, err, "KV_"+bus.LegionAgentBucket, bus.RepairSessionListener)
	require.True(t, opened.ProcessMakesIt, "an open-or-create open makes the bucket with the variable unset")
	require.ErrorContains(t, err, removal)
	require.ErrorIs(t, err, natsgo.ErrBucketNotFound, "the open's error lost the server's answer")

	_, err = bus.EnsureKeyValue(t.Context(), client.Conn, client.JS(), &natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: natsgo.FileStorage})
	require.ErrorIs(t, err, bus.ErrBucketMissing)
	var notMade *bus.StoreNotMadeError
	require.False(t, errors.As(err, &notMade), "a missing copied bucket was a *bus.StoreNotMadeError: %v", err)
}

// Beside the auth service (ENVOY_STREAMS_OPERATOR_MADE=1) a start reads its streams and makes
// none: with ENVOY_NOTIFICATIONS missing, ConnectOwningStream stops with a *bus.StoreNotMadeError
// of it that names its maker's repair, and once the stream exists, a start's open of a missing
// KV_legion_agents, a bucket no listener copies, stops the same way. The start asks the server for
// no stream create and no update, and a bucket made outside the start then opens as it is.
func TestAStartStopsOnAMissingStream(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream()
	require.NoError(t, err)
	writes := testnats.WatchStreamWrites(t, uri)

	_, err = bus.ConnectOwningStream([]string{uri}, bus.WithEnvironment(operatorMade))
	requireNotMade(t, err, bus.Stream, bus.RepairSessionListener)
	require.Empty(t, writes.Take(t), "the start asked for a stream write")
	_, err = adminJS.StreamInfo(bus.Stream)
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "the start made the notification stream")

	makeNotificationStream(t, adminJS)
	writes.Take(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithEnvironment(operatorMade))
	require.NoError(t, err, "a start found the stream the operator made and did not go on")
	t.Cleanup(client.Close)

	bucket := &natsgo.KeyValueConfig{Bucket: bus.LegionAgentBucket, Storage: natsgo.FileStorage}
	_, err = bus.EnsureKeyValue(t.Context(), client.Conn, client.JS(), bucket)
	requireNotMade(t, err, "KV_"+bus.LegionAgentBucket, bus.RepairSessionListener)
	_, err = adminJS.StreamInfo("KV_" + bus.LegionAgentBucket)
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "the start made the agent bucket")
	require.Empty(t, writes.Take(t), "the start asked for a stream write")

	made, err := adminJS.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.LegionAgentBucket, Storage: natsgo.FileStorage, TTL: time.Hour})
	require.NoError(t, err)
	_, err = made.Put("agent.a", []byte("ses_a"))
	require.NoError(t, err)
	writes.Take(t)
	kv, err := bus.EnsureKeyValue(t.Context(), client.Conn, client.JS(), bucket)
	require.NoError(t, err, "a start did not open the bucket the operator made")
	entry, err := kv.Get("agent.a")
	require.NoError(t, err)
	require.Equal(t, "ses_a", string(entry.Value()))
	require.Empty(t, writes.Take(t), "the start asked for a stream write")
	info, err := adminJS.StreamInfo("KV_" + bus.LegionAgentBucket)
	require.NoError(t, err)
	require.Equal(t, time.Hour, info.Config.MaxAge, "the start changed the bucket the operator made")
}

// With StreamsOperatorMadeEnvVar set a missing copied bucket (bus.CopiedBuckets) is
// ErrBucketMissing, as it is everywhere: only `envoy-infra buckets create` makes one, and a
// listener's start waits for it again on that error alone (cmd/listener's openExisting), so the
// start holds at its gates rather than ending. The start asks the server for no stream write.
func TestAnOperatorMadeStartAnswersAMissingCopiedBucketAsMissing(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream()
	require.NoError(t, err)
	makeNotificationStream(t, adminJS)
	writes := testnats.WatchStreamWrites(t, uri)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithEnvironment(operatorMade))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	writes.Take(t)

	bucket := &natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: natsgo.FileStorage}
	_, err = bus.EnsureKeyValue(t.Context(), client.Conn, client.JS(), bucket)
	require.ErrorIs(t, err, bus.ErrBucketMissing, "a missing copied bucket was not answered missing")
	require.NotErrorIs(t, err, bus.ErrStreamNotMade, "a missing copied bucket was answered as a store no start makes")
	require.ErrorContains(t, err, "KV_"+bus.RoleClaimBucket)
	require.ErrorContains(t, err, "envoy-infra buckets")
	_, err = adminJS.StreamInfo("KV_" + bus.RoleClaimBucket)
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "the start made the copied bucket")
	require.Empty(t, writes.Take(t), "the start asked for a stream write")
}

// OpenKeyValue makes no bucket, with or without the variable. With the variable it names a missing
// bucket's maker as a start's open does: a bucket with a row is a *bus.StoreNotMadeError of the
// topology Job, a copied bucket ErrBucketMissing, and any other bucket a *bus.StoreNotMadeError of
// the session listener's restart, which names the variable's removal only on a client that keeps
// the bucket (bus.WithKeptBuckets), as a listener does each bucket its start makes. Each error
// still reads as the server's "bucket not found", which a probe of the bucket reads. Without the
// variable the open answers the server's report alone.
func TestAnOperatorMadeOpenNamesAMissingBucketsMaker(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	removal := "remove " + bus.StreamsOperatorMadeEnvVar + " from this process"
	open := func(client *bus.Client, bucket string) error {
		t.Helper()
		_, err := bus.OpenKeyValue(t.Context(), client.Conn, client.JS(), bucket)
		require.ErrorIs(t, err, natsgo.ErrBucketNotFound, "the open of a missing %s lost the server's answer", bucket)
		return err
	}
	connect := func(opts ...bus.ConnectOption) *bus.Client {
		t.Helper()
		client, err := bus.Connect([]string{uri}, opts...)
		require.NoError(t, err)
		t.Cleanup(client.Close)
		return client
	}
	dispatch := connect(bus.WithEnvironment(operatorMade))
	requireNotMade(t, open(dispatch, bus.MergeStateBucket), "KV_"+bus.MergeStateBucket, bus.RepairTopologyJob)
	copied := open(dispatch, bus.CIStateBucket)
	require.ErrorIs(t, copied, bus.ErrBucketMissing)
	require.NotErrorIs(t, copied, bus.ErrStreamNotMade, "a missing copied bucket was answered as a store no start makes")
	require.ErrorContains(t, copied, "KV_"+bus.CIStateBucket)
	agents := requireNotMade(t, open(dispatch, bus.LegionAgentBucket), "KV_"+bus.LegionAgentBucket, bus.RepairSessionListener)
	require.False(t, agents.ProcessMakesIt, "a client that keeps no bucket was taken for its maker")
	require.NotContains(t, agents.Error(), removal)

	listener := connect(bus.WithEnvironment(operatorMade), bus.WithKeptBuckets(bus.LegionAgentBucket))
	kept := requireNotMade(t, open(listener, bus.LegionAgentBucket), "KV_"+bus.LegionAgentBucket, bus.RepairSessionListener)
	require.True(t, kept.ProcessMakesIt, "a client that keeps the bucket makes it with the variable unset")
	require.ErrorContains(t, kept, bus.RepairSessionListener.String()+", or "+removal)

	unset := connect(bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	plain := open(unset, bus.MergeStateBucket)
	require.NotErrorIs(t, plain, bus.ErrStreamNotMade, "an open without the variable named the variable")
	require.NotErrorIs(t, plain, bus.ErrBucketMissing)
}

// Beside the auth service the program runs no keeper and sets no bucket's age: a stream whose
// age, duplicate window and discard differ from this binary's, which a keeper puts back within one
// period, is left as the operator made it, and SetKeyValueMaxAge answers the age the bucket
// carries and writes none. The keeper's period runs on a clocktest.Fake (WithKeepClock), on which a
// keeper arms its first period as it starts (keep), and Close returns only once a keeper the start
// began has ended (awaitKeeper): a fake on which nothing was ever armed once the client has closed
// shows that no keeper ran.
func TestAnOperatorMadeStartKeepsNothing(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream()
	require.NoError(t, err)
	makeNotificationStream(t, adminJS)
	_, err = adminJS.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.SessionBucket, Storage: natsgo.FileStorage, TTL: 5 * time.Minute})
	require.NoError(t, err)
	writes := testnats.WatchStreamWrites(t, uri)

	keeps := clocktest.New(time.Now())
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithEnvironment(operatorMade),
		bus.WithKeepClock(keeps), bus.WithKeptBuckets(bus.SessionBucket))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	age, err := bus.SetKeyValueMaxAge(ctx, client.Conn, client.JS(), bus.SessionBucket, time.Hour)
	require.NoError(t, err)
	require.Equal(t, 5*time.Minute, age, "SetKeyValueMaxAge answered an age the bucket does not carry")
	client.Close()
	require.Zero(t, keeps.Arms(), "the program ran a keeper: it armed a period on the keeper's clock")
	require.Empty(t, writes.Take(t), "the program wrote a stream the operator made")
	info, err := adminJS.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.Equal(t, time.Hour, info.Config.MaxAge, "the keeper put back the stream's age")
}

// The setting reads "1" as on, "0", unset or blank as off, and refuses anything else by name,
// before any dial: a "true" read as off would have the start make its streams.
func TestTheOperatorMadeSettingIsReadStrictly(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]bool{"": false, " ": false, "0": false, "1": true, " 1 ": true} {
		got, err := bus.ParseStreamsOperatorMade(raw)
		require.NoError(t, err, "%q", raw)
		require.Equal(t, want, got, "%q", raw)
	}
	for _, raw := range []string{"true", "yes", "2", "on"} {
		_, err := bus.ParseStreamsOperatorMade(raw)
		require.ErrorContains(t, err, bus.StreamsOperatorMadeEnvVar, "%q", raw)
		require.ErrorContains(t, err, raw, "%q", raw)
	}
	_, err := bus.ConnectOwningStream([]string{"nats://127.0.0.1:1"}, bus.WithEnvironment(func(name string) (string, bool) {
		if name == bus.StreamsOperatorMadeEnvVar {
			return "yes", true
		}
		return "", false
	}))
	require.ErrorContains(t, err, bus.StreamsOperatorMadeEnvVar)
}
