package kvrecords

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type fakeInfo struct {
	last    uint64
	created time.Time
}

func fakeStream(t *testing.T, nc *nats.Conn, bucket string, infos ...fakeInfo) {
	t.Helper()
	var asked atomic.Int64
	serveStream(t, nc, bucket, func() fakeInfo { return infos[min(int(asked.Add(1))-1, len(infos)-1)] }, func() {})
}

func movingStream(t *testing.T, nc *nats.Conn, bucket string, created time.Time) {
	t.Helper()
	var last atomic.Uint64
	last.Store(1)
	serveStream(t, nc, bucket, func() fakeInfo { return fakeInfo{last.Load(), created} }, func() { last.Add(1) })
}

func serveStream(t *testing.T, nc *nats.Conn, bucket string, info func() fakeInfo, got func()) {
	t.Helper()
	infoSub, err := nc.Subscribe("$JS.API.STREAM.INFO.KV_"+bucket, func(msg *nats.Msg) {
		state := info()
		answer, _ := json.Marshal(map[string]any{"created": state.created,
			"state": map[string]uint64{"first_seq": 1, "last_seq": state.last}})
		_ = msg.Respond(answer)
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = infoSub.Unsubscribe() })
	getSub, err := nc.Subscribe("$JS.API.STREAM.MSG.GET.KV_"+bucket, func(msg *nats.Msg) {
		var body struct {
			Seq uint64 `json:"seq"`
		}
		_ = json.Unmarshal(msg.Data, &body)
		got()
		answer, _ := json.Marshal(map[string]any{"message": map[string]any{
			"subject": fmt.Sprintf("$KV.%s.k%d", bucket, body.Seq), "seq": body.Seq, "data": []byte("v"),
			"time": time.Unix(int64(body.Seq), 0).UTC(),
		}})
		_ = msg.Respond(answer)
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = getSub.Unsubscribe() })
	require.NoError(t, nc.FlushWithContext(testnats.Context(t)))
}

func holdWalkClock(t *testing.T) {
	t.Helper()
	previous := walkClock
	walkClock = clocktest.New(time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC))
	t.Cleanup(func() { walkClock = previous })
}

func TestAWalkThatCannotCatchTheStreamFailsNamingItsBound(t *testing.T) {
	holdWalkClock(t)
	_, url := testnats.StartConfig(t, "", nil, true)
	nc, err := testnats.AwaitConnectSeed(t, url, "", nats.NoReconnect())
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	const bucket = "walk_never_caught"
	movingStream(t, nc, bucket, time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC))
	_, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	dir := filepath.Join(t.TempDir(), "copy")
	manifest, err := Write(testwait.Context(t), nc, bucket, dir, key)
	require.Error(t, err, "the walk wrote a copy of %d records at last_seq %d of a stream that never stopped moving", manifest.Records, manifest.LastSeq)
	require.ErrorContains(t, err, "10 passes", "the walk's error does not name its bound")
	_, statErr := os.Stat(dir)
	require.ErrorIs(t, statErr, fs.ErrNotExist, "the walk past its bound left a copy")
}

func TestAWalkWhoseLastSeqFellFails(t *testing.T) {
	_, url := testnats.StartConfig(t, "", nil, true)
	nc, err := testnats.AwaitConnectSeed(t, url, "", nats.NoReconnect())
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	const bucket = "walk_falls"
	made := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	fakeStream(t, nc, bucket, fakeInfo{3, made}, fakeInfo{1, made})
	_, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	dir := filepath.Join(t.TempDir(), "copy")
	manifest, err := Write(t.Context(), nc, bucket, dir, key)
	require.Error(t, err, "the walk wrote a copy of %d records at last_seq %d across a fall", manifest.Records, manifest.LastSeq)
	require.ErrorContains(t, err, "last_seq fell from 3 to 1")
	_, statErr := os.Stat(dir)
	require.True(t, errors.Is(statErr, fs.ErrNotExist), "the walk across a fall left a copy")
	require.False(t, slices.Contains(lineFields, ""))
}

func TestAWalkAcrossAStreamMadeAgainFails(t *testing.T) {
	t.Parallel()

	_, url := testnats.StartConfig(t, "", nil, true)
	nc, err := testnats.AwaitConnectSeed(t, url, "", nats.NoReconnect())
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	const bucket = "walk_made_again"
	made := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	fakeStream(t, nc, bucket, fakeInfo{3, made}, fakeInfo{5, made.Add(time.Second)})
	_, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	dir := filepath.Join(t.TempDir(), "copy")
	manifest, err := Write(t.Context(), nc, bucket, dir, key)
	require.Error(t, err, "the walk wrote a copy of %d records at last_seq %d across a stream made again", manifest.Records, manifest.LastSeq)
	require.ErrorContains(t, err, "KV_"+bucket)
	require.ErrorContains(t, err, "was made again")
	_, statErr := os.Stat(dir)
	require.True(t, errors.Is(statErr, fs.ErrNotExist), "the walk across a stream made again left a copy")
}
