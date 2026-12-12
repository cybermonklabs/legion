package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/jsm.go"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/operatorname"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// The destination buckets the tests write to: production's pair is one in the hub's region and
// one outside it, and a region's restore reads the second.
const (
	inRegionBucket  = "envoy-store-backup-us-east4"
	outRegionBucket = "envoy-store-backup-us-central1"
)

// firstGeneration is the generation the fake Cloud Storage gives its first object, then one more
// for each: above 2^53, so a generation read as a JSON number into a float64 and written back
// would come out changed, and a receipt that keeps it whole proves it was never converted.
const firstGeneration uint64 = 1796886923481029012

// storageRequest is one request the fake Cloud Storage was sent: its method, its escaped path, its
// raw query and its Content-Type.
type storageRequest struct {
	Method, Path, Query, ContentType string
}

// fakeStorage is Cloud Storage's JSON API as Storage calls it, in an httptest server: an insert
// (POST /upload/storage/v1/b/<bucket>/o?uploadType=media&name=<object>&ifGenerationMatch=0) stores
// the body as a new generation and answers testdata/insert.json with the bucket, name, generation
// and size of the object it made, or answers testdata/precondition-failed.json with 412 for a
// bucket it refuses and for an object that exists, as ifGenerationMatch=0 does; a media read (GET
// /storage/v1/b/<bucket>/o/<object>?alt=media&generation=<n>) answers exactly that generation. An
// objects.list (GET /storage/v1/b/<bucket>/o?prefix=<prefix>) requires a nonempty prefix and returns
// the latest generation of each matching object, one per page, with generations as decimal strings.
// Every other request is answered 400. It records every request it is sent.
type fakeStorage struct {
	server  *httptest.Server
	insert  []byte
	refused []byte
	refuse  map[string]bool

	mu       sync.Mutex
	requests []storageRequest
	objects  map[string][]byte
	next     uint64
}

// newFakeStorage starts a fake Cloud Storage that refuses every insert into each bucket of refuse.
func newFakeStorage(t *testing.T, refuse ...string) *fakeStorage {
	t.Helper()
	f := &fakeStorage{
		insert:  readFixture(t, "insert.json"),
		refused: readFixture(t, "precondition-failed.json"),
		refuse:  map[string]bool{},
		objects: map[string][]byte{},
		next:    firstGeneration,
	}
	for _, bucket := range refuse {
		f.refuse[bucket] = true
	}
	f.server = httptest.NewServer(f)
	t.Cleanup(f.server.Close)
	return f
}

// readFixture is testdata/name. The two answers are Cloud Storage's documented JSON for an
// object's insert and for its 412 (conditionNotMet), written by hand in that form.
func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return raw
}

// storage is a Storage of the fake.
func (f *fakeStorage) storage() *Storage {
	return &Storage{Endpoint: f.server.URL, Client: f.server.Client()}
}

// taken is every request the fake was sent so far, in order.
func (f *fakeStorage) taken() []storageRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// objectKey keys an object generation in the fake's store.
func objectKey(bucket, object, generation string) string {
	return bucket + "\x00" + object + "\x00" + generation
}

// put stores data as a new generation of object in bucket without a request, as a writer the
// tests do not run would have, and returns the generation.
func (f *fakeStorage) put(bucket, object string, data []byte) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.store(bucket, object, data)
}

// store is put with f.mu held.
func (f *fakeStorage) store(bucket, object string, data []byte) string {
	generation := strconv.FormatUint(f.next, 10)
	f.next++
	f.objects[objectKey(bucket, object, generation)] = data
	return generation
}

// exists reports whether any generation of object is in bucket, with f.mu held.
func (f *fakeStorage) exists(bucket, object string) bool {
	prefix := bucket + "\x00" + object + "\x00"
	for key := range f.objects {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// archive is the generation of object in bucket, which must be there.
func (f *fakeStorage) archive(t *testing.T, bucket, object, generation string) []byte {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.objects[objectKey(bucket, object, generation)]
	require.True(t, ok, "the fake holds no gs://%s/%s#%s", bucket, object, generation)
	return data
}

func (f *fakeStorage) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, query := r.URL.EscapedPath(), r.URL.Query()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, storageRequest{Method: r.Method, Path: path, Query: r.URL.RawQuery, ContentType: r.Header.Get("Content-Type")})
	switch {
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/upload/storage/v1/b/") && strings.HasSuffix(path, "/o"):
		bucket, err := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(path, "/upload/storage/v1/b/"), "/o"))
		object := query.Get("name")
		if err != nil || object == "" || query.Get("uploadType") != "media" || query.Get("ifGenerationMatch") != "0" {
			http.Error(w, "not an insert this fake takes", http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if f.refuse[bucket] || f.exists(bucket, object) {
			w.Header().Set("Content-Type", "application/json; charset=UTF-8")
			w.WriteHeader(http.StatusPreconditionFailed)
			_, _ = w.Write(f.refused)
			return
		}
		generation := f.store(bucket, object, body)
		var answer map[string]any
		if err := json.Unmarshal(f.insert, &answer); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		answer["bucket"], answer["name"], answer["generation"], answer["size"] = bucket, object, generation, strconv.Itoa(len(body))
		raw, err := json.Marshal(answer)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=UTF-8")
		_, _ = w.Write(raw)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/storage/v1/b/") && strings.HasSuffix(path, "/o"):
		bucket, err := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(path, "/storage/v1/b/"), "/o"))
		if err != nil || bucket == "" {
			http.Error(w, "not an objects.list this fake takes", http.StatusBadRequest)
			return
		}
		prefix := query.Get("prefix")
		if prefix == "" {
			http.Error(w, "objects.list requires a nonempty prefix", http.StatusForbidden)
			return
		}
		type listedObject struct {
			Bucket     string `json:"bucket"`
			Name       string `json:"name"`
			Generation string `json:"generation"`
		}
		latest := map[string]listedObject{}
		for key := range f.objects {
			parts := strings.Split(key, "\x00")
			if parts[0] != bucket || !strings.HasPrefix(parts[1], prefix) {
				continue
			}
			generation, err := strconv.ParseUint(parts[2], 10, 64)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			previous, _ := strconv.ParseUint(latest[parts[1]].Generation, 10, 64)
			if generation > previous {
				latest[parts[1]] = listedObject{Bucket: bucket, Name: parts[1], Generation: parts[2]}
			}
		}
		names := slices.Sorted(maps.Keys(latest))
		start := 0
		if token := query.Get("pageToken"); token != "" {
			start, err = strconv.Atoi(token)
			if err != nil || start < 0 || start >= len(names) {
				http.Error(w, "no such objects.list page", http.StatusBadRequest)
				return
			}
		}
		answer := struct {
			Kind          string         `json:"kind"`
			Items         []listedObject `json:"items"`
			NextPageToken string         `json:"nextPageToken,omitempty"`
		}{Kind: "storage#objects", Items: []listedObject{}}
		if start < len(names) {
			answer.Items = append(answer.Items, latest[names[start]])
			if start+1 < len(names) {
				answer.NextPageToken = strconv.Itoa(start + 1)
			}
		}
		w.Header().Set("Content-Type", "application/json; charset=UTF-8")
		_ = json.NewEncoder(w).Encode(answer)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/storage/v1/b/"):
		bucketPart, objectPart, named := strings.Cut(strings.TrimPrefix(path, "/storage/v1/b/"), "/o/")
		bucket, bucketErr := url.PathUnescape(bucketPart)
		object, objectErr := url.PathUnescape(objectPart)
		if !named || bucketErr != nil || objectErr != nil || query.Get("alt") != "media" {
			http.Error(w, "not a media read this fake takes", http.StatusBadRequest)
			return
		}
		data, ok := f.objects[objectKey(bucket, object, query.Get("generation"))]
		if !ok {
			http.Error(w, "no such object generation", http.StatusNotFound)
			return
		}
		_, _ = w.Write(data)
	default:
		http.Error(w, "a call this fake does not take", http.StatusBadRequest)
	}
}

