package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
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

// Restore restores one store on nc from the archive opts.Archive names exactly (fetchArchive), which
// it checks before it changes anything, and then restores it (restoreUnpacked). It prints the
// Restored line to stdout and returns it.
func Restore(ctx context.Context, nc *nats.Conn, storage *Storage, opts RestoreOptions, stdout io.Writer) (_ Restored, err error) {
	scratch, err := os.MkdirTemp("", "envoy-store-restore-")
	if err != nil {
		return Restored{}, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	archive, err := fetchArchive(ctx, storage, opts.Archive, scratch)
	if err != nil {
		return Restored{}, err
	}
	return restoreUnpacked(ctx, nc, archive, opts, stdout)
}

// fetchArchive downloads the archive ref names into scratch (Storage.Download, by bucket, object
// and generation, never the newest object) and checks it (readArchive), before anything reaches
// the hub, so a hold is set and a store is cleared only for an archive that is whole.
func fetchArchive(ctx context.Context, storage *Storage, ref ArchiveRef, scratch string) (unpacked, error) {
	archivePath := filepath.Join(scratch, "archive"+archiveSuffix)
	if err := download(ctx, storage, ref, archivePath); err != nil {
		return unpacked{}, err
	}
	dir := filepath.Join(scratch, "snapshot")
	if err := os.Mkdir(dir, 0o700); err != nil {
		return unpacked{}, err
	}
	archive, err := readArchive(archivePath, dir)
	if err != nil {
		return unpacked{}, fmt.Errorf("the archive gs://%s/%s#%s: %w", ref.Bucket, ref.Object, ref.Generation, err)
	}
	return archive, nil
}

// restoreUnpacked restores archive's store on nc, the archive opts.Archive names, checked already.
// It refuses a store that exists, so no restore writes over live data; with ReplaceEmpty it first
// deletes one that holds no message and no consumer, and still refuses one that holds either
// (clearTarget). The restore request carries the archive's configuration with a new
// StreamIDMetadataKey in place of the archive's (bus.OwnMetadata drops the keys nats-server sets
// itself, which it sets again), so the restored stream starts a new epoch with no update after
// it: a resume that names the archive's id is answered as a gap. A restore JetStream refuses to
// place, as it does for a while after a hold's restart, stores nothing and is sent again
// (writerhold.RetryPlacement, as `envoy-infra buckets` sends its creates and restores). A
// restored stream whose message count or last sequence is not the archive's is an error. A
// failure after the hub changed is a *writerhold.Left naming what it left, which a held restore's
// stop records: the empty store it deleted or perhaps deleted, a stream a restore that stopped
// after its start may have made part way, or a stream restored with another state than the
// archive's; a failure before any change is the error alone. It prints the Restored line to
// stdout and returns it.
func restoreUnpacked(ctx context.Context, nc *nats.Conn, archive unpacked, opts RestoreOptions, stdout io.Writer) (Restored, error) {
	ref := opts.Archive
	store := archive.meta.Store
	cleared, err := clearTarget(ctx, nc, store, opts.ReplaceEmpty)
	if err != nil {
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
		err = fmt.Errorf("restore %s from gs://%s/%s#%s: %w", store, ref.Bucket, ref.Object, ref.Generation, err)
		partial := ""
		if !writerhold.PlacementRefused(err) {
			partial = store + " perhaps made part way by its stopped restore"
		}
		return Restored{}, leftBehind(err, cleared, partial)
	}
	if state.Msgs != archive.meta.Messages || state.LastSeq != archive.meta.LastSeq {
		return Restored{}, leftBehind(fmt.Errorf("restore %s restored %d messages to seq %d, and the archive holds %d to seq %d",
			store, state.Msgs, state.LastSeq, archive.meta.Messages, archive.meta.LastSeq),
			cleared, store+" restored with another state than its archive's")
	}
	restored := Restored{
		Event: RestoreEvent, Store: store, Bucket: ref.Bucket, Object: ref.Object, Generation: ref.Generation,
		PreviousStreamID: previous, StreamID: config.Metadata[bus.StreamIDMetadataKey],
		Messages: state.Msgs, LastSeq: state.LastSeq,
	}
	if err := printJSON(stdout, restored); err != nil {
		return Restored{}, leftBehind(err, cleared, store+" restored under the new stream id "+restored.StreamID)
	}
	return restored, nil
}

// leftBehind is err with what the restore left before it failed, each part of what that is not
// empty (a *writerhold.Left), or err alone when every part is empty: the restore changed nothing.
func leftBehind(err error, what ...string) error {
	var parts []string
	for _, part := range what {
		if part != "" {
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return err
	}
	return &writerhold.Left{What: strings.Join(parts, ", "), Err: err}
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
// which it then deletes. It returns what it changed, "" for nothing; a delete that fails is a
// *writerhold.Left, since its answer may be lost after the server deleted the store. Each request
// waits restoreRequest at most.
func clearTarget(ctx context.Context, nc *nats.Conn, store string, replaceEmpty bool) (string, error) {
	js, err := nc.JetStream()
	if err != nil {
		return "", err
	}
	bounded, cancel := context.WithTimeout(ctx, restoreRequest)
	defer cancel()
	info, err := js.StreamInfo(store, nats.Context(bounded))
	switch {
	case errors.Is(err, nats.ErrStreamNotFound):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("read %s before its restore: %w", store, err)
	case !replaceEmpty:
		return "", fmt.Errorf("refusing to restore %s: it exists, holding %d messages and %d consumers, and a restore never writes over a store; --replace-empty replaces one that holds no message and no consumer", store, info.State.Msgs, info.State.Consumers)
	case info.State.Msgs > 0 || info.State.Consumers > 0:
		return "", fmt.Errorf("refusing to restore %s: it holds %d messages and %d consumers, and --replace-empty replaces only a store that holds no message and no consumer", store, info.State.Msgs, info.State.Consumers)
	}
	deleting, cancel := context.WithTimeout(ctx, restoreRequest)
	defer cancel()
	if err := js.DeleteStream(store, nats.Context(deleting)); err != nil {
		return "", &writerhold.Left{What: "the empty " + store + " perhaps deleted", Err: fmt.Errorf("delete the empty %s before its restore: %w", store, err)}
	}
	return "deleted the empty " + store, nil
}

// restoreRun is one restore of config's stream from dir through jsm.go, the restore request
// carrying config (jsm.RestoreConfiguration), on a connection of its own made with nc's options
// (its credential, its inbox prefix, its client name with " restore" after it, its dialer) and no
// reconnect, as buckets' restoreRun makes one: a restore whose connection is cut part way must end
// then, not resume its chunks on a reconnected connection that the server's restore no longer
// answers, whose last request jsm.go waits an hour for. The hold's operator's name keeps its
// words, so the auth service admits this connection under the held grant as it admits nc.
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
