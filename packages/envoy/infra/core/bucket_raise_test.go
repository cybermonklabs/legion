package core_test

import (
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A raise of a bucket's copies is an update of the bucket's stream, and no listener's grant holds
// that update: the topology's provisioning makes every bucket at the deployment's copies, and no
// data-plane grant changes a stream's configuration, so ListenerPermissions names no create or
// update of a stream. On a three-server cluster enforcing the users this module renders, a client
// holding ListenerPermissions finds the interest bucket at the one copy the operator made it with
// and sends its stream's update to three copies: the server refuses it, reporting the permissions
// violation that names the update on the client's connection, and the bucket keeps its one copy.
// The control is the operator's own raise of the same bucket, which the server takes.
func TestListenerPermissionsCannotRaiseABucketOnACluster(t *testing.T) {
	t.Parallel()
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

	// The operator makes the bucket at one copy, through the cluster, so the member the listener's
	// client is on answers for the bucket before that client looks it up.
	operator := testnats.Connect(t, cluster.URL())
	t.Cleanup(operator.Close)
	cluster.CreateKeyValue(t, operator, &natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Replicas: 1})
	raised := testnats.AwaitStreamCopies(t, adminJS, bucketStream, 1).Config
	raised.Replicas = 3

	_, refusedJS, refusedErrs := connectGranted(t, cluster.URL(), listenerSeed, 2*time.Second)
	_, err = refusedJS.UpdateStream(&raised)
	require.Error(t, err, "a client holding ListenerPermissions raised the bucket")
	requirePublishRefused(t, refusedErrs, "$JS.API.STREAM.UPDATE."+bucketStream)
	t.Logf("the refused raise: %v", err)
	testnats.AwaitStreamCopies(t, adminJS, bucketStream, 1)

	operatorJS, err := operator.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	testnats.UpdateStream(t, operatorJS, raised)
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
