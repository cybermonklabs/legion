package codegraphbases

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

type publicationTimestampEntry struct {
	Entry
	PublishedAt string `json:"publishedAt"`
	Alias       string `json:"PublishedAt,omitempty"`
}

type publicationTimestampIndex struct {
	Index
	Entries []publicationTimestampEntry `json:"entries"`
}

func TestPrepareBreaksEqualEstimatesByPublishedAt(t *testing.T) {
	for _, tc := range []struct {
		name            string
		separateBuckets bool
		alias           bool
	}{
		{name: "one_bucket"},
		{name: "both_buckets", separateBuckets: true},
		{name: "one_bucket_wrong_case_alias", alias: true},
		{name: "both_buckets_wrong_case_alias", separateBuckets: true, alias: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			primary, objects := newObjectTestStore(t)
			order := []string{objectTestBucket}
			laterBucket, laterStorage := objectTestBucket, primary
			if tc.separateBuckets {
				laterBucket = "example-bases-other"
				order = append(order, laterBucket)
				laterStorage = publicationTimestampBucket(t, primary, laterBucket)
			}

			checkout, firstCommit := prepareContractCheckout(t)
			secondCommit := prepareContractCommit(t, checkout, "package second\n", "second")
			prepareContractCommit(t, checkout, "package head\n", "head")
			engine := prepareContractIdentity(1000)
			later := publicationTimestampEntry{
				Entry:       seedPrepareContractBase(t, laterStorage, engine, 2, firstCommit, []byte("published later")).entry,
				PublishedAt: "2027-01-05T12:00:00Z",
			}
			earlier := publicationTimestampEntry{
				Entry:       seedPrepareContractBase(t, primary, engine, 1, secondCommit, []byte("published earlier")).entry,
				PublishedAt: "2027-01-05T11:00:00Z",
			}
			if tc.alias {
				earlier.Alias = "2027-01-05T13:00:00Z"
			}
			later.RunSequence, earlier.RunSequence = 1, 2
			later.Created = time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
			earlier.Created = time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)
			indexName := prepareContractIndexName(engine.index.Hash)
			index := Index{Engine: engine.index, Withdrawn: []string{}, Retired: []RetiredEntry{}}
			if tc.separateBuckets {
				primary.putJSON(indexName, publicationTimestampIndex{Index: index, Entries: []publicationTimestampEntry{earlier}})
				laterStorage.putJSON(indexName, publicationTimestampIndex{Index: index, Entries: []publicationTimestampEntry{later}})
			} else {
				primary.putJSON(indexName, publicationTimestampIndex{Index: index, Entries: []publicationTimestampEntry{later, earlier}})
			}

			consumer := prepareContractConsumer(t, objects)
			if tc.separateBuckets {
				consumer.Buckets["other"] = laterBucket
			}
			result, err := consumer.prepareRepo(t.Context(), checkout, objectTestRepo, objectTestRepositoryID, engine.index.Hash, order, order[0])
			if err != nil {
				t.Fatalf("prepare: %v", err)
			}
			if result.Generation != later.Generation {
				t.Fatalf("prepare selected %s, want %s published at %s", result.Generation, later.Generation, later.PublishedAt)
			}
			base := filepath.Join(result.Store, objectTestRepo, "bases", result.Generation)
			source, err := os.ReadFile(filepath.Join(base, "source-bucket"))
			if err != nil || strings.TrimSpace(string(source)) != laterBucket {
				t.Fatalf("installed source-bucket = %q, %v, want %q", source, err, laterBucket)
			}
		})
	}
}

