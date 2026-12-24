package buckets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/jsm.go"
	"github.com/nats-io/jsm.go/api"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func verificationBucket(t *testing.T) (*nats.Conn, nats.JetStreamContext, string, *Manifest) {
	t.Helper()
	_, url := testnats.Start(t)
	nc := testnats.Connect(t, url)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	const bucket = bus.RoleClaimBucket
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, History: 1, Storage: nats.FileStorage}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"a", "b", "c"} {
		if _, err := js.Publish("$KV."+bucket+"."+key, []byte("original "+key)); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	if _, err := Backup(testwait.Context(t), nc, dir, []string{bucket}, io.Discard); err != nil {
		t.Fatal(err)
	}
	manifest, err := ReadManifest(dir, []string{bucket})
	if err != nil {
		t.Fatal(err)
	}
	return nc, js, dir, manifest
}

func TestBucketRestoreRehashesDataAndMetadataBeforeMutation(t *testing.T) {
	t.Parallel()
	for _, part := range []string{"DATA", "metadata"} {
		t.Run(part, func(t *testing.T) {
			nc, js, dir, manifest := verificationBucket(t)
			const bucket = bus.RoleClaimBucket
			before, err := js.StreamInfo("KV_" + bucket)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, bucket, jsm.SnapshotMetaFile)
			if part == "DATA" {
				path, err = jsm.SnapshotDataPath(filepath.Join(dir, bucket))
				if err != nil {
					t.Fatal(err)
				}
			}
			file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, wrote := file.WriteString("\n")
			closed := file.Close()
			if wrote != nil || closed != nil {
				t.Fatalf("plant local input change: %v / %v", wrote, closed)
			}
			_, _, err = restoreAll(testwait.Context(t), nc, io.Discard, dir, manifest, []string{bucket}, 0)
			if err == nil || !strings.Contains(err.Error(), "no longer matches its validated manifest") {
				t.Fatalf("changed %s was restored: %v", part, err)
			}
			after, err := js.StreamInfo("KV_" + bucket)
			if err != nil || !after.Created.Equal(before.Created) || after.State.Msgs != 3 || after.State.LastSeq != 3 {
				t.Fatalf("an input hash refusal mutated the target: %+v / %v", after, err)
			}
		})
	}
}

func TestBucketVerificationFailurePreservesTheDataWithoutACutRerun(t *testing.T) {
	t.Parallel()
	nc, js, dir, manifest := verificationBucket(t)
	const bucket = bus.RoleClaimBucket
	archive, source, err := readArchiveSource(filepath.Join(dir, bucket))
	if err != nil {
		t.Fatal(err)
	}
	if archive != manifest.Buckets[bucket] {
		t.Fatal("fixture's validated manifest changed")
	}
	// Plant the comparison's original-hash fault after source preparation. The data restore
	// itself remains real and valid; its immediate verifier must fail and preserve it.
	source.SHA256 = strings.Repeat("0", 64)
	var out bytes.Buffer
	restored, err := restoreOne(testwait.Context(t), nc, &out, bucket, filepath.Join(dir, bucket), archive, source, 0)
	var left *writerhold.Left
	if !errors.As(err, &left) || !strings.Contains(err.Error(), "not the sha256 its backup recorded") || !strings.Contains(left.What, "restored but unverified") {
		t.Fatalf("want restored-but-unverified failure, got %v", err)
	}
	if strings.Contains(out.String(), "stopped part way") {
		t.Fatalf("verification was treated as a cut restore and retried: %s", out.String())
	}
	info, readErr := js.StreamInfo("KV_" + bucket)
	if readErr != nil || info.State.Msgs != 3 || info.State.LastSeq != 3 {
		t.Fatalf("verification deleted the restored data: %+v / %v", info, readErr)
	}
	nc.Close()
	_, again := restored.verifier.Verify(context.Background())
	if again == nil || !strings.Contains(again.Error(), "not the sha256 its backup recorded") {
		t.Fatalf("the failed verifier did I/O or cleared its failure: %v", again)
	}
}

