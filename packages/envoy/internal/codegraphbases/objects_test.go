package codegraphbases

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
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

	"cloud.google.com/go/storage"
	"google.golang.org/api/option"
)

const (
	objectTestBucket          = "example-bases"
	objectTestRepo            = "github.com/example/widget"
	objectTestRepositoryID    = 123456789
	objectTestPodUID          = "660f80d4-3795-42da-8831-93813afc462f"
	objectTestGeneration      = "00000000-0000-4000-8000-000000000001"
	objectTestOtherGeneration = "00000000-0000-4000-8000-000000000002"
	objectTestCommit          = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	objectTestTree            = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type storageTestRequest struct{ kind, name, generation string }

type objectTestServer struct {
	t               *testing.T
	mu              sync.Mutex
	live            map[string]int64
	objects         map[string]map[int64][]byte
	next            int64
	requests        []storageTestRequest
	handleRequest   func(http.ResponseWriter, *http.Request) bool
	beforeUpload    func(string)
	badCRC          string
	failUpload      string
	mediaGeneration map[string]int64
}

func newObjectTestStore(t *testing.T) (*objectTestServer, Store) {
	t.Helper()
	fake := &objectTestServer{t: t, live: make(map[string]int64), objects: make(map[string]map[int64][]byte), mediaGeneration: make(map[string]int64)}
	server := httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(server.Close)
	client, err := NewClient(t.Context(), option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return fake, Store{Client: client}
}

func useUnknownTestRegion(t *testing.T) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/computeMetadata/v1/instance/zone" {
			t.Errorf("unexpected metadata request %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Metadata-Flavor", "Google")
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	t.Setenv("GCE_METADATA_HOST", server.Listener.Addr().String())
}

func (f *objectTestServer) put(name string, raw []byte) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.putLocked(name, raw)
}

func (f *objectTestServer) putLocked(name string, raw []byte) int64 {
	f.next++
	if f.objects[name] == nil {
		f.objects[name] = make(map[int64][]byte)
	}
	f.objects[name][f.next] = raw
	f.live[name] = f.next
	return f.next
}

func (f *objectTestServer) putJSON(name string, value any) int64 {
	f.t.Helper()
	raw, err := jsonv2.Marshal(value, jsonv2.Deterministic(true))
	if err != nil {
		f.t.Fatal(err)
	}
	return f.put(name, raw)
}

func (f *objectTestServer) history() []storageTestRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]storageTestRequest(nil), f.requests...)
}

