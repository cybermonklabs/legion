package store

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// realRuns creates actual snapshots of every marked store. Negative cases alter only their
// published manifests, so RestoreRun must reject them before any target mutation or older fallback.
func realRuns(t *testing.T) (*fakeStorage, Manifest, Manifest, time.Time) {
	t.Helper()
	source, js := loneHub(t)
	rows := backedUpRows()
	makeStores(t, js, rows, 1)
	fake := newFakeStorage(t)
	backup := func(id string) Manifest {
		for _, row := range rows {
			writeMessages(t, js, row, 1)
		}
		var out bytes.Buffer
		_, err := Backup(testwait.Context(t), source, fake.storage(), BackupOptions{
			Destinations: []string{outRegionBucket}, Prefix: "source", Started: time.Now(), RunID: id,
		}, &out)
		require.NoError(t, err)
		_, receipts := backupOutput(t, out.String())
		require.Len(t, receipts, 1)
		var manifest Manifest
		ref := receipts[0]
		require.NoError(t, json.Unmarshal(fake.archive(t, ref.Bucket, ref.Object, ref.Generation), &manifest))
		return manifest
	}
	older := backup("older")
	newer := backup("newer")
	return fake, older, newer, time.Now().UTC()
}

func putRun(t *testing.T, fake *fakeStorage, prefix, name string, manifest Manifest) {
	t.Helper()
	raw, err := json.Marshal(manifest)
	require.NoError(t, err)
	fake.put(outRegionBucket, prefix+name+".json", raw)
}

func cloneManifest(manifest Manifest) Manifest {
	manifest.Archives = slices.Clone(manifest.Archives)
	return manifest
}

func TestRestoreRunRefusesMixedPartialStaleAndCorruptRuns(t *testing.T) {
	t.Parallel()
	fake, older, newer, lostAt := realRuns(t)
	target, js := loneHub(t)
	for _, tc := range []struct {
		name   string
		change func(*Manifest)
		want   string
	}{
		{"partial", func(m *Manifest) { m.Archives = m.Archives[:len(m.Archives)-1] }, "a partial run is never restored"},
		{"duplicate", func(m *Manifest) { m.Archives = append(m.Archives, m.Archives[0]) }, "twice"},
		{"foreign", func(m *Manifest) { m.Archives[0].Store = "FOREIGN_STORE" }, "no store the topology table marks for backup"},
		{"other-bucket", func(m *Manifest) { m.Archives[0].Bucket = inRegionBucket }, "not in the run's bucket"},
		{"no-generation", func(m *Manifest) { m.Archives[0].Generation = "" }, "not an object at its decimal generation"},
		{"unsupported-schema", func(m *Manifest) { m.Schema = "unsupported" }, "its schema"},
		{"mixed", func(m *Manifest) { m.Archives[len(m.Archives)-1] = older.Archives[len(older.Archives)-1] }, "a mixed run is never restored"},
		{"archive-hash", func(m *Manifest) { m.Archives[len(m.Archives)-1].ArchiveSHA256 = strings.Repeat("0", 64) }, "the archive hashes to"},
		{"sequence-binding", func(m *Manifest) { m.Archives[len(m.Archives)-1].LastSeq++ }, "records last_seq"},
		{"capture-binding", func(m *Manifest) {
			at, err := time.Parse(time.RFC3339Nano, m.Archives[len(m.Archives)-1].CapturedAt)
			require.NoError(t, err)
			m.Archives[len(m.Archives)-1].CapturedAt = at.Add(-time.Nanosecond).Format(time.RFC3339Nano)
		}, "records captured_at"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prefix := "cases/" + tc.name + "/"
			putRun(t, fake, prefix, "older", older)
			bad := cloneManifest(newer)
			tc.change(&bad)
			putRun(t, fake, prefix, "newer", bad)
			var out bytes.Buffer
			_, err := RestoreRun(testwait.Context(t), target, fake.storage(), RestoreRunOptions{
				Bucket: outRegionBucket, ManifestPrefix: prefix, LostAt: lostAt,
			}, &out)
			require.ErrorContains(t, err, tc.want)
			require.Empty(t, out.String(), "a corrupt chosen run fell back or started a restore")
			for _, name := range BackedUpStores() {
				_, err := js.StreamInfo(name)
				require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "a refused run changed %s", name)
			}
		})
	}
	t.Run("stale", func(t *testing.T) {
		prefix := "cases/stale/"
		stale := cloneManifest(newer)
		for i := range stale.Archives {
			stale.Archives[i].CapturedAt = lostAt.Add(-2 * time.Hour).Format(time.RFC3339Nano)
		}
		putRun(t, fake, prefix, "stale", stale)
		_, err := RestoreRun(testwait.Context(t), target, fake.storage(), RestoreRunOptions{
			Bucket: outRegionBucket, ManifestPrefix: prefix, LostAt: lostAt,
		}, io.Discard)
		require.ErrorContains(t, err, "the one-hour guarantee is broken")
	})
	t.Run("future-fault", func(t *testing.T) {
		before := len(fake.taken())
		_, err := RestoreRun(testwait.Context(t), target, fake.storage(), RestoreRunOptions{
			Bucket: outRegionBucket, ManifestPrefix: "source/manifests/", LostAt: time.Now().Add(time.Hour),
		}, io.Discard)
		require.ErrorContains(t, err, "later than now")
		require.Len(t, fake.taken(), before, "a future fault reached storage")
	})
	t.Run("no-eligible-run", func(t *testing.T) {
		_, err := RestoreRun(testwait.Context(t), target, fake.storage(), RestoreRunOptions{
			Bucket: outRegionBucket, ManifestPrefix: "source/manifests/", LostAt: lostAt.Add(-time.Hour),
		}, io.Discard)
		require.ErrorContains(t, err, "no complete run")
	})
}

