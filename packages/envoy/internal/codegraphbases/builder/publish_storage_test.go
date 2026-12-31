package builder

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"mime"
	"mime/multipart"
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

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"google.golang.org/api/option"
)

const publicationRepositoryID int64 = 123456789

const (
	publicationRepo         = "github.com/example/widget"
	publicationEnginePrefix = "v1/github.com/example/widget/repositories/123456789/engines/"
	publicationRunPrefix    = "runs/v1/github.com/example/widget/repositories/123456789/"
	publicationWest         = "example-bases-west"
	publicationCentral      = "example-bases-central"
	publicationEngineJSON   = `{"cli":"1.0.0","extraction":9,"schema":8,"search":1,"resolutionInputs":3,"overlay":2,"ambiguousNameCeiling":64,"parseTimeoutMs":1000,"valueReferences":true}`
)

type publicationKey struct {
	bucket, name string
}

type publicationStoredObject struct {
	generation int64
	created    time.Time
	body       []byte
}

type publicationStorage struct {
	mu        sync.Mutex
	clock     time.Time
	sequence  int64
	objects   map[publicationKey]publicationStoredObject
	before    map[string]map[publicationKey]func()
	refuse    map[publicationKey]bool
	conflicts map[publicationKey]int
	lifecycle []publicationLifecycleRule
}

// publicationLifecycleRule is one Delete rule of a bucket lifecycle. It deletes an object once the
// object is ageDays days old and its name starts with one of prefixes, or with any name when
// prefixes is empty.
type publicationLifecycleRule struct {
	ageDays  int64
	prefixes []string
}

func (r publicationLifecycleRule) deletes(name string, age time.Duration) bool {
	if age < time.Duration(r.ageDays)*24*time.Hour {
		return false
	}
	return len(r.prefixes) == 0 || slices.ContainsFunc(r.prefixes, func(prefix string) bool { return strings.HasPrefix(name, prefix) })
}

// lifecycleTestdata holds the lifecycle rules of the production and the test CodeGraph base
// buckets, in the shape that `gcloud storage buckets describe --format='json(lifecycle_config)'`
// prints. Its source note names the theorem-labs/agent-infra declaration it came from.
const lifecycleTestdata = "testdata/codegraph-bases-lifecycle.json"

// loadLifecycleRules returns every rule of the named set ("production" or "test") in
// lifecycleTestdata. It refuses a field or an action that the fake bucket cannot apply, so that a
// rule the fake would skip fails the test instead.
func loadLifecycleRules(t *testing.T, set string) []publicationLifecycleRule {
	t.Helper()
	data, err := os.ReadFile(lifecycleTestdata)
	if err != nil {
		t.Fatal(err)
	}
	var sets map[string]struct {
		Config *struct {
			Rule []struct {
				Action struct {
					Type string `json:"type"`
				} `json:"action"`
				Condition struct {
					Age           *int64   `json:"age"`
					MatchesPrefix []string `json:"matchesPrefix"`
				} `json:"condition"`
			} `json:"rule"`
		} `json:"lifecycle_config"`
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&sets); err != nil {
		t.Fatalf("%s: %v", lifecycleTestdata, err)
	}
	described, ok := sets[set]
	if !ok || described.Config == nil || len(described.Config.Rule) == 0 {
		t.Fatalf("%s has no lifecycle rules for the %s buckets", lifecycleTestdata, set)
	}
	rules := make([]publicationLifecycleRule, 0, len(described.Config.Rule))
	for i, rule := range described.Config.Rule {
		if rule.Action.Type != "Delete" {
			t.Fatalf("%s %s rule %d has action %q; the fake bucket applies only Delete", lifecycleTestdata, set, i, rule.Action.Type)
		}
		var age int64
		if rule.Condition.Age != nil {
			age = *rule.Condition.Age
		}
		rules = append(rules, publicationLifecycleRule{ageDays: age, prefixes: rule.Condition.MatchesPrefix})
	}
	return rules
}