func (f *objectTestServer) serve(w http.ResponseWriter, r *http.Request) {
	if f.handleRequest != nil && f.handleRequest(w, r) {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.serveLocked(w, r)
}

func (f *objectTestServer) serveLocked(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	path := r.URL.EscapedPath()
	if r.Method == http.MethodGet {
		prefix := "/storage/v1/b/" + objectTestBucket + "/o/"
		encodedName, ok := strings.CutPrefix(path, prefix)
		if !ok {
			f.t.Errorf("unexpected storage GET %s", path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		name, err := url.PathUnescape(encodedName)
		if err != nil {
			f.t.Errorf("object name %s: %v", encodedName, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		kind := "attrs"
		if query.Get("alt") == "media" {
			kind = "media"
		}
		version := query.Get("generation")
		f.requests = append(f.requests, storageTestRequest{kind, name, version})
		generation := f.live[name]
		if version != "" {
			generation, err = strconv.ParseInt(version, 10, 64)
			if err != nil || generation <= 0 {
				f.t.Errorf("invalid requested object generation %q", version)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		raw, exists := f.objects[name][generation]
		if !exists {
			storageTestHTTPError(w, http.StatusNotFound, "No such object")
			return
		}
		if kind == "media" {
			if override := f.mediaGeneration[name]; override > 0 {
				generation = override
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
			w.Header().Set("X-Goog-Generation", strconv.FormatInt(generation, 10))
			_, _ = w.Write(raw)
			return
		}
		f.writeAttrs(w, name, generation, raw, false)
		return
	}
	if r.Method != http.MethodPost || path != "/upload/storage/v1/b/"+objectTestBucket+"/o" || query.Get("uploadType") != "multipart" {
		f.t.Errorf("unexpected storage request %s %s", r.Method, r.URL.RequestURI())
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	name, raw, err := storageTestUpload(r)
	if err != nil {
		f.t.Errorf("invalid multipart upload: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if queryName := query.Get("name"); queryName != "" {
		if name != "" && name != queryName {
			f.t.Errorf("conflicting object names %q and %q", name, queryName)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		name = queryName
	}
	match := query.Get("ifGenerationMatch")
	f.requests = append(f.requests, storageTestRequest{"upload", name, match})
	if f.beforeUpload != nil {
		f.beforeUpload(name)
	}
	if name == f.failUpload {
		storageTestHTTPError(w, http.StatusForbidden, "write refused")
		return
	}
	if match != "" && match != strconv.FormatInt(f.live[name], 10) {
		storageTestHTTPError(w, http.StatusPreconditionFailed, "generation changed")
		return
	}
	generation := f.putLocked(name, raw)
	f.writeAttrs(w, name, generation, raw, name == f.badCRC)
}

func storageTestCRC(raw []byte) string {
	var check [4]byte
	binary.BigEndian.PutUint32(check[:], crc32.Checksum(raw, crc32.MakeTable(crc32.Castagnoli)))
	return base64.StdEncoding.EncodeToString(check[:])
}

func storageTestUpload(r *http.Request) (string, []byte, error) {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return "", nil, err
	}
	parts := multipart.NewReader(r.Body, params["boundary"])
	attrs, err := parts.NextPart()
	if err != nil {
		return "", nil, err
	}
	var metadata struct {
		Name   string `json:"name"`
		CRC32C string `json:"crc32c"`
	}
	if err := json.NewDecoder(attrs).Decode(&metadata); err != nil {
		return "", nil, err
	}
	media, err := parts.NextPart()
	if err != nil {
		return "", nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(media, 1<<20))
	if err != nil {
		return "", nil, err
	}
	if metadata.CRC32C != storageTestCRC(raw) {
		return "", nil, errors.New("CRC32C mismatch")
	}
	return metadata.Name, raw, nil
}

func storageTestHTTPError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"error":{"code":%d,"message":%q}}`, status, message)
}

func (f *objectTestServer) writeAttrs(w http.ResponseWriter, name string, generation int64, raw []byte, wrongCRC bool) {
	crc := storageTestCRC(raw)
	if wrongCRC {
		crc = storageTestCRC(append([]byte("bad"), raw...))
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"bucket": objectTestBucket, "name": name, "generation": strconv.FormatInt(generation, 10),
		"size": strconv.Itoa(len(raw)), "crc32c": crc, "contentType": "application/octet-stream",
	})
}

func readObjectGolden(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name+".golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestCheckEntryReadsOnlyNamedObjectMetadata(t *testing.T) {
	for _, scenario := range []string{"older version", "missing version", "wrong length"} {
		t.Run(scenario, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			fixture := seedObjectTestGeneration(t, fake)
			fake.put(fixture.entry.Manifest.Object, []byte("newer manifest"))
			fake.put(fixture.entry.Database.Object, []byte("newer database"))
			if scenario == "missing version" {
				fixture.entry.Database.ObjectGeneration = 999
			}
			if scenario == "wrong length" {
				fixture.entry.Database.Size++
			}
			err := store.CheckEntry(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, fixture.engine.Hash, fixture.entry)
			if (err == nil) != (scenario == "older version") || (scenario == "missing version" && !errors.Is(err, storage.ErrObjectNotExist)) {
				t.Fatalf("CheckEntry: %v", err)
			}
			want := []storageTestRequest{
				{"attrs", fixture.entry.Manifest.Object, strconv.FormatInt(fixture.entry.Manifest.ObjectGeneration, 10)},
				{"attrs", fixture.entry.Database.Object, strconv.FormatInt(fixture.entry.Database.ObjectGeneration, 10)},
			}
			if got := fake.history(); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("Cloud Storage requests = %v, want %v", got, want)
			}
		})
	}
}

func TestCheckEntryRejectsInvalidRawDatabaseMetadata(t *testing.T) {
	for _, scenario := range []struct{ name, reason string }{
		{name: "valid"},
		{name: "zero size", reason: "invalid size for raw database"},
		{name: "malformed digest", reason: "invalid SHA-256 for raw database"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			fixture := seedObjectTestGeneration(t, fake)
			switch scenario.name {
			case "zero size":
				fixture.entry.Raw.Size = 0
			case "malformed digest":
				fixture.entry.Raw.SHA256 = "invalid"
			}
			err := store.CheckEntry(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, fixture.engine.Hash, fixture.entry)
			if scenario.reason == "" {
				if err != nil || len(fake.history()) != 2 {
					t.Fatalf("CheckEntry with valid raw database metadata = %v, requests %v", err, fake.history())
				}
			} else if !errors.Is(err, ErrObjectIntegrity) || !strings.Contains(err.Error(), scenario.reason) || len(fake.history()) != 0 {
				t.Fatalf("CheckEntry did not reject invalid raw database metadata before object requests: %v, requests %v", err, fake.history())
			}
		})
	}
}

func TestReadIndexAndRunResultUseV1Names(t *testing.T) {
	fake, store := newObjectTestStore(t)
	var wantIndex Index
	if err := json.Unmarshal(readObjectGolden(t, "index"), &wantIndex); err != nil {
		t.Fatal(err)
	}
	indexName := objectTestIndexName()
	wantGeneration := fake.put(indexName, readObjectGolden(t, "index"))
	index, generation, err := store.ReadIndex(context.Background(), objectTestBucket, objectTestRepo, objectTestRepositoryID, wantIndex.Engine.Hash)
	if err != nil || generation != wantGeneration || len(index.Entries) != 2 || len(index.Retired) != 1 {
		t.Fatalf("ReadIndex: index=%+v generation=%d err=%v", index, generation, err)
	}
	const job = "cgb-update-7f3a9c"
	readName := "runs/v1/" + objectTestRepo + "/repositories/123456789/" + wantIndex.Engine.Hash + "/" + job + "/" + objectTestPodUID + ".json"
	_, err = store.ReadRunResult(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, wantIndex.Engine.Hash, job, objectTestPodUID)
	if !errors.Is(err, storage.ErrObjectNotExist) {
		t.Fatalf("missing run result: %v", err)
	}
	fake.put(readName, readObjectGolden(t, "run-result"))
	result, err := store.ReadRunResult(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, wantIndex.Engine.Hash, job, objectTestPodUID)
	if err != nil || result.Job != job || result.PodUID != objectTestPodUID || result.Generation != "0b6f4c1e-2d0a-4f7e-9a51-3c8e7d2b9f10" ||
		result.Outcome != "" || result.Buckets["us-west1"].Result != "ok" || result.Parent == nil || len(result.Phases) != 1 {
		t.Fatalf("ReadRunResult: %+v, %v", result, err)
	}
}

func TestReadIndexDistinguishesLostResponseFromAbsentObject(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		t.Run(strconv.FormatBool(interrupted), func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			body := readObjectGolden(t, "index")
			const generation = "17"
			first, retried := make(chan struct{}, 1), make(chan string, 1)
			if interrupted {
				fake.handleRequest = func(w http.ResponseWriter, req *http.Request) bool {
					query := req.URL.Query()
					if req.Method != http.MethodGet || query.Get("alt") != "media" ||
						!strings.HasSuffix(req.URL.Path, "/o/"+objectTestIndexName()) {
						return false
					}
					if query.Get("generation") == "" {
						w.Header().Set("X-Goog-Generation", generation)
						w.Header().Set("Content-Length", strconv.Itoa(len(body)))
						_, _ = w.Write(body[:len(body)/2])
						http.NewResponseController(w).Flush()
						first <- struct{}{}
						return true
					}
					retried <- query.Get("generation") + ":" + req.Header.Get("Range")
					storageTestHTTPError(w, http.StatusNotFound, "interrupted index version unavailable")
					return true
				}
			}
			_, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash)
			if !interrupted {
				if !errors.Is(err, storage.ErrObjectNotExist) || errors.Is(err, ErrObjectIntegrity) {
					t.Errorf("first-open 404 = %v, want object absence without an integrity error", err)
				}
				return
			}
			select {
			case <-first:
			default:
				t.Fatal("fixture did not serve the initial partial response")
			}
			select {
			case got := <-retried:
				if !strings.HasPrefix(got, generation+":bytes=") {
					t.Fatalf("index retry = %q, want a range at version %s", got, generation)
				}
			default:
				t.Fatal("fixture did not see the pinned range retry")
			}
			if !errors.Is(err, ErrObjectIntegrity) || errors.Is(err, storage.ErrObjectNotExist) || !strings.Contains(err.Error(), "interrupted index version unavailable") {
				t.Errorf("interrupted pinned read = %v, want an integrity error without object absence", err)
			}
		})
	}
}

func TestReadIndexRequiresCanonicalChainFields(t *testing.T) {
	fake, store := newObjectTestStore(t)
	canonical := string(readObjectGolden(t, "index"))
	for _, tc := range []struct{ name, member, replacement string }{
		{"listed entries", `"entries":`, `"Entries":`},
		{"entry generation", `"generation": "` + objectTestGeneration + `"`, `"Generation": "` + objectTestGeneration + `"`},
		{"withdrawal list", `"withdrawn": [`, `"Withdrawn": [`},
		{"retirement list", `"retired":`, `"Retired":`},
		{"retirement generation", `"retired": [{"generation":`, `"retired": [{"Generation":`},
		{"run sequence", `"runSequence": 2`, `"RunSequence": 2`},
		{"entry withdrawal", `"withdrawn": true`, `"Withdrawn": true`},
		{"missing engine settings", `"settings":`, `"Settings":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.Replace(canonical, tc.member, tc.replacement, 1)
			if body == canonical {
				t.Fatal("control did not alter the canonical index")
			}
			fake.put(objectTestIndexName(), []byte(body))
			_, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash)
			if !errors.Is(err, ErrObjectIntegrity) {
				t.Fatalf("ReadIndex returned %v, want an integrity error", err)
			}
		})
	}
	fake.put(objectTestIndexName(), []byte(canonical))
	index, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash)
	if err != nil || len(index.Entries) != 2 || len(index.Retired) != 1 || !index.Entries[0].Withdrawn {
		t.Fatalf("ReadIndex on the canonical chain = %+v, %v", index, err)
	}
}

func TestAdministrativeIndexRefusesMalformedGeneration(t *testing.T) {
	fake, store := newObjectTestStore(t)
	canonical := string(readObjectGolden(t, "index"))
	for _, generation := range []string{`"../outside-staging"`, `null`, `123`} {
		t.Run(generation, func(t *testing.T) {
			body := strings.Replace(canonical, `"generation": "`+objectTestOtherGeneration+`"`, `"generation": `+generation, 1)
			if body == canonical {
				t.Fatal("fixture did not change")
			}
			fake.put(objectTestIndexName(), []byte(body))
			_, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash)
			if !errors.Is(err, ErrObjectIntegrity) {
				t.Errorf("administrative read = %v, want an integrity error", err)
			}
			start := len(fake.history())
			if err := store.WithdrawFromExistingIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngine(), objectTestGeneration); err == nil {
				t.Error("withdrawal rewrote an index with a malformed generation")
			}
			for _, request := range fake.history()[start:] {
				if request.kind == "upload" {
					t.Errorf("administrative edit attempted to rewrite an invalid index: %+v", request)
				}
			}
		})
	}
	var index Index
	if err := json.Unmarshal([]byte(canonical), &index); err != nil {
		t.Fatal(err)
	}
	start := len(fake.history())
	index.Entries[0].Generation = "../outside-staging"
	if err := store.WriteIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, index, 0); !errors.Is(err, ErrObjectIntegrity) {
		t.Errorf("write with malformed generation = %v, want an integrity error", err)
	}
	index.Entries[0].Generation = objectTestGeneration
	index.Retired[0].Generation = ""
	if err := store.WriteIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, index, 0); !errors.Is(err, ErrObjectIntegrity) {
		t.Errorf("write with malformed retirement = %v, want an integrity error", err)
	}
	if requests := fake.history()[start:]; len(requests) != 0 {
		t.Errorf("malformed write reached Storage: %v", requests)
	}
}

func TestAdministrativeIndexRequiresMatchingObjectNames(t *testing.T) {
	const unlisted = "00000000-0000-4000-8000-000000000099"
	for _, tc := range []struct {
		name   string
		damage func(*Index)
	}{
		{"substituted generation", func(index *Index) { index.Entries[1].Generation = unlisted }},
		{"manifest from sibling", func(index *Index) { index.Entries[1].Manifest = index.Entries[0].Manifest }},
		{"database from sibling", func(index *Index) { index.Entries[1].Database = index.Entries[0].Database }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			var index Index
			canonical := readObjectGolden(t, "index")
			if err := json.Unmarshal(canonical, &index); err != nil {
				t.Fatal(err)
			}
			fake.put(objectTestIndexName(), canonical)
			if _, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, index.Engine.Hash); err != nil {
				t.Fatalf("canonical index was refused: %v", err)
			}
			tc.damage(&index)
			fake.putJSON(objectTestIndexName(), index)
			if _, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, index.Engine.Hash); !errors.Is(err, ErrObjectIntegrity) {
				t.Errorf("administrative read returned %v, want an integrity error", err)
			}
			start := len(fake.history())
			if err := store.WithdrawFromExistingIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, index.Engine, unlisted); !errors.Is(err, ErrObjectIntegrity) {
				t.Errorf("withdrawal returned %v, want an integrity error", err)
			}
			for _, request := range fake.history()[start:] {
				if request.kind == "upload" {
					t.Errorf("administrative edit attempted to rewrite an invalid index: %+v", request)
				}
			}
			start = len(fake.history())
			if err := store.WriteIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, index, 0); !errors.Is(err, ErrObjectIntegrity) {
				t.Errorf("direct write returned %v, want an integrity error", err)
			}
			if requests := fake.history()[start:]; len(requests) != 0 {
				t.Errorf("malformed write reached Storage: %v", requests)
			}
		})
	}
}