// forbiddenStorageCalls is each request of requests a backup must never send, named: a compose,
// which a parallel composite upload sends after its parts and which the backup writer's fence
// refuses; a delete, which such an upload sends for its parts; any read, a media read, an object's
// metadata or a list; a second create of one object; and any other call that is not one create.
func forbiddenStorageCalls(requests []storageRequest) []string {
	var found []string
	creates := map[string]int{}
	for _, r := range requests {
		query, _ := url.ParseQuery(r.Query)
		switch {
		case r.Method == http.MethodDelete:
			found = append(found, "a delete: "+r.Method+" "+r.Path)
		case strings.Contains(r.Path, "/compose"):
			found = append(found, "a compose: "+r.Method+" "+r.Path)
		case r.Method == http.MethodGet:
			found = append(found, "a read or a list: "+r.Method+" "+r.Path+"?"+r.Query)
		case r.Method == http.MethodPost && strings.HasPrefix(r.Path, "/upload/storage/v1/b/") && strings.HasSuffix(r.Path, "/o") &&
			slices.Contains([]string{"media", "resumable"}, query.Get("uploadType")):
			object := r.Path + " " + query.Get("name")
			creates[object]++
			if creates[object] > 1 {
				found = append(found, "a second create of "+object)
			}
		default:
			found = append(found, "a call that is no create: "+r.Method+" "+r.Path+"?"+r.Query)
		}
	}
	return found
}

// grantedAuthorization is a hub's authorization block: admin, the no_auth_user every client with
// no credential connects as, which may do anything, and users, each an nkey user held to its
// grant's allow lists (grantedUser), as a hub without an auth service renders a static user.
func grantedAuthorization(admin string, users ...string) string {
	entries := append([]string{fmt.Sprintf("{nkey: %q}", admin)}, users...)
	return fmt.Sprintf("authorization {\n  users = [ %s ]\n}\nno_auth_user: %q\n", strings.Join(entries, ", "), admin)
}

// grantedUser is the user entry of the nkey user public held to grant's allow lists.
func grantedUser(public string, grant natsgrant.Permissions) string {
	quoted := func(subjects []string) string {
		out := make([]string, len(subjects))
		for i, subject := range subjects {
			out[i] = strconv.Quote(subject)
		}
		return strings.Join(out, ", ")
	}
	return fmt.Sprintf("{nkey: %q, permissions: {publish: {allow: [%s]}, subscribe: {allow: [%s]}}}", public, quoted(grant.Publish), quoted(grant.Subscribe))
}

// backedUpRows are the rows of topology.Declared() marked for backup, spelled here from the table.
func backedUpRows() []topology.Store {
	var rows []topology.Store
	for _, row := range topology.Declared() {
		if row.BackedUp {
			rows = append(rows, row)
		}
	}
	return rows
}

// rowNamed is the row of topology.Declared() whose stream is stream.
func rowNamed(t *testing.T, stream string) topology.Store {
	t.Helper()
	for _, row := range topology.Declared() {
		if row.Name() == stream {
			return row
		}
	}
	require.FailNow(t, "topology.Declared() holds no row of "+stream)
	return topology.Store{}
}

// makeStores makes each row's stream on js at replicas copies and with no byte limit, which a test
// hub's disk could not reserve at the table's, the notification stream with a stream id as the
// provisioning step stamps one.
func makeStores(t *testing.T, js natsgo.JetStreamContext, rows []topology.Store, replicas int) {
	t.Helper()
	for _, row := range rows {
		config := row.Config()
		config.Replicas, config.MaxBytes = replicas, -1
		if config.Metadata == nil {
			config.Metadata = map[string]string{}
		}
		if config.Name == topology.Stream {
			config.Metadata[bus.StreamIDMetadataKey] = nuid.Next()
		}
		_, err := js.AddStream(&config)
		require.NoError(t, err, "make %s", config.Name)
	}
}

// written is one message a test stored: its sequence, subject and data.
type written struct {
	seq     uint64
	subject string
	data    string
}

// writeMessages stores n messages on row's stream, each on a subject of its own under the stream's
// first subject (a key of its own for a bucket), and returns them.
func writeMessages(t *testing.T, js natsgo.JetStreamContext, row topology.Store, n int) []written {
	t.Helper()
	config := row.Config()
	var out []written
	for i := range n {
		subject := strings.Replace(strings.ReplaceAll(config.Subjects[0], "*", "w"), ">", fmt.Sprintf("k%d", i), 1)
		data := fmt.Sprintf("%s message %d", config.Name, i)
		ack, err := js.Publish(subject, []byte(data))
		require.NoError(t, err, "store a message on %s", subject)
		out = append(out, written{seq: ack.Sequence, subject: subject, data: data})
	}
	return out
}

// loneHub is a NATS server of the test's own and a JetStream context on a connection to it with no
// credential.
func loneHub(t *testing.T) (*natsgo.Conn, natsgo.JetStreamContext) {
	t.Helper()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	return conn, js
}

// archiveOf snapshots store on nc as a backup does (snapshotArchive) and uploads the archive to
// bucket of storage under a name of its own (uploadArchive), returning the archive's name as its
// receipt gives it.
func archiveOf(t *testing.T, nc *natsgo.Conn, storage *Storage, bucket, store string) ObjectRef {
	t.Helper()
	mgr, err := jsm.New(nc, jsm.WithTimeout(snapshotRequest))
	require.NoError(t, err)
	archive, err := snapshotArchive(testwait.Context(t), mgr, store, filepath.Join(t.TempDir(), store), nuid.Next())
	require.NoError(t, err)
	object := "envoy-store/test-" + nuid.Next() + "/" + store + archiveSuffix
	receipt, err := uploadArchive(testwait.Context(t), storage, io.Discard, store, bucket, object, archive.path)
	require.NoError(t, err)
	return ObjectRef{Bucket: receipt.Bucket, Object: receipt.Object, Generation: receipt.Generation}
}

// restoreOne exercises the actual private single-store machinery for per-archive wire tests.
// Complete-run selection and preflight tests use RestoreRun or Command instead.
func restoreOne(t *testing.T, ctx context.Context, nc *natsgo.Conn, storage *Storage, opts restoreOptions, stdout io.Writer) (Restored, error) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "archive"+archiveSuffix)
	if _, err := download(ctx, storage, opts.archive, path); err != nil {
		return Restored{}, err
	}
	archive, err := readArchive(path, t.TempDir())
	if err != nil {
		return Restored{}, err
	}
	restored, _, err := restoreUnpacked(ctx, nc, archive, opts, stdout)
	return restored, err
}

// streamID is stream's StreamIDMetadataKey on js.
func streamID(t *testing.T, js natsgo.JetStreamContext, stream string) string {
	t.Helper()
	info, err := js.StreamInfo(stream)
	require.NoError(t, err)
	return info.Config.Metadata[bus.StreamIDMetadataKey]
}

