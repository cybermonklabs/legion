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
}

func TestPublishFixtureResumesOneRegionAtTheOriginalSequence(t *testing.T) {
	const repo = "github.com/example/widget"
	const repositoryID = 123456789
	const generation = "00000000-0000-4000-8000-000000000001"
	engine := json.RawMessage(`{"cli":"1.6.7","settings":{"CODEGRAPH_PARSE_TIMEOUT_MS":1000,"CODEGRAPH_VALUE_REFS":true}}`)
	hash, err := codegraphbases.ManifestEngineHash(engine)
	if err != nil {
		t.Fatal(err)
	}
	manifest := codegraphbases.Manifest{
		Repo: repo, RepositoryID: repositoryID, Engine: engine, Generation: generation,
		Commit: strings.Repeat("a", 40), Tree: strings.Repeat("b", 40),
	}
	row := codegraphbases.Engine{Hash: hash, Release: "v1.6.7", Settings: map[string]string{
		"CODEGRAPH_PARSE_TIMEOUT_MS": "1000", "CODEGRAPH_VALUE_REFS": "1",
	}}
	writeJSON := func(name string, value any) {
		t.Helper()
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	store := t.TempDir()
	dir := filepath.Join(store, repo, "bases", generation)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writeJSON(filepath.Join(dir, "manifest.json"), manifest)
	if err := os.WriteFile(filepath.Join(dir, "codegraph.db"), []byte("sealed fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	engineRow := filepath.Join(store, "engine.json")
	writeJSON(engineRow, row)
	const chain = "v1/github.com/example/widget/repositories/123456789/engines/"
	prefix := chain + hash + "/"
	base := prefix + "generations/" + generation + "/"
	seed := []string{"--repo", repo, "--engine-store", store, "--generation", generation, "--engine-row", engineRow}

	for _, blocked := range []struct{ name, object string }{
		{"manifest", base + "manifest.json"},
		{"database", base + "codegraph.db.zst"},
		{"index", prefix + "index.json"},
	} {
		t.Run(blocked.name, func(t *testing.T) {
			fake := newCommandStorage(t)
			fake.mu.Lock()
			fake.refuseUpload = fixtureCentral + "/" + blocked.object
			fake.mu.Unlock()
			if out, err := fake.run(t, "publish", seed...); err == nil || !strings.Contains(err.Error(), "injected fixture upload refusal") {
				t.Fatalf("first publication = %s, %v; want injected Central write refusal", out, err)
			}
			var west codegraphbases.Index
			fake.read(t, fixtureWest, prefix+"index.json", &west)
			if len(west.Entries) != 1 || west.Entries[0].RunSequence != 1 {
				t.Fatalf("West before retry = %+v; want the original publication at sequence 1", west)
			}
			fake.mu.Lock()
			centralManifest := fake.objects[fixtureCentral+"/"+base+"manifest.json"].version
			databaseKey := fixtureCentral + "/" + base + "codegraph.db.zst"
			centralDatabase := fake.objects[databaseKey]
			centralIndex := fake.objects[fixtureCentral+"/"+prefix+"index.json"].version
			centralReceipt := fake.objects[fixtureCentral+"/"+prefix+"seed-receipts/"+generation+".json"].version
			fake.refuseUpload = ""
			fake.mu.Unlock()
			if (centralManifest != "") != (blocked.name != "manifest") || centralIndex != "" {
				t.Fatalf("wrong partial publication before retry for %s: manifest %q and index %q", blocked.name, centralManifest, centralIndex)
			}
			if (centralReceipt != "") != (blocked.name == "index") {
				t.Fatalf("wrong seed receipt before retry for %s: receipt version %q", blocked.name, centralReceipt)
			}
			if blocked.name == "index" {
				corrupt := bytes.Clone(centralDatabase.body)
				if len(corrupt) == 0 {
					t.Fatal("interrupted append left no Central database to verify")
				}
				corrupt[0] ^= 1
				fake.mu.Lock()
				fake.objects[databaseKey] = commandObject{body: corrupt, version: centralDatabase.version}
				fake.mu.Unlock()
				if out, err := fake.run(t, "publish", seed...); err == nil || !strings.Contains(err.Error(), "SHA-256") {
					t.Fatalf("retry accepted a corrupt Central database of the same size: %s, %v", out, err)
				}
				fake.mu.Lock()
				indexAfterRefusal := fake.objects[fixtureCentral+"/"+prefix+"index.json"].version
				fake.objects[databaseKey] = centralDatabase
				fake.mu.Unlock()
				if indexAfterRefusal != "" {
					t.Fatalf("corrupt database replay wrote Central index version %s", indexAfterRefusal)
				}
			}
			if out, err := fake.run(t, "publish", seed...); err != nil {
				t.Fatalf("retry did not complete regional publication: %s, %v", out, err)
			}
			var central codegraphbases.Index
			fake.read(t, fixtureCentral, prefix+"index.json", &central)
			if len(central.Entries) != 1 || central.Entries[0].RunSequence != 1 {
				t.Fatalf("Central after retry = %+v; want the original publication at sequence 1", central)
			}
			if centralManifest != "" && strconv.FormatInt(central.Entries[0].Manifest.ObjectGeneration, 10) != centralManifest {
				t.Fatalf("retry replaced the original Central manifest version %s", centralManifest)
			}
			if centralDatabase.version != "" && strconv.FormatInt(central.Entries[0].Database.ObjectGeneration, 10) != centralDatabase.version {
				t.Fatalf("retry replaced the original Central database version %s", centralDatabase.version)
			}
		})
	}

	for _, change := range []string{"changed_fixture", "missing_indexed_version"} {
		t.Run(change, func(t *testing.T) {
			fake := newCommandStorage(t)
			fake.mu.Lock()
			fake.refuseUpload = fixtureCentral + "/" + base + "manifest.json"
			fake.mu.Unlock()
			if out, err := fake.run(t, "publish", seed...); err == nil || !strings.Contains(err.Error(), "injected fixture upload refusal") {
				t.Fatalf("first publication = %s, %v; want injected Central write refusal", out, err)
			}
			var west codegraphbases.Index
			fake.read(t, fixtureWest, prefix+"index.json", &west)
			if len(west.Entries) != 1 || west.Entries[0].RunSequence != 1 {
				t.Fatalf("West before retry = %+v; want an indexed fixture at sequence 1", west)
			}
			database := filepath.Join(dir, "codegraph.db")
			fake.mu.Lock()
			fake.refuseUpload = ""
			writesBefore := fake.writes
			fake.mu.Unlock()

			var want string
			switch change {
			case "changed_fixture":
				want = "SHA-256"
				t.Cleanup(func() {
					if err := os.WriteFile(database, []byte("sealed fixture"), 0600); err != nil {
						t.Error(err)
					}
				})
				if err := os.WriteFile(database, []byte("sealed fixturE"), 0600); err != nil {
					t.Fatal(err)
				}
			case "missing_indexed_version":
				want = "generation " + strconv.FormatInt(west.Entries[0].Database.ObjectGeneration, 10)
				key := fixtureWest + "/" + base + "codegraph.db.zst"
				fake.mu.Lock()
				replacement := fake.objects[key]
				fake.next++
				replacement.version = strconv.Itoa(fake.next)
				fake.objects[key] = replacement
				fake.mu.Unlock()
			}
			output, err := fake.run(t, "publish", seed...)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("retry accepted invalid indexed fixture (%s): %s, %v; want %q", change, output, err, want)
			}
			fake.mu.Lock()
			defer fake.mu.Unlock()
			if fake.writes != writesBefore {
				t.Fatalf("retry made %d write requests before refusing the invalid indexed fixture", fake.writes-writesBefore)
			}
		})
	}

	t.Run("same_commit_different_generation", func(t *testing.T) {
		fake := newCommandStorage(t)
		indexName := prefix + "index.json"
		fake.mu.Lock()
		fake.refuseUpload = indexName
		fake.mu.Unlock()
		if out, err := fake.run(t, "publish", seed...); err == nil || !strings.Contains(err.Error(), "injected fixture upload refusal") {
			t.Fatalf("first publication = %s, %v; want index write refusals", out, err)
		}
		fake.mu.Lock()
		for _, bucket := range []string{fixtureWest, fixtureCentral} {
			if fake.objects[bucket+"/"+indexName].version != "" ||
				fake.objects[bucket+"/"+prefix+"seed-receipts/"+generation+".json"].version == "" {
				fake.mu.Unlock()
				t.Fatalf("%s did not retain just the requested generation's intent", bucket)
			}
		}
		fake.refuseUpload = ""
		fake.mu.Unlock()

		const otherGeneration = "00000000-0000-4000-8000-000000000002"
		otherDir := filepath.Join(store, repo, "bases", otherGeneration)
		if err := os.MkdirAll(otherDir, 0700); err != nil {
			t.Fatal(err)
		}
		otherManifest := manifest
		otherManifest.Generation = otherGeneration
		writeJSON(filepath.Join(otherDir, "manifest.json"), otherManifest)
		if err := os.WriteFile(filepath.Join(otherDir, "codegraph.db"), []byte("another fixture"), 0600); err != nil {
			t.Fatal(err)
		}
		if out, err := fake.run(t, "publish", "--repo", repo, "--engine-store", store, "--generation", otherGeneration, "--engine-row", engineRow); err != nil {
			t.Fatalf("same-commit fixture could not publish first: %s, %v", out, err)
		}
		if out, err := fake.run(t, "publish", seed...); err != nil {
			t.Fatalf("interrupted append did not complete after a different same-commit generation: %s, %v", out, err)
		}
		for _, bucket := range []string{fixtureWest, fixtureCentral} {
			var index codegraphbases.Index
			fake.read(t, bucket, indexName, &index)
			if len(index.Entries) != 2 || index.Entries[0].Generation != otherGeneration ||
				index.Entries[1].Generation != generation || index.Entries[1].RunSequence != 2 {
				t.Fatalf("%s reported success without indexing the requested seed generation: %+v", bucket, index.Entries)
			}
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
	mu           sync.Mutex
	markers      map[string]bool
	westMarker   string
	objects      map[string]commandObject
	next         int
	writes       int
	refuseUpload string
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

func (f *commandStorage) run(t *testing.T, name string, args ...string) (string, error) {
	t.Helper()
	const pair = "us-west1=" + fixtureWest + ",us-central1=" + fixtureCentral
	command := []string{name, "--test", "--buckets", pair, "--test-buckets", pair, "--production-buckets", "w=example-bases-prod,c=example-bases-prod-central"}
	f.mu.Lock()
	clear(f.markers)
	f.mu.Unlock()
	var out bytes.Buffer
	err := run(t.Context(), append(command, args...), &out, io.Discard)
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
		if f.refuseUpload == bucket+"/"+name || f.refuseUpload == name {
			http.Error(w, "injected fixture upload refusal", http.StatusForbidden)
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
	var checksum [4]byte
	binary.BigEndian.PutUint32(checksum[:], crc32.Checksum(object.body, crc32.MakeTable(crc32.Castagnoli)))
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"bucket": bucket, "name": name, "generation": object.version,
		"size": strconv.Itoa(len(object.body)), "crc32c": base64.StdEncoding.EncodeToString(checksum[:]),
	})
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
