package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"cloud.google.com/go/storage"

	"github.com/sjawhar/envoy/internal/codegraphbases"
)

const (
	prepareOfflineHelper     = "CODEGRAPH_BASES_PREPARE_OFFLINE_HELPER"
	prepareOfflineCheckout   = "CODEGRAPH_BASES_PREPARE_OFFLINE_CHECKOUT"
	prepareOfflineRepo       = "github.com/example/widget"
	prepareOfflineRepoID     = 123456789
	prepareOfflineGeneration = "00000000-0000-4000-8000-000000000001"
	prepareOfflinePair       = "us-west1=" + fixtureWest + ",us-central1=" + fixtureCentral
	prepareOfflineDatabase   = "offline fixture database bytes"
)

type prepareOfflineFault func(w http.ResponseWriter, r *http.Request, bucket, name string) bool

func prepareOfflineUnavailable(w http.ResponseWriter, bucket string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = fmt.Fprintf(w, `{"error":{"code":503,"message":"fixture outage of %s"}}`, bucket)
}

func TestPrepareOfflineListedOutage(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	absentImageList := filepath.Join(t.TempDir(), "absent-image-list.json")
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", absentImageList)

	engine := json.RawMessage(`{"cli":"1.6.7","settings":{"CODEGRAPH_PARSE_TIMEOUT_MS":1000}}`)
	hash, err := codegraphbases.ManifestEngineHash(engine)
	if err != nil {
		t.Fatal(err)
	}
	indexName, err := codegraphbases.IndexObjectName(prepareOfflineRepo, prepareOfflineRepoID, hash)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := json.Marshal(codegraphbases.EngineID{Engine: engine, Hash: hash})
	if err != nil {
		t.Fatal(err)
	}
	stubs := t.TempDir()
	codegraph := filepath.Join(stubs, "codegraph")
	stub := "#!/bin/sh\ncase \"$*\" in\n'base engine-id') printf '%s\\n' '" + string(identity) + "' ;;\n" +
		"'base gc --repo " + prepareOfflineRepo + "') ;;\n" +
		"*) printf 'unexpected codegraph arguments: %s\\n' \"$*\" >&2; exit 64 ;;\nesac\n"
	if err := os.WriteFile(codegraph, []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}

	fake := &commandStorage{markers: map[string]bool{fixtureWest: true, fixtureCentral: true}, objects: make(map[string]commandObject)}
	var mu sync.Mutex
	var fault prepareOfflineFault
	indexReads := make(map[string]int)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/computeMetadata/v1/instance/zone" {
			w.Header().Set("Metadata-Flavor", "Google")
			_, _ = io.WriteString(w, "projects/1/zones/us-west1-a")
			return
		}
		bucket, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/storage/v1/b/"), "/o/")
		mu.Lock()
		inject := fault
		if name == indexName {
			indexReads[bucket]++
		}
		mu.Unlock()
		if inject != nil && inject(w, r, bucket, name) {
			return
		}
		fake.serve(w, r)
	}))
	t.Cleanup(server.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	t.Setenv("GCE_METADATA_HOST", server.Listener.Addr().String())
	setFault := func(t *testing.T, next prepareOfflineFault) {
		t.Helper()
		mu.Lock()
		fault = next
		clear(indexReads)
		mu.Unlock()
		t.Cleanup(func() {
			mu.Lock()
			fault = nil
			mu.Unlock()
		})
	}
	readIndexes := func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		return maps.Clone(indexReads)
	}

	pair, err := codegraphbases.ParseBucketPair(prepareOfflinePair)
	if err != nil {
		t.Fatal(err)
	}
	newConsumer := func(t *testing.T, root string, log io.Writer, retry ...storage.RetryOption) codegraphbases.Consumer {
		t.Helper()
		client, err := codegraphbases.NewClient(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Close() })
		if len(retry) != 0 {
			client.SetRetry(retry...)
		}
		return codegraphbases.Consumer{Root: root, Buckets: pair, Objects: codegraphbases.Store{Client: client}, CodeGraph: codegraph, Log: log}
	}
	noRetry := storage.WithPolicy(storage.RetryNever)

	engineStore := t.TempDir()
	sealed := filepath.Join(engineStore, prepareOfflineRepo, "bases", prepareOfflineGeneration)
	if err := os.MkdirAll(sealed, 0700); err != nil {
		t.Fatal(err)
	}
	manifest, err := json.Marshal(codegraphbases.Manifest{
		Repo: prepareOfflineRepo, RepositoryID: prepareOfflineRepoID, Generation: prepareOfflineGeneration, Engine: engine,
		Commit: strings.Repeat("a", 40), Tree: strings.Repeat("b", 40),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sealed, "manifest.json"), manifest, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sealed, "codegraph.db"), []byte(prepareOfflineDatabase), 0600); err != nil {
		t.Fatal(err)
	}
	row := codegraphbases.Engine{Hash: hash, Release: "v1.6.7-fork.1", Settings: map[string]string{"CODEGRAPH_PARSE_TIMEOUT_MS": "1000"}}
	publication, err := newConsumer(t, t.TempDir(), io.Discard).PublishFixture(t.Context(), prepareOfflineRepo, engineStore, prepareOfflineGeneration, &row)
	if err != nil || !maps.Equal(publication.Buckets, map[string]string{"us-west1": "ok", "us-central1": "ok"}) {
		t.Fatalf("publish fixture generation = %+v, %v", publication, err)
	}
	listed := fmt.Sprintf(`[{"repo":%q,"repositoryId":%d,"defaultBranch":"main"}]`, prepareOfflineRepo, prepareOfflineRepoID)
	fake.mu.Lock()
	for _, bucket := range []string{fixtureWest, fixtureCentral} {
		fake.next++
		fake.objects[bucket+"/"+codegraphbases.SourcesObjectName] = commandObject{
			version: strconv.Itoa(fake.next),
			body:    []byte(`{"revision":1,"sources":` + listed + `}`),
		}
	}
	fake.mu.Unlock()

	newStore := func(t *testing.T, shared func(root string) string) string {
		t.Helper()
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "shared.json"), []byte(shared(root)), 0600); err != nil {
			t.Fatal(err)
		}
		return root
	}
	verifiedList := func(repositories string) func(string) string {
		return func(root string) string {
			return fmt.Sprintf(`{"store":%q,"repositories":%s,"listRevision":1,"buckets":{"us-central1":%q,"us-west1":%q}}`,
				filepath.Join(root, hash), repositories, fixtureCentral, fixtureWest)
		}
	}
	newCheckout := func(t *testing.T) string {
		t.Helper()
		checkout, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(checkout, "README"), []byte("offline fixture\n"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{
			{"init", "--quiet"},
			{"remote", "add", "origin", "https://" + prepareOfflineRepo + ".git"},
			{"add", "README"},
			{"-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "-m", "fixture"},
		} {
			if out, err := exec.CommandContext(t.Context(), git, append([]string{"-C", checkout}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v: %s", args, err, out)
			}
		}
		return checkout
	}
	everyBucketUnavailable := func(w http.ResponseWriter, _ *http.Request, bucket, _ string) bool {
		prepareOfflineUnavailable(w, bucket)
		return true
	}
	assertNoBase := func(t *testing.T, root string) {
		t.Helper()
		bases, err := os.ReadDir(filepath.Join(root, hash, prepareOfflineRepo, "bases"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if len(bases) != 0 {
			t.Fatalf("prepare installed %d bases, want none", len(bases))
		}
	}

	t.Run("index_outage_reports_base_missing", func(t *testing.T) {
		t.Parallel()
		setFault(t, everyBucketUnavailable)
		root := newStore(t, verifiedList(listed))
		var log bytes.Buffer
		result, err := newConsumer(t, root, &log).Prepare(t.Context(), newCheckout(t))
		if reads := readIndexes(); reads[fixtureWest] == 0 || reads[fixtureCentral] == 0 {
			t.Fatalf("index reads per bucket = %v, want both buckets' index read during the outage", reads)
		}
		if !errors.Is(err, codegraphbases.ErrBaseMissing) || errors.Is(err, codegraphbases.ErrObjectIntegrity) || result.Generation != "" {
			t.Fatalf("offline prepare with a verified cached list and both indexes unavailable = %+v, %v, want base-missing\nlog:\n%s", result, err, &log)
		}
		for _, bucket := range []string{fixtureWest, fixtureCentral} {
			for _, diagnostic := range []string{"read index for " + prepareOfflineRepo + " from " + bucket, "fixture outage of " + bucket} {
				if !strings.Contains(log.String(), diagnostic) {
					t.Errorf("prepare log is missing the outage diagnostic %q\nlog:\n%s", diagnostic, &log)
				}
			}
		}
		assertNoBase(t, root)
		t.Logf("offline prepare returned %v with the outage in the log", err)
	})

	t.Run("command_exits_base_missing_when_indexes_refuse_connections", func(t *testing.T) {
		t.Parallel()
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		refused := "http://" + listener.Addr().String()
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
		root := newStore(t, verifiedList(listed))
		shared := filepath.Join(root, "shared.json")
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestPrepareOfflineListedOutageCLIProcess$")
		cmd.Env = []string{
			prepareOfflineHelper + "=1",
			prepareOfflineCheckout + "=" + newCheckout(t),
			"PATH=" + stubs + string(os.PathListSeparator) + filepath.Dir(git),
			"HOME=" + t.TempDir(),
			"TMPDIR=" + t.TempDir(),
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_CONFIG_NOSYSTEM=1",
			"CODEGRAPH_SHARED_CONFIG=" + shared,
			"CODEGRAPH_BASES_BUCKETS=" + prepareOfflinePair,
			"CODEGRAPH_BASES_IMAGE_LIST=" + absentImageList,
			"STORAGE_EMULATOR_HOST=" + refused,
			"GCE_METADATA_HOST=" + server.Listener.Addr().String(),
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		exit := 0
		if err := cmd.Run(); err != nil {
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("run prepare subprocess: %v\nstdout: %s\nstderr: %s", err, &stdout, &stderr)
			}
			exit = exitErr.ExitCode()
		}
		if exit != 3 {
			t.Fatalf("prepare with a verified cached list and refused index reads exited %d, want exit 3 (base-missing)\nstdout: %s\nstderr: %s", exit, &stdout, &stderr)
		}
		for _, diagnostic := range []string{
			"read index for " + prepareOfflineRepo + " from " + fixtureWest,
			"read index for " + prepareOfflineRepo + " from " + fixtureCentral,
			"connection refused",
			"base-missing",
		} {
			if !strings.Contains(stderr.String(), diagnostic) {
				t.Errorf("prepare stderr is missing %q\nstderr: %s", diagnostic, &stderr)
			}
		}
		assertNoBase(t, root)
		t.Logf("prepare exited %d; stderr:\n%s", exit, &stderr)
	})

	t.Run("malformed_index_stays_distinct", func(t *testing.T) {
		setFault(t, func(w http.ResponseWriter, r *http.Request, bucket, name string) bool {
			if bucket == fixtureCentral && name == indexName && r.URL.Query().Get("alt") == "media" {
				w.Header().Set("X-Goog-Generation", "1")
				_, _ = io.WriteString(w, `{"entries":[`)
				return true
			}
			prepareOfflineUnavailable(w, bucket)
			return true
		})
		root := newStore(t, verifiedList(listed))
		var log bytes.Buffer
		result, err := newConsumer(t, root, &log, noRetry).Prepare(t.Context(), newCheckout(t))
		if reads := readIndexes(); reads[fixtureWest] == 0 || reads[fixtureCentral] == 0 {
			t.Fatalf("index reads per bucket = %v, want both buckets' index read", reads)
		}
		decode := "decode gs://" + fixtureCentral + "/" + indexName
		if err == nil || errors.Is(err, codegraphbases.ErrBaseMissing) || !strings.Contains(err.Error(), decode) || result.Generation != "" {
			t.Fatalf("offline prepare with a malformed index in %s = %+v, %v, want an error naming %q and not base-missing\nlog:\n%s", fixtureCentral, result, err, decode, &log)
		}
		assertNoBase(t, root)
		t.Logf("malformed index kept a distinct error: %v", err)
	})

	t.Run("missing_index_beside_outage_stays_distinct", func(t *testing.T) {
		setFault(t, func(w http.ResponseWriter, r *http.Request, bucket, name string) bool {
			if bucket == fixtureCentral && name == indexName {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"error":{"code":404,"message":"no such fixture index"}}`)
				return true
			}
			prepareOfflineUnavailable(w, bucket)
			return true
		})
		root := newStore(t, verifiedList(listed))
		var log bytes.Buffer
		result, err := newConsumer(t, root, &log, noRetry).Prepare(t.Context(), newCheckout(t))
		if reads := readIndexes(); reads[fixtureWest] == 0 || reads[fixtureCentral] == 0 {
			t.Fatalf("index reads per bucket = %v, want both buckets' index read", reads)
		}
		outage := "fixture outage of " + fixtureWest
		if err == nil || errors.Is(err, codegraphbases.ErrBaseMissing) || !strings.Contains(err.Error(), outage) || result.Generation != "" {
			t.Fatalf("offline prepare with %s unavailable and no index in %s = %+v, %v, want the outage error naming %q and not base-missing\nlog:\n%s", fixtureWest, fixtureCentral, result, err, outage, &log)
		}
		assertNoBase(t, root)
	})

	t.Run("object_integrity_stays_distinct", func(t *testing.T) {
		manifestSuffix := "/generations/" + prepareOfflineGeneration + "/manifest.json"
		setFault(t, func(w http.ResponseWriter, r *http.Request, bucket, name string) bool {
			switch {
			case bucket == fixtureWest || name == codegraphbases.SourcesObjectName:
				prepareOfflineUnavailable(w, bucket)
				return true
			case strings.HasSuffix(name, manifestSuffix) && r.URL.Query().Get("alt") == "media":
				fake.mu.Lock()
				object := fake.objects[bucket+"/"+name]
				fake.mu.Unlock()
				tampered := bytes.Replace(object.body, []byte(`"commit":"a`), []byte(`"commit":"c`), 1)
				if bytes.Equal(tampered, object.body) {
					t.Errorf("manifest fixture %s has no commit to tamper", name)
				}
				w.Header().Set("X-Goog-Generation", object.version)
				w.Header().Set("Content-Length", strconv.Itoa(len(tampered)))
				_, _ = w.Write(tampered)
				return true
			}
			return false
		})
		root := newStore(t, verifiedList(listed))
		var log bytes.Buffer
		result, err := newConsumer(t, root, &log, noRetry).Prepare(t.Context(), newCheckout(t))
		if reads := readIndexes(); reads[fixtureWest] == 0 || reads[fixtureCentral] == 0 {
			t.Fatalf("index reads per bucket = %v, want both buckets' index read", reads)
		}
		if !errors.Is(err, codegraphbases.ErrObjectIntegrity) || errors.Is(err, codegraphbases.ErrBaseMissing) || !strings.Contains(err.Error(), "manifest SHA-256") || result.Generation != "" {
			t.Fatalf("offline prepare with a tampered manifest in %s = %+v, %v, want the integrity failure and not base-missing\nlog:\n%s", fixtureCentral, result, err, &log)
		}
		assertNoBase(t, root)
		t.Logf("tampered manifest kept a distinct error: %v", err)
	})

	t.Run("online_install", func(t *testing.T) {
		setFault(t, nil)
		root := newStore(t, verifiedList(listed))
		var log bytes.Buffer
		result, err := newConsumer(t, root, &log).Prepare(t.Context(), newCheckout(t))
		if err != nil || result.Generation != prepareOfflineGeneration || result.Store != filepath.Join(root, hash) {
			t.Fatalf("online prepare = %+v, %v, want generation %s installed in %s\nlog:\n%s", result, err, prepareOfflineGeneration, filepath.Join(root, hash), &log)
		}
		installed, err := os.ReadFile(filepath.Join(root, hash, prepareOfflineRepo, "bases", prepareOfflineGeneration, "codegraph.db"))
		if err != nil || string(installed) != prepareOfflineDatabase {
			t.Fatalf("installed database = %q, %v, want the published bytes", installed, err)
		}
	})

	t.Run("unlisted_checkout_keeps_unlisted", func(t *testing.T) {
		setFault(t, everyBucketUnavailable)
		root := newStore(t, verifiedList(`[{"repo":"github.com/example/gadget","repositoryId":123456790,"defaultBranch":"main"}]`))
		var log bytes.Buffer
		result, err := newConsumer(t, root, &log, noRetry).Prepare(t.Context(), newCheckout(t))
		if !errors.Is(err, codegraphbases.ErrUnlisted) || errors.Is(err, codegraphbases.ErrBaseMissing) || result.Generation != "" {
			t.Fatalf("offline prepare of a checkout the cached list does not name = %+v, %v, want unlisted\nlog:\n%s", result, err, &log)
		}
		if reads := readIndexes(); len(reads) != 0 {
			t.Fatalf("unlisted prepare read indexes %v, want none", reads)
		}
	})

	t.Run("unverified_list_keeps_refusal", func(t *testing.T) {
		setFault(t, everyBucketUnavailable)
		root := newStore(t, func(root string) string {
			return fmt.Sprintf(`{"store":%q,"repositories":%s,"buckets":{"us-central1":%q,"us-west1":%q}}`,
				filepath.Join(root, hash), listed, fixtureCentral, fixtureWest)
		})
		var log bytes.Buffer
		result, err := newConsumer(t, root, &log, noRetry).Prepare(t.Context(), newCheckout(t))
		if err == nil || errors.Is(err, codegraphbases.ErrBaseMissing) || !strings.Contains(err.Error(), "source list requires listRevision") || result.Generation != "" {
			t.Fatalf("offline prepare with an unverified cached list = %+v, %v, want the list refusal and not base-missing\nlog:\n%s", result, err, &log)
		}
		if reads := readIndexes(); len(reads) != 0 {
			t.Fatalf("prepare with an unverified list read indexes %v, want none", reads)
		}
	})
}

func TestPrepareOfflineListedOutageCLIProcess(t *testing.T) {
	if os.Getenv(prepareOfflineHelper) != "1" {
		return
	}
	os.Args = []string{"codegraph-bases", "prepare", "--checkout", os.Getenv(prepareOfflineCheckout)}
	main()
	os.Exit(0)
}
