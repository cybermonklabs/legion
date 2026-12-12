// Package store is `envoy-infra store`: the backup of every store topology's public table marks
// for backup (topology.Store.BackedUp) to Cloud Storage, the restore of all those stores from one
// complete run, and the new stream id a recovery from a lost quorum stamps on a stream.
//
// backup snapshots each marked store with JetStream's stream snapshot (jsm.go's
// SnapshotToDirectory) as the backup service (natsgrant.Backup, inbox prefix
// natsgrant.BackupInbox), packs the snapshot's files and a metadata file (MetadataFile) into one
// .tar.gz archive, and uploads it to each destination bucket under a new name in one insert
// (Storage.Upload), printing one JSON receipt line (Receipt) for each accepted archive. Once all
// stores are captured, each destination that accepted them all gets a complete-run Manifest,
// created last, and its own ManifestReceipt. An archive receipt alone proves no complete run.
// restore lists only its explicit manifest prefix and chooses the newest complete run captured
// whole at or before the stated fault time. It reads exact generations, checks every archive and
// every target before clearing any target, and restores every store under a new StreamIDMetadataKey
// with restoreRun's transfer, which sends the archive directory's meta and data files as jsm.go's
// RestoreSnapshotFromDirectory would, and no update afterward, verifying each restored store's
// records against its archive as its restore returns (infra/internal/restoreverify); a
// held restore's postcheck verifies them again. new-epoch stamps a new StreamIDMetadataKey on a
// stream that a recovery from a lost quorum kept, since new writes after a lossy recovery reuse the
// lost sequence numbers and a resume whose cursor they pass reads no gap from its sequence alone.
//
// In production restore and new-epoch run as the writer hold's operator (--as operator), each a
// held command of the store-recovery workflow (holdrecord.WorkflowStoreRecovery): with the hold's
// flags, reaching the hub as `envoy-infra hold` does, their intent, done or stop entries in the
// hold's journal, through writerhold.RunHeld as `envoy-infra buckets restore` runs. In the
// recovery rehearsal, whose hub runs no auth service and no writer hold, restore connects as the
// synthetic held operator (--as rehearsal); new-epoch keeps its synthetic topology user
// (--as topology).
package store

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/nats-io/jsm.go"
	"github.com/nats-io/jsm.go/api"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/infra/internal/restoreverify"
	"github.com/sjawhar/envoy/topology"
)

// MetadataFile is the file each archive holds beside the snapshot's own files: its run id,
// conservative capture cutoff, snapshot end time, store, last sequence, message count and the
// sha256 of the snapshot's data file (Metadata).
const MetadataFile = "store-backup.json"

// archiveSuffix ends every archive's object name and file.
const archiveSuffix = ".tar.gz"

// The event of each JSON line the commands print.
const (
	UploadEvent     = "envoy_store_backup_upload"
	RestoreEvent    = "envoy_store_restore"
	RestoreRunEvent = "envoy_store_restore_run"
	NewEpochEvent   = "envoy_store_new_epoch"
)

// Metadata is an archive's MetadataFile. CapturedAt is the conservative UTC cutoff immediately
// before requesting the snapshot, and BackedUpAt is when the snapshot ended, both as RFC 3339.
// LastSeq and Messages are the state jsm.go's meta file (backup.json) recorded. SHA256 is the
// snapshot data file's hex hash, checked before a restore sends any chunk; the full archive's hash
// is ManifestArchive.ArchiveSHA256, since an archive cannot contain its own hash.
type Metadata struct {
	RunID      string `json:"run_id"`
	CapturedAt string `json:"captured_at"`
	Store      string `json:"store"`
	LastSeq    uint64 `json:"last_seq"`
	Messages   uint64 `json:"messages"`
	BackedUpAt string `json:"backed_up_at"`
	SHA256     string `json:"sha256"`
}

// Receipt is the line backup prints for each archive upload Cloud Storage accepted: the store,
// and the bucket, object and generation the insert's answer named, the generation a decimal
// string exactly as Cloud Storage wrote it. It proves that archive was accepted, not that a run
// is complete; a restore selects a complete Manifest, not an archive receipt.
type Receipt struct {
	Event      string `json:"event"`
	Store      string `json:"store"`
	Bucket     string `json:"bucket"`
	Object     string `json:"object"`
	Generation string `json:"generation"`
}

// BackedUpStores are the streams of every row topology.Declared() marks for backup
// (topology.Store.Name), in the table's order, and of no other row.
func BackedUpStores() []string {
	var streams []string
	for _, row := range topology.Declared() {
		if row.BackedUp {
			streams = append(streams, row.Name())
		}
	}
	return streams
}

// newStreamID is a fresh StreamIDMetadataKey value, a nuid, never previous.
func newStreamID(previous string) string {
	for {
		if id := nuid.Next(); id != previous {
			return id
		}
	}
}

// printJSON writes v to w as one line of JSON.
func printJSON(w io.Writer, v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append(line, '\n'))
	return err
}

// snapshotFiles are the names an archive may hold: MetadataFile and jsm.go's meta and data files,
// the data file under the name a 2.15 server's snapshot takes or an older one's.
var snapshotFiles = []string{MetadataFile, jsm.SnapshotMetaFile, jsm.SnapshotDataFile, jsm.SnapshotLegacyDataFile}

