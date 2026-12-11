package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/jsm.go"
	"github.com/nats-io/jsm.go/api"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/internal/restoreverify"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
)

// restoreRequest bounds each request a restore sends and waits on: jsm.go's (restoreRun) and the
// read and delete of the stream it would replace, in place of nats.go's 5 s default, which a
// loaded hub's answer to a delete can outlast. It is buckets' restoreRequest.
const restoreRequest = 30 * time.Second

// ObjectRef names one object generation of Cloud Storage exactly: the bucket, the object's name
// and its generation, the decimal string Cloud Storage wrote. The list of a manifest prefix
// (Storage.List) names each manifest so, and a manifest names each archive so (ManifestArchive).
type ObjectRef struct {
	Bucket, Object, Generation string
}

// restoreOptions are one archive's restore, one store of a complete run's: the archive's exact
// name, what the restore may replace and how long a placement refusal is sent again.
type restoreOptions struct {
	archive ObjectRef
	// replaceEmpty deletes the store first when it exists holding no message and no consumer. A
	// store holding either is refused with or without it.
	replaceEmpty bool
	// placementBound is how long a restore JetStream refuses to place (code 10005) is sent again
	// (writerhold.RetryPlacement): writerhold.PodRestartLimit when zero.
	placementBound time.Duration
	plannedID      string
	restart        bool
	ownedIDs       []string
	preflightIDs   []string
}

// Restored is what the restore of one store of a complete run made, the line it prints once the
// restored stream verified against its archive: the store, its archive's exact name, the stream id
// the archive carried and the new one the restored stream carries, and the message count and last
// sequence the restore answered. The last sequence is the archive's. The message count can be
// below the archive's, which is the count at its snapshot's start and counts records the server
// removes once they expire; the verification compared the records themselves.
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

