package buckets

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/jsm.go"
	"github.com/nats-io/jsm.go/api"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/holdrecord"
)

// ManifestFile is the backup's manifest, beside each bucket's directory.
const ManifestFile = "manifest.json"

// Manifest is a backup's manifest: each bucket's archive, by its bucket's name.
type Manifest struct {
	Buckets map[string]Archive `json:"buckets"`
}

// Archive is one bucket's archive in a backup: the stream it is a snapshot of, the sha256 of its
// data file and of jsm.go's meta file (backup.json), the last sequence the snapshot recorded, and
// how many messages the archive holds. A restore of it must reproduce both, less the messages that
// have passed the bucket's age since (unexpired).
type Archive struct {
	Stream     string `json:"stream"`
	SHA256     string `json:"sha256"`
	MetaSHA256 string `json:"meta_sha256"`
	LastSeq    uint64 `json:"last_seq"`
	Messages   uint64 `json:"messages"`

	// maxAge is the bucket's age, 0 for none, and expires the time each message passes it, in
	// UnixNano and in order (proveArchive).
	maxAge  time.Duration
	expires []int64
	// ownLifetimes says the stream allows a message an age of its own, or the marker that the
	// server writes when one expires.
	ownLifetimes bool
	// firstSeq and oldest are the sequence and the time of the first message: the one that the
	// stream's state names, with a zero time when the server could not read it, and after
	// proveArchive the sequence of the first that the archive holds, or the one after its last when
	// it holds none.
	firstSeq uint64
	oldest   time.Time
}

// snapshotMeta is the part of jsm.go's backup.json that a restore is judged by: the stream's name,
// what makes its messages expire, and its state at the snapshot's start.
type snapshotMeta struct {
	Config struct {
		Name                   string        `json:"name"`
		MaxAge                 time.Duration `json:"max_age"`
		AllowMsgTTL            bool          `json:"allow_msg_ttl"`
		SubjectDeleteMarkerTTL time.Duration `json:"subject_delete_marker_ttl"`
	} `json:"config"`
	State struct {
		Msgs      uint64    `json:"messages"`
		FirstSeq  uint64    `json:"first_seq"`
		FirstTime time.Time `json:"first_ts"`
		LastSeq   uint64    `json:"last_seq"`
	} `json:"state"`
}

// Backup snapshots each of buckets' streams on nc into dir/<bucket> (jsm.go's
// SnapshotToDirectory, which takes its replies under nc's inbox prefix), proves that each archive
// restores (proveArchive), since jsm.go ends a snapshot at the server's end marker and a reconnect
// of nc can have lost pieces of it before that, and holds every message that its stream counted
// (holdsItsStream), then writes dir's manifest, and returns the done entry's outputs:
// each bucket's archive sha256, and the manifest's absolute path (BackupManifestOutput), by which
// `buckets recreate` reads what the backup covered.
// It runs only inside a hold, as `buckets backup`, the first command of the buckets-recreate and
// buckets-restore workflows, since a snapshot names its own deliver subject. A dir that already
// holds a manifest is refused, so a backup never overwrites one.
func Backup(ctx context.Context, nc *nats.Conn, dir string, buckets []string, stdout io.Writer) (map[string]string, error) {
	return backupWithin(ctx, productionWaits(clock.Real()), nc, dir, buckets, stdout)
}

