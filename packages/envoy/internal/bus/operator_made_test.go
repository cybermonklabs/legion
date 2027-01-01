package bus_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

func operatorMade(name string) (string, bool) {
	if name == bus.StreamsOperatorMadeEnvVar {
		return "1", true
	}
	return "", false
}

func makeNotificationStream(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	_, err := js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: bus.StreamSubjects(), Storage: natsgo.FileStorage, MaxAge: time.Hour})
	require.NoError(t, err)
}

const (
	notMadeWords          = " is missing, and ENVOY_STREAMS_OPERATOR_MADE=1 makes no store: "
	topologyJobRepair     = "the topology Job makes it from its table where ENVOY_COPIED_BUCKET_REPAIR says so, and a change to the Job's pod template runs the Job again"
	sessionListenerRepair = "restart the hub's session listener (envoy-nats-listener), whose start makes it"
	recoveryRepair        = "where the hub has lost it, follow packages/envoy/infra/docs/nats-hub.md#recovery-of-the-hub; on a new hub, the start of its session listener (envoy-nats-listener) makes it, or a run of the topology Job with ENVOY_COPIED_BUCKET_REPAIR=create where that listener makes no store"
	variableRemoval       = ", or remove ENVOY_STREAMS_OPERATOR_MADE from this process"
	bucketMissingWords    = ": bucket is missing; no listener creates a bucket it copies: nats: bucket not found"
	copiedBucketRepair    = "; `envoy-infra buckets create` makes it on a hub that has a static user to run it, and packages/envoy/infra/docs/buckets.md#missing-buckets-and-replica-counts names the repair of any other hub"
	streamNotFound        = " (nats: stream not found)"
	bucketNotFound        = " (nats: bucket not found)"
)

func requireMissing(t *testing.T, err error, want string, answer error) {
	t.Helper()
	require.Error(t, err)
	require.True(t, strings.HasSuffix(err.Error(), want), "the error\n%s\ndoes not end with\n%s", err, want)
	require.ErrorIs(t, err, answer, "the error lost the server's answer")
}