func TestPublishSourcesRejectsMissingCanonicalRevision(t *testing.T) {
	fake, store := newObjectTestStore(t)
	for _, body := range []string{`{"Revision":10,"sources":[]}`, `{"revision":null,"sources":[]}`, `{"sources":[]}`} {
		t.Run(body, func(t *testing.T) {
			fake.put(SourcesObjectName, []byte(body))
			start := len(fake.history())
			changed, err := store.PublishSources(t.Context(), objectTestBucket, Sources{Revision: 9, Sources: []Source{}})
			if err == nil || changed {
				t.Errorf("PublishSources = %t, %v, want an invalid revision error", changed, err)
			}
			for _, request := range fake.history()[start:] {
				if request.kind == "upload" {
					t.Errorf("malformed source list triggered a revision overwrite: %+v", request)
				}
			}
		})
	}
	fake.put(SourcesObjectName, []byte(`{"revision":0,"sources":[]}`))
	list, _, err := store.ReadSources(t.Context(), objectTestBucket)
	if err != nil || list.Revision != 0 || list.Sources == nil {
		t.Fatalf("ReadSources on a legitimate empty revision = %+v, %v", list, err)
	}
}

func TestRunResultFetchProbeRecordsWholeJobFailure(t *testing.T) {
	fake, store := newObjectTestStore(t)
	const job = "cgb-probe-example"
	if err := store.WriteRunResult(t.Context(), objectTestBucket, objectTestRepo, objectTestEngineHash, RunResult{
		RepositoryID: objectTestRepositoryID, Job: job, Attempt: 1, PodUID: objectTestPodUID,
		Generation: objectTestGeneration, Outcome: "source", Reason: "checkout failed",
	}); err != nil {
		t.Fatal(err)
	}
	got, err := store.ReadRunResult(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash, job, objectTestPodUID)
	if err != nil || got.Outcome != "source" || got.Reason != "checkout failed" || got.Parent != nil || got.Buckets == nil {
		t.Fatalf("ReadRunResult = %+v, %v", got, err)
	}
	name := "runs/v1/" + objectTestRepo + "/repositories/123456789/" + objectTestEngineHash + "/" + job + "/" + objectTestPodUID + ".json"
	want := []storageTestRequest{{"upload", name, "0"}, {"media", name, ""}}
	if got := fake.history(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("Cloud Storage requests = %v, want %v", got, want)
	}
	if _, err := RunResultObjectName(objectTestRepo, objectTestRepositoryID, "fetch-probe", job, objectTestPodUID); err == nil {
		t.Fatal("fetch-probe was accepted in place of the test chain engine hash")
	}
}