// backupWithin is Backup with the waits w.
func backupWithin(ctx context.Context, w waits, nc *nats.Conn, dir string, buckets []string, stdout io.Writer) (map[string]string, error) {
	if _, err := os.Stat(filepath.Join(dir, ManifestFile)); err == nil {
		return nil, fmt.Errorf("%s already holds a backup's manifest: back up into a new directory", dir)
	}
	mgr, err := jsm.New(nc, jsm.WithTimeout(w.request))
	if err != nil {
		return nil, err
	}
	manifest := Manifest{Buckets: map[string]Archive{}}
	outputs := map[string]string{}
	for _, bucket := range buckets {
		stream, err := mgr.LoadStream("KV_" + bucket)
		if err != nil {
			return nil, fmt.Errorf("read KV_%s: %w", bucket, err)
		}
		bucketDir := filepath.Join(dir, bucket)
		if err := os.MkdirAll(bucketDir, 0o700); err != nil {
			return nil, err
		}
		if err := snapshot(ctx, w, stream, bucketDir); err != nil {
			return nil, fmt.Errorf("snapshot KV_%s: %w", bucket, err)
		}
		read, err := readArchive(bucketDir)
		if err != nil {
			return nil, fmt.Errorf("the snapshot of KV_%s: %w", bucket, err)
		}
		archive, err := proveArchive(bucketDir, read)
		if err != nil {
			return nil, fmt.Errorf("the snapshot of KV_%s cannot be restored: %w", bucket, err)
		}
		if err := holdsItsStream(read, archive, w.clock.Now()); err != nil {
			return nil, fmt.Errorf("the snapshot of KV_%s %w", bucket, err)
		}
		archive.Stream = stream.Name()
		manifest.Buckets[bucket] = archive
		outputs["sha256."+bucket] = archive.SHA256
		fmt.Fprintf(stdout, "backed up %s: %d messages to seq %d, sha256 %s\n", bucket, archive.Messages, archive.LastSeq, archive.SHA256)
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	raw = append(raw, '\n')
	tmp := filepath.Join(dir, ManifestFile+".tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return nil, err
	}
	path, err := filepath.Abs(filepath.Join(dir, ManifestFile))
	if err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, path); err != nil {
		return nil, err
	}
	// The sha256 is of the bytes this backup wrote, never of a second read of the file.
	outputs[BackupManifestOutput] = path
	outputs[BackupManifestSHA256Output] = bytesSHA256(raw)
	return outputs, nil
}

// BackupManifestOutput is the output of `buckets backup`'s done entry that names its manifest, and
// BackupManifestSHA256Output the one that holds the manifest's sha256.
const (
	BackupManifestOutput       = "manifest"
	BackupManifestSHA256Output = "manifest_sha256"
)

// backupCovers refuses, naming each bucket of buckets it does not cover, unless the hold's backup
// covers it by its signed record, never by the manifest file alone: the latest done `buckets
// backup` entry of the hold's journal d names a manifest that hashes to the sha256 the entry
// records, the entry records the bucket's archive sha256, and the archive is there, readable, of
// stream KV_<bucket>, hashes to that sha256 and to the manifest's, and restores (decodeManifest). The
// manifest is read once, and the bytes hashed are the bytes decoded, so a manifest replaced after
// that read is never read in its place. No such entry, and a manifest that is missing or hashes to
// another sha256 (one edited to name a bucket the backup never took), refuse every bucket. `buckets
// recreate` runs it before its first delete, so it deletes no bucket whose only copy the hold's
// backup cannot restore.
func backupCovers(d holdrecord.Done, buckets []string) error {
	refuse := func(format string, args ...any) error {
		return &writerhold.Refusal{Step: writerhold.StepPreflight, What: "recreate deletes only what its hold's backup covered: " + fmt.Sprintf(format, args...)}
	}
	all := strings.Join(buckets, ", ")
	backup, ok := d.Latest(CommandBackup, holdrecord.StateDone)
	if !ok {
		return refuse("the hold has no done buckets backup entry, so none of %s is covered", all)
	}
	path, signed := backup.Outputs[BackupManifestOutput], backup.Outputs[BackupManifestSHA256Output]
	if path == "" || signed == "" {
		return refuse("the hold's done buckets backup entry names no manifest and its sha256, so none of %s is covered", all)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return refuse("read the backup's manifest %s: %v, so none of %s is covered", path, err, all)
	}
	if sum := bytesSHA256(raw); sum != signed {
		return refuse("the backup's manifest %s hashes to %s, not the sha256 its signed done entry records (%s), so none of %s is covered", path, sum, signed, all)
	}
	var problems, recorded []string
	for _, bucket := range buckets {
		if backup.Outputs["sha256."+bucket] == "" {
			problems = append(problems, bucket+" is not in the backup's signed done entry")
			continue
		}
		recorded = append(recorded, bucket)
	}
	if m, err := decodeManifest(filepath.Dir(path), raw, recorded); err != nil {
		problems = append(problems, err.Error())
	} else {
		for _, bucket := range recorded {
			archive := m.Buckets[bucket]
			switch {
			case archive.Stream != "KV_"+bucket:
				problems = append(problems, fmt.Sprintf("%s's archive is of stream %q, not KV_%s", bucket, archive.Stream, bucket))
			case archive.SHA256 != backup.Outputs["sha256."+bucket]:
				problems = append(problems, fmt.Sprintf("%s's archive does not hash to the sha256 the backup's signed done entry records", bucket))
			}
		}
	}
	if len(problems) > 0 {
		return refuse("%s (manifest %s)", strings.Join(problems, "; "), path)
	}
	return nil
}

