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
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lineFields is every JSON field of line, read from line's own tags, so a field added to the wire
// struct is checked for presence too. It fails when line gains a field that lineFields leaves out,
// or lineFields names one line does not have.
func TestLineFieldsAreTheWireStructsFields(t *testing.T) {
	kind := reflect.TypeFor[line]()
	tags := make([]string, 0, kind.NumField())
	for index := range kind.NumField() {
		name, _, _ := strings.Cut(kind.Field(index).Tag.Get("json"), ",")
		require.NotEmpty(t, name, "line's field %s has no JSON name", kind.Field(index).Name)
		tags = append(tags, name)
	}
	require.Equal(t, tags, lineFields, "lineFields is not line's JSON fields, in order")
}

// fakeInfo is one answer of a fake stream's info: its last_seq, and when the stream was made.
type fakeInfo struct {
	last    uint64
	created time.Time
}

// fakeStream answers the STREAM.INFO and STREAM.MSG.GET requests of KV_<bucket> on a server with no
// JetStream: infos is what each info request answers in turn, the last one again once they run
// out, and every sequence up to the highest is a message of the key k<seq>.
func fakeStream(t *testing.T, nc *nats.Conn, bucket string, infos ...fakeInfo) {
	t.Helper()
	var asked atomic.Int64
	serveStream(t, nc, bucket, func() fakeInfo { return infos[min(int(asked.Add(1))-1, len(infos)-1)] }, func() {})
}

// movingStream answers the STREAM.INFO and STREAM.MSG.GET requests of KV_<bucket> on a server with
// no JetStream as a stream the walk's own gets move, made at created: it starts with one message,
// each get stores one more message before it answers, as a stream that republished each get onto
// the bucket did on a real server, and each info answers the last_seq those gets have made. The
// stream so moves after every pass by that pass's gets alone, whatever the machine's speed, and
// stands still for a walk that fetches no message.
func movingStream(t *testing.T, nc *nats.Conn, bucket string, created time.Time) {
	t.Helper()
	var last atomic.Uint64
	last.Store(1)
	serveStream(t, nc, bucket, func() fakeInfo { return fakeInfo{last.Load(), created} }, func() { last.Add(1) })
}

// serveStream answers KV_<bucket>'s STREAM.INFO requests with info's answer and its STREAM.MSG.GET
// requests, after it calls got, with the message of the key k<seq> at the sequence asked for.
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
	require.NoError(t, nc.Flush())
}

// holdWalkClock has every walk until t ends time its passes after the first on a fake clock that
// nothing moves (walkClock), so the catch-up bound (maxCatchUp) never ends a walk and a walk that
// cannot catch its stream meets the pass bound (maxPasses), however slow the machine is. No test
// of this package runs in parallel, so no other walk reads the clock while t holds it.
func holdWalkClock(t *testing.T) {
	t.Helper()
	previous := walkClock
	walkClock = clocktest.New(time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC))
	t.Cleanup(func() { walkClock = previous })
}

// A walk that cannot catch its stream fails naming its bound and writes nothing. The stream is a
// responder on a server with no JetStream that the walk's own gets move (movingStream): every get
// stores one more message, so each pass ends with the stream moved by that pass's gets, and the
// walk reaches its tenth pass deterministically. A walk that read the stream's info and fetched no
// message would see the stream stand after its first pass, catch it, and write a copy, which the
// error and directory reads below fail. A real server's reread of a moved stream is
// TestAKeyRewrittenDuringTheWalkIsInTheCopy's.
//
// The bound the row reads is the pass bound. The walk times its catch-up bound on a clock the row
// holds still (holdWalkClock) and runs under the shared wait's context (testwait.Context),
// so neither the catch-up bound nor a deadline of the row's own ends a walk before its tenth pass.
//
// Run by hand, the control is the walk with no pass bound: it never ends, since its gets keep the
// stream moving, and the test fails when the shared wait gives up, naming no bound.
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

// A walk whose stream's last_seq fell between its info reads fails, naming the fall, and writes
// nothing: a stream made again under the bucket's name starts its sequences over, and a copy
// walked across it is of no one stream. The stream here is a responder on a server with no
// JetStream, whose info answers last_seq 3, then 1, so the fall comes at the first pass's end.
//
// Run by hand, the control is the walk at c8794950fd, whose `last <= LastSeq` takes a fall as the
// end of the walk: it writes a copy of three records at last_seq 3.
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

// A walk across a stream deleted and made again between two of its info reads fails, naming the
// stream and that it was made again, and writes nothing, though the new stream's last_seq grew
// past the old one's so the fall check cannot see it: every info read's created time must be the
// first's. A real server cannot be made to place the delete and the create between two of the
// walk's reads, since JetStream answers the walk's requests itself, so the stream is a responder on
// a server with no JetStream, whose info answers last_seq 3, made at one time, then last_seq 5,
// made at a later one. A real server does give a stream made again a new created time: the first
// subtest measures it.
//
// Run by hand, the control is the walk at 36406c1949, which reads no created time: it walks on to
// the new stream's last_seq and writes a copy of five records at last_seq 5.
func TestAWalkAcrossAStreamMadeAgainFails(t *testing.T) {
	t.Run("a real server gives a stream made again a new created time", func(t *testing.T) {
		server, _ := testnats.Start(t)
		nc := testnats.Connect(t, server.URL())
		t.Cleanup(nc.Close)
		js, err := nc.JetStream()
		require.NoError(t, err)
		config := &nats.StreamConfig{Name: "KV_made_again", Subjects: []string{"$KV.made_again.>"}}
		createdTime := func() time.Time {
			info, err := js.StreamInfo(config.Name)
			require.NoError(t, err)
			return info.Created
		}
		_, err = js.AddStream(config)
		require.NoError(t, err)
		first := createdTime()
		require.NoError(t, js.DeleteStream(config.Name))
		// The stream was its account's last, so the delete's own goroutine can still be removing
		// the account's streams directory when the create comes: the test waits for that goroutine
		// (testnats.AwaitStreamDeleteCleanups), and the create retries the server's store failure
		// (testnats.RecreateStream).
		testnats.AwaitStreamDeleteCleanups(t)
		testnats.RecreateStream(t, js, config)
		second := createdTime()
		require.False(t, first.IsZero())
		require.True(t, second.After(first), "the stream made again was created at %s, the first at %s", second, first)
	})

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
