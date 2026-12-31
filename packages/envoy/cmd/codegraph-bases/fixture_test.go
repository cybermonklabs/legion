package main

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
)

const (
	fixtureWest    = "example-bases-test"
	fixtureCentral = "example-bases-test-central"
)

func TestGuardedCommandsPublishFetchAndWithdrawGeneration(t *testing.T) {
	const repo = "github.com/example/widget"
	const repositoryID = 123456789
	const generation = "00000000-0000-4000-8000-000000000001"
	const release = "v1.6.7-fork.1"
	const database = "fixture database bytes"
	engine := json.RawMessage(`{"cli":"1.6.7","settings":{"CODEGRAPH_PARSE_TIMEOUT_MS":1000,"CODEGRAPH_VALUE_REFS":true}}`)
	hash, err := codegraphbases.ManifestEngineHash(engine)
	if err != nil {
		t.Fatal(err)
	}
	settings := map[string]string{"CODEGRAPH_PARSE_TIMEOUT_MS": "1000", "CODEGRAPH_VALUE_REFS": "1"}
	engineRow := codegraphbases.Engine{Hash: hash, Release: release, Settings: settings}
	manifest := codegraphbases.Manifest{Repo: repo, RepositoryID: repositoryID, Generation: generation, Engine: engine,
		Commit: strings.Repeat("a", 40), Tree: strings.Repeat("b", 40)}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	manifestBytes = append(manifestBytes, '\n')

	engineStore := t.TempDir()
	sealed := filepath.Join(engineStore, repo, "bases", generation)
	if err := os.MkdirAll(sealed, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path string, body []byte) {
		t.Helper()
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(sealed, "manifest.json"), manifestBytes)
	write(filepath.Join(sealed, "codegraph.db"), []byte(database))
	row, err := json.Marshal(engineRow)
	if err != nil {
		t.Fatal(err)
	}
	rowFile := filepath.Join(engineStore, "engine-row.json")
	write(rowFile, append(row, '\n'))
	listFile := filepath.Join(engineStore, "sources.json")
	write(listFile, []byte(`{"revision":2,"sources":[{"repo":"github.com/example/widget","repositoryId":123456789,"defaultBranch":"main"}],"test":true}`))

	fake := newCommandStorage(t)
	command := fake.run
	const enginePrefix = "v1/github.com/example/widget/repositories/123456789/engines/"
	indexName := enginePrefix + hash + "/index.json"
	seed := []string{"--repo", repo, "--engine-store", engineStore, "--generation", generation}
	wrongRowFile := filepath.Join(engineStore, "wrong-engine-row.json")
	write(wrongRowFile, bytes.Replace(row, []byte(hash), []byte(strings.Repeat("f", 64)), 1))
	productionRow, err := json.Marshal(struct {
		codegraphbases.Engine
		Test bool `json:"test"`
	}{Engine: engineRow, Test: false})
	if err != nil {
		t.Fatal(err)
	}
	productionRowFile := filepath.Join(engineStore, "production-engine-row.json")
	write(productionRowFile, productionRow)
	nullSettingFile := filepath.Join(engineStore, "null-setting-engine-row.json")
	write(nullSettingFile, bytes.Replace(row, []byte(`"CODEGRAPH_VALUE_REFS":"1"`), []byte(`"CODEGRAPH_VALUE_REFS":null`), 1))
	trailingRowFile := filepath.Join(engineStore, "trailing-engine-row.json")
	write(trailingRowFile, append(row, []byte("\n{}")...))
	for _, refusal := range []struct {
		name string
		args []string
		want string
	}{
		{"missing_engine_row", seed, "requires --engine-row"},
		{"mismatched_hash", append(seed, "--engine-row", wrongRowFile), "does not match sealed generation engine"},
		{"production_row", append(seed, "--engine-row", productionRowFile), `unknown object member name "test"`},
		{"null_setting", append(seed, "--engine-row", nullSettingFile), `setting "CODEGRAPH_VALUE_REFS" must be a string`},
		{"source_list_as_engine_row", append(seed, "--engine-row", listFile), `unknown object member name "revision"`},
		{"trailing_value", append(seed, "--engine-row", trailingRowFile), "after top-level value"},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			fake.mu.Lock()
			before := fake.writes
			fake.mu.Unlock()
			output, err := command(t, "publish", refusal.args...)
			fake.mu.Lock()
			writes := fake.writes - before
			fake.mu.Unlock()
			if err == nil || !strings.Contains(err.Error(), refusal.want) || writes != 0 {
				t.Fatalf("publication returned %v and attempted %d writes, want %q and zero writes\n%s",
					err, writes, refusal.want, output)
			}
		})
	}
	published, err := command(t, "publish", append(seed, "--engine-row", rowFile)...)
	if err != nil {
		t.Fatalf("publish sealed generation: %v\n%s", err, published)
	}
	var publication codegraphbases.FixturePublication
	if err := json.Unmarshal([]byte(published), &publication); err != nil || publication.Generation != generation ||
		!maps.Equal(publication.Buckets, map[string]string{"us-west1": "ok", "us-central1": "ok"}) {
		t.Fatalf("unexpected publication %s: %v", published, err)
	}
	for _, bucket := range []string{fixtureWest, fixtureCentral} {
		var index codegraphbases.Index
		fake.read(t, bucket, indexName, &index)
		if index.Engine.Hash != hash || index.Engine.Release != release || !maps.Equal(index.Engine.Settings, settings) ||
			len(index.Entries) != 1 || index.Entries[0].Generation != generation ||
			index.Entries[0].RepositoryID != repositoryID || index.Entries[0].Withdrawn {
			t.Fatalf("unexpected index in %s: %+v", bucket, index)
		}
		generationPrefix := enginePrefix + hash + "/generations/" + generation + "/"
		entry := index.Entries[0]
		if entry.Manifest.Object != generationPrefix+"manifest.json" || entry.Database.Object != generationPrefix+"codegraph.db.zst" {
			t.Fatalf("%s published manifest %q and database %q outside %s", bucket, entry.Manifest.Object, entry.Database.Object, generationPrefix)
		}
	}
	t.Run("rejects_parent_component_before_reading_engine_row", func(t *testing.T) {
		if err := os.Mkdir(filepath.Join(engineStore, "hop"), 0700); err != nil {
			t.Fatal(err)
		}
		rawStore := engineStore + "/hop/.."
		rowPath := filepath.Join(engineStore, "observed-engine-row.json")
		const sentinel = "observedEngineRowBeforeParentCheck"
		if err := os.WriteFile(rowPath, []byte(`{"`+sentinel+`":true}`), 0600); err != nil {
			t.Fatal(err)
		}

		var mu sync.Mutex
		var operations []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			operations = append(operations, r.Method+" "+r.URL.RequestURI())
			mu.Unlock()
			fake.serve(w, r)
		}))
		t.Cleanup(server.Close)
		t.Setenv("STORAGE_EMULATOR_HOST", server.URL)

		args := fixtureCommandArgs("publish", "--repo", repo, "--engine-store", rawStore, "--generation", generation, "--engine-row", rowPath)
		var out bytes.Buffer
		err := run(t.Context(), args, &out, io.Discard)
		mu.Lock()
		defer mu.Unlock()
		want := fmt.Sprintf("engine store %q contains a parent component", rawStore)
		if !errors.Is(err, codegraphbases.ErrObjectIntegrity) || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), sentinel) || len(operations) != 0 {
			t.Fatalf("publish returned %v with Storage requests %q, want %q before reading the engine row or contacting Storage\n%s",
				err, operations, want, out.String())
		}
		t.Logf("publish refused the raw engine-store path with zero Storage requests: %v", err)
	})
	if output, err := command(t, "publish", "--list", listFile); err != nil {
		t.Fatalf("publish source list: %v\n%s", err, output)
	}
	for _, bucket := range []string{fixtureWest, fixtureCentral} {
		var stored map[string]json.RawMessage
		fake.read(t, bucket, "v1/sources.json", &stored)
		if _, ok := stored["test"]; ok {
			t.Fatalf("stored list in %s includes the input-only test flag", bucket)
		}
		var list codegraphbases.Sources
		fake.read(t, bucket, "v1/sources.json", &list)
		if list.Revision != 2 || len(list.Sources) != 1 ||
			list.Sources[0] != (codegraphbases.Source{Repo: repo, RepositoryID: repositoryID, DefaultBranch: "main"}) {
			t.Fatalf("unexpected list in %s: %+v", bucket, list)
		}
	}
	fetch := func(root string) (string, error) {
		return command(t, "fetch", "--repo", repo, "--engine", hash, "--generation", generation, "--store", root)
	}
	root := t.TempDir()
	fetched, err := fetch(root)
	if err != nil {
		t.Fatalf("fetch sealed generation: %v\n%s", err, fetched)
	}
	var prepared codegraphbases.Prepared
	if err := json.Unmarshal([]byte(fetched), &prepared); err != nil || prepared.Generation != generation || prepared.Store != filepath.Join(root, hash) {
		t.Fatalf("unexpected fetch result %s: %v", fetched, err)
	}
	for file, want := range map[string][]byte{"manifest.json": manifestBytes, "codegraph.db": []byte(database)} {
		got, err := os.ReadFile(filepath.Join(root, hash, repo, "bases", generation, file))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("installed %s: got %q, %v, want %q", file, got, err, want)
		}
	}
	if out, err := command(t, "publish", "--repo", repo, "--engine", hash, "--withdraw", generation); err != nil {
		t.Fatalf("withdraw generation: %v\n%s", err, out)
	}
	for _, bucket := range []string{fixtureWest, fixtureCentral} {
		var index codegraphbases.Index
		fake.read(t, bucket, indexName, &index)
		if len(index.Entries) != 1 || !codegraphbases.EntryWithdrawn(index, index.Entries[0]) {
			t.Fatalf("withdrawal missing from %s: %+v", bucket, index)
		}
	}
	blocked := t.TempDir()
	if out, err := fetch(blocked); err == nil || !strings.Contains(err.Error(), "withdrawn") {
		t.Fatalf("fetch of withdrawn generation returned %v and %q", err, out)
	}
	for _, dir := range []string{"bases", "staging"} {
		if _, err := os.Stat(filepath.Join(blocked, hash, repo, dir)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("fetch of withdrawn generation left %s: %v", dir, err)
		}
	}
	// Ruling 104: a west index lost after the fixture seeded west stays lost. The next fixture refuses
	// west as UNKNOWN and writes nothing there, and it still publishes into central.
	t.Run("refuses_bucket_whose_index_was_lost_beside_a_seed_receipt", func(t *testing.T) {
		next := manifest
		next.Generation, next.Commit = "00000000-0000-4000-8000-000000000002", strings.Repeat("c", 40)
		nextBytes, err := json.MarshalIndent(next, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		nextSealed := filepath.Join(engineStore, repo, "bases", next.Generation)
		if err := os.MkdirAll(nextSealed, 0700); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string][]byte{"manifest.json": append(nextBytes, '\n'), "codegraph.db": []byte(database)} {
			if err := os.WriteFile(filepath.Join(nextSealed, name), body, 0600); err != nil {
				t.Fatal(err)
			}
		}
		westObjects := func() map[string]string {
			fake.mu.Lock()
			defer fake.mu.Unlock()
			versions := make(map[string]string)
			for key, object := range fake.objects {
				if name, ok := strings.CutPrefix(key, fixtureWest+"/"); ok {
					versions[name] = object.version
				}
			}
			return versions
		}
		fake.mu.Lock()
		delete(fake.objects, fixtureWest+"/"+indexName)
		fake.mu.Unlock()
		before := westObjects()
		output, err := command(t, "publish", "--repo", repo, "--engine-store", engineStore, "--generation", next.Generation)
		var publication codegraphbases.FixturePublication
		if err == nil || !strings.Contains(err.Error(), "UNKNOWN") || !strings.Contains(err.Error(), fixtureWest) ||
			strings.Contains(err.Error(), fixtureCentral) || strings.Contains(err.Error(), repo) ||
			json.Unmarshal([]byte(output), &publication) != nil ||
			publication.Buckets["us-west1"] == "ok" || publication.Buckets["us-central1"] != "ok" {
			t.Fatalf("publication after the west index was lost = %v\n%s\nwant an UNKNOWN refusal naming %s alone, not %s, and ok in us-central1",
				err, output, fixtureWest, repo)
		}
		if after := westObjects(); !maps.Equal(after, before) {
			t.Fatalf("refused publication changed %s objects from %v to %v", fixtureWest, before, after)
		}
		var central codegraphbases.Index
		fake.read(t, fixtureCentral, indexName, &central)
		if len(central.Entries) != 2 || central.Entries[1].Generation != next.Generation {
			t.Fatalf("central index after the publication = %+v, want %s appended", central.Entries, next.Generation)
		}
	})
}

