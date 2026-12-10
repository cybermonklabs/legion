package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"time"

	"github.com/nats-io/jsm.go"
	"github.com/nats-io/jsm.go/api"
	"github.com/nats-io/nats.go"
)

// snapshotRequest bounds each JetStream request a backup's snapshot sends (jsm.go's own requests,
// the stream's info and the snapshot's start), in place of jsm.go's 5 s default, which a loaded
// hub's answer can outlast.
const snapshotRequest = 30 * time.Second

// BackupOptions are what one backup run writes where: each archive goes to every bucket of
// Destinations, as <Prefix>/<Started, UTC, ISO 8601 basic>-<RunID>/<store>.tar.gz, a name no
// earlier run used.
type BackupOptions struct {
	Destinations []string
	Prefix       string
	Started      time.Time
	RunID        string
}

// objectName is the object store's archive goes to in the run opts describes.
func (opts BackupOptions) objectName(store string) string {
	run := opts.Started.UTC().Format("20060102T150405Z") + "-" + opts.RunID
	return path.Join(opts.Prefix, run, store+archiveSuffix)
}

// Backup snapshots every store BackedUpStores names on nc, which connects as the backup service
// (natsgrant.Backup, with natsgrant.BackupInbox as its inbox prefix: jsm.go takes a snapshot's
// replies and chunks under nc's prefix), packs each into one archive (writeArchive) in a scratch
// directory of its own, and uploads it to each destination (uploadArchive), printing a Receipt for
// each upload Cloud Storage accepted. A store whose snapshot fails, and an upload Cloud Storage
// refuses, print no receipt, and the run goes on to the next upload and the next store, so one
// refused destination costs no other its copy; Backup then returns every such failure, joined, and
// the command ends with a nonzero status. Each archive is removed once its uploads end, so the
// scratch directory holds one store's at a time. It returns the receipts it printed.
func Backup(ctx context.Context, nc *nats.Conn, storage *Storage, opts BackupOptions, stdout io.Writer) (receipts []Receipt, err error) {
	if len(opts.Destinations) == 0 {
		return nil, errors.New("a backup needs at least one destination bucket")
	}
	mgr, err := jsm.New(nc, jsm.WithTimeout(snapshotRequest))
	if err != nil {
		return nil, err
	}
	scratch, err := os.MkdirTemp("", "envoy-store-backup-")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	var errs []error
	for _, store := range BackedUpStores() {
		dir := filepath.Join(scratch, store)
		archive, err := snapshotArchive(ctx, mgr, store, dir)
		if err != nil {
			errs = append(errs, fmt.Errorf("back up %s: %w", store, err))
			if err := os.RemoveAll(dir); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		object := opts.objectName(store)
		for _, bucket := range opts.Destinations {
			receipt, err := uploadArchive(ctx, storage, stdout, store, bucket, object, archive)
			if err != nil {
				errs = append(errs, fmt.Errorf("back up %s: %w", store, err))
				continue
			}
			receipts = append(receipts, receipt)
		}
		if err := os.RemoveAll(dir); err != nil {
			errs = append(errs, err)
		}
	}
	return receipts, errors.Join(errs...)
}

// snapshotArchive snapshots store into dir/snapshot with jsm.go's SnapshotToDirectory, without
// its consumers (jsm.go's default: a restored stream's consumers are the provisioning step's and
// the listener's to make again), and packs it into dir/<store>.tar.gz with its Metadata, the time
// the snapshot ended as its backed_up_at. It returns the archive's path.
func snapshotArchive(ctx context.Context, mgr *jsm.Manager, store, dir string) (string, error) {
	stream, err := mgr.LoadStream(store)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", store, err)
	}
	snapshotDir := filepath.Join(dir, "snapshot")
	if _, err := stream.SnapshotToDirectory(ctx, snapshotDir); err != nil {
		return "", fmt.Errorf("snapshot %s: %w", store, err)
	}
	ended := time.Now().UTC()
	var taken api.JSApiStreamRestoreRequest
	if err := readJSONFile(filepath.Join(snapshotDir, jsm.SnapshotMetaFile), &taken); err != nil {
		return "", err
	}
	if taken.Config.Name != store {
		return "", fmt.Errorf("the snapshot of %s is of stream %q", store, taken.Config.Name)
	}
	data, err := jsm.SnapshotDataPath(snapshotDir)
	if err != nil {
		return "", err
	}
	sum, err := fileSHA256(data)
	if err != nil {
		return "", err
	}
	meta := Metadata{
		Store:      store,
		LastSeq:    taken.State.LastSeq,
		Messages:   taken.State.Msgs,
		BackedUpAt: ended.Format(time.RFC3339),
		SHA256:     sum,
	}
	archive := filepath.Join(dir, store+archiveSuffix)
	if err := writeArchive(archive, meta, snapshotDir); err != nil {
		return "", fmt.Errorf("pack the snapshot of %s: %w", store, err)
	}
	return archive, nil
}

// uploadArchive uploads the archive at archivePath to bucket as object in one insert
// (Storage.Upload) and, once Cloud Storage accepted it, prints its Receipt to stdout, the bucket,
// object and generation the insert's answer named. A refused upload prints nothing.
func uploadArchive(ctx context.Context, storage *Storage, stdout io.Writer, store, bucket, object, archivePath string) (Receipt, error) {
	file, err := os.Open(archivePath)
	if err != nil {
		return Receipt{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Receipt{}, err
	}
	inserted, err := storage.Upload(ctx, bucket, object, file, info.Size())
	if err != nil {
		return Receipt{}, err
	}
	receipt := Receipt{Event: UploadEvent, Store: store, Bucket: inserted.Bucket, Object: inserted.Object, Generation: inserted.Generation}
	if err := printJSON(stdout, receipt); err != nil {
		return Receipt{}, fmt.Errorf("print the receipt of gs://%s/%s#%s: %w", inserted.Bucket, inserted.Object, inserted.Generation, err)
	}
	return receipt, nil
}