// A backup sends Cloud Storage one create for each archive and one final manifest at each
// destination, and nothing else: no compose, no delete, no read and no list. Under the fence the
// backup writer may only create objects. Each create is a media insert with
// ifGenerationMatch=0, so it never replaces an object, of the object its receipt names. The
// controls are a parallel composite upload's calls, two parts, a compose and a part's delete, and
// a media read and a list, each of which the check refuses.
func TestTheBackupUploadSendsOneCreateAndNoComposeDeleteOrRead(t *testing.T) {
	t.Parallel()
	conn, js := loneHub(t)
	rows := backedUpRows()
	makeStores(t, js, rows, 1)
	for _, row := range rows {
		writeMessages(t, js, row, 1)
	}
	fake := newFakeStorage(t)
	var out bytes.Buffer
	receipts, err := Backup(testwait.Context(t), conn, fake.storage(),
		BackupOptions{Destinations: []string{inRegionBucket, outRegionBucket}, Prefix: "envoy-store", Started: time.Now(), RunID: nuid.Next()}, &out)
	require.NoError(t, err)

	requests := fake.taken()
	require.Empty(t, forbiddenStorageCalls(requests), "the backup sent Cloud Storage a call other than one create of each archive")
	require.Len(t, requests, 2*(len(rows)+1), "one create of each archive and one final manifest at each destination")
	archiveReceipts, manifestReceipts := backupOutput(t, out.String())
	require.Equal(t, receipts, archiveReceipts)
	require.Len(t, manifestReceipts, 2)
	require.Len(t, receipts, 2*len(rows))
	for i, request := range requests {
		var bucket, object string
		if i < len(receipts) {
			bucket, object = receipts[i].Bucket, receipts[i].Object
		} else {
			bucket, object = manifestReceipts[i-len(receipts)].Bucket, manifestReceipts[i-len(receipts)].Object
		}
		query, err := url.ParseQuery(request.Query)
		require.NoError(t, err)
		require.Equal(t, http.MethodPost, request.Method)
		require.Equal(t, "/upload/storage/v1/b/"+bucket+"/o", request.Path)
		require.Equal(t, url.Values{"uploadType": {"media"}, "name": {object}, "ifGenerationMatch": {"0"}}, query)
		require.Equal(t, "application/octet-stream", request.ContentType)
	}

	t.Run("control: a parallel composite upload fails the check", func(t *testing.T) {
		composite := []storageRequest{
			{Method: http.MethodPost, Path: "/upload/storage/v1/b/" + inRegionBucket + "/o", Query: "ifGenerationMatch=0&name=a.tar.gz.part-1&uploadType=media"},
			{Method: http.MethodPost, Path: "/upload/storage/v1/b/" + inRegionBucket + "/o", Query: "ifGenerationMatch=0&name=a.tar.gz.part-2&uploadType=media"},
			{Method: http.MethodPost, Path: "/storage/v1/b/" + inRegionBucket + "/o/a.tar.gz/compose"},
			{Method: http.MethodDelete, Path: "/storage/v1/b/" + inRegionBucket + "/o/a.tar.gz.part-1"},
		}
		found := forbiddenStorageCalls(composite)
		require.Len(t, found, 2, "%q", found)
		require.True(t, strings.HasPrefix(found[0], "a compose: "), "%q", found)
		require.True(t, strings.HasPrefix(found[1], "a delete: "), "%q", found)
	})
	t.Run("control: a read and a list fail the check", func(t *testing.T) {
		found := forbiddenStorageCalls([]storageRequest{
			{Method: http.MethodGet, Path: "/storage/v1/b/" + inRegionBucket + "/o/a.tar.gz", Query: "alt=media&generation=1"},
			{Method: http.MethodGet, Path: "/storage/v1/b/" + inRegionBucket + "/o", Query: "prefix=envoy-store"},
		})
		require.Len(t, found, 2, "%q", found)
		for _, call := range found {
			require.True(t, strings.HasPrefix(call, "a read or a list: "), "%q", found)
		}
	})
}

// Each upload Cloud Storage accepts prints one JSON line naming the store and the bucket, object
// and generation the insert's answer named, the generation a string exactly as Cloud Storage wrote
// it; an upload it refuses with 412 prints none, and is an error naming the status, the bucket, the
// object and the reason. Captured Cloud Storage insert and refusal answers check these wire
// fields without requiring JSON field order. A backup whose second destination refuses every
// create preserves each accepted generation above 2^53, creates the first destination's manifest
// last, and returns an error.
func TestTheBackupLogsTheObjectAndGenerationOfEachUpload(t *testing.T) {
	t.Parallel()
	insert, refused := readFixture(t, "insert.json"), readFixture(t, "precondition-failed.json")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=UTF-8")
		if r.URL.EscapedPath() == "/upload/storage/v1/b/"+outRegionBucket+"/o" {
			w.WriteHeader(http.StatusPreconditionFailed)
			_, _ = w.Write(refused)
			return
		}
		_, _ = w.Write(insert)
	}))
	t.Cleanup(server.Close)
	storage := &Storage{Endpoint: server.URL, Client: server.Client()}
	archivePath := filepath.Join(t.TempDir(), "ENVOY_NOTIFICATIONS.tar.gz")
	require.NoError(t, os.WriteFile(archivePath, []byte("an archive"), 0o600))
	const object = "envoy-store/20261210T065523Z-QnVJ8rS0f2tYk1hW3xZ9aB/ENVOY_NOTIFICATIONS.tar.gz"

	var out bytes.Buffer
	receipt, err := uploadArchive(testwait.Context(t), storage, &out, topology.Stream, inRegionBucket, object, archivePath)
	require.NoError(t, err)
	var printed Receipt
	require.NoError(t, json.Unmarshal(out.Bytes(), &printed))
	require.Equal(t, Receipt{Event: UploadEvent, Store: topology.Stream, Bucket: inRegionBucket, Object: object, Generation: "1796886923481029"}, printed)
	require.Equal(t, Receipt{Event: UploadEvent, Store: topology.Stream, Bucket: inRegionBucket, Object: object, Generation: "1796886923481029"}, receipt)

	_, err = uploadArchive(testwait.Context(t), storage, &out, topology.Stream, outRegionBucket, object, archivePath)
	require.Error(t, err)
	for _, part := range []string{"412", "gs://" + outRegionBucket + "/" + object, "conditionNotMet"} {
		require.ErrorContains(t, err, part)
	}
	require.Equal(t, 1, strings.Count(out.String(), "\n"), "a refused upload printed a receipt:\n%s", out.String())

	t.Run("a backup run with a refused destination", func(t *testing.T) {
		conn, js := loneHub(t)
		rows := backedUpRows()
		makeStores(t, js, rows, 1)
		fake := newFakeStorage(t, outRegionBucket)
		var out bytes.Buffer
		receipts, err := Backup(testwait.Context(t), conn, fake.storage(),
			BackupOptions{Destinations: []string{inRegionBucket, outRegionBucket}, Prefix: "envoy-store", Started: time.Now(), RunID: nuid.Next()}, &out)
		require.Error(t, err, "a backup whose destination refused every create ended without an error")
		require.Equal(t, len(rows), strings.Count(err.Error(), "answered 412 Precondition Failed"), "each refused create is named: %v", err)
		lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
		require.Len(t, lines, len(rows)+1, "accepted archives and the complete first destination")
		require.Len(t, receipts, len(rows))
		for i, line := range lines[:len(rows)] {
			receipt := receipts[i]
			require.Equal(t, inRegionBucket, receipt.Bucket)
			require.Equal(t, strconv.FormatUint(firstGeneration+uint64(i), 10), receipt.Generation)
			var printed Receipt
			require.NoError(t, json.Unmarshal([]byte(line), &printed))
			require.Equal(t, receipt, printed)
		}
		_, complete := backupOutput(t, out.String())
		require.Len(t, complete, 1)
		require.Equal(t, inRegionBucket, complete[0].Bucket)
		require.Equal(t, strconv.FormatUint(firstGeneration+uint64(len(rows)), 10), complete[0].Generation)
	})
}