func TestSourcesDistinguishesMalformedObjectResponseFromInitial404(t *testing.T) {
	for _, state := range []string{"initial 404", "size limit", "oversized", "omitted generation"} {
		t.Run(state, func(t *testing.T) {
			useUnknownTestRegion(t)
			const mirrorBucket = "example-bases-mirror"
			fake, objects := newObjectTestStore(t)
			mirror := publicationTimestampBucket(t, fake, mirrorBucket)
			putConsumerAuditSources(mirror, 1, objectTestRepositoryID)
			primary := `{"revision":9,"sources":[{"repo":"github.com/example/widget","repositoryId":123456789,"defaultBranch":"main"}]}`
			switch state {
			case "size limit":
				fake.put(SourcesObjectName, []byte(primary+strings.Repeat(" ", maxObjectJSON-len(primary))))
			case "oversized":
				fake.put(SourcesObjectName, []byte(primary+strings.Repeat(" ", maxObjectJSON+1-len(primary))))
			}
			var omittedSent bool
			route := fake.handleRequest
			fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
				if route(w, r) {
					return true
				}
				if state == "omitted generation" && r.URL.Path == "/storage/v1/b/"+objectTestBucket+"/o/"+SourcesObjectName {
					w.Header().Set("Content-Length", strconv.Itoa(len(primary)))
					_, _ = w.Write([]byte(primary))
					return true
				}
				return false
			}
			if state == "omitted generation" {
				_, _, err := objects.ReadSources(t.Context(), objectTestBucket)
				omittedSent = err != nil && strings.Contains(err.Error(), "omitted the object generation")
			}
			c := Consumer{Objects: objects, Buckets: BucketPair{"fixture-a": objectTestBucket, "fixture-b": mirrorBucket}}
			got, err := c.Sources(t.Context(), true)
			if state != "omitted generation" && !consumerAuditReadMedia(fake, SourcesObjectName) || state == "omitted generation" && !omittedSent {
				t.Fatal("missing exact malformed-source response control")
			}
			switch state {
			case "size limit":
				if err != nil || got.Revision != 9 {
					t.Errorf("exact maximum source object did not retain authority: %+v, %v", got, err)
				}
			case "initial 404":
				if err != nil || got.Revision != 1 {
					t.Errorf("true absent source object did not use mirror: %+v, %v", got, err)
				}
			default:
				if !errors.Is(err, ErrObjectIntegrity) || got.Sources != nil {
					t.Errorf("malformed primary response disappeared behind a healthy mirror: %+v, %v", got, err)
				}
			}
		})
	}
}