// readArchive reads the archive in bucketDir: its files' sha256 and the state its meta file holds,
// the meta file read once, its sha256 that of the bytes decoded.
func readArchive(bucketDir string) (Archive, error) {
	data, err := jsm.SnapshotDataPath(bucketDir)
	if err != nil {
		return Archive{}, err
	}
	sum, err := fileSHA256(data)
	if err != nil {
		return Archive{}, err
	}
	metaPath := filepath.Join(bucketDir, jsm.SnapshotMetaFile)
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return Archive{}, err
	}
	var meta snapshotMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return Archive{}, fmt.Errorf("%s does not decode: %w", metaPath, err)
	}
	return Archive{Stream: meta.Config.Name, SHA256: sum, MetaSHA256: bytesSHA256(raw), LastSeq: meta.State.LastSeq, Messages: meta.State.Msgs,
		maxAge: meta.Config.MaxAge, ownLifetimes: meta.Config.AllowMsgTTL || meta.Config.SubjectDeleteMarkerTTL > 0,
		firstSeq: meta.State.FirstSeq, oldest: meta.State.FirstTime}, nil
}

// bytesSHA256 is raw's sha256, in hex.
func bytesSHA256(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ReadManifest reads dir's manifest and validates each of buckets' archives against it
// (decodeManifest). Anything else refuses the restore, naming the bucket, before any hold is set.
func ReadManifest(dir string, buckets []string) (*Manifest, error) {
	raw, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if err != nil {
		return nil, fmt.Errorf("read the backup's manifest: %w", err)
	}
	return decodeManifest(dir, raw, buckets)
}

// decodeManifest decodes raw, dir's manifest as read, and validates each of buckets' archives
// against it: the entry names KV_<bucket>, the archive is there, its data and meta files hash to
// what the manifest records, its meta file names KV_<bucket>, and its last sequence is the
// manifest's. Then it proves that the archive restores (proveArchive) and that the manifest's
// messages are the archive's own. The manifest it returns holds each archive as proved.
func decodeManifest(dir string, raw []byte, buckets []string) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("the backup's manifest does not decode: %w", err)
	}
	var problems []string
	for _, bucket := range buckets {
		wantStream := "KV_" + bucket
		want, ok := m.Buckets[bucket]
		if !ok {
			problems = append(problems, bucket+" is not in the backup")
			continue
		}
		if want.Stream != wantStream {
			problems = append(problems, fmt.Sprintf("%s's manifest entry names stream %q, not %s", bucket, want.Stream, wantStream))
			continue
		}
		bucketDir := filepath.Join(dir, bucket)
		got, err := readArchive(bucketDir)
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("%s's archive: %v", bucket, err))
		case got.SHA256 != want.SHA256 || got.MetaSHA256 != want.MetaSHA256:
			problems = append(problems, fmt.Sprintf("%s's archive does not hash to the manifest's sha256", bucket))
		case got.Stream != wantStream:
			problems = append(problems, fmt.Sprintf("%s's archive is of stream %q, not %s", bucket, got.Stream, wantStream))
		case got.LastSeq != want.LastSeq:
			problems = append(problems, fmt.Sprintf("%s's archive's state is not the manifest's", bucket))
		default:
			proved, err := proveArchive(bucketDir, got)
			switch {
			case err != nil:
				problems = append(problems, fmt.Sprintf("%s's archive cannot be restored: %v", bucket, err))
			case want.Messages != proved.Messages:
				problems = append(problems, fmt.Sprintf("%s's archive's state is not the manifest's", bucket))
			default:
				m.Buckets[bucket] = proved
			}
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("the backup in %s is not whole: %s", dir, strings.Join(problems, "; "))
	}
	return &m, nil
}