func newPublicationStore(t *testing.T) (*publicationStorage, *codegraphbases.Store) {
	t.Helper()
	fake := &publicationStorage{
		clock:     time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		objects:   make(map[publicationKey]publicationStoredObject),
		before:    map[string]map[publicationKey]func(){http.MethodPost: {}, http.MethodDelete: {}},
		refuse:    make(map[publicationKey]bool),
		conflicts: make(map[publicationKey]int),
		lifecycle: loadLifecycleRules(t, "production"),
	}
	server := httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(server.Close)
	client, err := codegraphbases.NewClient(t.Context(), option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return fake, &codegraphbases.Store{Client: client, Now: fake.now}
}

func (f *publicationStorage) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/upload")
	bucket, objectPath, _ := strings.Cut(strings.TrimPrefix(path, "/storage/v1/b/"), "/")
	name, err := url.PathUnescape(strings.TrimPrefix(objectPath, "o/"))
	if err != nil {
		publicationStorageError(w, http.StatusBadRequest)
		return
	}
	query := r.URL.Query()
	var body []byte
	if r.Method == http.MethodPost {
		name, body, err = readPublicationUpload(r)
		if err != nil {
			publicationStorageError(w, http.StatusBadRequest)
			return
		}
	}
	key := publicationKey{bucket, name}
	f.mu.Lock()
	if hook := f.before[r.Method][key]; hook != nil {
		delete(f.before[r.Method], key)
		f.mu.Unlock()
		hook()
		f.mu.Lock()
	}
	defer f.mu.Unlock()
	obj, exists := f.objects[key]
	switch r.Method {
	case http.MethodPost:
		if f.refuse[key] {
			publicationStorageError(w, http.StatusForbidden)
			return
		}
		if query.Has("ifGenerationMatch") && query.Get("ifGenerationMatch") != strconv.FormatInt(obj.generation, 10) {
			f.conflicts[key]++
			publicationStorageError(w, http.StatusPreconditionFailed)
			return
		}
		writePublicationJSON(w, publicationAttrs(key, f.putLocked(key, body, f.clock)))
	case http.MethodGet:
		if objectPath == "o" {
			var items []map[string]string
			for key, obj := range f.objects {
				if key.bucket == bucket && strings.HasPrefix(key.name, query.Get("prefix")) {
					items = append(items, publicationAttrs(key, obj))
				}
			}
			writePublicationJSON(w, map[string]any{"items": items})
			return
		}
		if !exists || query.Has("generation") && query.Get("generation") != strconv.FormatInt(obj.generation, 10) {
			publicationStorageError(w, http.StatusNotFound)
			return
		}
		if query.Get("alt") == "media" {
			w.Header().Set("X-Goog-Generation", strconv.FormatInt(obj.generation, 10))
			w.Header().Set("Content-Length", strconv.Itoa(len(obj.body)))
			_, _ = w.Write(obj.body)
			return
		}
		writePublicationJSON(w, publicationAttrs(key, obj))
	case http.MethodDelete:
		if !exists {
			publicationStorageError(w, http.StatusNotFound)
			return
		}
		if query.Has("ifGenerationMatch") && query.Get("ifGenerationMatch") != strconv.FormatInt(obj.generation, 10) {
			f.conflicts[key]++
			publicationStorageError(w, http.StatusPreconditionFailed)
			return
		}
		if query.Has("generation") && query.Get("generation") != strconv.FormatInt(obj.generation, 10) {
			publicationStorageError(w, http.StatusNotFound)
			return
		}
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		publicationStorageError(w, http.StatusBadRequest)
	}
}