func TestReadIndexRequiresCanonicalPublicationTimestamp(t *testing.T) {
	fake, store := newObjectTestStore(t)
	entry := readObjectGolden(t, "index")
	for _, tc := range []struct{ name, from, to string }{
		{"canonical", "", ""},
		{"alias only", `"publishedAt"`, `"PublishedAt"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := string(entry)
			if tc.from != "" {
				body = strings.Replace(body, tc.from, tc.to, 1)
				if body == string(entry) {
					t.Fatal("control did not change the index")
				}
			}
			fake.put(objectTestIndexName(), []byte(body))
			index, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash)
			if tc.from != "" {
				if !errors.Is(err, ErrObjectIntegrity) {
					t.Fatalf("ReadIndex returned %+v, %v, want an integrity failure", index.Entries, err)
				}
			} else if err != nil || len(index.Entries) != 2 {
				t.Fatalf("ReadIndex returned %+v, %v, want two canonical entries", index.Entries, err)
			}
		})
	}
}

func publicationTimestampBucket(t *testing.T, primary *objectTestServer, bucket string) *objectTestServer {
	t.Helper()
	secondary := &objectTestServer{
		t:       t,
		live:    make(map[string]int64),
		objects: make(map[string]map[int64][]byte),
	}
	from := "/storage/v1/b/" + bucket + "/o/"
	to := "/storage/v1/b/" + objectTestBucket + "/o/"
	primary.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		object, ok := strings.CutPrefix(r.URL.Path, from)
		if r.Method != http.MethodGet || !ok {
			return false
		}
		routed := r.Clone(r.Context())
		routed.URL.Path = to + object
		if encoded, ok := strings.CutPrefix(r.URL.RawPath, from); ok {
			routed.URL.RawPath = to + encoded
		}
		secondary.serve(w, routed)
		return true
	}
	return secondary
}

func TestIndexGoldenPublishedAtSchema(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("testdata", "index.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document any
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	const location = "https://example.test/index.schema.json"
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	if err := compiler.AddResource(location, document); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile(location)
	if err != nil {
		t.Fatal(err)
	}
	golden := readObjectGolden(t, "index")
	var index map[string]any
	if err := json.Unmarshal(golden, &index); err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(index); err != nil {
		t.Errorf("index schema rejected its golden example: %v", err)
	}
	for _, tc := range []struct {
		name      string
		timestamp string
		valid     bool
	}{
		{name: "utc", timestamp: "2027-01-05T10:00:00Z", valid: true},
		{name: "missing"},
		{name: "non_utc", timestamp: "2027-01-05T11:00:00+01:00"},
		{name: "invalid_date", timestamp: "2027-13-05T10:00:00Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var index map[string]any
			if err := json.Unmarshal(golden, &index); err != nil {
				t.Fatal(err)
			}
			entries, ok := index["entries"].([]any)
			if !ok || len(entries) == 0 {
				t.Fatal("index golden must contain at least one entry")
			}
			entry, ok := entries[0].(map[string]any)
			if !ok {
				t.Fatal("the first index golden entry must be an object")
			}
			if tc.timestamp == "" {
				delete(entry, "publishedAt")
			} else {
				entry["publishedAt"] = tc.timestamp
			}
			err := schema.Validate(index)
			if tc.valid {
				if err != nil {
					t.Fatalf("index schema rejected valid publishedAt %q: %v", tc.timestamp, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("index schema accepted publishedAt %q", tc.timestamp)
			}
			if !strings.Contains(err.Error(), "publishedAt") {
				t.Fatalf("index schema rejected the fixture for another reason: %v", err)
			}
		})
	}
}

// The schema checks the bytes WriteIndex stores for a retired entry that keeps its publication identity,
// so a Go field that stops writing run or commit as a string fails here. The numeric arms change one
// member of those bytes and show the schema refuses it.
func TestIndexSchemaTypesRetiredPublicationIdentity(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("testdata", "index.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document any
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	const location = "https://example.test/index.schema.json"
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	if err := compiler.AddResource(location, document); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile(location)
	if err != nil {
		t.Fatal(err)
	}
	const run, commit = "d63667f7-34fb-4249-a705-23ca11d93397", "0123456789abcdef0123456789abcdef01234567"
	fake, store := newObjectTestStore(t)
	retiredEntry := RetiredEntry{
		Generation: objectTestGeneration, RunSequence: 3, Run: run, Commit: commit,
		LeftAt: time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC),
	}
	if err := store.WriteIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, Index{Engine: objectTestEngine(), Retired: []RetiredEntry{retiredEntry}}, 0); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	written := fake.objects[objectTestIndexName()][fake.live[objectTestIndexName()]]
	fake.mu.Unlock()
	for _, tc := range []struct {
		name   string
		member string
		value  any
		valid  bool
	}{
		{name: "written", valid: true},
		{name: "numeric_run", member: "run", value: float64(7)},
		{name: "numeric_commit", member: "commit", value: float64(7)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var index map[string]any
			if err := json.Unmarshal(written, &index); err != nil {
				t.Fatalf("WriteIndex stored %q: %v", written, err)
			}
			retired, ok := index["retired"].([]any)
			if !ok || len(retired) != 1 {
				t.Fatalf("WriteIndex stored retired %v, want the one retired entry it was given", index["retired"])
			}
			entry, ok := retired[0].(map[string]any)
			if !ok {
				t.Fatalf("WriteIndex stored retired entry %v, want an object", retired[0])
			}
			if tc.member != "" {
				entry[tc.member] = tc.value
			}
			err := schema.Validate(index)
			if tc.valid {
				if err != nil {
					t.Fatalf("index schema rejected the index WriteIndex stored: %v", err)
				}
				if entry["run"] != run || entry["commit"] != commit {
					t.Fatalf("WriteIndex stored retired run %v and commit %v, want %q and %q", entry["run"], entry["commit"], run, commit)
				}
				return
			}
			if err == nil {
				t.Fatalf("index schema accepted retired %s %v", tc.member, tc.value)
			}
			if !strings.Contains(err.Error(), "/retired/0/"+tc.member) {
				t.Fatalf("index schema rejected the stored index for another reason: %v", err)
			}
		})
	}
}

func TestPublishGenerationStampsSuccessfulIndexWrite(t *testing.T) {
	fake, store := newObjectTestStore(t)
	sealed, entry := objectTestSealed(t)
	engine := objectTestEngine()
	entry.Created = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	indexName := objectTestIndexName()
	concurrent, err := json.Marshal(Index{
		Engine: engine, Entries: []Entry{}, Withdrawn: []string{}, Retired: []RetiredEntry{},
	})
	if err != nil {
		t.Fatal(err)
	}
	var conflictAt, acceptedAt time.Time
	seedEmptyObjectTestIndex(fake)
	attempts := 0
	fake.beforeUpload = func(name string) {
		if name != indexName {
			return
		}
		attempts++
		switch attempts {
		case 1:
			fake.putLocked(indexName, concurrent)
			conflictAt = time.Now()
		case 2:
			acceptedAt = time.Now()
		}
	}

	result, _, err := store.PublishGeneration(t.Context(), objectTestBucket, objectTestRepo, engine, entry, sealed)
	if err != nil || result != "ok" {
		t.Fatalf("PublishGeneration = %q, %v", result, err)
	}
	fake.mu.Lock()
	firstFailure, successfulWrite, writes := conflictAt, acceptedAt, attempts
	fake.mu.Unlock()
	if writes != 2 {
		t.Fatalf("index write attempts = %d, want one conflict and one successful retry", writes)
	}
	readPublished := func() publicationTimestampEntry {
		t.Helper()
		index, _, err := readStoreJSON[publicationTimestampIndex](t.Context(), store, objectTestBucket, indexName)
		if err != nil || len(index.Entries) != 1 || index.Entries[0].Generation != entry.Generation {
			t.Fatalf("expected one index entry for %s, got %+v, %v", entry.Generation, index.Entries, err)
		}
		return index.Entries[0]
	}
	published := readPublished()
	if published.PublishedAt == "" {
		t.Fatal("stored index entry is missing publishedAt")
	}
	stamp, err := time.Parse(time.RFC3339Nano, published.PublishedAt)
	if err != nil || !strings.HasSuffix(published.PublishedAt, "Z") {
		t.Fatalf("stored publishedAt = %q, want an RFC 3339 UTC timestamp", published.PublishedAt)
	}
	if stamp.Before(firstFailure) || stamp.After(successfulWrite) {
		t.Fatalf("publishedAt = %s, want a clock reading between the conflict at %s and the successful write at %s", stamp, firstFailure, successfulWrite)
	}
	if !published.Created.Equal(entry.Created) {
		t.Fatalf("stored created = %s, want original build time %s", published.Created, entry.Created)
	}
	if err := store.WithdrawFromExistingIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine, entry.Generation); err != nil {
		t.Fatal(err)
	}
	rewritten := readPublished()
	if !rewritten.Withdrawn || rewritten.PublishedAt != published.PublishedAt {
		t.Fatalf("withdrawal stored withdrawn = %t and publishedAt = %q, want true and %q", rewritten.Withdrawn, rewritten.PublishedAt, published.PublishedAt)
	}
}