// The JetStream errors a restore's start answers, nats-server's errors.json: 10130 a restore
// refused because the stream's name is still taken, the leftover of a cut restore; 10049 the
// stream's store not made yet, which passes.
const (
	errRestoreNameInUse = 10130
	errCreatingStore    = 10049
)

// errFirstPieceUnheard is a restore the hub accepted and nobody took a piece of. The server that
// takes the pieces listens for them before it accepts, but the server this client is on can learn
// of that after the answer, and until then it answers a piece with "no responders".
var errFirstPieceUnheard = errors.New("no server listened for its first piece yet")

// waits are a run's waits: the clock they run on, and how long each of a restore's own lasts.
type waits struct {
	// clock is the clock of the watch for a leftover, of the retry of a start and of create's retry
	// of a refused request. A request's own bound is nats.go's, on the wall clock.
	clock clock.Clock
	// start bounds how long a restore's start is retried through 10130, 10049 and "no responders",
	// which a cut restore's leftover answers for about 10 s on a clustered hub.
	start time.Duration
	// request bounds each request a restore sends and waits on: each of jsm.go's (restoreRun) and
	// each delete of the stream it replaces or of a cut run's leftover (deleteNow), in place of
	// nats.go's 5 s default, which a loaded hub's answer to a delete can outlast. It is also how long
	// a backup's snapshot waits for its next piece (snapshot).
	request time.Duration
	// leftover is how long deleteLeftover watches for a cut restore's stream to appear: on a
	// clustered hub STREAM.INFO answers 10059 for about 10 s after the cut, then an empty stream
	// appears and stays.
	leftover time.Duration
}

// productionWaits are a real run's waits, on clk.
func productionWaits(clk clock.Clock) waits {
	return waits{clock: clk, start: 60 * time.Second, request: 30 * time.Second, leftover: 20 * time.Second}
}

// restoreRuns is how many times a restore of one bucket is run before it stops: 2, its one rerun.
const restoreRuns = 2

// clockAllowance is how far this host's clock may run behind the hub's.
const clockAllowance = time.Minute

// restoreAll restores each of buckets from dir/<bucket> on nc, each with restoreOne, a restore
// JetStream cannot place yet made again within bound. Each bucket's change states the archive, how
// many of its messages the bucket's age leaves at a later time, and the stream's own reading right
// after its restore (writerhold.Change.Restored), which restoreOne has already judged against the
// archive. A restore that stops is a *writerhold.Left naming what
// the command left: each bucket restored before it, and the stopped one's stream deleted, or
// perhaps left when its delete did not complete (leftoverRemains).
func restoreAll(ctx context.Context, w waits, nc *nats.Conn, stdout io.Writer, dir string, m *Manifest, buckets []string, bound time.Duration) (map[string]writerhold.Change, map[string]string, error) {
	changes, outputs := map[string]writerhold.Change{}, map[string]string{}
	var left []string
	for _, bucket := range buckets {
		archive := m.Buckets[bucket]
		restored, err := restoreOne(ctx, w, nc, stdout, bucket, filepath.Join(dir, bucket), archive, bound)
		if err != nil {
			var remains *leftoverRemains
			if errors.As(err, &remains) {
				left = append(left, "KV_"+bucket+" perhaps left, its restore stopped and its delete did not complete")
			} else {
				left = append(left, "KV_"+bucket+" deleted, its restore stopped")
			}
			return nil, nil, &writerhold.Left{What: strings.Join(left, ", "), Err: err}
		}
		left = append(left, "KV_"+bucket+" restored")
		fmt.Fprintf(stdout, "restored %s: %d messages to seq %d\n", bucket, restored.Msgs, restored.LastSeq)
		changes["KV_"+bucket] = writerhold.Change{Kind: writerhold.ChangeRestored,
			Archive:   writerhold.ArchiveState{LastSeq: archive.LastSeq, Messages: archive.Messages},
			Unexpired: archive.unexpired,
			Restored:  writerhold.ArchiveState{LastSeq: restored.LastSeq, Messages: restored.Msgs}}
		outputs["sha256."+bucket] = archive.SHA256
	}
	return changes, outputs, nil
}

