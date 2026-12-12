package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/jsm.go"
	"github.com/nats-io/jsm.go/api"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// restoreFake answers one restore transfer of config's stream as nats-server's restore does, on a
// server with no JetStream: the start's answer names a deliver subject, each chunk gets an empty
// reply, and the empty final request gets a stream_create_response carrying state. It subscribes
// to the deliver subject subscribeAfter after it answers the start, as a restore whose
// subscription reaches the client's server after the start's answer does, or before it answers
// the start when subscribeAfter is zero. silent leaves every chunk unanswered, and refusal, when
// set, is the start's whole answer.
type restoreFake struct {
	config         api.StreamConfig
	state          api.StreamState
	subscribeAfter time.Duration
	silent         bool
	refusal        string

	mu sync.Mutex
	// starts holds each start request's body, chunks each chunk in the order it arrived, and
	// finals the count of chunks that had arrived when each final request did.
	starts [][]byte
	chunks [][]byte
	finals []int
	// faults are the fake's own failures, which its callbacks record rather than report on a test
	// that may have ended.
	faults []error
	timer  *time.Timer
}

// newRestoreFake is a fake for the transfer of an archive of three chunks, the last a short one,
// which it writes as jsm.go's SnapshotToDirectory does: the meta file (jsm.SnapshotMetaFile)
// holding the restore request, and the data file under the name jsm.SnapshotDataPath finds. The
// archive's configuration carries another stream id than the transfer's, config. It returns the
// fake, the archive's directory and the chunks a transfer of it sends, in order.
func newRestoreFake(t *testing.T) (*restoreFake, string, [][]byte) {
	t.Helper()
	config := api.StreamConfig{
		Name:     "ENVOY_TRANSFER",
		Subjects: []string{"transfer.>"},
		MaxMsgs:  -1,
		MaxBytes: -1,
		Storage:  api.FileStorage,
		Replicas: 1,
		Metadata: map[string]string{"stream_id": "restored"},
	}
	archived := config
	archived.Metadata = map[string]string{"stream_id": "archived"}
	state := api.StreamState{Msgs: 7, Bytes: 4096, FirstSeq: 3, LastSeq: 9}
	dir := t.TempDir()
	meta, err := json.Marshal(api.JSApiStreamRestoreRequest{Config: archived, State: state})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, jsm.SnapshotMetaFile), meta, 0o600))
	// Each chunk's bytes differ from every other chunk's, so a chunk out of its place shows.
	data := make([]byte, 2*restoreChunk+1000)
	for i := range data {
		data[i] = byte(i*31 + i/restoreChunk)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, jsm.SnapshotDataFile), data, 0o600))
	var chunks [][]byte
	for at := 0; at < len(data); at += restoreChunk {
		chunks = append(chunks, data[at:min(at+restoreChunk, len(data))])
	}
	return &restoreFake{config: config, state: state}, dir, chunks
}

// fault records err, when there is one; f.mu is held.
func (f *restoreFake) fault(err error) {
	if err != nil {
		f.faults = append(f.faults, err)
	}
}

// serve starts a server with no JetStream and f's responders on it, and returns a client's
// connection to that server, closed when the test ends.
func (f *restoreFake) serve(t *testing.T) *natsgo.Conn {
	t.Helper()
	_, url := testnats.StartConfig(t, "", nil, true)
	receiver := plainConn(t, url, "receiver")
	deliver := fmt.Sprintf("$JS.SNAPSHOT.RESTORE.%s.transfer", f.config.Name)
	final, err := json.Marshal(api.JSApiStreamCreateResponse{
		JSApiResponse: api.JSApiResponse{Type: "io.nats.jetstream.api.v1.stream_create_response"},
		StreamInfo:    &api.StreamInfo{Config: f.config, State: f.state},
	})
	require.NoError(t, err)
	receive := func(msg *natsgo.Msg) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(msg.Data) == 0 {
			f.finals = append(f.finals, len(f.chunks))
			f.fault(msg.Respond(final))
			return
		}
		f.chunks = append(f.chunks, bytes.Clone(msg.Data))
		if !f.silent {
			f.fault(msg.Respond(nil))
		}
	}
	subscribe := func() {
		_, err := receiver.Subscribe(deliver, receive)
		if err == nil {
			err = receiver.Flush()
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.fault(err)
	}
	if f.subscribeAfter == 0 {
		subscribe()
	}
	answer := []byte(fmt.Sprintf(`{"type":"io.nats.jetstream.api.v1.stream_restore_response","deliver_subject":%q}`, deliver))
	if f.refusal != "" {
		answer = []byte(f.refusal)
	}
	_, err = receiver.Subscribe(fmt.Sprintf(api.JSApiStreamRestoreT, f.config.Name), func(msg *natsgo.Msg) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.starts = append(f.starts, bytes.Clone(msg.Data))
		f.fault(msg.Respond(answer))
		if f.subscribeAfter > 0 && f.timer == nil {
			f.timer = time.AfterFunc(f.subscribeAfter, subscribe)
		}
	})
	require.NoError(t, err)
	require.NoError(t, receiver.Flush())
	t.Cleanup(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.timer != nil {
			f.timer.Stop()
		}
	})
	return plainConn(t, url, "restore")
}

// received is what f received so far: each start request's body, each chunk in arrival order,
// the count of chunks that had arrived at each final request, and f's own faults.
func (f *restoreFake) received() (starts, chunks [][]byte, finals []int, faults []error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.starts), slices.Clone(f.chunks), slices.Clone(f.finals), slices.Clone(f.faults)
}