func TestCandidateIndexWithholdsInvalidRawMetadata(t *testing.T) {
	for _, zeroSize := range []bool{false, true} {
		t.Run(fmt.Sprintf("zero_size=%t", zeroSize), func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			fixture := seedObjectTestGeneration(t, fake)
			if zeroSize {
				fixture.entry.Raw.Size = 0
			}
			prepareFixtureIndex(t, fake, fixture, fixture.entry)
			index, complete, err := store.readCandidateIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, fixture.engine.Hash)
			if err != nil {
				t.Fatal(err)
			}
			if zeroSize {
				if complete || len(index.Entries) != 0 {
					t.Errorf("invalid raw metadata scored a complete candidate index: complete=%t, rows=%d", complete, len(index.Entries))
				}
			} else if !complete || len(index.Entries) != 1 {
				t.Errorf("valid raw metadata rejected: complete=%t, rows=%d", complete, len(index.Entries))
			}
		})
	}
}

func TestIndexRewriteKeepsRetiredPublicationIdentity(t *testing.T) {
	const run = "d63667f7-34fb-4249-a705-23ca11d93397"
	const commit = "0123456789abcdef0123456789abcdef01234567"
	const legacyTail = `"leftAt": "2027-01-05T10:00:00Z"}]`
	canonical := string(readObjectGolden(t, "index"))
	identified := strings.Replace(canonical, legacyTail, fmt.Sprintf(`"leftAt": "2027-01-05T10:00:00Z", "run": %q, "commit": %q}]`, run, commit), 1)
	if identified == canonical {
		t.Fatal("fixture did not add a publication identity to the retired entry")
	}
	type wireRetirement struct {
		Generation string  `json:"generation"`
		Run        *string `json:"run"`
		Commit     *string `json:"commit"`
	}
	for _, tc := range []struct {
		name       string
		body       string
		identified bool
	}{
		{name: "identified", body: identified, identified: true},
		{name: "legacy", body: canonical},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			name := objectTestIndexName()
			fake.put(name, []byte(tc.body))
			if _, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash); err != nil {
				t.Fatalf("administrative read refused the retired entry: %v", err)
			}
			if _, err := store.ReadParentCandidates(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash); err != nil {
				t.Fatalf("parent read refused the retired entry: %v", err)
			}
			const withdrawn = "00000000-0000-4000-8000-000000000009"
			if err := store.WithdrawFromExistingIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngine(), withdrawn); err != nil {
				t.Fatalf("administrative rewrite: %v", err)
			}
			fake.mu.Lock()
			body := fake.objects[name][fake.live[name]]
			fake.mu.Unlock()
			var stored struct {
				Withdrawn []string         `json:"withdrawn"`
				Retired   []wireRetirement `json:"retired"`
			}
			if err := json.Unmarshal(body, &stored); err != nil {
				t.Fatalf("decode rewritten index: %v", err)
			}
			if !slices.Contains(stored.Withdrawn, withdrawn) || len(stored.Retired) != 1 {
				t.Fatalf("fixture did not rewrite the index with its one retired entry: %s", body)
			}
			got := stored.Retired[0]
			if tc.identified && (got.Run == nil || *got.Run != run || got.Commit == nil || *got.Commit != commit) {
				t.Fatalf("rewrite dropped the retired publication identity: %s", body)
			}
			if !tc.identified && (got.Run != nil || got.Commit != nil) {
				t.Fatalf("rewrite added members to a legacy retired entry: %s", body)
			}
		})
	}
	for member, value := range map[string]string{"run": run, "commit": commit} {
		alias := strings.ToUpper(member[:1]) + member[1:]
		t.Run("alias_"+alias, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			body := strings.Replace(identified, fmt.Sprintf("%q: %q", member, value), fmt.Sprintf("%q: %q", alias, value), 1)
			if body == identified {
				t.Fatal("fixture did not alter the retired member")
			}
			fake.put(objectTestIndexName(), []byte(body))
			if _, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash); !errors.Is(err, ErrObjectIntegrity) {
				t.Fatalf("administrative read accepted retired %q spelled %q: %v", member, alias, err)
			}
		})
	}
}

func TestReadParentCandidatesReportsSkippedEntries(t *testing.T) {
	canonical := string(readObjectGolden(t, "index"))
	damaged := strings.Replace(canonical, `"raw": {"size": 1048576000,`, `"raw": {"size": 0,`, 1)
	if damaged == canonical {
		t.Fatal("fixture did not damage the listed entry")
	}
	for _, tc := range []struct {
		name      string
		body      string
		want      []string
		integrity bool
	}{
		{name: "complete", body: canonical, want: []string{objectTestGeneration, objectTestOtherGeneration}},
		{name: "skipped_entry", body: damaged, want: []string{objectTestGeneration}, integrity: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			fake.put(objectTestIndexName(), []byte(tc.body))
			index, err := store.ReadParentCandidates(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash)
			var got []string
			for _, entry := range index.Entries {
				got = append(got, entry.Generation)
			}
			if !slices.Equal(got, tc.want) || errors.Is(err, ErrObjectIntegrity) != tc.integrity || (!tc.integrity && err != nil) {
				t.Fatalf("ReadParentCandidates = %v, %v; want %v and an integrity error %t", got, err, tc.want, tc.integrity)
			}
		})
	}
}