// restoreOne restores bucket's stream from bucketDir, which replaces the stream: it deletes the
// stream first, since a restore makes it and one that exists refuses it. A restore cut part way
// (its connection closed, an answer that does not come) is run again from its first chunk,
// restoreRuns times in all, each after the cut's leftover is gone; a cut on the last run stops the
// command, naming the bucket and each run's error, with the leftover deleted, so no partial stream
// stays. Each delete is deleteNow's, waited on for w.request and never sent again: a delete
// that ends UNKNOWN (leftoverRemains) stops the command at once, with no delete after it. A start
// JetStream refuses to place (a peer still offline after the hold's restart) stores
// nothing and is sent again (writerhold.RetryPlacementUntil), the runs sharing one placement limit
// of bound; the limit passing is UNKNOWN naming the restore and the code, and no cut: no run
// follows and no leftover is searched for, since the server stored nothing. A restored stream whose
// state is not the archive's stops it too, but messages that have passed the bucket's age may be
// missing. It returns the restored stream's state it read.
func restoreOne(ctx context.Context, w waits, nc *nats.Conn, stdout io.Writer, bucket, bucketDir string, archive Archive, bound time.Duration) (streamState, error) {
	stream := "KV_" + bucket
	if err := deleteNow(ctx, w, nc, stream, "delete "+stream+" before its restore"); err != nil {
		return streamState{}, remainsAfter(err)
	}
	placement := time.Now().Add(writerhold.PlacementBound(bound))
	var errs []error
	stopped := func(err error) (streamState, error) {
		errs = append(errs, err)
		return streamState{}, remainsAfter(fmt.Errorf("restore %s stopped, and the delete of %s did not complete: %w", bucket, stream, errors.Join(errs...)))
	}
	for run := 1; run <= restoreRuns; run++ {
		var state streamState
		err := writerhold.RetryPlacementUntil(ctx, placement, "restore "+stream, stdout, func() error {
			var err error
			state, err = startRestore(ctx, w, nc, stdout, stream, bucketDir)
			return err
		})
		if err == nil {
			// The hub's clock decides what has expired, and this host's may differ from it.
			least := archive.unexpired(w.clock.Now().Add(clockAllowance))
			if state.LastSeq != archive.LastSeq || state.Msgs > archive.Messages || state.Msgs < least {
				errs = append(errs, fmt.Errorf("run %d restored %d messages to seq %d, and the archive holds %d to seq %d", run, state.Msgs, state.LastSeq, archive.Messages, archive.LastSeq))
				break
			}
			return state, nil
		}
		if writerhold.PlacementRefused(err) {
			return streamState{}, fmt.Errorf("restore %s stopped, and %s is deleted: %w", bucket, stream, err)
		}
		var remains *leftoverRemains
		if errors.As(err, &remains) {
			return stopped(fmt.Errorf("run %d: %w", run, err))
		}
		errs = append(errs, fmt.Errorf("run %d: %w", run, err))
		fmt.Fprintf(stdout, "restore of %s: run %d of %d stopped part way: %v\n", bucket, run, restoreRuns, err)
		if run == restoreRuns {
			break
		}
		if err := deleteLeftover(ctx, w, nc, stream); err != nil {
			return stopped(err)
		}
	}
	if err := deleteLeftover(ctx, w, nc, stream); err != nil {
		return stopped(err)
	}
	return streamState{}, fmt.Errorf("restore %s stopped, and %s is deleted: %w", bucket, stream, errors.Join(errs...))
}

