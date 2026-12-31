package bus_test

import (
	"context"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// ClearKeyValueMaxAge sets an existing bucket's age to none, with one update that writes back its
// stream with the age alone changed, and with the age already none it sends nothing. On the
// connection of a client with ENVOY_STREAMS_OPERATOR_MADE=1 it sends no update, and the bucket keeps
// the age its maker gave it.
func TestClearKeyValueMaxAgeWritesNothingWhenOperatorMade(t *testing.T) {
	t.Parallel()
	const bucket = "aged"
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream()
	require.NoError(t, err)
	_, err = adminJS.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bucket, History: 3, Storage: natsgo.FileStorage, TTL: time.Hour})
	require.NoError(t, err)
	made, err := adminJS.StreamInfo("KV_" + bucket)
	require.NoError(t, err)
	writes := testnats.WatchStreamWrites(t, uri)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	operator, err := bus.Connect([]string{uri}, bus.WithEnvironment(operatorMade))
	require.NoError(t, err)
	t.Cleanup(operator.Close)
	require.NoError(t, bus.ClearKeyValueMaxAge(ctx, operator.Conn, operator.JS(), bucket))
	require.Empty(t, writes.Take(t), "the operator-made client wrote the bucket's stream")
	kept, err := adminJS.StreamInfo("KV_" + bucket)
	require.NoError(t, err)
	require.Equal(t, time.Hour, kept.Config.MaxAge, "the operator-made client changed the bucket's age")

	unset := func(string) (string, bool) { return "", false }
	owner, err := bus.Connect([]string{uri}, bus.WithEnvironment(unset))
	require.NoError(t, err)
	t.Cleanup(owner.Close)
	require.NoError(t, bus.ClearKeyValueMaxAge(ctx, owner.Conn, owner.JS(), bucket))
	require.Equal(t, []string{"$JS.API.STREAM.UPDATE.KV_" + bucket}, writes.Take(t))
	cleared, err := adminJS.StreamInfo("KV_" + bucket)
	require.NoError(t, err)
	want := made.Config
	want.MaxAge = 0
	require.Equal(t, want, cleared.Config, "the clear changed more of the bucket's stream than its age")

	require.NoError(t, bus.ClearKeyValueMaxAge(ctx, owner.Conn, owner.JS(), bucket))
	require.Empty(t, writes.Take(t), "a clear of a bucket with no age wrote its stream")
}