// A backup of a three-server hub, taken as the backup service and restored in one complete run
// once every store is gone, as the synthetic HELD operator, from the copy outside the region, brings
// back each store marked for backup: each message at its own stream sequence with its subject and
// data, the first and last sequence and the message count as at the backup, and each bucket's
// keys.
func TestABackupRestoresEveryStoreOnAnEmptyHub(t *testing.T) {
	t.Parallel()
	backupSeed, backupKey := testnats.User(t)
	operatorSeed, operatorKey := testnats.User(t)
	_, adminKey := testnats.User(t)
	cluster := testnats.StartClusterConfig(t, 3, grantedAuthorization(adminKey,
		grantedUser(backupKey, natsgrant.Backup()), grantedUser(operatorKey, natsgrant.Operator(natsgrant.OperatorPhaseHeld))))
	url := cluster.Servers[0].URL()
	admin := testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	rows := backedUpRows()
	makeStores(t, js, rows, 3)
	messages := map[string][]written{}
	before := map[string]natsgo.StreamState{}
	ids := map[string]string{}
	for _, row := range rows {
		messages[row.Name()] = writeMessages(t, js, row, 3)
		info, err := js.StreamInfo(row.Name())
		require.NoError(t, err)
		before[row.Name()] = info.State
		ids[row.Name()] = info.Config.Metadata[bus.StreamIDMetadataKey]
	}

	backupConn := testnats.Connect(t, url, testnats.SeedOption(t, backupSeed), natsgo.CustomInboxPrefix(natsgrant.BackupInbox))
	t.Cleanup(backupConn.Close)
	fake := newFakeStorage(t)
	var out bytes.Buffer
	receipts, err := Backup(testwait.Context(t), backupConn, fake.storage(),
		BackupOptions{Destinations: []string{inRegionBucket, outRegionBucket}, Prefix: "envoy-store", Started: time.Now(), RunID: nuid.Next()}, &out)
	require.NoError(t, err)
	require.Len(t, receipts, 2*len(rows))

	for _, row := range rows {
		require.NoError(t, js.DeleteStream(row.Name()))
		_, err := js.StreamInfo(row.Name())
		require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "%s is still there", row.Name())
	}

	restoreConn := testnats.Connect(t, url, testnats.SeedOption(t, operatorSeed), natsgo.CustomInboxPrefix(natsgrant.OperatorInbox), natsgo.Name(operatorname.Name()))
	t.Cleanup(restoreConn.Close)
	run, err := RestoreRun(testwait.Context(t), restoreConn, fake.storage(),
		RestoreRunOptions{Bucket: outRegionBucket, ManifestPrefix: "envoy-store/manifests/", LostAt: time.Now()}, &out)
	require.NoError(t, err)
	restoredStores := map[string]Restored{}
	for _, restored := range run.Stores {
		restoredStores[restored.Store] = restored
	}

	for _, row := range rows {
		name := row.Name()
		require.Contains(t, restoredStores, name, "no restore of %s", name)
		info, err := js.StreamInfo(name)
		require.NoError(t, err, "%s after its restore", name)
		require.Equal(t, before[name].FirstSeq, info.State.FirstSeq, "%s's first sequence", name)
		require.Equal(t, before[name].LastSeq, info.State.LastSeq, "%s's last sequence", name)
		require.Equal(t, before[name].Msgs, info.State.Msgs, "%s's messages", name)
		require.NotEqual(t, ids[name], info.Config.Metadata[bus.StreamIDMetadataKey], "%s kept its stream id", name)
		for _, message := range messages[name] {
			stored, err := js.GetMsg(name, message.seq)
			require.NoError(t, err, "%s's message at %d", name, message.seq)
			require.Equal(t, message.subject, stored.Subject, "%s's message at %d", name, message.seq)
			require.Equal(t, message.data, string(stored.Data), "%s's message at %d", name, message.seq)
		}
		if row.Bucket == nil {
			continue
		}
		kv, err := js.KeyValue(row.Bucket.Bucket)
		require.NoError(t, err)
		keys, err := kv.Keys()
		require.NoError(t, err)
		var want []string
		for _, message := range messages[name] {
			want = append(want, strings.TrimPrefix(message.subject, "$KV."+row.Bucket.Bucket+"."))
		}
		require.ElementsMatch(t, want, keys, "%s's keys", name)
	}
}

// One backup run takes an archive of each row the table marks for backup, in the table's order,
// and of no other row, though the hub holds every row of the table. Each archive holds its store's
// metadata and snapshot, of the stream its receipt names. The control is the rows the table does
// not mark, which the hub holds and no receipt names.
func TestABackupTakesEveryRowMarkedForBackupAndNoOther(t *testing.T) {
	t.Parallel()
	conn, js := loneHub(t)
	rows := topology.Declared()
	makeStores(t, js, rows, 1)
	var marked, unmarked []string
	for _, row := range rows {
		writeMessages(t, js, row, 1)
		if row.BackedUp {
			marked = append(marked, row.Name())
		} else {
			unmarked = append(unmarked, row.Name())
		}
	}
	require.Contains(t, unmarked, topology.CIRevisionsStream, "the control needs a row the table does not mark")
	require.Contains(t, marked, topology.Stream)
	require.Contains(t, marked, topology.CIEventsStream, "the table does not mark the CI events stream for backup")
	fake := newFakeStorage(t)
	receipts, err := Backup(testwait.Context(t), conn, fake.storage(),
		BackupOptions{Destinations: []string{inRegionBucket}, Prefix: "envoy-store", Started: time.Now(), RunID: nuid.Next()}, io.Discard)
	require.NoError(t, err)
	var took []string
	for _, receipt := range receipts {
		took = append(took, receipt.Store)
		require.NotContains(t, unmarked, receipt.Store, "the backup took %s, a row the table does not mark", receipt.Store)
		data := fake.archive(t, receipt.Bucket, receipt.Object, receipt.Generation)
		archivePath := filepath.Join(t.TempDir(), "archive"+archiveSuffix)
		require.NoError(t, os.WriteFile(archivePath, data, 0o600))
		archive, err := readArchive(archivePath, t.TempDir())
		require.NoError(t, err, "the archive of %s", receipt.Store)
		require.Equal(t, receipt.Store, archive.meta.Store)
		require.Equal(t, receipt.Store, archive.request.Config.Name)
		require.Equal(t, uint64(1), archive.meta.Messages, "the archive of %s", receipt.Store)
		_, err = time.Parse(time.RFC3339, archive.meta.BackedUpAt)
		require.NoError(t, err, "backed_up_at of %s", receipt.Store)
	}
	require.Equal(t, marked, took)
	require.Equal(t, marked, BackedUpStores())
}

// A restore refuses a store that exists, before it changes anything: the store keeps its messages
// and its stream id. The control is the same restore once the store is gone, which restores it.
func TestRestoreRefusesAStoreThatExists(t *testing.T) {
	t.Parallel()
	conn, js := loneHub(t)
	makeStores(t, js, []topology.Store{rowNamed(t, topology.Stream)}, 1)
	writeMessages(t, js, rowNamed(t, topology.Stream), 2)
	fake := newFakeStorage(t)
	ref := archiveOf(t, conn, fake.storage(), outRegionBucket, topology.Stream)
	writeMessages(t, js, rowNamed(t, topology.Stream), 1)
	id := streamID(t, js, topology.Stream)

	_, err := restoreOne(t, testwait.Context(t), conn, fake.storage(), restoreOptions{archive: ref}, io.Discard)
	require.ErrorContains(t, err, "refusing to restore ENVOY_NOTIFICATIONS: it exists, holding 3 messages and 0 consumers")
	info, err := js.StreamInfo(topology.Stream)
	require.NoError(t, err)
	require.Equal(t, uint64(3), info.State.Msgs, "the refused restore changed the store")
	require.Equal(t, id, info.Config.Metadata[bus.StreamIDMetadataKey], "the refused restore changed the stream id")

	t.Run("control: the store gone", func(t *testing.T) {
		require.NoError(t, js.DeleteStream(topology.Stream))
		restored, err := restoreOne(t, testwait.Context(t), conn, fake.storage(), restoreOptions{archive: ref}, io.Discard)
		require.NoError(t, err)
		require.Equal(t, uint64(2), restored.Messages)
	})
}

// With --replace-empty a restore deletes and replaces a store that holds no message and no
// consumer, and still refuses one that holds a message or a consumer, leaving it as it was.
func TestRestoreReplacesOnlyAnEmptyStore(t *testing.T) {
	t.Parallel()
	conn, js := loneHub(t)
	row := rowNamed(t, topology.Stream)
	makeStores(t, js, []topology.Store{row}, 1)
	writeMessages(t, js, row, 2)
	fake := newFakeStorage(t)
	ref := archiveOf(t, conn, fake.storage(), outRegionBucket, topology.Stream)

	for _, tc := range []struct {
		name               string
		message, consumer  bool
		wantMsgs, wantCons int
		refused            string
	}{
		{name: "a store holding a message", message: true, wantMsgs: 1, refused: "it holds 1 messages and 0 consumers"},
		{name: "a store holding a consumer", consumer: true, wantCons: 1, refused: "it holds 0 messages and 1 consumers"},
		{name: "a store holding neither", wantMsgs: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, js.DeleteStream(topology.Stream))
			makeStores(t, js, []topology.Store{row}, 1)
			if tc.message {
				writeMessages(t, js, row, 1)
			}
			if tc.consumer {
				_, err := js.AddConsumer(topology.Stream, &natsgo.ConsumerConfig{Durable: "held", AckPolicy: natsgo.AckExplicitPolicy})
				require.NoError(t, err)
			}
			id := streamID(t, js, topology.Stream)
			restored, err := restoreOne(t, testwait.Context(t), conn, fake.storage(), restoreOptions{archive: ref, replaceEmpty: true}, io.Discard)
			info, infoErr := js.StreamInfo(topology.Stream)
			require.NoError(t, infoErr)
			require.Equal(t, uint64(tc.wantMsgs), info.State.Msgs)
			require.Equal(t, tc.wantCons, info.State.Consumers)
			if tc.refused != "" {
				require.ErrorContains(t, err, "refusing to restore ENVOY_NOTIFICATIONS: "+tc.refused)
				require.Equal(t, id, info.Config.Metadata[bus.StreamIDMetadataKey], "the refused restore changed the store")
				return
			}
			require.NoError(t, err)
			require.Equal(t, uint64(2), restored.Messages)
			require.Equal(t, restored.StreamID, info.Config.Metadata[bus.StreamIDMetadataKey])
		})
	}
}

