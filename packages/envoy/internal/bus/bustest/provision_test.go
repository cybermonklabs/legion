//go:build unix

package bustest_test

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestOpenTestBucketAndRemoveBucket(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client, err := bus.Connect([]string{url}, bustest.Answered(t, bus.WithEnvironment(testnats.SeedOnly("")))...)
	require.NoError(t, err)
	t.Cleanup(func() { bustest.Close(t, client) })
	js := client.JS()

	config := natsgo.KeyValueConfig{Bucket: "test_bucket", TTL: time.Hour, Storage: natsgo.MemoryStorage}
	bucket := bustest.OpenTestBucket(t, client, config)
	_, err = bucket.Put("key", []byte("before removal"))
	require.NoError(t, err)
	info, err := js.StreamInfo("KV_"+config.Bucket, testnats.MaxWait(t))
	require.NoError(t, err)
	require.Equal(t, config.TTL, info.Config.MaxAge)
	require.Equal(t, config.Storage, info.Config.Storage)
	require.Equal(t, uint64(1), info.State.Msgs)

	bustest.RemoveBucket(t, js, config.Bucket)
	_, err = js.StreamInfo("KV_"+config.Bucket, testnats.MaxWait(t))
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound)
}
