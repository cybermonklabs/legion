package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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
	"github.com/nats-io/nuid"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/operatorname"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
// /storage/v1/b/<bucket>/o/<object>?alt=media&generation=<n>) answers exactly that generation.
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
func archiveOf(t *testing.T, nc *natsgo.Conn, storage *Storage, bucket, store string) ArchiveRef {
	t.Helper()
	mgr, err := jsm.New(nc, jsm.WithTimeout(snapshotRequest))
	require.NoError(t, err)
	path, err := snapshotArchive(testwait.Context(t), mgr, store, filepath.Join(t.TempDir(), store))
	require.NoError(t, err)
	object := "envoy-store/test-" + nuid.Next() + "/" + store + archiveSuffix
	receipt, err := uploadArchive(testwait.Context(t), storage, io.Discard, store, bucket, object, path)
	require.NoError(t, err)
	return ArchiveRef{Bucket: receipt.Bucket, Object: receipt.Object, Generation: receipt.Generation}
}

// streamID is stream's StreamIDMetadataKey on js.
func streamID(t *testing.T, js natsgo.JetStreamContext, stream string) string {
	t.Helper()
	info, err := js.StreamInfo(stream)
	require.NoError(t, err)
	return info.Config.Metadata[bus.StreamIDMetadataKey]
}

// A backup sends Cloud Storage one create for each archive at each destination and nothing else:
// no compose, no delete, no read and no list (decision 41 of dispatch://INFRA-7052: under the
// fence the backup writer may only create objects). Each create is a media insert with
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
	require.Len(t, requests, 2*len(rows), "one create of each store's archive at each destination")
	require.Len(t, receipts, len(requests))
	for i, request := range requests {
		receipt := receipts[i]
		query, err := url.ParseQuery(request.Query)
		require.NoError(t, err)
		require.Equal(t, http.MethodPost, request.Method)
		require.Equal(t, "/upload/storage/v1/b/"+receipt.Bucket+"/o", request.Path)
		require.Equal(t, url.Values{"uploadType": {"media"}, "name": {receipt.Object}, "ifGenerationMatch": {"0"}}, query)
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
// object and the reason. Against a server answering testdata/insert.json and
// testdata/precondition-failed.json, the line is spelled out whole. A backup run whose second
// destination refuses every create prints a line for each archive at the first, keeps each
// generation, above 2^53, whole, and returns an error, which ends the command with status 1.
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
	require.Equal(t, `{"event":"envoy_store_backup_upload","store":"ENVOY_NOTIFICATIONS","bucket":"envoy-store-backup-us-east4","object":"envoy-store/20261210T065523Z-QnVJ8rS0f2tYk1hW3xZ9aB/ENVOY_NOTIFICATIONS.tar.gz","generation":"1796886923481029"}`+"\n", out.String())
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
		require.Len(t, lines, len(rows))
		require.Len(t, receipts, len(rows))
		for i, line := range lines {
			receipt := receipts[i]
			require.Equal(t, inRegionBucket, receipt.Bucket)
			require.Equal(t, strconv.FormatUint(firstGeneration+uint64(i), 10), receipt.Generation)
			want, err := json.Marshal(receipt)
			require.NoError(t, err)
			require.Equal(t, string(want), line)
			require.Contains(t, line, `"generation":"`+receipt.Generation+`"`)
		}
	})
}