// restoreAll installs the real verifier in each ChangeRestored. Postcheck must run it again,
// rather than accept the immediate proof after a key was lost or a raw write reached the stream.
func TestBucketRestoreVerifiesRecordsAgainInPostcheck(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"lost key", "extra write", "expired originals"} {
		t.Run(fault, func(t *testing.T) {
			nc, js, dir, manifest := verificationBucket(t)
			if fault == "expired originals" {
				manifest = expiringArchive(t, nc, dir, manifest)
			}
			const bucket = bus.RoleClaimBucket
			const name = "KV_" + bucket
			info, err := js.StreamInfo(name)
			if err != nil {
				t.Fatal(err)
			}
			var step1 []writerhold.StreamReading
			for _, stream := range streamset.HoldStreams() {
				reading := writerhold.StreamReading{Name: stream, Absent: true}
				if stream == name {
					reading = writerhold.StreamReading{Name: stream, Created: info.Created, LastSeq: info.State.LastSeq, Messages: info.State.Msgs}
				}
				step1 = append(step1, reading)
			}
			changes, _, err := restoreAll(testwait.Context(t), nc, io.Discard, dir, manifest, []string{bucket}, 0)
			if err != nil {
				t.Fatal(err)
			}
			after, err := writerhold.Postcheck(testwait.Context(t), nc, step1, changes)
			if err != nil {
				t.Fatalf("control: actual restored records did not pass Postcheck: %v", err)
			}
			wantMessages := uint64(3)
			if fault == "expired originals" {
				wantMessages = 0
			}
			for _, reading := range after {
				if reading.Name == name && (reading.Created.Equal(info.Created) || reading.LastSeq != 3 || reading.Messages != wantMessages) {
					t.Fatalf("wrong restored closing reading or old created compared: %+v", reading)
				}
			}
			if fault == "expired originals" {
				return
			}
			want := "missing unexpired original record at sequence 2"
			if fault == "lost key" {
				// SDK KV streams deny single-message deletion but permit subject purge.
				// Unlike a KV Purge marker, this removes b without publishing a new sequence.
				err = js.PurgeStream(name, &nats.StreamPurgeRequest{Subject: "$KV." + bucket + ".b"})
			} else {
				_, err = js.Publish("$KV."+bucket+".a", []byte("unexpected replacement"))
				want = "last_seq 4, and its archive's is 3"
			}
			if err != nil {
				t.Fatal(err)
			}
			if fault == "lost key" {
				purged, readErr := js.StreamInfo(name)
				if readErr != nil {
					t.Fatal(readErr)
				}
				if purged.State.LastSeq != 3 || purged.State.Msgs != 2 {
					t.Fatalf("subject purge did not leave the intended sequence hole: %+v", purged.State)
				}
			}
			_, err = writerhold.Postcheck(testwait.Context(t), nc, step1, changes)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Postcheck missed %s with its real verifier: %v", fault, err)
			}
		})
	}
}

// expiringArchive gives the fixture a valid manifest and a server-supported MaxAge, then waits
// for the source server's clock to reach the newest archived record's expiry before any restore.
// DATA remains the real server's exact snapshot. Re-reading the newly written manifest checks
// the same bytes the restore will authenticate.
func expiringArchive(t *testing.T, nc *nats.Conn, dir string, manifest *Manifest) *Manifest {
	t.Helper()
	const bucket = bus.RoleClaimBucket
	path := filepath.Join(dir, bucket, jsm.SnapshotMetaFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var meta api.JSApiStreamRestoreRequest
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatal(err)
	}
	// Both deployed server releases require a nonzero MaxAge to be at least 100ms.
	meta.Config.MaxAge = 100 * time.Millisecond
	// Match the SDK's TTL configuration: duplicate_window must not exceed MaxAge.
	meta.Config.Duplicates = meta.Config.MaxAge
	if meta.State.LastTime.IsZero() {
		t.Fatal("the fixture archive has no newest-record timestamp")
	}
	expires := meta.State.LastTime.Add(meta.Config.MaxAge)
	raw, err = json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	entry, err := readArchive(filepath.Join(dir, bucket))
	if err != nil {
		t.Fatal(err)
	}
	manifest.Buckets[bucket] = entry
	raw, err = json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err = ReadManifest(dir, []string{bucket})
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := jsm.New(nc, jsm.WithTimeout(restoreRequest))
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the source server clock to reach every archived record's MaxAge", func() bool {
		// Load on every poll: LatestInformation on an old handle would reuse its cached ts.
		stream, err := mgr.LoadStream(entry.Stream)
		if err != nil {
			t.Fatal(err)
		}
		info, err := stream.LatestInformation()
		if err != nil {
			t.Fatal(err)
		}
		if info.TimeStamp.IsZero() {
			t.Fatal("the source STREAM.INFO has no server timestamp")
		}
		return !info.TimeStamp.Before(expires)
	})
	return manifest
}