// A missing store's error names its repair: the topology Job for a store of its table, the recovery of
// the hub for ENVOY_NOTIFICATIONS, a restart of the hub's session listener for a store outside the table,
// with the variable's removal only where the process makes the store with the variable unset, and
// ErrBucketMissing's text and the repair by hub for a copied bucket, with or without the variable.
// Without the variable it does not name it. The server's answer follows the message, and the error reads
// as it.
func TestEachMissingStoreNamesItsMakersRepair(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		stream                       string
		operatorMade, processMakesIt bool
		answer                       error
		want                         string
		notMade, bucketMissing       bool
	}{
		{"ENVOY_CI_EVENTS", true, true, natsgo.ErrStreamNotFound, "ENVOY_CI_EVENTS" + notMadeWords + topologyJobRepair + streamNotFound, true, false},
		{"KV_envoy_merge_state", true, true, natsgo.ErrBucketNotFound, "KV_envoy_merge_state" + notMadeWords + topologyJobRepair + bucketNotFound, true, false},
		{"KV_envoy_webhook_redelivery", true, false, natsgo.ErrBucketNotFound, "KV_envoy_webhook_redelivery" + notMadeWords + topologyJobRepair + bucketNotFound, true, false},
		{"KV_envoy_presence", true, false, natsgo.ErrBucketNotFound, "KV_envoy_presence" + notMadeWords + topologyJobRepair + bucketNotFound, true, false},
		{"ENVOY_NOTIFICATIONS", true, true, natsgo.ErrStreamNotFound, "ENVOY_NOTIFICATIONS" + notMadeWords + recoveryRepair + streamNotFound, true, false},
		{"ENVOY_NOTIFICATIONS", true, false, natsgo.ErrStreamNotFound, "ENVOY_NOTIFICATIONS" + notMadeWords + recoveryRepair + streamNotFound, true, false},
		{"KV_legion_agents", true, true, natsgo.ErrBucketNotFound, "KV_legion_agents" + notMadeWords + topologyJobRepair + bucketNotFound, true, false},
		{"KV_envoy_dpop_proofs", true, false, natsgo.ErrBucketNotFound, "KV_envoy_dpop_proofs" + notMadeWords + topologyJobRepair + bucketNotFound, true, false},
		{"KV_unlisted", true, true, natsgo.ErrBucketNotFound, "KV_unlisted" + notMadeWords + sessionListenerRepair + variableRemoval + bucketNotFound, true, false},
		{"KV_unlisted", true, false, natsgo.ErrBucketNotFound, "KV_unlisted" + notMadeWords + sessionListenerRepair + bucketNotFound, true, false},
		{"KV_envoy_roles", true, true, natsgo.ErrBucketNotFound, "KV_envoy_roles" + bucketMissingWords + copiedBucketRepair, false, true},
		{"KV_envoy_sessions", true, false, natsgo.ErrStreamNotFound, "KV_envoy_sessions" + bucketMissingWords + copiedBucketRepair, false, true},
		{"KV_envoy_known_sessions", false, false, natsgo.ErrBucketNotFound, "KV_envoy_known_sessions" + bucketMissingWords + copiedBucketRepair, false, true},
		{"ENVOY_NOTIFICATIONS", false, false, natsgo.ErrStreamNotFound, "ENVOY_NOTIFICATIONS is missing: " + recoveryRepair + streamNotFound, false, false},
		{"ENVOY_NOTIFICATIONS", false, true, natsgo.ErrStreamNotFound, "ENVOY_NOTIFICATIONS is missing: " + recoveryRepair + streamNotFound, false, false},
		{"ENVOY_CI_EVENTS", true, true, nil, "ENVOY_CI_EVENTS" + notMadeWords + topologyJobRepair, true, false},
	} {
		err := bus.MissingStore(row.stream, row.operatorMade, row.processMakesIt, row.answer)
		require.EqualError(t, err, row.want, "%+v", row)
		if row.answer != nil {
			require.ErrorIs(t, err, row.answer, "%+v", row)
		}
		var notMade *bus.StoreNotMadeError
		require.Equal(t, row.notMade, errors.As(err, &notMade), "a *bus.StoreNotMadeError: %+v", row)
		require.Equal(t, row.notMade, errors.Is(err, bus.ErrStreamNotMade), "bus.ErrStreamNotMade: %+v", row)
		require.Equal(t, row.bucketMissing, errors.Is(err, bus.ErrBucketMissing), "bus.ErrBucketMissing: %+v", row)
	}
}

// The topology Job is the repair of each store of its table, but for the copied buckets, which a listener's
// user can make again, and ENVOY_NOTIFICATIONS, about whose loss a person decides.
func TestTheTopologyJobIsTheRepairOfEachStoreButTheCopiedOnesAndTheLog(t *testing.T) {
	t.Parallel()
	for _, store := range topology.Declared() {
		want := bus.RepairTopologyJob
		switch {
		case store.Copied:
			want = bus.RepairBucketsCreate
		case store.Name() == bus.Stream:
			want = bus.RepairRecovery
		}
		require.Equal(t, want, bus.MissingStoreRepair(store.Name()), store.Name())
	}
}