// A backup of a three-server hub, taken as the backup service (natsgrant.Backup, as a static
// user) and restored on the same hub once every store is gone, as the topology service
// (natsgrant.Topology, as the rehearsal's static user), from the copy outside the region, brings
// back each store marked for backup: each message at its own stream sequence with its subject and
// data, the first and last sequence and the message count as at the backup, and each bucket's
// keys.
func TestABackupRestoresEveryStoreOnAnEmptyHub(t *testing.T) {
	t.Parallel()
	backupSeed, backupKey := testnats.User(t)
	topologySeed, topologyKey := testnats.User(t)
	_, adminKey := testnats.User(t)
	cluster := testnats.StartClusterConfig(t, 3, grantedAuthorization(adminKey,
		grantedUser(backupKey, natsgrant.Backup()), grantedUser(topologyKey, natsgrant.Topology())))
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

	restoreConn := testnats.Connect(t, url, testnats.SeedOption(t, topologySeed), natsgo.CustomInboxPrefix(natsgrant.TopologyInbox))
	t.Cleanup(restoreConn.Close)
	restoredStores := map[string]Restored{}
	for _, receipt := range receipts {
		if receipt.Bucket != outRegionBucket {
			continue
		}
		restored, err := Restore(testwait.Context(t), restoreConn, fake.storage(),
			RestoreOptions{Archive: ArchiveRef{Bucket: receipt.Bucket, Object: receipt.Object, Generation: receipt.Generation}}, &out)
		require.NoError(t, err, "restore %s", receipt.Store)
		restoredStores[receipt.Store] = restored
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

	_, err := Restore(testwait.Context(t), conn, fake.storage(), RestoreOptions{Archive: ref}, io.Discard)
	require.ErrorContains(t, err, "refusing to restore ENVOY_NOTIFICATIONS: it exists, holding 3 messages and 0 consumers")
	info, err := js.StreamInfo(topology.Stream)
	require.NoError(t, err)
	require.Equal(t, uint64(3), info.State.Msgs, "the refused restore changed the store")
	require.Equal(t, id, info.Config.Metadata[bus.StreamIDMetadataKey], "the refused restore changed the stream id")

	t.Run("control: the store gone", func(t *testing.T) {
		require.NoError(t, js.DeleteStream(topology.Stream))
		restored, err := Restore(testwait.Context(t), conn, fake.storage(), RestoreOptions{Archive: ref}, io.Discard)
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
			restored, err := Restore(testwait.Context(t), conn, fake.storage(), RestoreOptions{Archive: ref, ReplaceEmpty: true}, io.Discard)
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

			restored, err := Restore(testwait.Context(t), conn, fake.storage(), RestoreOptions{Archive: ref}, io.Discard)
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

			epoch, err := NewEpoch(testwait.Context(t), js, row.Name())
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

	restored, err := Restore(testwait.Context(t), conn, fake.storage(), RestoreOptions{Archive: ref}, io.Discard)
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

	first, err := NewEpoch(testwait.Context(t), js, topology.Stream)
	require.NoError(t, err)
	require.Equal(t, before.Config.Metadata[bus.StreamIDMetadataKey], first.PreviousStreamID)
	require.NotEmpty(t, first.StreamID)
	require.NotEqual(t, first.PreviousStreamID, first.StreamID)
	second, err := NewEpoch(testwait.Context(t), js, topology.Stream)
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

// restore and new-epoch run --as operator connect under the operator's one client name
// (operatorname.Name), the name every connection of `envoy-infra hold` presents: the held
// operator's grant writes the session consumers' selection bucket, so once the broker's
// BROKER_NATS_REQUIRE_SELECTION_TTL is on the auth service refuses an operator connection whose
// name lacks the build and selection-ttl. new-epoch runs --as operator, then --as topology, whose
// grant (natsgrant.Topology) writes no key of that bucket and which keeps the command's own name,
// each as the service user with its token, and the server's census of its closed connections names
// each run's connection. restore names its connection through the same identity (identity.name);
// its archive read needs Application Default Credentials, so it does not run here. It fails when a
// store command connects as the operator under its own name, envoy-infra-store-new-epoch, as it
// did before.
func TestTheStoreCommandsConnectAsTheOperatorUnderTheOperatorsName(t *testing.T) {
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

	var want []string
	for _, c := range []struct{ as, name string }{
		{"operator", operatorname.Name()},
		{"topology", "envoy-infra-store-new-epoch"},
	} {
		var stdout, stderr bytes.Buffer
		code := Command(testwait.Context(t), []string{"new-epoch", "--servers", uri, "--token-file", token, "--as", c.as}, &stdout, &stderr)
		require.Equal(t, 0, code, "new-epoch --as %s: %s%s", c.as, stdout.String(), stderr.String())
		want = append(want, c.name)
		testwait.Until(t, fmt.Sprintf("the server to list new-epoch --as %s's connection, named %q, among the closed", c.as, c.name), func() ([]string, bool) {
			names := closedNames(t, server, natscred.ServiceUser)
			return names, slices.Equal(names, want)
		})
	}
}