func TestPublishListRejectsUnmarkedFixtures(t *testing.T) {
	for _, test := range []struct{ name, file, want string }{
		{"production_list", "scheduler-production-list.json", `unknown object member name "test"`},
		{"production_list_export", "published-production-list.json", `requires "test": true`},
		{"missing_list_test_flag", "unmarked-fixture-list.json", `requires "test": true`},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := newCommandStorage(t)
			output, err := fake.run(t, "publish", "--list", filepath.Join("testdata", test.file))
			fake.mu.Lock()
			writes := fake.writes
			fake.mu.Unlock()
			if err == nil || !strings.Contains(err.Error(), test.want) || writes != 0 {
				t.Fatalf("publication returned %v and attempted %d writes, want %q and zero writes\n%s",
					err, writes, test.want, output)
			}
		})
	}
}

func TestPublishListRejectsAmbiguousTestAuthorization(t *testing.T) {
	for _, test := range []struct{ name, body, westMarker string }{
		{name: "case_variant", body: `{"revision":8,"sources":[],"Test":true}`},
		{name: "case_variant_overrides_false", body: `{"revision":8,"sources":[],"test":false,"TEST":true}`},
		{name: "duplicate_overrides_false", body: `{"revision":8,"sources":[],"test":false,"test":true}`},
		{name: "ambiguous_bucket_marker", body: `{"revision":8,"sources":[],"test":true}`, westMarker: `{"role":"production","role":"test"}`},
		{name: "missing_sources", body: `{"revision":8,"test":true}`},
		{name: "null_sources", body: `{"revision":8,"sources":null,"test":true}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := newCommandStorage(t)
			path := filepath.Join(t.TempDir(), "list.json")
			canonical := `{"revision":7,"sources":[{"repo":"github.com/example/widget","repositoryId":123456789,"defaultBranch":"main"}],"test":true}`
			if err := os.WriteFile(path, []byte(canonical), 0600); err != nil {
				t.Fatal(err)
			}
			if out, err := fake.run(t, "publish", "--list", path); err != nil {
				t.Fatalf("publish canonical list: %v\n%s", err, out)
			}
			if err := os.WriteFile(path, []byte(test.body), 0600); err != nil {
				t.Fatal(err)
			}
			fake.mu.Lock()
			fake.westMarker = test.westMarker
			before := fake.writes
			fake.mu.Unlock()
			if out, err := fake.run(t, "publish", "--list", path); err == nil {
				t.Errorf("published with invalid fixture authorization: %s", out)
			}
			fake.mu.Lock()
			writes := fake.writes - before
			fake.mu.Unlock()
			if writes != 0 {
				t.Errorf("invalid fixture authorization attempted %d writes", writes)
			}
			for _, bucket := range []string{fixtureWest, fixtureCentral} {
				var got codegraphbases.Sources
				fake.read(t, bucket, codegraphbases.SourcesObjectName, &got)
				if got.Revision != 7 || len(got.Sources) != 1 {
					t.Errorf("list in %s changed to %+v", bucket, got)
				}
			}
		})
	}
}

type commandObject struct {
	version string
	body    []byte
}

type commandStorage struct {
	mu         sync.Mutex
	markers    map[string]bool
	westMarker string
	objects    map[string]commandObject
	next       int
	writes     int
}

func newCommandStorage(t *testing.T) *commandStorage {
	t.Helper()
	fake := &commandStorage{markers: make(map[string]bool), objects: make(map[string]commandObject)}
	server := httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(server.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	t.Setenv("GCE_METADATA_HOST", server.Listener.Addr().String())
	return fake
}

func fixtureCommandArgs(name string, args ...string) []string {
	const pair = "us-west1=" + fixtureWest + ",us-central1=" + fixtureCentral
	command := []string{name, "--test", "--buckets", pair, "--test-buckets", pair, "--production-buckets", "w=example-bases-prod,c=example-bases-prod-central"}
	return append(command, args...)
}

func (f *commandStorage) run(t *testing.T, name string, args ...string) (string, error) {
	t.Helper()
	f.mu.Lock()
	clear(f.markers)
	f.mu.Unlock()
	var out bytes.Buffer
	err := run(t.Context(), fixtureCommandArgs(name, args...), &out, io.Discard)
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.markers[fixtureWest] || !f.markers[fixtureCentral] {
		t.Fatalf("%s %v did not check both bucket markers: %v", name, args, err)
	}
	return out.String(), err
}

func (f *commandStorage) read(t *testing.T, bucket, name string, value any) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := json.Unmarshal(f.objects[bucket+"/"+name].body, value); err != nil {
		t.Fatalf("read %s/%s: %v", bucket, name, err)
	}
}

func (f *commandStorage) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method != http.MethodGet {
		f.writes++
	}
	path := strings.TrimPrefix(r.URL.Path, "/upload")
	const prefix = "/storage/v1/b/"
	bucket, objectPath, ok := strings.Cut(strings.TrimPrefix(path, prefix), "/o")
	if !ok || !strings.HasPrefix(path, prefix) || (bucket != fixtureWest && bucket != fixtureCentral) {
		http.Error(w, "only test objects are available", http.StatusBadRequest)
		return
	}
	name := strings.TrimPrefix(objectPath, "/")
	if r.Method == http.MethodGet && name == "v1/bucket-role.json" {
		f.markers[bucket] = true
		marker := `{"role":"test"}`
		if bucket == fixtureWest && f.westMarker != "" {
			marker = f.westMarker
		}
		_, _ = io.WriteString(w, marker)
		return
	}
	if !f.markers[fixtureWest] || !f.markers[fixtureCentral] {
		http.Error(w, "an object operation preceded the bucket checks", http.StatusBadRequest)
		return
	}
	query := r.URL.Query()
	if r.Method == http.MethodGet && name == "" {
		f.list(w, bucket, query.Get("prefix"))
		return
	}
	var object commandObject
	switch r.Method {
	case http.MethodGet:
		object = f.objects[bucket+"/"+name]
		if want := query.Get("generation"); object.version == "" || (want != "" && object.version != want) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"code":404,"message":"no such test object version"}}`)
			return
		}
		if query.Get("alt") == "media" {
			w.Header().Set("X-Goog-Generation", object.version)
			w.Header().Set("Content-Length", strconv.Itoa(len(object.body)))
			_, _ = w.Write(object.body)
			return
		}
	case http.MethodPost:
		var err error
		name, object.body, err = commandUpload(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		previous := f.objects[bucket+"/"+name].version
		if previous == "" {
			previous = "0"
		}
		if query.Get("ifGenerationMatch") != previous {
			http.Error(w, "object generation precondition failed", http.StatusPreconditionFailed)
			return
		}
		f.next++
		object.version = strconv.Itoa(f.next)
		f.objects[bucket+"/"+name] = object
	default:
		http.Error(w, "unknown operation", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(commandAttrs(bucket, name, object))
}

// list answers an object listing with the objects of bucket whose names start with prefix, in name order.
func (f *commandStorage) list(w http.ResponseWriter, bucket, prefix string) {
	items := make([]map[string]string, 0)
	for _, key := range slices.Sorted(maps.Keys(f.objects)) {
		if name, ok := strings.CutPrefix(key, bucket+"/"); ok && strings.HasPrefix(name, prefix) {
			items = append(items, commandAttrs(bucket, name, f.objects[key]))
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
}

func commandAttrs(bucket, name string, object commandObject) map[string]string {
	var checksum [4]byte
	binary.BigEndian.PutUint32(checksum[:], crc32.Checksum(object.body, crc32.MakeTable(crc32.Castagnoli)))
	return map[string]string{
		"bucket": bucket, "name": name, "generation": object.version,
		"size": strconv.Itoa(len(object.body)), "crc32c": base64.StdEncoding.EncodeToString(checksum[:]),
	}
}

func commandUpload(r *http.Request) (string, []byte, error) {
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
		Name string `json:"name"`
	}
	if err := json.NewDecoder(attrs).Decode(&metadata); err != nil {
		return "", nil, err
	}
	if metadata.Name == "" {
		return "", nil, fmt.Errorf("multipart upload lacks an object name")
	}
	media, err := parts.NextPart()
	if err != nil {
		return "", nil, err
	}
	body, err := io.ReadAll(io.LimitReader(media, 1<<20))
	return metadata.Name, body, err
}
