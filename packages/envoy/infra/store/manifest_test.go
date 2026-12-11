package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// backupOutput reads the two distinct receipt events a backup prints, without interpreting a
// generation as a JSON number. Unknown events fail, so an archive cannot masquerade as a run.
func backupOutput(t *testing.T, output string) ([]Receipt, []ManifestReceipt) {
	t.Helper()
	var archives []Receipt
	var manifests []ManifestReceipt
	decoder := json.NewDecoder(strings.NewReader(output))
	for {
		var raw json.RawMessage
		err := decoder.Decode(&raw)
		if errors.Is(err, io.EOF) {
			return archives, manifests
		}
		require.NoError(t, err)
		var event struct {
			Event string `json:"event"`
		}
		require.NoError(t, json.Unmarshal(raw, &event))
		switch event.Event {
		case UploadEvent:
			var receipt Receipt
			require.NoError(t, json.Unmarshal(raw, &receipt))
			archives = append(archives, receipt)
		case ManifestEvent:
			var receipt ManifestReceipt
			require.NoError(t, json.Unmarshal(raw, &receipt))
			manifests = append(manifests, receipt)
		default:
			require.FailNow(t, "unexpected backup event", "%s", raw)
		}
	}
}

// Every destination's manifest is its last create, after all stores from the same run. Its
// entries name the exact accepted generations, full archive hashes, snapshot cutoffs and last
// sequences. Each archive's own metadata binds those facts to the same run. The request observer
// sees each snapshot after its cutoff, not at backup completion, and snapshot end remains separate.
func TestTheBackupCreatesEachCompleteManifestLast(t *testing.T) {
	t.Parallel()
	conn, js := loneHub(t)
	rows := backedUpRows()
	makeStores(t, js, rows, 1)
	lastSeq := map[string]uint64{}
	for _, row := range rows {
		messages := writeMessages(t, js, row, 3)
		lastSeq[row.Name()] = messages[len(messages)-1].seq
	}
	type observedSnapshot struct {
		store string
		at    time.Time
	}
	seen := make(chan observedSnapshot, len(rows))
	watch, err := conn.Subscribe("$JS.API.STREAM.SNAPSHOT.*", func(msg *natsgo.Msg) {
		seen <- observedSnapshot{store: strings.TrimPrefix(msg.Subject, "$JS.API.STREAM.SNAPSHOT."), at: time.Now().UTC()}
	})
	require.NoError(t, err)
	defer watch.Unsubscribe()
	require.NoError(t, conn.Flush())
	fake := newFakeStorage(t)
	opts := BackupOptions{Destinations: []string{inRegionBucket, outRegionBucket}, Prefix: "envoy-store", Started: time.Now(), RunID: nuid.Next()}
	before := time.Now().UTC()
	var out bytes.Buffer
	receipts, err := Backup(testwait.Context(t), conn, fake.storage(), opts, &out)
	after := time.Now().UTC()
	require.NoError(t, err)
	requested := map[string]time.Time{}
	ctx := testwait.Context(t)
	for range rows {
		select {
		case snapshot := <-seen:
			requested[snapshot.store] = snapshot.at
		case <-ctx.Done():
			t.Fatal("the observer did not see every snapshot request")
		}
	}
	printed, complete := backupOutput(t, out.String())
	require.Equal(t, receipts, printed)
	require.Len(t, receipts, len(rows)*2)
	require.Len(t, complete, 2)
	requests := fake.taken()
	require.Empty(t, forbiddenStorageCalls(requests))
	require.Len(t, requests, len(receipts)+2)
	for i, receipt := range complete {
		require.Equal(t, opts.Destinations[i], receipt.Bucket)
		require.Equal(t, opts.RunID, receipt.RunID)
		require.Equal(t, path.Join(opts.Prefix, "manifests", opts.Started.UTC().Format("20060102T150405Z")+"-"+opts.RunID+".json"), receipt.Object)
		require.Equal(t, strconv.FormatUint(firstGeneration+uint64(len(receipts)+i), 10), receipt.Generation)
		request := requests[len(receipts)+i]
		query, err := url.ParseQuery(request.Query)
		require.NoError(t, err)
		require.Equal(t, http.MethodPost, request.Method)
		require.Equal(t, "/upload/storage/v1/b/"+receipt.Bucket+"/o", request.Path)
		require.Equal(t, url.Values{"uploadType": {"media"}, "name": {receipt.Object}, "ifGenerationMatch": {"0"}}, query)
		var manifest Manifest
		require.NoError(t, json.Unmarshal(fake.archive(t, receipt.Bucket, receipt.Object, receipt.Generation), &manifest))
		require.Equal(t, ManifestSchema, manifest.Schema)
		require.Equal(t, opts.RunID, manifest.RunID)
		require.Len(t, manifest.Archives, len(rows))
		var earliest time.Time
		for j, entry := range manifest.Archives {
			accepted := receipts[2*j+i]
			require.Equal(t, rows[j].Name(), entry.Store)
			require.Equal(t, accepted.Store, entry.Store)
			require.Equal(t, accepted.Bucket, entry.Bucket)
			require.Equal(t, accepted.Object, entry.Object)
			require.Equal(t, accepted.Generation, entry.Generation)
			require.Equal(t, opts.objectName(entry.Store), entry.Object)
			data := fake.archive(t, entry.Bucket, entry.Object, entry.Generation)
			sum := sha256.Sum256(data)
			require.Equal(t, hex.EncodeToString(sum[:]), entry.ArchiveSHA256)
			archivePath := filepath.Join(t.TempDir(), "archive"+archiveSuffix)
			require.NoError(t, os.WriteFile(archivePath, data, 0o600))
			archive, err := readArchive(archivePath, t.TempDir())
			require.NoError(t, err)
			require.Equal(t, manifest.RunID, archive.meta.RunID)
			require.Equal(t, entry.CapturedAt, archive.meta.CapturedAt)
			require.Equal(t, entry.LastSeq, archive.meta.LastSeq)
			require.Equal(t, lastSeq[entry.Store], entry.LastSeq)
			require.Equal(t, archive.request.State.LastSeq, entry.LastSeq)
			require.NotEqual(t, archive.meta.SHA256, entry.ArchiveSHA256, "the full archive hash is not the snapshot data hash")
			captured, err := time.Parse(time.RFC3339Nano, entry.CapturedAt)
			require.NoError(t, err)
			ended, err := time.Parse(time.RFC3339Nano, archive.meta.BackedUpAt)
			require.NoError(t, err)
			require.Equal(t, "Z", entry.CapturedAt[len(entry.CapturedAt)-1:])
			require.False(t, captured.Before(before), "cutoff precedes this backup")
			require.False(t, captured.After(requested[entry.Store]), "cutoff is after requesting the snapshot")
			require.False(t, captured.After(ended), "cutoff is after snapshot end")
			require.False(t, ended.After(after), "snapshot end is after backup end")
			if earliest.IsZero() || captured.Before(earliest) {
				earliest = captured
			}
		}
		require.Equal(t, earliest.Format(time.RFC3339Nano), receipt.EarliestCapturedAt)
	}
}