// Beside the auth service (ENVOY_STREAMS_OPERATOR_MADE=1) a start reads its streams and makes
// none: with ENVOY_NOTIFICATIONS missing, ConnectOwningStream stops naming the recovery of the hub.
// Once the stream exists, a start's EnsureKeyValue of a missing bucket stops naming its maker, the
// topology Job. Each error ends with the server's answer. The start asks the server for no stream create and no
// update, and a bucket made outside the start then opens as it is.
func TestAStartStopsOnAMissingStream(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream()
	require.NoError(t, err)
	writes := testnats.WatchStreamWrites(t, uri)

	_, err = bus.ConnectOwningStream([]string{uri}, bus.WithEnvironment(operatorMade))
	requireMissing(t, err, "ENVOY_NOTIFICATIONS"+notMadeWords+recoveryRepair+streamNotFound, natsgo.ErrStreamNotFound)
	require.ErrorIs(t, err, bus.ErrStreamNotMade)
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
	requireMissing(t, err, "KV_legion_agents"+notMadeWords+topologyJobRepair+bucketNotFound, natsgo.ErrBucketNotFound)
	_, err = bus.EnsureKeyValue(t.Context(), client.Conn, client.JS(), &natsgo.KeyValueConfig{Bucket: bus.MergeStateBucket, Storage: natsgo.FileStorage})
	requireMissing(t, err, "KV_envoy_merge_state"+notMadeWords+topologyJobRepair+bucketNotFound, natsgo.ErrBucketNotFound)
	for _, stream := range []string{"KV_legion_agents", "KV_envoy_merge_state"} {
		_, err = adminJS.StreamInfo(stream)
		require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "the start made %s", stream)
	}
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
// ErrBucketMissing, named for the bucket's lookup, as it is everywhere: only `envoy-infra buckets
// create` makes one, and a listener's start waits for it again on that error alone (cmd/listener's
// openExisting), so the start holds at its gates rather than ending. The start asks the server for
// no stream write.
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
	require.EqualError(t, err, "KV_envoy_roles STREAM.INFO"+bucketMissingWords)
	require.ErrorIs(t, err, bus.ErrBucketMissing, "a missing copied bucket was not answered missing")
	require.NotErrorIs(t, err, bus.ErrStreamNotMade, "a missing copied bucket was answered as a store no start makes")
	_, err = adminJS.StreamInfo("KV_" + bus.RoleClaimBucket)
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "the start made the copied bucket")
	require.Empty(t, writes.Take(t), "the start asked for a stream write")
}

// OpenKeyValue makes no bucket, with or without the variable. With the variable it names a missing
// bucket's maker as a start's open does: the topology Job for a bucket with a row,
// ErrBucketMissing's text and the repair by hub for a copied bucket, and the session listener's
// restart for any other bucket, which names the variable's removal only on a client that keeps the
// bucket (bus.WithKeptBuckets), as a listener does each bucket its start makes. The server's answer
// follows each message, and each
// error still reads as the server's "bucket not found", which a probe of the bucket reads. Without
// the variable the open answers the server's report alone.
func TestAnOperatorMadeOpenNamesAMissingBucketsMaker(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	open := func(client *bus.Client, bucket, want string) {
		t.Helper()
		_, err := bus.OpenKeyValue(t.Context(), client.Conn, client.JS(), bucket)
		require.EqualError(t, err, want, "the open of a missing %s", bucket)
		require.ErrorIs(t, err, natsgo.ErrBucketNotFound, "the open of a missing %s lost the server's answer", bucket)
	}
	connect := func(opts ...bus.ConnectOption) *bus.Client {
		t.Helper()
		client, err := bus.Connect([]string{uri}, opts...)
		require.NoError(t, err)
		t.Cleanup(client.Close)
		return client
	}
	dispatch := connect(bus.WithEnvironment(operatorMade))
	open(dispatch, bus.MergeStateBucket, "KV_envoy_merge_state"+notMadeWords+topologyJobRepair+bucketNotFound)
	open(dispatch, bus.CIStateBucket, "KV_envoy_ci_state"+bucketMissingWords+copiedBucketRepair)
	open(dispatch, bus.LegionAgentBucket, "KV_legion_agents"+notMadeWords+topologyJobRepair+bucketNotFound)
	open(dispatch, "unlisted", "KV_unlisted"+notMadeWords+sessionListenerRepair+bucketNotFound)

	listener := connect(bus.WithEnvironment(operatorMade), bus.WithKeptBuckets("unlisted"))
	open(listener, "unlisted", "KV_unlisted"+notMadeWords+sessionListenerRepair+variableRemoval+bucketNotFound)

	unset := connect(bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	open(unset, bus.MergeStateBucket, "nats: bucket not found")
	open(unset, bus.CIStateBucket, "nats: bucket not found")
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