// Every restored stream carries a new stream id, stamped into the restore request's configuration
// and different from the archive's, the notification stream's and a bucket's alike (a bucket's
// archive carries none), with every other metadata key the archive's, and with no stream update
// after the restore. The control is a new epoch on the restored stream, an update the same
// subscription sees.
func TestARestoredStreamCarriesANewStreamID(t *testing.T) {
	t.Parallel()
	conn, js := loneHub(t)
	rows := []topology.Store{rowNamed(t, topology.Stream), rowNamed(t, "KV_"+topology.SessionBucket)}
	makeStores(t, js, rows, 1)
	fake := newFakeStorage(t)
	for _, row := range rows {
		t.Run(row.Name(), func(t *testing.T) {
			writeMessages(t, js, row, 2)
			info, err := js.StreamInfo(row.Name())
			require.NoError(t, err)
			previous := info.Config.Metadata[bus.StreamIDMetadataKey]
			ref := archiveOf(t, conn, fake.storage(), outRegionBucket, row.Name())
			require.NoError(t, js.DeleteStream(row.Name()))
			updates, err := conn.SubscribeSync("$JS.API.STREAM.UPDATE." + row.Name())
			require.NoError(t, err)
			t.Cleanup(func() { _ = updates.Unsubscribe() })

			restored, err := restoreOne(t, testwait.Context(t), conn, fake.storage(), restoreOptions{archive: ref}, io.Discard)
			require.NoError(t, err)
			require.Equal(t, previous, restored.PreviousStreamID)
			require.NotEmpty(t, restored.StreamID)
			require.NotEqual(t, previous, restored.StreamID)
			after, err := js.StreamInfo(row.Name())
			require.NoError(t, err)
			require.Equal(t, restored.StreamID, after.Config.Metadata[bus.StreamIDMetadataKey])
			require.Equal(t, info.Config.Metadata[topology.VersionMetadataKey], after.Config.Metadata[topology.VersionMetadataKey])
			require.Equal(t, info.Config.Metadata[topology.InputsMetadataKey], after.Config.Metadata[topology.InputsMetadataKey])
			require.NoError(t, conn.Flush())
			pending, _, err := updates.Pending()
			require.NoError(t, err)
			require.Zero(t, pending, "the restore sent a stream update")

			epoch, err := NewEpoch(testwait.Context(t), conn, row.Name())
			require.NoError(t, err)
			require.NotEqual(t, restored.StreamID, epoch.StreamID)
			_, err = updates.NextMsg(10 * time.Second)
			require.NoError(t, err, "control: the subscription saw no update of the new epoch")
		})
	}
}

// A restore downloads exactly the archive its receipt names: the bucket, the object and the
// generation, never the object's newest generation or another bucket's copy. Here the in-region
// bucket holds no copy, and the out-of-region one holds two generations of the object, the newer
// an archive of more messages; the restore of the older generation brings back the older archive's
// messages, and its one request names that bucket, that object and that generation.
func TestRestoreTakesTheArchiveItsReceiptNames(t *testing.T) {
	t.Parallel()
	conn, js := loneHub(t)
	row := rowNamed(t, topology.Stream)
	makeStores(t, js, []topology.Store{row}, 1)
	writeMessages(t, js, row, 1)
	fake := newFakeStorage(t)
	ref := archiveOf(t, conn, fake.storage(), outRegionBucket, topology.Stream)
	writeMessages(t, js, row, 2)
	newer := archiveOf(t, conn, fake.storage(), outRegionBucket, topology.Stream)
	newest := fake.put(outRegionBucket, ref.Object, fake.archive(t, newer.Bucket, newer.Object, newer.Generation))
	require.NotEqual(t, ref.Generation, newest)
	require.NoError(t, js.DeleteStream(topology.Stream))
	before := len(fake.taken())

	restored, err := restoreOne(t, testwait.Context(t), conn, fake.storage(), restoreOptions{archive: ref}, io.Discard)
	require.NoError(t, err)
	require.Equal(t, uint64(1), restored.Messages, "the restore took another archive than its receipt names")
	requests := fake.taken()[before:]
	require.Len(t, requests, 1)
	require.Equal(t, http.MethodGet, requests[0].Method)
	require.Equal(t, "/storage/v1/b/"+outRegionBucket+"/o/"+url.PathEscape(ref.Object), requests[0].Path)
	query, err := url.ParseQuery(requests[0].Query)
	require.NoError(t, err)
	require.Equal(t, url.Values{"alt": {"media"}, "generation": {ref.Generation}}, query)
	require.Contains(t, requests[0].Path, "%2F", "the object's slashes are escaped into one path segment")
}

// A new epoch stamps a new stream id on the stream, never the one it carried, with one update that
// keeps every other setting and metadata key and every message. The update is seen on its
// subject once for each new epoch.
func TestNewEpochStampsANewStreamID(t *testing.T) {
	t.Parallel()
	conn, js := loneHub(t)
	row := rowNamed(t, topology.Stream)
	makeStores(t, js, []topology.Store{row}, 1)
	writeMessages(t, js, row, 2)
	before, err := js.StreamInfo(topology.Stream)
	require.NoError(t, err)
	updates, err := conn.SubscribeSync("$JS.API.STREAM.UPDATE." + topology.Stream)
	require.NoError(t, err)
	t.Cleanup(func() { _ = updates.Unsubscribe() })

	first, err := NewEpoch(testwait.Context(t), conn, topology.Stream)
	require.NoError(t, err)
	require.Equal(t, before.Config.Metadata[bus.StreamIDMetadataKey], first.PreviousStreamID)
	require.NotEmpty(t, first.StreamID)
	require.NotEqual(t, first.PreviousStreamID, first.StreamID)
	second, err := NewEpoch(testwait.Context(t), conn, topology.Stream)
	require.NoError(t, err)
	require.Equal(t, first.StreamID, second.PreviousStreamID)
	require.NotEqual(t, first.StreamID, second.StreamID)

	after, err := js.StreamInfo(topology.Stream)
	require.NoError(t, err)
	require.Equal(t, second.StreamID, after.Config.Metadata[bus.StreamIDMetadataKey])
	for key, value := range bus.OwnMetadata(before.Config.Metadata, 0) {
		if key != bus.StreamIDMetadataKey {
			require.Equal(t, value, after.Config.Metadata[key], "metadata key %s", key)
		}
	}
	keptBefore, keptAfter := before.Config, after.Config
	keptBefore.Metadata, keptAfter.Metadata = nil, nil
	require.Equal(t, keptBefore, keptAfter, "the new epoch changed another setting")
	require.Equal(t, before.State.Msgs, after.State.Msgs)
	require.Equal(t, before.State.LastSeq, after.State.LastSeq)
	for range 2 {
		_, err := updates.NextMsg(10 * time.Second)
		require.NoError(t, err, "an update of a new epoch")
	}
}

