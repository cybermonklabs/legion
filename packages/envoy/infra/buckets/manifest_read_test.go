package buckets

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/jsm.go"

	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
)

// `buckets recreate` checks the backup's manifest by the bytes it decodes: it reads the manifest
// once, and hashes and decodes those bytes, so a manifest replaced between a hash and a second read
// cannot pass the signed sha256 with the bytes it was hashed by and be read as other bytes. Here the
// manifest is a named pipe: its first read gets the backup's own manifest, whose sha256 the backup's
// signed done entry records, and a second read, when the check makes one, an edited manifest, which
// records the state and the sha256 of another meta file; the bucket's directory holds that other
// meta file, as a writer of the backup's directory would leave it. The check refuses, naming the
// bucket: the bytes it hashed record the meta file the backup took. The control is the check as it
// stood, which hashed the first read, decoded a second, the edited manifest, and found the bucket
// covered.
func TestRecreateChecksTheManifestBytesItHashed(t *testing.T) {
	sum := func(b []byte) string {
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}
	dir := t.TempDir()
	bucket := bus.SessionBucket
	bucketDir := filepath.Join(dir, bucket)
	if err := os.Mkdir(bucketDir, 0o700); err != nil {
		t.Fatal(err)
	}
	data := []byte("the archive's data")
	meta := []byte(`{"config":{"name":"KV_` + bucket + `"},"state":{"messages":4,"last_seq":4}}`)
	other := []byte(`{"config":{"name":"KV_` + bucket + `"},"state":{"messages":0,"last_seq":0}}`)
	for name, body := range map[string][]byte{jsm.SnapshotDataFile: data, jsm.SnapshotMetaFile: other} {
		if err := os.WriteFile(filepath.Join(bucketDir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	manifest := func(metaFile []byte, messages uint64) []byte {
		raw, err := json.Marshal(Manifest{Buckets: map[string]Archive{bucket: {
			Stream: "KV_" + bucket, SHA256: sum(data), MetaSHA256: sum(metaFile), LastSeq: messages, Messages: messages,
		}}})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	taken, edited := manifest(meta, 4), manifest(other, 0)

	path := filepath.Join(dir, ManifestFile)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	d := holdrecord.Done{Ops: []holdrecord.Operation{{Command: CommandBackup, State: holdrecord.StateDone, Outputs: map[string]string{
		BackupManifestOutput: path, BackupManifestSHA256Output: sum(taken), "sha256." + bucket: sum(data),
	}}}}
	checked := make(chan error, 1)
	go func() { checked <- backupCovers(d, []string{bucket}) }()
	// The first read: the open waits for the check's.
	pipe, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = pipe.Write(taken)
	_ = pipe.Close()
	select {
	case err = <-checked:
	case <-time.After(5 * time.Second):
		// The check opened the manifest again: the second read gets the edited one.
		if pipe, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_, _ = pipe.Write(edited)
			_ = pipe.Close()
		}
		select {
		case err = <-checked:
		case <-time.After(10 * time.Second):
			t.Fatal("the check did not end")
		}
	}
	var refusal *writerhold.Refusal
	if !errors.As(err, &refusal) || !strings.Contains(err.Error(), bucket+"'s archive does not hash to the manifest's sha256") {
		t.Fatalf("a manifest edited after its hash = %v, want a refusal naming %s's archive", err, bucket)
	}
}
