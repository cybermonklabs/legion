package bus_test

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A client whose Drain waits for a delivery in flight still carries requests, and it obeys
// StreamsOperatorMadeEnvVar there as before its stop: an open of a missing bucket names the bucket's
// maker, and no open creates or raises a bucket and no age pass changes one. With the variable unset
// the same calls write, so the calls do reach the server.
func TestADrainingClientMakesNoStoreWhenStreamsAreOperatorMade(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		environment func(string) (string, bool)
		writes      []string
	}{
		{"with the variable", operatorMade, nil},
		{"without the variable", func(string) (string, bool) { return "", false }, []string{
			"$JS.API.STREAM.CREATE.KV_legion_agents",
			"$JS.API.STREAM.UPDATE.KV_envoy_webhook_redelivery",
			"$JS.API.STREAM.UPDATE.KV_envoy_merge_state",
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.Start(t)
			admin := testnats.Connect(t, uri)
			t.Cleanup(admin.Close)
			adminJS, err := admin.JetStream()
			require.NoError(t, err)
			makeNotificationStream(t, adminJS)
			for _, bucket := range []string{bus.WebhookRedeliveryBucket, bus.MergeStateBucket} {
				_, err := adminJS.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bucket, Storage: natsgo.FileStorage, TTL: time.Hour})
				require.NoError(t, err)
			}

			start := time.Now()
			fake := clocktest.New(start)
			client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithReplicas(1), bus.WithClock(fake), bus.WithEnvironment(row.environment))...)
			require.NoError(t, err)
			t.Cleanup(client.Close)
			started, release := make(chan struct{}), make(chan struct{})
			_, err = client.SubscribeCore("notifications.role.drain-held", func(*natsgo.Msg) {
				close(started)
				<-release
			}, "drain-held")
			require.NoError(t, err)
			require.NoError(t, client.Conn.Publish("notifications.role.drain-held", nil))
			testwait.Receive(t, "the delivery to reach its handler", started)
			conn, js := client.Conn, client.JS()
			writes := testnats.WatchStreamWrites(t, uri)

			const timeout, hooksShare = 10 * time.Second, 3 * time.Second
			drained := make(chan error, 1)
			go func() { drained <- client.Drain(timeout) }()
			fake.AwaitArmedAt(t, "the end of the deliveries' share of the drain", start.Add(timeout-hooksShare))

			_, missingErr := bus.EnsureKeyValue(t.Context(), conn, js, &natsgo.KeyValueConfig{Bucket: bus.LegionAgentBucket, Storage: natsgo.FileStorage})
			_, heldErr := bus.EnsureKeyValue(t.Context(), conn, js, &natsgo.KeyValueConfig{Bucket: bus.WebhookRedeliveryBucket, Storage: natsgo.FileStorage, Replicas: 3})
			age, ageErr := bus.SetKeyValueMaxAge(t.Context(), conn, js, bus.MergeStateBucket, 2*time.Hour)
			require.Equal(t, row.writes, writes.Take(t), "the stream writes of a client that drains")
			require.NoError(t, ageErr)
			if len(row.writes) == 0 {
				requireMissing(t, missingErr, "KV_legion_agents"+notMadeWords+sessionListenerRepair+variableRemoval+bucketNotFound, natsgo.ErrBucketNotFound)
				require.NoError(t, heldErr, "an open of a bucket its maker made at fewer copies")
				require.Equal(t, time.Hour, age, "the age the bucket's maker gave it")
			} else {
				require.NoError(t, missingErr)
				require.Equal(t, 2*time.Hour, age)
			}

			close(release)
			require.NoError(t, testwait.Receive(t, "the drain to end once the delivery did", drained))
		})
	}
}

// A connection a client dials in place of one that closed obeys StreamsOperatorMadeEnvVar as the
// first did: an open of a missing bucket on it names the bucket's maker and creates nothing. So does
// a caller that read the closed connection before the client replaced it and the JetStream context
// after, whose requests go out on the new one: it raises no bucket and changes no age.
func TestARedialledConnectionMakesNoStoreWhenStreamsAreOperatorMade(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream()
	require.NoError(t, err)
	makeNotificationStream(t, adminJS)
	for _, bucket := range []string{bus.WebhookRedeliveryBucket, bus.MergeStateBucket} {
		_, err := adminJS.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bucket, Storage: natsgo.FileStorage, TTL: time.Hour})
		require.NoError(t, err)
	}
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithEnvironment(operatorMade))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	first := client.Connection()
	first.Close()
	redialled := testwait.Until(t, "the client to dial a connection in place of the one the test closed", func() (*natsgo.Conn, bool) {
		conn := client.Connection()
		return conn, conn != first && conn != nil && conn.IsConnected()
	})
	js, err := redialled.JetStream()
	require.NoError(t, err)
	writes := testnats.WatchStreamWrites(t, uri)
	_, err = bus.EnsureKeyValue(t.Context(), redialled, js, &natsgo.KeyValueConfig{Bucket: bus.LegionAgentBucket, Storage: natsgo.FileStorage})
	requireMissing(t, err, "KV_legion_agents"+notMadeWords+sessionListenerRepair+variableRemoval+bucketNotFound, natsgo.ErrBucketNotFound)
	require.Empty(t, writes.Take(t), "the stream writes on the redialled connection")

	age, err := bus.SetKeyValueMaxAge(t.Context(), first, client.JS(), bus.MergeStateBucket, 2*time.Hour)
	require.NoError(t, err, "an age pass that holds the closed connection and the new one's JetStream context")
	require.Equal(t, time.Hour, age, "the age the bucket's maker gave it")
	_, _ = bus.EnsureKeyValue(t.Context(), first, client.JS(), &natsgo.KeyValueConfig{Bucket: bus.WebhookRedeliveryBucket, Storage: natsgo.FileStorage, Replicas: 3})
	require.Empty(t, writes.Take(t), "the stream writes of a caller that holds the closed connection and the new one's JetStream context")
}