func TestRestoreRunPreflightsEveryTargetBeforeClearingAny(t *testing.T) {
	t.Parallel()
	fake, _, _, lostAt := realRuns(t)
	rows := backedUpRows()
	for _, tc := range []struct {
		name                       string
		replace, message, consumer bool
	}{
		{name: "existing-target-without-replace"},
		{name: "later-message", replace: true, message: true},
		{name: "later-consumer", replace: true, consumer: true},
		{name: "all-empty", replace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, js := loneHub(t)
			makeStores(t, js, rows, 1)
			last := rows[len(rows)-1]
			if tc.message {
				writeMessages(t, js, last, 1)
			}
			if tc.consumer {
				_, err := js.AddConsumer(last.Name(), &natsgo.ConsumerConfig{Durable: "blocked", AckPolicy: natsgo.AckExplicitPolicy})
				require.NoError(t, err)
			}
			before := map[string]*natsgo.StreamInfo{}
			for _, row := range rows {
				info, err := js.StreamInfo(row.Name())
				require.NoError(t, err)
				before[row.Name()] = info
			}
			var out bytes.Buffer
			run, err := RestoreRun(testwait.Context(t), target, fake.storage(), RestoreRunOptions{
				Bucket: outRegionBucket, ManifestPrefix: "source/manifests/", LostAt: lostAt, ReplaceEmpty: tc.replace,
			}, &out)
			if tc.name == "all-empty" {
				require.NoError(t, err)
				require.Len(t, run.Stores, len(rows))
				return
			}
			require.ErrorContains(t, err, "refusing to restore "+last.Name())
			require.Empty(t, out.String(), "target preflight started an earlier restore")
			for _, row := range rows {
				info, err := js.StreamInfo(row.Name())
				require.NoError(t, err)
				require.Equal(t, before[row.Name()].Created, info.Created, "%s was replaced", row.Name())
				require.Equal(t, before[row.Name()].State.Msgs, info.State.Msgs)
				require.Equal(t, before[row.Name()].State.Consumers, info.State.Consumers)
				require.Equal(t, before[row.Name()].Config.Metadata[bus.StreamIDMetadataKey], info.Config.Metadata[bus.StreamIDMetadataKey])
			}
		})
	}
}

// An empty page with a continuation is not the end of a listing. RestoreRun itself follows an
// opaque token through a recording endpoint and restores real stores, rather than testing a fake.
func TestRestoreRunFollowsAnEmptyManifestPage(t *testing.T) {
	t.Parallel()
	fake, _, newer, lostAt := realRuns(t)
	const prefix = "empty-page/manifests/"
	const token = "opaque /+ token"
	putRun(t, fake, prefix, "complete", newer)
	var tokens []string
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/o") {
			q := r.URL.Query()
			mu.Lock()
			tokens = append(tokens, q.Get("pageToken"))
			mu.Unlock()
			if q.Get("pageToken") == "" {
				_ = json.NewEncoder(w).Encode(map[string]string{"nextPageToken": token})
				return
			}
			if q.Get("prefix") != prefix || q.Get("pageToken") != token {
				http.Error(w, "wrong prefix or opaque token", http.StatusBadRequest)
				return
			}
			q.Del("pageToken")
			r.URL.RawQuery = q.Encode()
		}
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	target, _ := loneHub(t)
	var out bytes.Buffer
	run, err := RestoreRun(testwait.Context(t), target, &Storage{Endpoint: server.URL, Client: server.Client()}, RestoreRunOptions{
		Bucket: outRegionBucket, ManifestPrefix: prefix, LostAt: lostAt,
	}, &out)
	require.NoError(t, err)
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []string{"", token}, tokens)
	require.Equal(t, newer.RunID, run.RunID)
	require.Len(t, run.Stores, len(BackedUpStores()))
	require.Contains(t, out.String(), `"event":"`+RestoreRunEvent+`"`)
}
