package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/nats-io/jsm.go"
	"github.com/nats-io/jsm.go/api"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
)

// restoreRequest bounds each request a restore sends and waits on: jsm.go's (restoreRun) and the
// read and delete of the stream it would replace, in place of nats.go's 5 s default, which a
// loaded hub's answer to a delete can outlast. It is buckets' restoreRequest.
const restoreRequest = 30 * time.Second

// ArchiveRef names one archive exactly, as an upload receipt (Receipt) gives it: the bucket, the
// object and the object's generation.
type ArchiveRef struct {
	Bucket, Object, Generation string
}

// RestoreOptions are one restore's archive and what it may replace.
type RestoreOptions struct {
	Archive ArchiveRef
	// ReplaceEmpty deletes the store first when it exists holding no message and no consumer. A
	// store holding either is refused with or without it.
	ReplaceEmpty bool
	// PlacementBound is how long a restore JetStream refuses to place (code 10005) is sent again
	// (writerhold.RetryPlacement): writerhold.PodRestartLimit when zero.
	PlacementBound time.Duration
}

// Restored is what a restore made: the store, the stream id the archive carried and the new one the
// restored stream carries, and the restored stream's message count and last sequence, which equal
// the archive's.
type Restored struct {
	Event            string `json:"event"`
	Store            string `json:"store"`
	Bucket           string `json:"bucket"`
	Object           string `json:"object"`
	Generation       string `json:"generation"`
	PreviousStreamID string `json:"previous_stream_id"`
	StreamID         string `json:"stream_id"`
	Messages         uint64 `json:"messages"`
	LastSeq          uint64 `json:"last_seq"`
}

