package kvrecords_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pastTheBusWait is later than the ten seconds the bus gives a request whose caller names no
// deadline (bus.RequestConfirmedOnConn), so only the caller's deadline keeps a request waiting
// for an answer this late.
const pastTheBusWait = 11 * time.Second

// emptyStreamInfo is a STREAM.INFO answer for a stream that never stored a message, which a walk
// reads twice and copies as no records.
var emptyStreamInfo = []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"KV_` + bucket +
	`"},"created":"2026-01-01T00:00:00Z","state":{"messages":0,"first_seq":0,"last_seq":0}}`)

// streamInfoStandIn is a connection to a server inside the caller's bubble on which nothing but
// answer serves the STREAM.INFO requests of bucket's stream, so the bubble's clock times each of
// Write's waits.
func streamInfoStandIn(t testing.TB, answer func(*nats.Msg)) *nats.Conn {
	t.Helper()
	server, err := natsserver.NewServer(&natsserver.Options{DontListen: true, NoSigs: true, NoLog: true})
	require.NoError(t, err)
	server.Start()
	t.Cleanup(func() {
		server.Shutdown()
		server.WaitForShutdown()
	})
	open := func() *nats.Conn {
		conn, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(server), nats.NoReconnect(), nats.Name(t.Name()))
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		return conn
	}
	standIn := open()
	_, err = standIn.Subscribe("$JS.API.STREAM.INFO.KV_"+bucket, answer)
	require.NoError(t, err)
	// nats.go refuses a flush whose context has no deadline (ErrNoDeadlineContext), and under
	// -timeout 0 testwait.Context has none. Made inside the bubble, this deadline is on the bubble's
	// clock, which reaches it only once every goroutine in the bubble is durably blocked, when no
	// answer to the flush can come.
	flushed, cancel := context.WithTimeout(testwait.Context(t), time.Minute)
	defer cancel()
	require.NoError(t, standIn.FlushWithContext(flushed))
	return open()
}

// A copy whose caller's deadline is later than the bus's ten seconds reads a stream info answered
// after them, so its walk ends and the copy is written.
func TestACopyReadsAnAnswerThatComesBeforeItsCallersDeadline(t *testing.T) {
	testwait.Bubble(t, func(t testing.TB) {
		conn := streamInfoStandIn(t, func(m *nats.Msg) {
			time.AfterFunc(pastTheBusWait, func() {
				if err := m.Respond(emptyStreamInfo); err != nil {
					t.Errorf("answer %s: %v", m.Subject, err)
				}
			})
		})
		_, key, err := ed25519.GenerateKey(rand.Reader)
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		manifest, err := kvrecords.Write(ctx, conn, bucket, filepath.Join(t.TempDir(), "copy"), key)
		require.NoError(t, err, "the copy whose stream info was answered %s after each request, within its caller's minute", pastTheBusWait)
		require.Zero(t, manifest.Records)
	})
}

// A copy whose stream info is never answered ends at its caller's deadline, later than the bus's
// ten seconds, and writes nothing.
func TestACopyWhoseAnswerNeverComesEndsAtItsCallersDeadline(t *testing.T) {
	testwait.Bubble(t, func(t testing.TB) {
		conn := streamInfoStandIn(t, func(*nats.Msg) {})
		_, key, err := ed25519.GenerateKey(rand.Reader)
		require.NoError(t, err)
		const deadline = 30 * time.Second
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		defer cancel()
		dir := filepath.Join(t.TempDir(), "copy")
		began := time.Now()
		_, err = kvrecords.Write(ctx, conn, bucket, dir, key)
		ended := time.Since(began)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, deadline, ended, "the copy ended %s after it began, want at its caller's deadline", ended)
		_, statErr := os.Stat(dir)
		require.ErrorIs(t, statErr, fs.ErrNotExist, "the copy its caller's deadline ended left a directory")
	})
}
