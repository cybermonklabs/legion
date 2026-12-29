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
	manifest := codegraphbases.Manifest{Repo: repo, Generation: generation, Engine: engine,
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
	write(listFile, []byte(`{"revision":2,"sources":[{"repo":"`+repo+`","defaultBranch":"main"}],"test":true}`))

	fake := &commandStorage{markers: make(map[string]bool), objects: make(map[string]commandObject)}
	server := httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(server.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	const pair = "us-west1=" + fixtureWest + ",us-central1=" + fixtureCentral
	flags := []string{"--test", "--buckets", pair, "--test-buckets", pair, "--production-buckets", "w=example-bases-prod,c=example-bases-prod-central"}
	command := func(t *testing.T, name string, args ...string) (string, error) {
		t.Helper()
		fake.mu.Lock()
		clear(fake.markers)
		fake.mu.Unlock()
		var out bytes.Buffer
		err := run(t.Context(), append(append([]string{name}, flags...), args...), &out, io.Discard)
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if !fake.markers[fixtureWest] || !fake.markers[fixtureCentral] {
			t.Fatalf("%s %v did not check both bucket markers: %v", name, args, err)
		}
		return out.String(), err
	}
	indexName, err := codegraphbases.IndexObjectName(repo, hash)
	if err != nil {
		t.Fatal(err)
	}
	if output, err := command(t, "publish", "--list", listFile); err != nil {
		t.Fatalf("publish source list: %v\n%s", err, output)
	}
	for _, bucket := range []string{fixtureWest, fixtureCentral} {
		var list codegraphbases.Sources
		fake.read(t, bucket, "v1/sources.json", &list)
		if list.Revision != 2 || len(list.Sources) != 1 || list.Sources[0].Repo != repo || list.Sources[0].DefaultBranch != "main" {
			t.Fatalf("unexpected list in %s: %+v", bucket, list)
		}
	}
	seed := []string{"--engine-store", engineStore, "--generation", generation}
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
	productionListFile := filepath.Join(engineStore, "production-sources.json")
	write(productionListFile, []byte(`{"revision":3,"sources":[{"repo":"`+repo+`","defaultBranch":"main","test":false,"enabled":true}]}`))
	projectedListFile := filepath.Join(engineStore, "projected-production-sources.json")
	write(projectedListFile, []byte(`{"revision":4,"sources":[{"repo":"`+repo+`","defaultBranch":"main"}]}`))
	unmarkedListFile := filepath.Join(engineStore, "unmarked-test-sources.json")
	write(unmarkedListFile, []byte(`{"revision":5,"sources":[{"repo":"github.com/example/test-fixture","defaultBranch":"fixture"}]}`))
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
		{"production_row", append(seed, "--engine-row", productionRowFile), `unknown field "test"`},
		{"production_list", []string{"--list", productionListFile}, `unknown field "test"`},
		{"production_list_export", []string{"--list", projectedListFile}, `requires "test": true`},
		{"missing_list_test_flag", []string{"--list", unmarkedListFile}, `requires "test": true`},
		{"null_setting", append(seed, "--engine-row", nullSettingFile), `setting "CODEGRAPH_VALUE_REFS" must be a string`},
		{"source_list_as_engine_row", append(seed, "--engine-row", listFile), `unknown field "revision"`},
		{"trailing_value", append(seed, "--engine-row", trailingRowFile), "expected one JSON object"},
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
			len(index.Entries) != 1 || index.Entries[0].Generation != generation || index.Entries[0].Withdrawn {
			t.Fatalf("unexpected index in %s: %+v", bucket, index)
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

type commandObject struct {
	version string
	body    []byte
}

type commandStorage struct {
	mu      sync.Mutex
	markers map[string]bool
	objects map[string]commandObject
	next    int
	writes  int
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
		_, _ = io.WriteString(w, `{"role":"test"}`)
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