// A new epoch on a stream made with allow_atomic keeps allow_atomic, names the stream id the stream
// carried as its previous one, and stamps its new id in the stream's metadata. The stream is a test
// profile, not a row of the table.
func TestANewEpochKeepsAllowAtomic(t *testing.T) {
	t.Parallel()
	conn, _ := loneHub(t)
	ctx := testwait.Context(t)
	const stream = "ATOMIC_PROFILE"
	config := natsgo.StreamConfig{
		Name: stream, Subjects: []string{"atomic.profile.>"}, Storage: natsgo.FileStorage,
		Retention: natsgo.LimitsPolicy, Discard: natsgo.DiscardNew, MaxBytes: 1 << 20, Replicas: 1,
		Metadata: map[string]string{bus.StreamIDMetadataKey: nuid.Next()},
	}
	var before streamset.Info
	require.NoError(t, streamset.StreamAPI(ctx, conn, "CREATE", stream,
		topology.WireConfig{StreamConfig: config, AllowAtomicPublish: true}, &before))
	require.True(t, before.AllowAtomicPublish, "the create left %s without allow_atomic", stream)

	epoch, err := NewEpoch(ctx, conn, stream)
	require.NoError(t, err)
	require.Equal(t, before.Config.Metadata[bus.StreamIDMetadataKey], epoch.PreviousStreamID)
	var after streamset.Info
	require.NoError(t, streamset.StreamAPI(ctx, conn, "INFO", stream, nil, &after))
	require.True(t, after.AllowAtomicPublish, "%s lost allow_atomic after its new epoch", stream)
	require.Equal(t, epoch.StreamID, after.Config.Metadata[bus.StreamIDMetadataKey], "%s's stream id after its new epoch", stream)
}

// closedNames are the client names of user's connections that the server's census of its closed
// connections (/connz?state=closed) lists, in the order they connected.
func closedNames(t *testing.T, server *testnats.Server, user string) []string {
	t.Helper()
	response, err := http.Get(server.MonitorURL() + "/connz?state=closed&auth=1&limit=1024")
	require.NoError(t, err, "read /connz")
	defer response.Body.Close()
	var connz struct {
		Connections []struct {
			Name           string `json:"name"`
			AuthorizedUser string `json:"authorized_user"`
		} `json:"connections"`
	}
	require.NoError(t, json.NewDecoder(response.Body).Decode(&connz), "decode /connz")
	var names []string
	for _, c := range connz.Connections {
		if c.AuthorizedUser == user {
			names = append(names, c.Name)
		}
	}
	return names
}

// restore and new-epoch run --as operator only inside a hold, as the hold's operator: given
// --servers, or without the hold's flags and --reason, each is a usage error that connects to
// nothing, and the hold's flags are refused --as topology. new-epoch --as topology runs on
// --servers as the topology service under the command's own name, which the server's census of
// its closed connections lists, the one connection of the service user there. The held run itself,
// as the operator under the operator's one client name, is writerhold/heldstore's
// (TestAHeldStoreRestoreRunsAsTheOperatorAndWritesItsJournal). It fails when --as operator runs on
// --servers outside a hold, as it did before the held run: that run exits 0.
func TestAStoreCommandRunsAsTheOperatorOnlyInsideAHold(t *testing.T) {
	t.Parallel()
	const serviceToken = "store-token"
	server, uri := testnats.StartConfig(t, fmt.Sprintf(`authorization {
  users = [
    { user: "admin", password: "admin" },
    { user: %q, password: %q }
  ]
}
no_auth_user: "admin"
`, natscred.ServiceUser, serviceToken), []string{"-js"}, true)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	makeStores(t, js, []topology.Store{rowNamed(t, topology.Stream)}, 1)
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte(serviceToken+"\n"), 0o600))

	for _, c := range []struct {
		name    string
		args    []string
		problem string
	}{
		{"--as operator on --servers", []string{"new-epoch", "--servers", uri, "--token-file", token, "--as", "operator", "--reason", "a lost quorum"},
			"--servers is not taken with --as operator"},
		{"--as operator without the hold's flags", []string{"restore", "--token-file", token, "--as", "operator", "--reason", "a lost store",
			"--bucket", outRegionBucket, "--manifest-prefix", "envoy-store/manifests/", "--lost-at", time.Now().Format(time.RFC3339Nano)}, "--broker-url is required"},
		{"--as operator without --reason", []string{"new-epoch", "--token-file", token, "--as", "operator", "--nats", uri}, "--reason is required"},
		{"the hold's flags --as topology", []string{"new-epoch", "--servers", uri, "--token-file", token, "--as", "topology", "--nats", uri},
			"--nats is the hold's operator's"},
		{"restore's retired topology identity", []string{"restore", "--as", "topology"}, "--as must be rehearsal or operator"},
		{"restore's retired archive selector", []string{"restore", "--object", "archive"}, "a flag this command does not take"},
		{"restore requires a prefix", []string{"restore", "--as", "rehearsal", "--bucket", outRegionBucket}, "--manifest-prefix is required"},
		{"restore requires a fault time", []string{"restore", "--as", "rehearsal", "--bucket", outRegionBucket, "--manifest-prefix", "envoy-store/manifests/"}, "--lost-at is required"},
		{"restore-restart requires operator", []string{"restore-restart", "--as", "rehearsal"}, "--as must be operator for restore-restart"},
		{"restore-restart refuses topology", []string{"restore-restart", "--as", "topology"}, "--as must be operator for restore-restart"},
		{"restore-restart requires --hold", []string{"restore-restart", "--as", "operator", "--reason", "restart",
			"--bucket", outRegionBucket, "--manifest-prefix", "envoy-store/manifests/", "--lost-at", time.Now().Format(time.RFC3339Nano)}, "--hold is required for restore-restart"},
		{"restore-restart refuses --replace-empty", []string{"restore-restart", "--as", "operator", "--hold", "h-1", "--reason", "restart",
			"--bucket", outRegionBucket, "--manifest-prefix", "envoy-store/manifests/", "--lost-at", time.Now().Format(time.RFC3339Nano), "--replace-empty"}, "restore-restart does not take --replace-empty"},
		{"restore-restart refuses --servers and --seed-file", []string{"restore-restart", "--as", "operator", "--hold", "h-1", "--reason", "restart",
			"--servers", uri, "--seed-file", token, "--bucket", outRegionBucket, "--manifest-prefix", "envoy-store/manifests/", "--lost-at", time.Now().Format(time.RFC3339Nano)}, "--servers is not taken with --as operator"},
	} {
		var stdout, stderr bytes.Buffer
		code := Command(testwait.Context(t), c.args, &stdout, &stderr, Deps{})
		require.Equal(t, 2, code, "%s: %s%s", c.name, stdout.String(), stderr.String())
		require.Contains(t, stderr.String(), c.problem, c.name)
	}
	require.Empty(t, closedNames(t, server, natscred.ServiceUser), "a refused run connected")

	var stdout, stderr bytes.Buffer
	code := Command(testwait.Context(t), []string{"new-epoch", "--servers", uri, "--token-file", token, "--as", "topology"}, &stdout, &stderr, Deps{})
	require.Equal(t, 0, code, "new-epoch --as topology: %s%s", stdout.String(), stderr.String())
	want := []string{"envoy-infra-store-new-epoch"}
	testwait.Until(t, "the server to list new-epoch --as topology's connection, under the command's own name, among the closed", func() ([]string, bool) {
		names := closedNames(t, server, natscred.ServiceUser)
		return names, slices.Equal(names, want)
	})
}

