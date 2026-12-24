//go:build unix

package topology_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// loneServerJetStream is the JetStream block of a test's server in no cluster: a file store limit
// nats-server takes as given, which holds the table's byte limits whatever the machine's disk
// (testnats.FileStoreLimit).
var loneServerJetStream = fmt.Sprintf("jetstream { max_file_store: %d }\n", int64(testnats.LargeFileStoreLimit))

// On a server in no cluster with no authorization, as the single-node compose file runs it, apply
// --no-credential connects with no credential, logs one copy, and makes every store at one copy,
// each carrying the digest of inputs at one copy; check --no-credential then logs one copy, prints
// nothing and exits 0, and a second apply prints nothing.
func TestTopologyNoCredentialTakesOneCopyOfEveryStoreOnAServerInNoCluster(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, loneServerJetStream, []string{"-js"}, true)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(testwait.Context(t), []string{"apply", "--servers", uri, "--no-credential"}, "", &stdout, &stderr), stderr.String())
	require.Equal(t, madeLines(reconcile.FixedNames), lines(stdout.String()))
	require.Equal(t, []string{copiesLog("apply", 1)}, lines(stderr.String()), "apply on a server in no cluster logs one copy")
	digest := topology.InputsDigest(topology.Inputs{Replicas: 1})
	for _, store := range topology.Declared() {
		info, err := js.StreamInfo(store.Name())
		require.NoError(t, err)
		require.Equal(t, 1, info.Config.Replicas, store.Name())
		require.Equal(t, digest, info.Config.Metadata[topology.InputsMetadataKey], store.Name())
	}

	for _, word := range []string{"check", "apply"} {
		stdout.Reset()
		stderr.Reset()
		require.Equal(t, 0, run(testwait.Context(t), []string{word, "--servers", uri, "--no-credential"}, "", &stdout, &stderr), stderr.String())
		require.Empty(t, stdout.String(), "%s after the apply", word)
		require.Equal(t, []string{copiesLog(word, 1)}, lines(stderr.String()))
	}
}

// A hub that requires a credential refuses --no-credential: either word exits 1 naming the
// server's authorization refusal, logs no copies and prints nothing.
func TestTopologyNoCredentialIsRefusedByAHubThatRequiresOne(t *testing.T) {
	t.Parallel()
	_, public := testnats.User(t)
	uri := testnats.StartNkeyAuthorized(t, public)
	for _, word := range []string{"apply", "check"} {
		var stdout, stderr bytes.Buffer
		require.Equal(t, 1, run(testwait.Context(t), []string{word, "--servers", uri, "--no-credential"}, "", &stdout, &stderr), stderr.String())
		require.Empty(t, stdout.String())
		require.Contains(t, stderr.String(), "connect: "+serverAuthorizationRefusal)
		require.NotContains(t, stderr.String(), "copies of every store")
		require.NotContains(t, stderr.String(), "copy of every store")
	}
}

// On a hub of static users and no auth callout, as the VM hub runs, the route that makes a missing
// copied bucket is the static topology user's apply (--seed-file, natsgrant.Topology's grant): it
// makes the session bucket at its row's settings at one copy, the server being in no cluster, and
// check then finds no difference. Before it, a listener's user (natsgrant.Listener's grant), with
// its own reply inbox, sends the exact valid create of that bucket while it is still missing: the
// server refuses the publish, naming the create's subject, sends no answer, and the bucket is
// still absent. The fault control grants that one create back to the listener's user, and the
// refusal assertion fails: the create is answered.
func TestTheStaticTopologyUserMakesAMissingCopiedBucketOnAHubWithNoCallout(t *testing.T) {
	t.Parallel()
	bucket := "KV_" + topology.SessionBucket
	create := "$JS.API.STREAM.CREATE." + bucket
	adminSeed, adminKey := testnats.User(t)
	topologySeed, topologyKey := testnats.User(t)
	listenerSeed, listenerKey := testnats.User(t)
	grant := natsgrant.Topology()
	listener := natsgrant.Listener("vm-hub-machine")
	require.NotContains(t, listener.Publish, create, "the listener's grant holds the bucket's create")
	config := loneServerJetStream + strings.TrimPrefix(testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: topologyKey, Publish: grant.Publish, Subscribe: grant.Subscribe},
		testnats.StaticUser{NKey: listenerKey, Publish: listener.Publish, Subscribe: listener.Subscribe},
	), "jetstream {}\n")
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	admin, err := testnats.ConnectSeed(t, uri, adminSeed, nats.Name(t.Name()+"/admin"))
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)

	rows := topology.DeclaredFor(topology.Inputs{Replicas: 1})
	row := rows[slices.IndexFunc(rows, func(store topology.Store) bool { return store.Name() == bucket })]
	body, err := json.Marshal(row.Config())
	require.NoError(t, err)
	violations := make(chan error, 8)
	conn, err := testnats.ConnectSeed(t, uri, listenerSeed, nats.Name(t.Name()+"/listener"),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			select {
			case violations <- err:
			default:
			}
		}))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	inbox := conn.NewInbox()
	replies := make(chan *nats.Msg, 1)
	sub, err := conn.ChanSubscribe(inbox, replies)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	require.NoError(t, conn.FlushWithContext(testwait.Context(t)))
	_, err = js.StreamInfo(bucket)
	require.ErrorIs(t, err, nats.ErrStreamNotFound, "the bucket is there before the listener's create")
	require.NoError(t, conn.PublishRequest(create, inbox, body))
	select {
	case err := <-violations:
		require.ErrorIs(t, err, nats.ErrPermissionViolation)
		require.Contains(t, err.Error(), create)
	case reply := <-replies:
		t.Fatalf("the listener's user's create of the missing %s was answered %s: a listener's user can make a copied bucket", bucket, reply.Data)
	case <-testwait.Context(t).Done():
		t.Fatalf("the server neither refused nor answered the listener's user's create of %s", bucket)
	}
	require.NoError(t, conn.FlushWithContext(testwait.Context(t)))
	select {
	case reply := <-replies:
		t.Fatalf("the refused create of %s was answered %s", bucket, reply.Data)
	default:
	}
	_, err = js.StreamInfo(bucket)
	require.True(t, errors.Is(err, nats.ErrStreamNotFound), "after the listener's refused create %s is %v, want it still absent", bucket, err)

	seedFile := writeFile(t, t.TempDir(), "topology.seed", topologySeed)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(testwait.Context(t), []string{"apply", "--servers", uri, "--seed-file", seedFile}, "", &stdout, &stderr), stderr.String())
	require.Contains(t, lines(stdout.String()), "made stream "+bucket)
	require.Equal(t, []string{copiesLog("apply", 1)}, lines(stderr.String()))
	require.NotContains(t, stdout.String()+stderr.String(), topologySeed)
	info, err := js.StreamInfo(bucket)
	require.NoError(t, err)
	require.Equal(t, 1, info.Config.Replicas)
	require.Equal(t, row.Config().MaxBytes, info.Config.MaxBytes)
	require.Equal(t, row.Config().MaxAge, info.Config.MaxAge)
	require.Equal(t, row.Config().Metadata[topology.InputsMetadataKey], info.Config.Metadata[topology.InputsMetadataKey])
	stdout.Reset()
	stderr.Reset()
	require.Equal(t, 0, run(testwait.Context(t), []string{"check", "--servers", uri, "--seed-file", seedFile}, "", &stdout, &stderr), stderr.String())
	require.Empty(t, stdout.String(), "check after the static topology user's apply")
}