// One refused archive leaves that destination incomplete even when it accepts every other
// archive. Another destination still gets its complete manifest; no archive receipt claims more
// than its accepted upload, and the planted object's bytes are never overwritten.
func TestARefusedArchivePreventsOnlyItsDestinationsManifest(t *testing.T) {
	t.Parallel()
	conn, js := loneHub(t)
	rows := backedUpRows()
	makeStores(t, js, rows, 1)
	require.Greater(t, len(rows), 1)
	fake := newFakeStorage(t)
	opts := BackupOptions{Destinations: []string{inRegionBucket, outRegionBucket}, Prefix: "envoy-store", Started: time.Now(), RunID: nuid.Next()}
	refusedObject := opts.objectName(rows[1].Name())
	planted := []byte("an earlier object that this create must not overwrite")
	generation := fake.put(outRegionBucket, refusedObject, planted)
	var out bytes.Buffer
	receipts, err := Backup(testwait.Context(t), conn, fake.storage(), opts, &out)
	require.ErrorContains(t, err, "412 Precondition Failed")
	require.ErrorContains(t, err, "gs://"+outRegionBucket+"/"+refusedObject)
	printed, complete := backupOutput(t, out.String())
	require.Equal(t, receipts, printed)
	require.Len(t, receipts, 2*len(rows)-1)
	require.Len(t, complete, 1)
	require.Equal(t, inRegionBucket, complete[0].Bucket)
	require.Equal(t, opts.RunID, complete[0].RunID)
	var manifest Manifest
	require.NoError(t, json.Unmarshal(fake.archive(t, complete[0].Bucket, complete[0].Object, complete[0].Generation), &manifest))
	var stores []string
	for _, entry := range manifest.Archives {
		stores = append(stores, entry.Store)
		require.Equal(t, inRegionBucket, entry.Bucket)
		data := fake.archive(t, entry.Bucket, entry.Object, entry.Generation)
		sum := sha256.Sum256(data)
		require.Equal(t, hex.EncodeToString(sum[:]), entry.ArchiveSHA256)
	}
	require.Equal(t, BackedUpStores(), stores)
	require.Equal(t, planted, fake.archive(t, outRegionBucket, refusedObject, generation))
	requests := fake.taken()
	require.Len(t, requests, 2*len(rows)+1)
	for _, request := range requests {
		query, err := url.ParseQuery(request.Query)
		require.NoError(t, err)
		if query.Get("name") == opts.manifestName() {
			require.Equal(t, "/upload/storage/v1/b/"+inRegionBucket+"/o", request.Path)
		}
	}
}