// The held operator's grant (natsgrant.Operator(natsgrant.OperatorPhaseHeld)), which `store
// restore --as operator` runs under, restores every store the table marks for backup: on a server
// whose operator user is held to exactly that grant's lists, under the operator's inbox prefix and
// client name, a restore with --replace-empty of each backed-up store from its archive, each store
// left empty as a server that restarted with no store leaves it, sends the stream's info, the empty
// stream's delete, the restore request and its chunks, and brings each back with the archive's
// messages under a new stream id. The control is the same grant less the chunk subject of one
// backed-up row ($JS.SNAPSHOT.RESTORE.<stream>.*), whose restore the server refuses on that
// subject. It fails when the held grant does not cover a row marked for backup.
func TestTheOperatorRestoreGrantCoversEveryRowMarkedForBackup(t *testing.T) {
	t.Parallel()
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	rows := backedUpRows()
	require.NotEmpty(t, rows, "the table marks no row for backup")
	first := rows[0].Name()
	chunks := "$JS.SNAPSHOT.RESTORE." + first + ".*"
	lacking := natsgrant.Permissions{Publish: slices.DeleteFunc(slices.Clone(held.Publish), func(s string) bool { return s == chunks }), Subscribe: held.Subscribe}
	require.Len(t, lacking.Publish, len(held.Publish)-1, "the held grant names %s once", chunks)
	operatorSeed, operatorKey := testnats.User(t)
	lackingSeed, lackingKey := testnats.User(t)
	_, adminKey := testnats.User(t)
	_, uri := testnats.StartConfig(t, grantedAuthorization(adminKey, grantedUser(operatorKey, held), grantedUser(lackingKey, lacking)), []string{"-js"}, true)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	makeStores(t, js, rows, 1)
	fake := newFakeStorage(t)
	refs := map[string]ObjectRef{}
	for _, row := range rows {
		writeMessages(t, js, row, 2)
		refs[row.Name()] = archiveOf(t, admin, fake.storage(), outRegionBucket, row.Name())
		require.NoError(t, js.DeleteStream(row.Name()))
		makeStores(t, js, []topology.Store{row}, 1)
	}

	// restoreAs restores ref's store as the user of seed, as the operator connects, and returns
	// the restore's answer and each subject the server refused it.
	restoreAs := func(seed string, ref ObjectRef) (Restored, []string, error) {
		work, cancel := context.WithCancelCause(testwait.Context(t))
		defer cancel(nil)
		var mu sync.Mutex
		var refused []string
		nc, err := testnats.ConnectSeed(t, uri, seed, natsgo.CustomInboxPrefix(natsgrant.OperatorInbox), natsgo.Name(operatorname.Name()),
			natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
				if errors.Is(err, natsgo.ErrPermissionViolation) {
					mu.Lock()
					refused = append(refused, err.Error())
					mu.Unlock()
					cancel(err)
				}
			}))
		require.NoError(t, err)
		defer nc.Close()
		restored, err := restoreOne(t, work, nc, fake.storage(), restoreOptions{archive: ref, replaceEmpty: true}, io.Discard)
		mu.Lock()
		defer mu.Unlock()
		return restored, slices.Clone(refused), err
	}
	for _, row := range rows {
		name := row.Name()
		restored, refused, err := restoreAs(operatorSeed, refs[name])
		require.NoError(t, err, "the held operator's restore of %s", name)
		require.Empty(t, refused, "the server refused the held operator's restore of %s", name)
		require.Equal(t, uint64(2), restored.Messages, name)
		require.Equal(t, restored.StreamID, streamID(t, js, name), "%s's stream id after its restore", name)
	}

	t.Run("control: the grant less "+chunks, func(t *testing.T) {
		require.NoError(t, js.DeleteStream(first))
		_, refused, err := restoreAs(lackingSeed, refs[first])
		require.Error(t, err, "the restore of %s without its chunk subject", first)
		require.NotEmpty(t, refused, "the server refused no subject of the restore of %s: %v", first, err)
		require.Contains(t, strings.Join(refused, "\n"), "$JS.SNAPSHOT.RESTORE."+first+".", "the refused subjects")
	})
}

// The held operator restores the CI events stream (topology.CIEventsStream) with no stream update.
// On a server whose operator user is held to exactly the held grant's lists
// (natsgrant.Operator(natsgrant.OperatorPhaseHeld)), under the operator's inbox prefix and client
// name, a restore with --replace-empty of the stream from its archive, the stream left empty as a
// server that restarted with no store leaves it, sends the stream's info, the empty stream's
// delete and one restore request, as a subscriber of every stream request reads them off the
// server. The restore request's configuration carries a new stream id, the one the restored stream
// holds with the archive's messages; no create or update of the stream is sent; and the server
// refuses no subject. The control is a new epoch on the restored stream over the same operator
// connection: the held grant holds the stream's update by its exact name, and the same subscriber
// reads that update, so it would have read one the restore sent.
func TestTheHeldOperatorRestoresTheCIStreamWithNoUpdate(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, topology.CIEventsStream)
	stream := row.Name()
	require.True(t, row.BackedUp, "the table does not mark %s for backup", stream)
	operatorSeed, operatorKey := testnats.User(t)
	_, adminKey := testnats.User(t)
	_, uri := testnats.StartConfig(t, grantedAuthorization(adminKey, grantedUser(operatorKey, natsgrant.Operator(natsgrant.OperatorPhaseHeld))), []string{"-js"}, true)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	config := row.Config()
	config.Replicas, config.MaxBytes = 1, -1
	previous := nuid.Next()
	config.Metadata[bus.StreamIDMetadataKey] = previous
	_, err = js.AddStream(&config)
	require.NoError(t, err, "make %s", stream)
	writeMessages(t, js, row, 2)
	fake := newFakeStorage(t)
	ref := archiveOf(t, admin, fake.storage(), outRegionBucket, stream)
	require.NoError(t, js.DeleteStream(stream))
	makeStores(t, js, []topology.Store{row}, 1)

	watch := testnats.Connect(t, uri)
	t.Cleanup(watch.Close)
	requests, err := watch.SubscribeSync("$JS.API.STREAM.>")
	require.NoError(t, err)
	require.NoError(t, watch.Flush())
	// sent are the stream requests the server delivered to the watcher since the last call: the
	// watcher's own round trip comes back after every message the server queued for it before.
	sent := func(t *testing.T) []*natsgo.Msg {
		t.Helper()
		require.NoError(t, watch.Flush())
		pending, _, err := requests.Pending()
		require.NoError(t, err)
		msgs := make([]*natsgo.Msg, 0, pending)
		for range pending {
			msg, err := requests.NextMsg(10 * time.Second)
			require.NoError(t, err)
			msgs = append(msgs, msg)
		}
		return msgs
	}
	subjectsOf := func(msgs []*natsgo.Msg) []string {
		subjects := make([]string, len(msgs))
		for i, msg := range msgs {
			subjects[i] = msg.Subject
		}
		return subjects
	}

	var mu sync.Mutex
	var refused []string
	refusals := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(refused)
	}
	operator, err := testnats.ConnectSeed(t, uri, operatorSeed, natsgo.CustomInboxPrefix(natsgrant.OperatorInbox), natsgo.Name(operatorname.Name()),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			if errors.Is(err, natsgo.ErrPermissionViolation) {
				mu.Lock()
				refused = append(refused, err.Error())
				mu.Unlock()
			}
		}))
	require.NoError(t, err)
	t.Cleanup(operator.Close)
	restored, err := restoreOne(t, testwait.Context(t), operator, fake.storage(), restoreOptions{archive: ref, replaceEmpty: true}, io.Discard)
	require.NoError(t, err, "the held operator's restore of %s", stream)
	msgs := sent(t)
	subjects := subjectsOf(msgs)
	require.Contains(t, subjects, "$JS.API.STREAM.INFO."+stream, "the restore read no info of %s", stream)
	require.Contains(t, subjects, "$JS.API.STREAM.DELETE."+stream, "the restore deleted no empty %s", stream)
	require.NotContains(t, subjects, "$JS.API.STREAM.CREATE."+stream, "the restore sent a stream create")
	require.NotContains(t, subjects, "$JS.API.STREAM.UPDATE."+stream, "the restore sent a stream update")
	var restores [][]byte
	for _, msg := range msgs {
		if msg.Subject == "$JS.API.STREAM.RESTORE."+stream {
			restores = append(restores, msg.Data)
		}
	}
	require.Len(t, restores, 1, "the restore requests of %s among %v", stream, subjects)
	var request struct {
		Config struct {
			Name     string            `json:"name"`
			Metadata map[string]string `json:"metadata"`
		} `json:"config"`
	}
	require.NoError(t, json.Unmarshal(restores[0], &request), "the restore request %s", restores[0])
	id := request.Config.Metadata[bus.StreamIDMetadataKey]
	require.Equal(t, stream, request.Config.Name)
	require.NotEmpty(t, id, "the restore request's configuration carries no stream id")
	require.NotEqual(t, previous, id, "the restore request's configuration carries the archive's stream id")
	require.Equal(t, previous, restored.PreviousStreamID)
	require.Equal(t, id, restored.StreamID)
	require.Equal(t, uint64(2), restored.Messages)
	require.Equal(t, id, streamID(t, js, stream), "%s's stream id after its restore", stream)
	require.Empty(t, refusals(), "the server refused the held operator's restore of %s", stream)

	t.Run("control: a new epoch on the restored stream", func(t *testing.T) {
		sent(t)
		epoch, err := NewEpoch(testwait.Context(t), operator, stream)
		require.NoError(t, err, "the held operator's new epoch on %s", stream)
		require.Equal(t, id, epoch.PreviousStreamID)
		require.Contains(t, subjectsOf(sent(t)), "$JS.API.STREAM.UPDATE."+stream, "the subscriber read no update of the new epoch")
		require.Empty(t, refusals(), "the server refused the held operator's update of %s", stream)
	})
}