// startRestore runs one restore of stream, retrying its start within w.start: before the server
// accepts it, through a cut restore's leftover, 10130 (the leftover deleted first), 10049 and "no
// responders"; and once it is accepted, while nobody listens for its first piece
// (errFirstPieceUnheard), after a whole watch for what that restore leaves (deleteLeftover). Any
// other error of an accepted restore is the run's.
func startRestore(ctx context.Context, w waits, nc *nats.Conn, stdout io.Writer, stream, bucketDir string) (streamState, error) {
	deadline := w.clock.Now().Add(w.start)
	for {
		started, state, err := restoreRun(ctx, w.request, nc, stream, bucketDir)
		if err == nil {
			return streamState{Msgs: state.Msgs, LastSeq: state.LastSeq}, nil
		}
		if started || w.clock.Now().After(deadline) {
			return streamState{}, err
		}
		retry, deleteFirst := startRefused(err)
		if !retry {
			return streamState{}, err
		}
		switch {
		case errors.Is(err, errFirstPieceUnheard):
			if err := deleteLeftover(ctx, w, nc, stream); err != nil {
				return streamState{}, err
			}
		case deleteFirst:
			if err := deleteNow(ctx, w, nc, stream, "delete the leftover of a cut restore of "+stream); err != nil {
				return streamState{}, err
			}
		}
		fmt.Fprintf(stdout, "restore of %s: its start was refused (%v); it starts again\n", stream, err)
		if err := w.clock.Sleep(ctx, time.Second); err != nil {
			return streamState{}, err
		}
	}
}

// startRefused sorts the error of a restore that has not started: retry for 10130 (and
// deleteFirst, since the name is the cut restore's leftover), 10049 and "no responders", read
// through jsm.go's typed error (api.ApiError) and nats.ErrNoResponders, never through the error's
// text, which any message holding those digits would match.
func startRefused(err error) (retry, deleteFirst bool) {
	switch {
	case jsm.IsNatsError(err, errRestoreNameInUse):
		return true, true
	case jsm.IsNatsError(err, errCreatingStore), errors.Is(err, nats.ErrNoResponders):
		return true, false
	}
	return false, false
}

// restoreRun is one restore of stream through jsm.go, on a connection of its own made with nc's
// options (its credential, its inbox prefix, its dialer) and no reconnect: a restore whose
// connection is cut part way must end then, not resume its chunks on a reconnected connection that
// the server's restore no longer answers, whose last request jsm.go waits an hour for. started
// says the server accepted the restore (jsm.go's first progress notice comes after its
// STREAM.RESTORE is answered and before its first chunk), so an error after it is a cut restore,
// whose leftover must go before a rerun, and never a start to retry. An accepted
// restore whose first piece got "no responders" has not started (errFirstPieceUnheard).
func restoreRun(ctx context.Context, request time.Duration, nc *nats.Conn, stream, bucketDir string) (started bool, state *api.StreamState, err error) {
	opts := nc.Opts
	opts.AllowReconnect = false
	opts.MaxReconnect = 0
	opts.Name = nc.Opts.Name + " restore"
	opts.DisconnectedErrCB, opts.ReconnectedCB, opts.ClosedCB = nil, nil, nil
	conn, err := opts.Connect()
	if err != nil {
		return false, nil, fmt.Errorf("connect for the restore of %s: %w", stream, err)
	}
	defer conn.Close()
	mgr, err := jsm.New(conn, jsm.WithTimeout(request))
	if err != nil {
		return false, nil, err
	}
	var notified, taken atomic.Bool
	_, state, err = mgr.RestoreSnapshotFromDirectory(ctx, stream, bucketDir, jsm.RestoreNotify(func(p jsm.RestoreProgress) {
		// jsm.go also notifies from a goroutine of its own, which can report an older count last.
		if p.ChunksSent() > 0 {
			taken.Store(true)
		}
		notified.Store(true)
	}))
	if notified.Load() && !taken.Load() && errors.Is(err, nats.ErrNoResponders) {
		return false, nil, fmt.Errorf("%w: %w", errFirstPieceUnheard, err)
	}
	return notified.Load(), state, err
}