// restoreUnpacked restores archive's store on nc, the archive opts.archive names, checked already.
// It refuses a store that exists, so no restore writes over live data; with replaceEmpty it first
// deletes one that holds no message and no consumer, and still refuses one that holds either
// (clearTarget). The restore request carries the archive's configuration with a new
// StreamIDMetadataKey in place of the archive's (bus.OwnMetadata drops the keys nats-server sets
// itself, which it sets again), so the restored stream starts a new epoch with no update after
// it: a resume that names the archive's id is answered as a gap. A restore JetStream refuses to
// place, as it does for a while after a hold's restart, stores nothing and is sent again
// (writerhold.RetryPlacement, as `envoy-infra buckets` sends its creates and restores). A
// restored stream whose last sequence is not the archive's is an error. When the restore returns,
// the verification of the restored stream's records against the archive begins
// (restoreverify.Start, its settle limit running from then) and runs once (Verify). A failure after
// the hub changed is a *writerhold.Left naming what it left, which a held restore's stop records:
// the empty store it deleted or perhaps deleted, a stream a restore that stopped after its start
// may have made part way under the new stream id it planned, a stream restored with another last
// sequence than the archive's, or a restored-but-unverified stream whose requested id is recorded
// as unconfirmed. Its data stays in place; a failure before any change is the error alone. Only a verified
// store's Restored line is printed to stdout. It returns that line and the verifier, which a held
// restore's postcheck runs again (writerhold.Change.Verify).
func restoreUnpacked(ctx context.Context, nc *nats.Conn, archive unpacked, opts restoreOptions, stdout io.Writer) (Restored, *restoreverify.Verifier, error) {
	ref := opts.archive
	store := archive.meta.Store
	config := archive.request.Config
	previous := config.Metadata[bus.StreamIDMetadataKey]
	id := opts.plannedID
	if id == "" {
		// Direct archive/API callers have no journal. Held runs supply the admitted ID.
		id = newStreamID(previous)
	}
	if id == previous {
		return Restored{}, nil, fmt.Errorf("refusing to restore %s: the planned stream id equals the archive id", store)
	}
	cleared, err := clearTarget(ctx, nc, store, opts)
	if err != nil {
		return Restored{}, nil, err
	}
	config.Metadata = bus.OwnMetadata(config.Metadata, 1)
	config.Metadata[bus.StreamIDMetadataKey] = id
	var state *api.StreamState
	var verifier *restoreverify.Verifier
	err = writerhold.RetryPlacement(ctx, opts.placementBound, "restore "+store, stdout, func() error {
		var err error
		state, err = restoreRun(ctx, nc, archive.dir, config)
		if err == nil {
			verifier = restoreverify.Start(nc, archive.source())
		}
		return err
	})
	if err != nil {
		err = fmt.Errorf("restore %s from gs://%s/%s#%s: %w", store, ref.Bucket, ref.Object, ref.Generation, err)
		partial := ""
		if !writerhold.PlacementRefused(err) {
			partial = store + " perhaps made part way under the new stream id " + id + " by its stopped restore"
		}
		return Restored{}, nil, leftBehind(err, cleared, partial)
	}
	var verifyErr error
	if state.LastSeq != archive.meta.LastSeq {
		verifyErr = fmt.Errorf("restore %s answered %d messages to seq %d, and the archive's last sequence is %d",
			store, state.Msgs, state.LastSeq, archive.meta.LastSeq)
	} else if _, err := verifier.Verify(ctx); err != nil {
		verifyErr = fmt.Errorf("restore %s from gs://%s/%s#%s: %w", store, ref.Bucket, ref.Object, ref.Generation, err)
	}
	if verifyErr != nil {
		return Restored{}, nil, leftBehind(verifyErr, cleared,
			fmt.Sprintf("%s restored but unverified; requested new stream id %s (not confirmed); restore answered %d messages to seq %d",
				store, id, state.Msgs, state.LastSeq))
	}
	restored := Restored{
		Event: RestoreEvent, Store: store, Bucket: ref.Bucket, Object: ref.Object, Generation: ref.Generation,
		PreviousStreamID: previous, StreamID: id,
		Messages: state.Msgs, LastSeq: state.LastSeq,
	}
	if err := printJSON(stdout, restored); err != nil {
		return Restored{}, nil, leftBehind(err, cleared, store+" restored under the new stream id "+restored.StreamID)
	}
	return restored, verifier, nil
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

// download writes the object ref names, at its exact generation, to path, a file it creates, and
// returns the hex SHA-256 of what it wrote, hashed as it writes.
func download(ctx context.Context, storage *Storage, ref ObjectRef, path string) (sum string, err error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	hash := sha256.New()
	if err := storage.Download(ctx, ref.Bucket, ref.Object, ref.Generation, io.MultiWriter(file, hash)); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// checkRestoreTarget applies the ordinary empty-store rule or the restart's journal ownership rule.
func checkRestoreTarget(ctx context.Context, js nats.JetStreamContext, store string, opts restoreOptions) (bool, error) {
	info, err := readRestoreTarget(ctx, js, store, opts)
	return info != nil, err
}

// readRestoreTarget returns one readable state. Preflight ownership never permits live data.
func readRestoreTarget(ctx context.Context, js nats.JetStreamContext, store string, opts restoreOptions) (*nats.StreamInfo, error) {
	bounded, cancel := context.WithTimeout(ctx, restoreRequest)
	defer cancel()
	info, err := js.StreamInfo(store, nats.Context(bounded))
	if errors.Is(err, nats.ErrStreamNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s before its restore: %w", store, err)
	}
	id := info.Config.Metadata[bus.StreamIDMetadataKey]
	if opts.restart && id != "" && slices.Contains(opts.ownedIDs, id) {
		return info, nil
	}
	if opts.restart || opts.preflightIDs != nil {
		if id == "" || !slices.Contains(opts.preflightIDs, id) {
			return info, fmt.Errorf("refusing to restart %s: live envoy_stream_id %q is not recorded in this hold's restore intents", store, id)
		}
	} else if !opts.replaceEmpty {
		return info, fmt.Errorf("refusing to restore %s: it exists, holding %d messages and %d consumers, and a restore never writes over a store; --replace-empty replaces one that holds no message and no consumer", store, info.State.Msgs, info.State.Consumers)
	}
	if info.State.Msgs != 0 || info.State.Consumers != 0 {
		rule := "--replace-empty replaces only a store that holds no message and no consumer"
		if opts.restart || opts.preflightIDs != nil {
			rule = "a preflight-owned target must still hold no message and no consumer"
		}
		return info, fmt.Errorf("refusing to restore %s: it holds %d messages and %d consumers, and %s", store, info.State.Msgs, info.State.Consumers, rule)
	}
	return info, nil
}

// clearTarget rechecks ownership or emptiness immediately before deletion. A failed delete
// records possible deletion because the server may have deleted the target before losing its reply.
func clearTarget(ctx context.Context, nc *nats.Conn, store string, opts restoreOptions) (string, error) {
	js, err := nc.JetStream()
	if err != nil {
		return "", err
	}
	exists, err := checkRestoreTarget(ctx, js, store, opts)
	if err != nil || !exists {
		return "", err
	}
	target := "the empty " + store
	if opts.restart {
		target = "the intent-owned " + store
	}
	deleting, cancel := context.WithTimeout(ctx, restoreRequest)
	defer cancel()
	if err := js.DeleteStream(store, nats.Context(deleting)); err != nil {
		return "", &writerhold.Left{What: target + " perhaps deleted", Err: fmt.Errorf("delete %s before its restore: %w", target, err)}
	}
	return "deleted " + target, nil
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