// A region's restore onto a new hub restores before the provisioning step makes any store
// (decision 44 of dispatch://INFRA-7052). A three-server hub provisioned as production's is
// (internal/topology.Apply of topology.Declared()), its notification stream stamped with an older
// table version, is backed up with writes in every store the backup takes, and then holds no store,
// as a new hub in another region does. Every backed-up store is restored there from the copy
// outside the lost region, with its messages under a new stream id; then the provisioning step's
// apply makes each store no backup holds and each declared consumer, makes no backed-up store
// again, moves the restored notification stream's version stamp to the table's and keeps its new
// stream id; and its check reports no difference. The control runs the apply first on the emptied
// hub, as an apply before the restore would: every restore of the runbook, which replaces no
// store, is then refused on the store the apply made, which stays empty. It fails when a restore
// does not bring a store back, when the apply does not make what the backup lacks or move a
// restored setting toward the table, and its control when a restore writes over a store the apply
// made.
func TestARegionRestoreRestoresBeforeTheProvisioningApply(t *testing.T) {
	t.Parallel()
	cluster := testnats.LargeFileStoreLimit.StartCluster(t, 3)
	admin := testnats.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	updater, err := jetstream.New(admin, testnats.RequestTimeout(t))
	require.NoError(t, err)
	declared := topology.Declared()
	settle := func() {
		for _, store := range declared {
			testnats.AwaitStreamCopies(t, js, store.Name(), store.Config().Replicas)
			for _, consumer := range store.Consumers {
				testnats.AwaitConsumerCopies(t, js, store.Name(), consumer.Config.Durable, consumer.Config.Replicas)
			}
		}
	}
	emptyHub := func() {
		ctx := testwait.Context(t)
		streamNames := func() []string {
			names := updater.StreamNames(ctx)
			var streams []string
			for name := range names.Name() {
				streams = append(streams, name)
			}
			require.NoError(t, names.Err(), "list the hub's streams")
			return streams
		}
		for _, name := range streamNames() {
			require.NoError(t, js.DeleteStream(name), "delete %s", name)
		}
		// Wait for the names listing to observe the acknowledged deletes.
		left := testwait.Until(t, "the hub to hold no stream", func() ([]string, bool) {
			names := streamNames()
			return names, len(names) == 0
		})
		require.Empty(t, left, "the hub still holds streams")
	}
	_, err = reconcile.Apply(testwait.Context(t), admin, declared, reconcile.FixedNames)
	require.NoError(t, err, "the lost region's provisioning apply")
	settle()
	// The fixture's administrative update keeps every field the server holds.
	notifications, err := updater.Stream(testwait.Context(t), topology.Stream)
	require.NoError(t, err)
	older := notifications.CachedInfo().Config
	older.Metadata = maps.Clone(older.Metadata)
	older.Metadata[topology.VersionMetadataKey] = previousVersion(t)
	_, err = updater.UpdateStream(testwait.Context(t), older)
	require.NoError(t, err, "stamp an older table version on %s", topology.Stream)
	rows := backedUpRows()
	backedUp := map[string]bool{}
	before := map[string]natsgo.StreamState{}
	for _, row := range rows {
		backedUp[row.Name()] = true
		writeMessages(t, js, row, 3)
		info, err := js.StreamInfo(row.Name())
		require.NoError(t, err)
		before[row.Name()] = info.State
	}
	fake := newFakeStorage(t)
	receipts, err := Backup(testwait.Context(t), admin, fake.storage(),
		BackupOptions{Destinations: []string{inRegionBucket, outRegionBucket}, Prefix: "envoy-store", Started: time.Now(), RunID: nuid.Next()}, io.Discard)
	require.NoError(t, err)
	var outside []Receipt
	for _, receipt := range receipts {
		if receipt.Bucket == outRegionBucket {
			outside = append(outside, receipt)
		}
	}
	require.Len(t, outside, len(rows), "one archive of each backed-up store outside the region")
	emptyHub()

	opts := RestoreRunOptions{Bucket: outRegionBucket, ManifestPrefix: "envoy-store/manifests/", LostAt: time.Now()}
	run, err := RestoreRun(testwait.Context(t), admin, fake.storage(), opts, io.Discard)
	require.NoError(t, err)
	ids := map[string]string{}
	for _, restored := range run.Stores {
		state := before[restored.Store]
		require.Equal(t, state.Msgs, restored.Messages, "%s's messages", restored.Store)
		require.Equal(t, state.LastSeq, restored.LastSeq, "%s's last sequence", restored.Store)
		ids[restored.Store] = restored.StreamID
	}
	require.Len(t, ids, len(rows), "a restore of each backed-up store")
	differences, _, err := reconcile.Check(testwait.Context(t), admin, declared, reconcile.FixedNames)
	require.NoError(t, err)
	require.Contains(t, differences, reconcile.Difference{Stream: topology.CIRevisionsStream}, "the check before the apply finds no missing revisions stream")

	changes, err := reconcile.Apply(testwait.Context(t), admin, declared, reconcile.FixedNames)
	require.NoError(t, err, "the provisioning apply after the restore")
	var made []string
	for _, change := range changes {
		if change.Field == "" {
			made = append(made, change.String())
		}
	}
	var want []string
	for _, store := range declared {
		if !backedUp[store.Name()] {
			want = append(want, reconcile.Change{Stream: store.Name()}.String())
		}
		for _, consumer := range store.Consumers {
			want = append(want, reconcile.Change{Stream: store.Name(), Consumer: consumer.Config.Durable}.String())
		}
	}
	require.Equal(t, want, made, "the apply made each store no backup holds and each declared consumer, and no backed-up store")
	require.Contains(t, changes, reconcile.Change{Stream: topology.Stream, Field: "metadata." + topology.VersionMetadataKey,
		From: strconv.Quote(previousVersion(t)), To: strconv.Quote(topology.Version)}, "the apply did not move the restored version stamp to the table's")
	settle()
	differences, owed, err := reconcile.Check(testwait.Context(t), admin, declared, reconcile.FixedNames)
	require.NoError(t, err)
	require.Empty(t, differences, "the check after the restore and the apply")
	require.Empty(t, owed)
	for _, row := range rows {
		info, err := js.StreamInfo(row.Name())
		require.NoError(t, err)
		require.Equal(t, before[row.Name()].Msgs, info.State.Msgs, "%s's messages after the apply", row.Name())
		require.Equal(t, ids[row.Name()], info.Config.Metadata[bus.StreamIDMetadataKey], "%s's restored stream id after the apply", row.Name())
	}

	t.Run("control: the apply first", func(t *testing.T) {
		emptyHub()
		_, err := reconcile.Apply(testwait.Context(t), admin, declared, reconcile.FixedNames)
		require.NoError(t, err)
		settle()
		_, err = RestoreRun(testwait.Context(t), admin, fake.storage(), opts, io.Discard)
		for _, row := range rows {
			require.ErrorContains(t, err, "refusing to restore "+row.Name()+": it exists, holding 0 messages", "a whole-run restore after the apply")
		}
		for _, row := range rows {
			info, err := js.StreamInfo(row.Name())
			require.NoError(t, err)
			require.Zero(t, info.State.Msgs, "%s after a refused restore", row.Name())
		}
	})
}

// previousVersion is the table's version before this head's, which the region test stamps on the
// lost hub's notification stream so its archive carries a setting the apply moves.
func previousVersion(t *testing.T) string {
	t.Helper()
	version, err := strconv.Atoi(topology.Version)
	require.NoError(t, err, "topology.Version %q is no number", topology.Version)
	require.Greater(t, version, 1, "topology.Version %q has no earlier version", topology.Version)
	return strconv.Itoa(version - 1)
}
