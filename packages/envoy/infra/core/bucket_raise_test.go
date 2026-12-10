package core_test

import (
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A start that finds a bucket with fewer copies than ENVOY_NATS_REPLICAS sends a raise, an update
// of the bucket's stream (bus.EnsureKeyValue), and no listener's grant holds that update: the
// topology's provisioning makes every bucket at the deployment's copies, and no data-plane grant
// changes a stream's configuration. On a three-server cluster enforcing the users this module
// renders, a client holding ListenerPermissions finds the interest bucket at the one copy the
// operator made it with and asks to raise it to three: the server refuses the raise, the start ends
// at once with the server's refusal naming the update and ENVOY_NATS_REPLICAS, and the bucket keeps
// its one copy. That client is a bus.Client, as every production caller's connection is, so the
// refusal the server reports on the connection is recorded and answers the raise
// (bus.ErrPublishDenied); a connection no client owns would read the refusal as an update nothing
// answered and send it again until the start's hang guard. The control is the operator's own raise
// of the same bucket, which the server takes.
func TestListenerPermissionsCannotRaiseABucketOnACluster(t *testing.T) {
	// Not parallel: the took < 3*time.Second assertion with a 2 s JetStream MaxWait can fail on a loaded runner.
	grant := core.ListenerPermissions("example-host-a")
	for _, entry := range grant.Publish.Allow {
		require.False(t, strings.HasPrefix(entry, "$JS.API.STREAM.CREATE.") || strings.HasPrefix(entry, "$JS.API.STREAM.UPDATE."),
			"ListenerPermissions holds %s, a create or an update of a stream", entry)
	}
	require.Contains(t, grant.Publish.Allow, "$JS.API.STREAM.INFO.KV_"+bus.InterestBucket, "ListenerPermissions does not read the bucket it is refused to raise")

	listenerSeed, listenerKey := testnats.User(t)
	_, adminKey := testnats.User(t)
	everything := core.Rules{Allow: []string{">"}}
	config, err := core.Authorization{Users: []core.User{
		{Name: "example-listener", NKey: listenerKey, Publish: &grant.Publish, Subscribe: &grant.Subscribe, HasSeed: true},
		// The cluster's readiness check, the operator's create and raise of the bucket and this
		// test's reads of it connect with no credential, as this user.
		{Name: "example-admin", NKey: adminKey, Publish: &everything, Subscribe: &everything},
	}, NoAuthUser: "example-admin"}.Render(nil)
	require.NoError(t, err)
	cluster := testnats.StartClusterConfig(t, 3, config)

	// The admin's JetStream context (no credential: the no_auth_user) reads the bucket's copies.
	adminJS := cluster.JetStream(t)
	bucketStream := "KV_" + bus.InterestBucket

	bucket := func(replicas int) *natsgo.KeyValueConfig {
		return &natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Replicas: replicas}
	}
	// The operator makes the bucket at one copy, through the cluster, so the member the listener's
	// client is on answers for the bucket before that client looks it up.
	operator := testnats.Connect(t, cluster.URL())
	t.Cleanup(operator.Close)
	cluster.CreateKeyValue(t, operator, bucket(1))
	testnats.AwaitStreamCopies(t, adminJS, bucketStream, 1)

	refused, err := bus.Connect(cluster.URLs(), bus.WithEnvironment(testnats.SeedOnly(listenerSeed)))
	require.NoError(t, err)
	t.Cleanup(refused.Close)
	refusedJS, err := refused.Conn.JetStream(natsgo.MaxWait(2 * time.Second))
	require.NoError(t, err)
	started := time.Now()
	_, err = bustest.EnsureKeyValue(t.Context(), refused.Conn, refusedJS, bucket(3))
	took := time.Since(started)
	require.ErrorIs(t, err, bus.ErrPublishDenied, "a client holding ListenerPermissions raised the bucket, or its raise did not end at the refusal")
	refusedRaise := "raise KV_" + bus.InterestBucket + ": " + bus.ReplicasEnvVar + "=3: "
	require.True(t, strings.HasPrefix(err.Error(), refusedRaise), "the refused raise's error %q does not start %q", err, refusedRaise)
	require.Contains(t, err.Error(), `Publish to "$JS.API.STREAM.UPDATE.KV_`+bus.InterestBucket+`"`)
	require.Less(t, took, 3*time.Second, "the refused raise ended after %s, not at the server's refusal", took)
	t.Logf("the refused raise, after %s: %v", took, err)
	testnats.AwaitStreamCopies(t, adminJS, bucketStream, 1)

	operatorJS, err := operator.JetStream(natsgo.MaxWait(10 * time.Second))
	require.NoError(t, err)
	_, err = bustest.EnsureKeyValue(t.Context(), operator, operatorJS, bucket(3))
	require.NoError(t, err, "control: the operator could not raise the bucket")
	testnats.AwaitStreamCopies(t, adminJS, bucketStream, 3)
}

// connectGranted connects to uri as the nkey user whose seed is seed, with JetStream requests that
// wait up to maxWait, and returns the connection, its JetStream context, and the asynchronous
// errors the server sends it, a permissions violation among them.
func connectGranted(t *testing.T, uri, seed string, maxWait time.Duration) (*natsgo.Conn, natsgo.JetStreamContext, <-chan error) {
	t.Helper()
	errs := make(chan error, 16)
	conn, err := testnats.ConnectSeed(t, uri, seed, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		select {
		case errs <- err:
		default:
		}
	}))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(natsgo.MaxWait(maxWait))
	require.NoError(t, err)
	return conn, js, errs
}