// Restore restores one store on nc from the archive opts.Archive names exactly (Storage.Download,
// by bucket, object and generation, never the newest object), which it checks before it changes
// anything (readArchive). It refuses a store that exists, so no restore writes over live data;
// with ReplaceEmpty it first deletes one that holds no message and no consumer, and still refuses
// one that holds either. The restore request carries the archive's configuration with a new
// StreamIDMetadataKey in place of the archive's (bus.OwnMetadata drops the keys nats-server sets
// itself, which it sets again), so the restored stream starts a new epoch with no update after
// it: a resume that names the archive's id is answered as a gap. A restore JetStream refuses to
// place, as it does for a while after a hold's restart, stores nothing and is sent again
// (writerhold.RetryPlacement). A restored stream whose message count or last sequence is not the
// archive's is an error. It prints the Restored line to stdout and returns it.
func Restore(ctx context.Context, nc *nats.Conn, storage *Storage, opts RestoreOptions, stdout io.Writer) (_ Restored, err error) {
	ref := opts.Archive
	scratch, err := os.MkdirTemp("", "envoy-store-restore-")
	if err != nil {
		return Restored{}, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	archivePath := filepath.Join(scratch, "archive"+archiveSuffix)
	if err := download(ctx, storage, ref, archivePath); err != nil {
		return Restored{}, err
	}
	dir := filepath.Join(scratch, "snapshot")
	if err := os.Mkdir(dir, 0o700); err != nil {
		return Restored{}, err
	}
	archive, err := readArchive(archivePath, dir)
	if err != nil {
		return Restored{}, fmt.Errorf("the archive gs://%s/%s#%s: %w", ref.Bucket, ref.Object, ref.Generation, err)
	}
	store := archive.meta.Store
	if err := clearTarget(ctx, nc, store, opts.ReplaceEmpty); err != nil {
		return Restored{}, err
	}
	config := archive.request.Config
	previous := config.Metadata[bus.StreamIDMetadataKey]
	config.Metadata = bus.OwnMetadata(config.Metadata, 1)
	config.Metadata[bus.StreamIDMetadataKey] = newStreamID(previous)
	var state *api.StreamState
	err = writerhold.RetryPlacement(ctx, opts.PlacementBound, "restore "+store, stdout, func() error {
		var err error
		state, err = restoreRun(ctx, nc, archive.dir, config)
		return err
	})
	if err != nil {
		return Restored{}, fmt.Errorf("restore %s from gs://%s/%s#%s: %w", store, ref.Bucket, ref.Object, ref.Generation, err)
	}
	if state.Msgs != archive.meta.Messages || state.LastSeq != archive.meta.LastSeq {
		return Restored{}, fmt.Errorf("restore %s restored %d messages to seq %d, and the archive holds %d to seq %d",
			store, state.Msgs, state.LastSeq, archive.meta.Messages, archive.meta.LastSeq)
	}
	restored := Restored{
		Event: RestoreEvent, Store: store, Bucket: ref.Bucket, Object: ref.Object, Generation: ref.Generation,
		PreviousStreamID: previous, StreamID: config.Metadata[bus.StreamIDMetadataKey],
		Messages: state.Msgs, LastSeq: state.LastSeq,
	}
	if err := printJSON(stdout, restored); err != nil {
		return Restored{}, err
	}
	return restored, nil
}

// download writes the archive ref names to path, a file it creates.
func download(ctx context.Context, storage *Storage, ref ArchiveRef, path string) (err error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	return storage.Download(ctx, ref.Bucket, ref.Object, ref.Generation, file)
}

// clearTarget leaves store absent for its restore or refuses: absent already, it does nothing; a
// store that exists is refused, unless replaceEmpty finds it holding no message and no consumer,
// which it then deletes. Each request waits restoreRequest at most.
func clearTarget(ctx context.Context, nc *nats.Conn, store string, replaceEmpty bool) error {
	js, err := nc.JetStream()
	if err != nil {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, restoreRequest)
	defer cancel()
	info, err := js.StreamInfo(store, nats.Context(bounded))
	switch {
	case errors.Is(err, nats.ErrStreamNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("read %s before its restore: %w", store, err)
	case !replaceEmpty:
		return fmt.Errorf("refusing to restore %s: it exists, holding %d messages and %d consumers, and a restore never writes over a store; --replace-empty replaces one that holds no message and no consumer", store, info.State.Msgs, info.State.Consumers)
	case info.State.Msgs > 0 || info.State.Consumers > 0:
		return fmt.Errorf("refusing to restore %s: it holds %d messages and %d consumers, and --replace-empty replaces only a store that holds no message and no consumer", store, info.State.Msgs, info.State.Consumers)
	}
	deleting, cancel := context.WithTimeout(ctx, restoreRequest)
	defer cancel()
	if err := js.DeleteStream(store, nats.Context(deleting)); err != nil {
		return fmt.Errorf("delete the empty %s before its restore: %w", store, err)
	}
	return nil
}

// restoreRun is one restore of config's stream from dir through jsm.go, the restore request
// carrying config (jsm.RestoreConfiguration), on a connection of its own made with nc's options
// (its credential, its inbox prefix, its dialer) and no reconnect, as buckets' restoreRun makes
// one: a restore whose connection is cut part way must end then, not resume its chunks on a
// reconnected connection that the server's restore no longer answers, whose last request jsm.go
// waits an hour for.
func restoreRun(ctx context.Context, nc *nats.Conn, dir string, config api.StreamConfig) (*api.StreamState, error) {
	opts := nc.Opts
	opts.AllowReconnect = false
	opts.MaxReconnect = 0
	opts.Name = nc.Opts.Name + " restore"
	opts.DisconnectedErrCB, opts.ReconnectedCB, opts.ClosedCB = nil, nil, nil
	conn, err := opts.Connect()
	if err != nil {
		return nil, fmt.Errorf("connect for the restore of %s: %w", config.Name, err)
	}
	defer conn.Close()
	mgr, err := jsm.New(conn, jsm.WithTimeout(restoreRequest))
	if err != nil {
		return nil, err
	}
	_, state, err := mgr.RestoreSnapshotFromDirectory(ctx, config.Name, dir, jsm.RestoreConfiguration(config))
	return state, err
}
