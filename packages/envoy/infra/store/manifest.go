package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"
)

// ManifestSchema identifies the complete-run manifest's format.
const ManifestSchema = "envoy_store_backup_run_v1"

// ManifestEvent distinguishes a complete-run receipt from an archive upload receipt.
const ManifestEvent = "envoy_store_backup_manifest"

// Manifest records one destination's complete backup run. Archives contains exactly the stores
// BackedUpStores named for that run, in table order, each accepted by this destination before the
// manifest was created. RunID also appears in each archive's Metadata.
type Manifest struct {
	Schema   string            `json:"schema"`
	RunID    string            `json:"run_id"`
	Archives []ManifestArchive `json:"archives"`
}

// ManifestArchive names one accepted archive generation and the facts needed to check it before
// restoring. ArchiveSHA256 hashes the entire .tar.gz, not the snapshot data Metadata.SHA256 hashes.
// CapturedAt and LastSeq match that archive's Metadata; generations remain exact decimal strings.
type ManifestArchive struct {
	Store         string `json:"store"`
	Bucket        string `json:"bucket"`
	Object        string `json:"object"`
	Generation    string `json:"generation"`
	ArchiveSHA256 string `json:"archive_sha256"`
	CapturedAt    string `json:"captured_at"`
	LastSeq       uint64 `json:"last_seq"`
}

// ManifestReceipt names the immutable manifest Cloud Storage accepted. EarliestCapturedAt is the
// run's earliest cutoff, not its completion time, so an alert can measure its age from this line.
type ManifestReceipt struct {
	Event              string `json:"event"`
	RunID              string `json:"run_id"`
	Bucket             string `json:"bucket"`
	Object             string `json:"object"`
	Generation         string `json:"generation"`
	EarliestCapturedAt string `json:"earliest_captured_at"`
}

// uploadManifest creates a complete run's manifest through the same create-only insert as an
// archive. Its caller has finished every snapshot and this bucket's archive uploads already.
func uploadManifest(ctx context.Context, storage *Storage, stdout io.Writer, bucket, object string, manifest Manifest) (ManifestReceipt, error) {
	var earliest time.Time
	var cutoff string
	for _, archive := range manifest.Archives {
		captured, err := time.Parse(time.RFC3339Nano, archive.CapturedAt)
		if err != nil {
			return ManifestReceipt{}, fmt.Errorf("the manifest's captured_at for %s: %w", archive.Store, err)
		}
		if earliest.IsZero() || captured.Before(earliest) {
			earliest, cutoff = captured, archive.CapturedAt
		}
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return ManifestReceipt{}, err
	}
	raw = append(raw, '\n')
	inserted, err := storage.Upload(ctx, bucket, object, bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return ManifestReceipt{}, err
	}
	receipt := ManifestReceipt{Event: ManifestEvent, RunID: manifest.RunID, Bucket: inserted.Bucket,
		Object: inserted.Object, Generation: inserted.Generation, EarliestCapturedAt: cutoff}
	if err := printJSON(stdout, receipt); err != nil {
		return receipt, fmt.Errorf("print the receipt of gs://%s/%s#%s: %w", inserted.Bucket, inserted.Object, inserted.Generation, err)
	}
	return receipt, nil
}