// plainConn connects to url with no reconnect, named for the test and role, and closes the
// connection when the test ends: testnats.Connect waits for JetStream, which url's server lacks.
func plainConn(t *testing.T, url, role string) *natsgo.Conn {
	t.Helper()
	conn, err := natsgo.Connect(url, natsgo.NoReconnect(), natsgo.Name(t.Name()+" "+role))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

// A chunk that reaches the client's server before the restore's subscription to its deliver
// subject does is answered with no responders and sent again. With restoreRun's own transfer, the
// receiver gets every chunk once and in order, then the final request, and the transfer returns
// the state that request's answer carries; the start carried the transfer's configuration and the
// archive's state. The client sent more than the start, the chunks and the final request: at least
// one resend. TestRestoreTransferWithoutResendsFailsNamingTheChunk is the control.
func TestRestoreTransferResendsAChunkNoSubscriberReceived(t *testing.T) {
	t.Parallel()
	fake, dir, want := newRestoreFake(t)
	fake.subscribeAfter = 300 * time.Millisecond
	client := fake.serve(t)
	state, err := restoreRunTransfer().run(testwait.Context(t), client, dir, fake.config)
	require.NoError(t, err)
	starts, chunks, finals, faults := fake.received()
	require.Empty(t, faults)
	require.Len(t, starts, 1)
	var start api.JSApiStreamRestoreRequest
	require.NoError(t, json.Unmarshal(starts[0], &start))
	require.Equal(t, fake.config.Metadata, start.Config.Metadata, "the start carries the transfer's configuration")
	require.Equal(t, fake.state.LastSeq, start.State.LastSeq, "the start carries the archive's state")
	require.Equal(t, want, chunks, "each chunk once, in order")
	require.Equal(t, []int{len(want)}, finals, "one final request, after every chunk")
	sent := client.Stats().OutMsgs
	require.Greater(t, sent, uint64(len(want)+2), "the client sent the start, %d chunks and the final request, and no resend", len(want))
	require.Equal(t, fake.state.Msgs, state.Msgs)
	require.Equal(t, fake.state.Bytes, state.Bytes)
	require.Equal(t, fake.state.FirstSeq, state.FirstSeq)
	require.Equal(t, fake.state.LastSeq, state.LastSeq)
}

// The control of TestRestoreTransferResendsAChunkNoSubscriberReceived: on the same fixture, with
// no resend, the first chunk's no-responders answer ends the transfer, naming that chunk.
func TestRestoreTransferWithoutResendsFailsNamingTheChunk(t *testing.T) {
	t.Parallel()
	fake, dir, want := newRestoreFake(t)
	fake.subscribeAfter = 300 * time.Millisecond
	client := fake.serve(t)
	transfer := restoreRunTransfer()
	transfer.resend = 0
	_, err := transfer.run(testwait.Context(t), client, dir, fake.config)
	require.ErrorIs(t, err, natsgo.ErrNoResponders)
	require.ErrorContains(t, err, fmt.Sprintf("the restore's chunk 1 of %d to $JS.SNAPSHOT.RESTORE.%s.transfer", len(want), fake.config.Name))
	require.Equal(t, uint64(2), client.Stats().OutMsgs, "the start and chunk 1, sent once")
}

// A chunk the receiver takes and never answers ends the transfer at the chunk's bound, naming the
// chunk, and is never sent again: the receiver got it once.
func TestRestoreTransferNeverResendsAChunkThatTimedOut(t *testing.T) {
	t.Parallel()
	fake, dir, want := newRestoreFake(t)
	fake.silent = true
	client := fake.serve(t)
	transfer := restoreRunTransfer()
	transfer.request = time.Second
	_, err := transfer.run(testwait.Context(t), client, dir, fake.config)
	require.ErrorIs(t, err, natsgo.ErrTimeout)
	require.ErrorContains(t, err, fmt.Sprintf("the restore's chunk 1 of %d", len(want)))
	_, chunks, finals, faults := fake.received()
	require.Empty(t, faults)
	require.Equal(t, want[:1], chunks, "chunk 1 reached the receiver once")
	require.Empty(t, finals)
	require.Equal(t, uint64(2), client.Stats().OutMsgs, "the start and chunk 1, sent once")
}

// A start JetStream refuses ends the transfer, naming the start, with the refusal's JetStream
// error kept, so writerhold.RetryPlacement still reads a placement refusal by its code; nothing is
// sent again and no chunk is sent.
func TestRestoreTransferNamesARefusedStart(t *testing.T) {
	t.Parallel()
	fake, dir, _ := newRestoreFake(t)
	fake.refusal = `{"type":"io.nats.jetstream.api.v1.stream_restore_response","error":{"code":503,"err_code":10005,"description":"no suitable peers for placement"}}`
	client := fake.serve(t)
	_, err := restoreRunTransfer().run(testwait.Context(t), client, dir, fake.config)
	require.ErrorContains(t, err, "the restore's start request on $JS.API.STREAM.RESTORE."+fake.config.Name)
	require.True(t, writerhold.PlacementRefused(err), "the start's refusal keeps its code: %v", err)
	starts, chunks, finals, faults := fake.received()
	require.Empty(t, faults)
	require.Len(t, starts, 1)
	require.Empty(t, chunks)
	require.Empty(t, finals)
	require.Equal(t, uint64(1), client.Stats().OutMsgs, "the start, sent once")
}