// writeArchive writes the archive at path: meta as MetadataFile, then each file of snapshotDir,
// jsm.go's meta and data files, in name order. It hashes the full archive as it writes and returns
// that hex SHA-256. The data file is already s2-compressed, so gzip stores it rather than compress
// it again.
func writeArchive(path string, meta Metadata, snapshotDir string) (sum string, err error) {
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return "", err
	}
	raw = append(raw, '\n')
	entries, err := os.ReadDir(snapshotDir)
	if err != nil {
		return "", err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	hash := sha256.New()
	zipped, err := gzip.NewWriterLevel(io.MultiWriter(file, hash), gzip.NoCompression)
	if err != nil {
		return "", err
	}
	archive := tar.NewWriter(zipped)
	modTime, err := time.Parse(time.RFC3339, meta.BackedUpAt)
	if err != nil {
		return "", fmt.Errorf("the metadata's backed_up_at %q: %w", meta.BackedUpAt, err)
	}
	if err := archive.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: MetadataFile, Mode: 0o600, Size: int64(len(raw)), ModTime: modTime}); err != nil {
		return "", err
	}
	if _, err := archive.Write(raw); err != nil {
		return "", err
	}
	for _, entry := range entries {
		if !slices.Contains(snapshotFiles[1:], entry.Name()) || !entry.Type().IsRegular() {
			return "", fmt.Errorf("the snapshot directory holds %s, which no snapshot writes", entry.Name())
		}
		if err := addFile(archive, filepath.Join(snapshotDir, entry.Name()), modTime); err != nil {
			return "", err
		}
	}
	if err := archive.Close(); err != nil {
		return "", err
	}
	if err := zipped.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// addFile writes the regular file at path into archive under its base name.
func addFile(archive *tar.Writer, path string, modTime time.Time) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if err := archive.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: filepath.Base(path), Mode: 0o600, Size: info.Size(), ModTime: modTime}); err != nil {
		return err
	}
	_, err = io.Copy(archive, file)
	return err
}

// unpacked is an archive extracted into a directory: its metadata, jsm.go's meta file as a restore
// request (the stream's configuration and its state at the snapshot), the directory, whose meta
// and data files restoreRun's transfer reads, and the path of the snapshot's data file in it.
type unpacked struct {
	meta    Metadata
	request api.JSApiStreamRestoreRequest
	dir     string
	data    string
}

// source is what a restore of a's store is verified against (restoreverify.Source): the data file,
// the sha256 the metadata records for it, the archive's last sequence, and the max_age of the
// configuration its meta file holds, which the whole archive's hash (ManifestArchive.ArchiveSHA256)
// covered before the restore.
func (a unpacked) source() restoreverify.Source {
	return restoreverify.Source{Stream: a.meta.Store, Data: a.data, SHA256: a.meta.SHA256, LastSeq: a.meta.LastSeq, MaxAge: a.request.Config.MaxAge}
}

// readArchive extracts the archive at path into dir and checks it before any restore: each entry
// is a regular file of one of snapshotFiles' names, named once, with no directory; the metadata,
// the meta file and one data file are there; the data file hashes to the metadata's sha256; and the
// meta file names the metadata's store and holds its state.
func readArchive(path, dir string) (unpacked, error) {
	file, err := os.Open(path)
	if err != nil {
		return unpacked{}, err
	}
	defer file.Close()
	zipped, err := gzip.NewReader(file)
	if err != nil {
		return unpacked{}, fmt.Errorf("the archive is not gzip: %w", err)
	}
	archive := tar.NewReader(zipped)
	seen := map[string]bool{}
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return unpacked{}, fmt.Errorf("the archive is not tar: %w", err)
		}
		if header.Typeflag != tar.TypeReg || !slices.Contains(snapshotFiles, header.Name) || seen[header.Name] {
			return unpacked{}, fmt.Errorf("the archive holds %q, which no backup writes", header.Name)
		}
		seen[header.Name] = true
		if err := extract(archive, filepath.Join(dir, header.Name)); err != nil {
			return unpacked{}, err
		}
	}
	if !seen[MetadataFile] || !seen[jsm.SnapshotMetaFile] {
		return unpacked{}, fmt.Errorf("the archive lacks %s or %s", MetadataFile, jsm.SnapshotMetaFile)
	}
	var out unpacked
	out.dir = dir
	if err := readJSONFile(filepath.Join(dir, MetadataFile), &out.meta); err != nil {
		return unpacked{}, err
	}
	if err := readJSONFile(filepath.Join(dir, jsm.SnapshotMetaFile), &out.request); err != nil {
		return unpacked{}, err
	}
	data, err := jsm.SnapshotDataPath(dir)
	if err != nil {
		return unpacked{}, fmt.Errorf("the archive's snapshot data: %w", err)
	}
	out.data = data
	sum, err := fileSHA256(data)
	if err != nil {
		return unpacked{}, err
	}
	switch {
	case sum != out.meta.SHA256:
		return unpacked{}, fmt.Errorf("the archive's snapshot data hashes to %s, and its %s records %s", sum, MetadataFile, out.meta.SHA256)
	case out.request.Config.Name != out.meta.Store:
		return unpacked{}, fmt.Errorf("the archive's %s is of stream %q, and its %s names %q", jsm.SnapshotMetaFile, out.request.Config.Name, MetadataFile, out.meta.Store)
	case out.request.State.Msgs != out.meta.Messages || out.request.State.LastSeq != out.meta.LastSeq:
		return unpacked{}, fmt.Errorf("the archive's %s records %d messages to seq %d, and its %s %d to seq %d",
			jsm.SnapshotMetaFile, out.request.State.Msgs, out.request.State.LastSeq, MetadataFile, out.meta.Messages, out.meta.LastSeq)
	}
	return out, nil
}

// extract writes the current entry of archive to path, a file it creates.
func extract(archive io.Reader, path string) (err error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	_, err = io.Copy(file, archive)
	return err
}

// readJSONFile decodes the JSON file at path into into.
func readJSONFile(path string, into any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return nil
}

// fileSHA256 is the sha256 of the file at path, in hex, read as a stream.
func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
