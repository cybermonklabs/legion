//go:build unix

package topology_test

import (
	"bytes"
	"fmt"
	"io"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTopologyApplyRefusesSelectedStoresBesideARecord(t *testing.T) {
	t.Setenv("ENVOY_TOPOLOGY_REPORT", "envoy/envoy-topology-report")
	var stderr bytes.Buffer
	args := []string{"apply", "--servers", "nats://127.0.0.1:4222", "--seed-file", "fixture", "--stores", "ENVOY_MEASURE"}
	require.Equal(t, 2, command.Command(testwait.Context(t), args, io.Discard, &stderr), stderr.String())
	require.Contains(t, stderr.String(), "ENVOY_TOPOLOGY_REPORT records a run over the whole set")
}

func TestTopologyApplySelectedStoresPreservesExistingMessagesAndSkipsOtherStores(t *testing.T) {
	seed, key := testnats.User(t)
	cluster := testnats.StartClusterConfigWithSeed(t, 3, fmt.Sprintf("authorization { users: [ { nkey: %q } ] }\n", key), seed)
	url := cluster.Servers[0].URL()
	conn, err := testnats.ConnectSeed(t, url, seed)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	require.NoError(t, err)
	seedFile := writeFile(t, t.TempDir(), "runtime.seed", seed)
	t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", "create")
	ctx := testwait.Context(t)
	call := func(word, names string) (int, string) {
		var stderr bytes.Buffer
		code := command.Command(ctx, []string{word, "--servers", url, "--seed-file", seedFile, "--stores", names}, io.Discard, &stderr)
		return code, stderr.String()
	}
	_, err = js.StreamInfo("KV_legion_tasks")
	require.ErrorIs(t, err, nats.ErrStreamNotFound)
	for _, names := range []string{"", "ENVOY_MEASURE,", "ENVOY_MEASURE,ENVOY_MEASURE", "NOT_A_DECLARED_STORE"} {
		code, output := call("apply", names)
		require.Equal(t, 2, code, output)
		_, err := js.StreamInfo("ENVOY_MEASURE")
		require.ErrorIs(t, err, nats.ErrStreamNotFound)
	}

	code, output := call("apply", "ENVOY_MEASURE")
	require.Zero(t, code, output)
	store, err := js.StreamInfo("ENVOY_MEASURE")
	require.NoError(t, err)
	require.Equal(t, 3, store.Config.Replicas)
	require.Equal(t, int64(1048576), store.Config.MaxBytes)
	require.Contains(t, store.Config.Subjects, "envoy-measure.>")
	ack, err := js.Publish("envoy-measure.trial", []byte("still here after a second deploy"))
	require.NoError(t, err)

	code, output = call("apply", "ENVOY_MEASURE")
	require.Zero(t, code, output)
	again, err := js.StreamInfo("ENVOY_MEASURE")
	require.NoError(t, err)
	require.Equal(t, store.Created, again.Created)
	message, err := js.GetMsg("ENVOY_MEASURE", ack.Sequence)
	require.NoError(t, err)
	require.Equal(t, "still here after a second deploy", string(message.Data))
	_, err = js.StreamInfo("KV_legion_tasks")
	require.ErrorIs(t, err, nats.ErrStreamNotFound)
	code, output = call("check", "ENVOY_MEASURE")
	require.Zero(t, code, output)
}