func publicationStorageError(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"error":{"code":%d,"message":%q}}`, status, http.StatusText(status))
}

func writePublicationJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func publicationAttrs(key publicationKey, obj publicationStoredObject) map[string]string {
	return map[string]string{
		"name": key.name, "bucket": key.bucket, "generation": strconv.FormatInt(obj.generation, 10),
		"size": strconv.Itoa(len(obj.body)), "crc32c": publicationCRC(obj.body), "timeCreated": obj.created.Format(time.RFC3339Nano),
	}
}

func readPublicationUpload(r *http.Request) (string, []byte, error) {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return "", nil, err
	}
	parts := multipart.NewReader(r.Body, params["boundary"])
	metadata, err := parts.NextPart()
	if err != nil {
		return "", nil, err
	}
	var attrs struct {
		Name   string `json:"name"`
		CRC32C string `json:"crc32c"`
	}
	if err := json.NewDecoder(metadata).Decode(&attrs); err != nil {
		return "", nil, err
	}
	media, err := parts.NextPart()
	if err != nil {
		return "", nil, err
	}
	body, err := io.ReadAll(io.LimitReader(media, 1<<20))
	if err == nil && strings.Contains(attrs.Name, "/generations/") && attrs.CRC32C != publicationCRC(body) {
		err = fmt.Errorf("missing or mismatched upload CRC32C for %s", attrs.Name)
	}
	return attrs.Name, body, err
}

func publicationCRC(body []byte) string {
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], crc32.Checksum(body, crc32.MakeTable(crc32.Castagnoli)))
	return base64.StdEncoding.EncodeToString(crc[:])
}

// advance moves the clock to now and applies every lifecycle rule to every object, as Cloud
// Storage does once an object meets all conditions of a rule.
func (f *publicationStorage) advance(now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clock = now
	for key, obj := range f.objects {
		if slices.ContainsFunc(f.lifecycle, func(rule publicationLifecycleRule) bool { return rule.deletes(key.name, now.Sub(obj.created)) }) {
			delete(f.objects, key)
		}
	}
}

// setLifecycle replaces the bucket's lifecycle rules.
func (f *publicationStorage) setLifecycle(rules []publicationLifecycleRule) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lifecycle = rules
}

func (f *publicationStorage) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clock
}

func (f *publicationStorage) putLocked(key publicationKey, body []byte, at time.Time) publicationStoredObject {
	f.sequence++
	obj := publicationStoredObject{generation: f.sequence, created: at, body: body}
	f.objects[key] = obj
	return obj
}

func (f *publicationStorage) put(bucket, name string, body []byte, at time.Time) publicationStoredObject {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.putLocked(publicationKey{bucket, name}, body, at)
}

func (f *publicationStorage) putJSON(bucket, name string, value any, at time.Time) {
	body, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	f.put(bucket, name, body, at)
}

func (f *publicationStorage) object(bucket, name string) (publicationStoredObject, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	obj, exists := f.objects[publicationKey{bucket, name}]
	return obj, exists
}

// bucketObjects returns a copy of every object stored in bucket, keyed by name.
func (f *publicationStorage) bucketObjects(bucket string) map[string]publicationStoredObject {
	f.mu.Lock()
	defer f.mu.Unlock()
	objects := make(map[string]publicationStoredObject)
	for key, obj := range f.objects {
		if key.bucket == bucket {
			objects[key.name] = obj
		}
	}
	return objects
}

// remove deletes an object as if it was lost, without a request through the fake server.
func (f *publicationStorage) remove(bucket, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, publicationKey{bucket, name})
}

func (f *publicationStorage) preconditions(bucket, name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conflicts[publicationKey{bucket, name}]
}

func (f *publicationStorage) refuseWrite(bucket, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refuse[publicationKey{bucket, name}] = true
}

// allowWrite lifts a refusal that refuseWrite set.
func (f *publicationStorage) allowWrite(bucket, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.refuse, publicationKey{bucket, name})
}

// generationIDs returns, sorted, each generation ID that has an object under engine's
// generations prefix in bucket, read from the stored objects and not from any index.
func (f *publicationStorage) generationIDs(bucket string, engine codegraphbases.Engine) []string {
	prefix := publicationEnginePrefix + engine.Hash + "/generations/"
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := make(map[string]bool)
	for key := range f.objects {
		if rest, ok := strings.CutPrefix(key.name, prefix); ok && key.bucket == bucket {
			id, _, _ := strings.Cut(rest, "/")
			ids[id] = true
		}
	}
	return slices.Sorted(maps.Keys(ids))
}

func (f *publicationStorage) beforeWrite(bucket, name string, hook func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.before[http.MethodPost][publicationKey{bucket, name}] = hook
}

func (f *publicationStorage) beforeDelete(bucket, name string, hook func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.before[http.MethodDelete][publicationKey{bucket, name}] = hook
}

func publicationEngine() codegraphbases.Engine {
	return codegraphbases.Engine{
		Hash: fmt.Sprintf("%x", sha256.Sum256([]byte(publicationEngineJSON))), Release: "v1.0.0",
		Settings: map[string]string{"CODEGRAPH_PARSE_TIMEOUT_MS": "1000", "CODEGRAPH_VALUE_REFS": "1"},
	}
}

func publicationIndex(engine codegraphbases.Engine) string {
	return publicationEnginePrefix + engine.Hash + "/index.json"
}

func publicationObject(engine codegraphbases.Engine, generation, leaf string) string {
	return publicationEnginePrefix + engine.Hash + "/generations/" + generation + "/" + leaf
}

func publicationGeneration(id int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", id)
}

func publicationEntry(id, sequence int, created time.Time) codegraphbases.Entry {
	return codegraphbases.Entry{
		RepositoryID: publicationRepositoryID,
		Generation:   publicationGeneration(id), Commit: fmt.Sprintf("%040x", id), Tree: strings.Repeat("b", 40),
		Created: created, Run: fmt.Sprintf("cgb-full-%d", sequence), RunSequence: int64(sequence), Kind: "full",
	}
}

// publicationManifest is the engine-owned manifest of entry's sealed generation.
func publicationManifest(entry codegraphbases.Entry) string {
	parent := "null"
	if entry.Parent != nil {
		parent = strconv.Quote(*entry.Parent)
	}
	return fmt.Sprintf(`{"repo":%q,"repositoryId":%d,"generation":%q,"parent":%s,"commit":%q,"tree":%q,"engine":%s,"extractionInputs":[],"resolutionInputs":[],"files":[]}`,
		publicationRepo, entry.RepositoryID, entry.Generation, parent, entry.Commit, entry.Tree, publicationEngineJSON)
}

func preparePublicationFixture(t *testing.T, entry codegraphbases.Entry, database string) *codegraphbases.PreparedGeneration {
	t.Helper()
	dir := t.TempDir()
	for name, data := range map[string]string{"manifest.json": publicationManifest(entry), "codegraph.db": database} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0400); err != nil {
			t.Fatal(err)
		}
	}
	prepared, err := codegraphbases.PrepareGeneration(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := prepared.Close(); err != nil {
			t.Errorf("close prepared generation: %v", err)
		}
	})
	return prepared
}

// writeSealedFixture writes entry's sealed generation into a new engine store and returns the store.
func writeSealedFixture(t *testing.T, entry codegraphbases.Entry, database string) string {
	t.Helper()
	engineStore := t.TempDir()
	dir := filepath.Join(engineStore, publicationRepo, "bases", entry.Generation)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"manifest.json": publicationManifest(entry), "codegraph.db": database} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return engineStore
}

func publishFixture(t *testing.T, store *codegraphbases.Store, bucket string, entry codegraphbases.Entry, database string) codegraphbases.Entry {
	t.Helper()
	if err := store.InitializeIndex(t.Context(), bucket, publicationRepo, publicationRepositoryID, publicationEngine()); err != nil {
		t.Fatal(err)
	}
	result, written, err := store.PublishPreparedGeneration(t.Context(), bucket, publicationRepo, publicationEngine(), entry, preparePublicationFixture(t, entry, database), nil)
	if err != nil || result != "ok" {
		t.Fatalf("seed publication = (%q, %v)", result, err)
	}
	return written
}

func (f *publicationStorage) seedEntry(t *testing.T, bucket string, engine codegraphbases.Engine, entry codegraphbases.Entry) {
	t.Helper()
	body := []byte("fixture object")
	sha := fmt.Sprintf("%x", sha256.Sum256(body))
	newRef := func(leaf string) codegraphbases.ObjectRef {
		name := publicationObject(engine, entry.Generation, leaf)
		obj := f.put(bucket, name, body, entry.Created)
		return codegraphbases.ObjectRef{Object: name, ObjectGeneration: obj.generation, Size: int64(len(body)), SHA256: sha}
	}
	entry.Manifest = newRef("manifest.json")
	entry.Database = newRef("codegraph.db.zst")
	entry.Raw = codegraphbases.Digest{Size: int64(len(body)), SHA256: sha}
	entry.PublishedAt = entry.Created.UTC()
	f.putJSON(bucket, publicationIndex(engine), codegraphbases.Index{
		Engine: engine, Entries: []codegraphbases.Entry{entry}, Withdrawn: []string{}, Retired: []codegraphbases.RetiredEntry{},
	}, entry.Created)
}

func readPublicationIndex(t *testing.T, store *codegraphbases.Store, bucket string, engine codegraphbases.Engine) codegraphbases.Index {
	t.Helper()
	index, _, err := store.ReadIndex(t.Context(), bucket, publicationRepo, publicationRepositoryID, engine.Hash)
	if err != nil {
		t.Fatal(err)
	}
	return index
}

func publicationIDs(entries []codegraphbases.Entry) []string {
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.Generation)
	}
	return ids
}