// streamState is the part of a restored stream's state restoreOne compares.
type streamState struct {
	Msgs, LastSeq uint64
}

// deleteLeftover deletes what a cut restore of stream left: it watches for w.leftover, deleting
// the stream each time it is found, and returns once the stream has stayed absent to the end.
func deleteLeftover(ctx context.Context, w waits, nc *nats.Conn, stream string) error {
	what := "delete the leftover of a cut restore of " + stream
	end := w.clock.Now().Add(w.leftover)
	for w.clock.Now().Before(end) {
		if err := deleteNow(ctx, w, nc, stream, what); err != nil {
			return err
		}
		if err := w.clock.Sleep(ctx, time.Second); err != nil {
			return err
		}
	}
	return deleteNow(ctx, w, nc, stream, what)
}

// deleteNow deletes stream if it is there, what naming the delete in an error. The delete is sent
// once, never again, and waited on for w.request. Only the hub's own answer refuses it. When none
// comes, since that time is over, the connection closed or ctx ended, writerhold.AbsentStreams is
// asked, within w.request too: an absent stream is gone, by this delete or another before it, and the
// command goes on. A stream that is there, or no whole answer, is
// UNKNOWN naming the stream (a leftoverRemains), since the command cannot say whether the delete
// will still land.
func deleteNow(ctx context.Context, w waits, nc *nats.Conn, stream, what string) error {
	js, err := nc.JetStream()
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	within, cancel := context.WithTimeout(ctx, w.request)
	defer cancel()
	// DeleteStream reads its bound from the call's own options alone, and else waits nats.go's 5 s.
	err = js.DeleteStream(stream, nats.Context(within))
	var refusal *nats.APIError
	switch {
	case err == nil, errors.Is(err, nats.ErrStreamNotFound):
		return nil
	case errors.As(err, &refusal):
		return fmt.Errorf("%s: %w", what, err)
	}
	reading, end := context.WithTimeout(ctx, w.request)
	defer end()
	absent, readErr := writerhold.AbsentStreams(reading, nc, writerhold.StepPostcheck, []string{stream}, nil)
	switch {
	case readErr != nil:
		return remainsAfter(&writerhold.Unknown{Step: writerhold.StepPostcheck, Err: errors.Join(err, readErr),
			What: fmt.Sprintf("%s: the delete had no answer, and whether %s is still there is not known", what, stream)})
	case len(absent) == 0:
		return remainsAfter(&writerhold.Unknown{Step: writerhold.StepPostcheck, Err: err,
			What: fmt.Sprintf("%s: the delete had no answer, and %s is still there", what, stream)})
	}
	return nil
}

// leftoverRemains is a restore stopped where a delete of its stream did not complete, so the
// stream may still be there: restoreAll records it as perhaps left, never as deleted, and
// restoreOne sends no delete after it.
type leftoverRemains struct{ err error }

func (r *leftoverRemains) Error() string { return r.err.Error() }
func (r *leftoverRemains) Unwrap() error { return r.err }

// remainsAfter marks err a leftoverRemains, once.
func remainsAfter(err error) error {
	var remains *leftoverRemains
	if errors.As(err, &remains) {
		return err
	}
	return &leftoverRemains{err: err}
}