// The backup grant less the second store's snapshot call fails that snapshot after the first
// store's uploads. Backup stops taking later stores and creates no complete manifest anywhere.
// The server's observer also checks requests, so a discarded later archive cannot hide a snapshot.
func TestAFailedSnapshotStopsTheRunWithoutAnyCompleteManifest(t *testing.T) {
	t.Parallel()
	rows := backedUpRows()
	require.Greater(t, len(rows), 2)
	failed := rows[1].Name()
	grant := natsgrant.Backup()
	snapshotSubject := "$JS.API.STREAM.SNAPSHOT." + failed
	grant.Publish = slices.DeleteFunc(slices.Clone(grant.Publish), func(subject string) bool { return subject == snapshotSubject })
	require.NotContains(t, grant.Publish, snapshotSubject)
	backupSeed, backupKey := testnats.User(t)
	_, adminKey := testnats.User(t)
	_, uri := testnats.StartConfig(t, grantedAuthorization(adminKey, grantedUser(backupKey, grant)), []string{"-js"}, true)
	admin := testnats.Connect(t, uri)
	defer admin.Close()
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	makeStores(t, js, rows, 1)
	watch, err := admin.SubscribeSync("$JS.API.STREAM.>")
	require.NoError(t, err)
	defer watch.Unsubscribe()
	require.NoError(t, admin.Flush())
	ctx, cancel := context.WithCancelCause(testwait.Context(t))
	defer cancel(nil)
	conn, err := testnats.ConnectSeed(t, uri, backupSeed, natsgo.CustomInboxPrefix(natsgrant.BackupInbox),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			if errors.Is(err, natsgo.ErrPermissionViolation) {
				cancel(err)
			}
		}))
	require.NoError(t, err)
	defer conn.Close()
	fake := newFakeStorage(t)
	var out bytes.Buffer
	receipts, err := Backup(ctx, conn, fake.storage(),
		BackupOptions{Destinations: []string{inRegionBucket, outRegionBucket}, Prefix: "envoy-store", Started: time.Now(), RunID: nuid.Next()}, &out)
	require.ErrorContains(t, err, "snapshot "+failed)
	require.ErrorIs(t, context.Cause(ctx), natsgo.ErrPermissionViolation)
	printed, complete := backupOutput(t, out.String())
	require.Equal(t, receipts, printed)
	require.Empty(t, complete)
	require.Len(t, receipts, 2)
	for _, receipt := range receipts {
		require.Equal(t, rows[0].Name(), receipt.Store)
	}
	require.Len(t, fake.taken(), 2, "only the first store's archives reached storage")
	require.NoError(t, admin.Flush())
	pending, _, err := watch.Pending()
	require.NoError(t, err)
	var subjects []string
	for range pending {
		msg, err := watch.NextMsg(10 * time.Second)
		require.NoError(t, err)
		subjects = append(subjects, msg.Subject)
	}
	require.Contains(t, subjects, "$JS.API.STREAM.SNAPSHOT."+rows[0].Name())
	require.Contains(t, subjects, "$JS.API.STREAM.INFO."+failed)
	for _, row := range rows[2:] {
		require.NotContains(t, subjects, "$JS.API.STREAM.INFO."+row.Name())
		require.NotContains(t, subjects, "$JS.API.STREAM.SNAPSHOT."+row.Name())
	}
}

