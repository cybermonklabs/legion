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
// earlier run used. Complete manifests have their own <Prefix>/manifests/ listing prefix.
type BackupOptions struct {
	Destinations []string
	Prefix       string
	Started      time.Time
	RunID        string
}

// runName is the shared time and id in the run's archive and manifest names.
func (opts BackupOptions) runName() string {
	return opts.Started.UTC().Format("20060102T150405Z") + "-" + opts.RunID
}

// objectName is the object store's archive goes to in the run opts describes.
func (opts BackupOptions) objectName(store string) string {
	return path.Join(opts.Prefix, opts.runName(), store+archiveSuffix)
}

// manifestName keeps complete manifests separate from archives, so a restore can list only an
// explicit manifest prefix and then read the exact archive generations the chosen manifest names.
func (opts BackupOptions) manifestName() string {
	return path.Join(opts.Prefix, "manifests", opts.runName()+".json")
}

// Backup snapshots every store BackedUpStores names on nc, which connects as the backup service
// (natsgrant.Backup, with natsgrant.BackupInbox as its inbox prefix: jsm.go takes a snapshot's
// replies and chunks under nc's prefix), packs each into one archive (writeArchive) in a scratch
// directory of its own, and uploads it to each destination (uploadArchive). Each accepted archive
// prints a Receipt. A refused destination prevents no other's copy, but receives no complete-run
// manifest. A failed snapshot stops before later stores and writes no manifest anywhere. Once all
// snapshots and archive uploads end, each complete destination's Manifest is created last and its
// ManifestReceipt printed. Failures are joined, so the command ends with a nonzero status even
// when another destination has a complete run. Each archive is removed once its uploads end, so
// scratch holds one store's at a time. The return value remains the accepted archive receipts;
// complete-run receipts are distinct stdout lines that name a whole run's manifest.
func Backup(ctx context.Context, nc *nats.Conn, storage *Storage, opts BackupOptions, stdout io.Writer) (receipts []Receipt, err error) {
	if len(opts.Destinations) == 0 {
		return nil, errors.New("a backup needs at least one destination bucket")
	}
	if opts.RunID == "" {
		return nil, errors.New("a backup needs a run id")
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
	stores := backedUpStores(declaredStores(ctx))
	manifests := make([]Manifest, len(opts.Destinations))
	for i := range manifests {
		manifests[i] = Manifest{Schema: ManifestSchema, RunID: opts.RunID, Archives: make([]ManifestArchive, 0, len(stores))}
	}
	var errs []error
	for _, store := range stores {
		dir := filepath.Join(scratch, store)
		archive, err := snapshotArchive(ctx, mgr, store, dir, opts.RunID)
		if err != nil {
			errs = append(errs, fmt.Errorf("back up %s: %w", store, err))
			return receipts, errors.Join(errs...)
		}
		object := opts.objectName(store)
		for i, bucket := range opts.Destinations {
			receipt, err := uploadArchive(ctx, storage, stdout, store, bucket, object, archive.path)
			if receipt.Generation != "" {
				receipts = append(receipts, receipt)
				manifests[i].Archives = append(manifests[i].Archives, ManifestArchive{
					Store: store, Bucket: receipt.Bucket, Object: receipt.Object, Generation: receipt.Generation,
					ArchiveSHA256: archive.sha256, CapturedAt: archive.meta.CapturedAt, LastSeq: archive.meta.LastSeq,
				})
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("back up %s: %w", store, err))
			}
		}
		if err := os.RemoveAll(dir); err != nil {
			errs = append(errs, err)
			return receipts, errors.Join(errs...)
		}
	}
	for i, bucket := range opts.Destinations {
		if len(manifests[i].Archives) != len(stores) {
			continue
		}
		if _, err := uploadManifest(ctx, storage, stdout, bucket, opts.manifestName(), manifests[i]); err != nil {
			errs = append(errs, fmt.Errorf("complete backup in %s: %w", bucket, err))
		}
	}
	return receipts, errors.Join(errs...)
}

// stagedArchive is the single store archive on local scratch, its full-archive SHA-256 and the
// metadata packed into it. Only the small manifest facts survive that store's uploads.
type stagedArchive struct {
	path   string
	sha256 string
	meta   Metadata
}

// snapshotArchive snapshots store into dir/snapshot with jsm.go's SnapshotToDirectory, without
// its consumers (jsm.go's default: a restored stream's consumers are the provisioning step's and
// the listener's to make again), and packs it into dir/<store>.tar.gz. Its Metadata binds the run
// id to the conservative UTC cutoff immediately before the snapshot request, distinct from the
// snapshot's end time, and to the exact last sequence in the snapshot's own meta file.
func snapshotArchive(ctx context.Context, mgr *jsm.Manager, store, dir, runID string) (stagedArchive, error) {
	stream, err := mgr.LoadStream(store)
	if err != nil {
		return stagedArchive{}, fmt.Errorf("read %s: %w", store, err)
	}
	snapshotDir := filepath.Join(dir, "snapshot")
	captured := time.Now().UTC()
	if _, err := stream.SnapshotToDirectory(ctx, snapshotDir); err != nil {
		return stagedArchive{}, fmt.Errorf("snapshot %s: %w", store, err)
	}
	ended := time.Now().UTC()
	var taken api.JSApiStreamRestoreRequest
	if err := readJSONFile(filepath.Join(snapshotDir, jsm.SnapshotMetaFile), &taken); err != nil {
		return stagedArchive{}, err
	}
	if taken.Config.Name != store {
		return stagedArchive{}, fmt.Errorf("the snapshot of %s is of stream %q", store, taken.Config.Name)
	}
	data, err := jsm.SnapshotDataPath(snapshotDir)
	if err != nil {
		return stagedArchive{}, err
	}
	sum, err := fileSHA256(data)
	if err != nil {
		return stagedArchive{}, err
	}
	meta := Metadata{
		RunID:      runID,
		CapturedAt: captured.Format(time.RFC3339Nano),
		Store:      store,
		LastSeq:    taken.State.LastSeq,
		Messages:   taken.State.Msgs,
		BackedUpAt: ended.Format(time.RFC3339Nano),
		SHA256:     sum,
	}
	archive := filepath.Join(dir, store+archiveSuffix)
	archiveSum, err := writeArchive(archive, meta, snapshotDir)
	if err != nil {
		return stagedArchive{}, fmt.Errorf("pack the snapshot of %s: %w", store, err)
	}
	return stagedArchive{path: archive, sha256: archiveSum, meta: meta}, nil
}

// uploadArchive uploads the archive at archivePath to bucket as object in one insert
// (Storage.Upload) and, once Cloud Storage accepted it, prints its Receipt to stdout, the bucket,
// object and generation the insert's answer named. A refused upload prints nothing. An accepted
// upload's Receipt is returned even if printing it fails.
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
		return receipt, fmt.Errorf("print the receipt of gs://%s/%s#%s: %w", inserted.Bucket, inserted.Object, inserted.Generation, err)
	}
	return receipt, nil
}
