package core_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestListenerPermissionsRaiseABucketOnACluster(t *testing.T) {
	t.Parallel()
	grant := core.ListenerPermissions("example-host-a")
	withoutUpdate := grant
	withoutUpdate.Publish.Allow = slices.DeleteFunc(slices.Clone(grant.Publish.Allow), func(entry string) bool {
		return strings.HasPrefix(entry, "$JS.API.STREAM.UPDATE.KV_")
	})
	require.Contains(t, grant.Publish.Allow, "$JS.API.STREAM.UPDATE.KV_"+bus.InterestBucket)
	require.NotContains(t, withoutUpdate.Publish.Allow, "$JS.API.STREAM.UPDATE.KV_"+bus.InterestBucket)

	listenerSeed, listenerKey := testnats.User(t)
	refusedSeed, refusedKey := testnats.User(t)
	_, adminKey := testnats.User(t)
	everything := core.Rules{Allow: []string{">"}}
	config, err := core.Authorization{Users: []core.User{
		{Name: "example-listener", NKey: listenerKey, Publish: &grant.Publish, Subscribe: &grant.Subscribe, HasSeed: true},
		{Name: "example-no-bucket-update", NKey: refusedKey, Publish: &withoutUpdate.Publish, Subscribe: &withoutUpdate.Subscribe, HasSeed: true},
		{Name: "example-admin", NKey: adminKey, Publish: &everything, Subscribe: &everything},
	}, NoAuthUser: "example-admin"}.Render(nil)
	require.NoError(t, err)
	cluster := testnats.StartClusterConfig(t, 3, config)

	adminJS := cluster.JetStream(t)
	bucketStream := "KV_" + bus.InterestBucket

	bucket := func(replicas int) *natsgo.KeyValueConfig {
		return &natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Replicas: replicas}
	}
	// The listener's context serves its start alone, the raise below (bus.EnsureKeyValue), so it
	// waits the ten seconds every production caller opens its context with (bus.RequestTimeout), a
	// bound of one send: on the cluster the start sends again its lookup, its read of the bucket's
	// stream, its raise and its reads of the raised copies when the members leave one unanswered
	// (sentAgain, updateStream, awaitStream), which never draws an answer later.
	listener, listenerJS, listenerErrs := connectGrantedWith(t, cluster.URL(), listenerSeed, natsgo.MaxWait(bus.RequestTimeout))
	cluster.CreateKeyValue(t, listener, bucket(1))
	testnats.AwaitStreamCopies(t, adminJS, bucketStream, 1)

	refused, err := bus.Connect(cluster.URLs(), bus.WithEnvironment(testnats.SeedOnly(refusedSeed)))
	require.NoError(t, err)
	t.Cleanup(refused.Close)
	// This context serves the refused client's start alone (bus.EnsureKeyValue), and each of its
	// sends waits 2 s: on the cluster the start sends again a request the members leave unanswered.
	refusedJS, err := refused.Conn.JetStream(natsgo.MaxWait(2 * time.Second))
	require.NoError(t, err)
	_, err = bus.EnsureKeyValue(t.Context(), refused.Conn, refusedJS, bucket(3))
	require.ErrorIs(t, err, bus.ErrPublishDenied, "a client without the bucket's stream update raised it, or its raise did not end at the refusal")
	refusedRaise := "raise KV_" + bus.InterestBucket + ": " + bus.ReplicasEnvVar + "=3: "
	require.True(t, strings.HasPrefix(err.Error(), refusedRaise), "the refused raise's error %q does not start %q", err, refusedRaise)
	require.Contains(t, err.Error(), `Publish to "$JS.API.STREAM.UPDATE.KV_`+bus.InterestBucket+`"`)
	testnats.AwaitStreamCopies(t, adminJS, bucketStream, 1)

	_, err = bus.EnsureKeyValue(t.Context(), listener, listenerJS, bucket(3))
	require.NoError(t, err, "a client holding ListenerPermissions could not raise the bucket")
	testnats.AwaitStreamCopies(t, adminJS, bucketStream, 3)
	require.NoError(t, listener.Flush())
	select {
	case err := <-listenerErrs:
		t.Fatalf("the server refused the listener's grant something: %v", err)
	default:
	}
}

func connectGranted(t *testing.T, uri, seed string) (*natsgo.Conn, <-chan error) {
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
	return conn, errs
}

func connectGrantedWith(t *testing.T, uri, seed string, wait natsgo.JSOpt) (*natsgo.Conn, natsgo.JetStreamContext, <-chan error) {
	t.Helper()
	conn, errs := connectGranted(t, uri, seed)
	js, err := conn.JetStream(wait)
	require.NoError(t, err)
	return conn, js, errs
}