// A manifest's receipt keeps its generation above 2^53 exactly and reports the earliest snapshot
// cutoff, even when the archives are not ordered by capture time.
func TestTheManifestReceiptNamesItsExactGenerationAndEarliestCutoff(t *testing.T) {
	t.Parallel()
	fake := newFakeStorage(t)
	manifest := Manifest{Schema: ManifestSchema, RunID: "example-run", Archives: []ManifestArchive{
		{Store: "FIRST", CapturedAt: "2026-12-10T06:55:23Z"},
		{Store: "SECOND", CapturedAt: "2026-12-10T06:55:22.123Z"},
	}}
	const object = "envoy-store/manifests/20261210T065523Z-example-run.json"
	var out bytes.Buffer
	_, err := uploadManifest(testwait.Context(t), fake.storage(), &out, inRegionBucket, object, manifest)
	require.NoError(t, err)
	var printed ManifestReceipt
	require.NoError(t, json.Unmarshal(out.Bytes(), &printed))
	require.Equal(t, ManifestReceipt{
		Event: ManifestEvent, RunID: manifest.RunID, Bucket: inRegionBucket, Object: object,
		Generation: strconv.FormatUint(firstGeneration, 10), EarliestCapturedAt: "2026-12-10T06:55:22.123Z",
	}, printed)
}

// Even the first destination's final create can be refused without preventing another
// destination's complete run. All accepted archive facts remain receipts at both destinations.
func TestARefusedManifestDoesNotPreventAnotherDestinationCompleting(t *testing.T) {
	t.Parallel()
	conn, js := loneHub(t)
	rows := backedUpRows()
	makeStores(t, js, rows, 1)
	fake := newFakeStorage(t)
	opts := BackupOptions{Destinations: []string{outRegionBucket, inRegionBucket}, Prefix: "envoy-store", Started: time.Now(), RunID: nuid.Next()}
	planted := []byte("an existing manifest object must not be overwritten")
	generation := fake.put(outRegionBucket, opts.manifestName(), planted)
	var out bytes.Buffer
	receipts, err := Backup(testwait.Context(t), conn, fake.storage(), opts, &out)
	require.ErrorContains(t, err, "412 Precondition Failed")
	require.ErrorContains(t, err, "gs://"+outRegionBucket+"/"+opts.manifestName())
	printed, complete := backupOutput(t, out.String())
	require.Equal(t, receipts, printed)
	require.Len(t, receipts, 2*len(rows))
	require.Len(t, complete, 1)
	require.Equal(t, inRegionBucket, complete[0].Bucket)
	var manifest Manifest
	require.NoError(t, json.Unmarshal(fake.archive(t, complete[0].Bucket, complete[0].Object, complete[0].Generation), &manifest))
	require.Equal(t, opts.RunID, manifest.RunID)
	var stores []string
	for i, entry := range manifest.Archives {
		stores = append(stores, entry.Store)
		accepted := receipts[2*i+1]
		require.Equal(t, accepted.Bucket, entry.Bucket)
		require.Equal(t, accepted.Object, entry.Object)
		require.Equal(t, accepted.Generation, entry.Generation)
	}
	require.Equal(t, BackedUpStores(), stores)
	require.Equal(t, planted, fake.archive(t, outRegionBucket, opts.manifestName(), generation))
	require.Len(t, fake.taken(), 2*(len(rows)+1))
}
