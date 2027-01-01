package builder

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"google.golang.org/api/googleapi"
)

// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process environment.
func TestExecuteListPublishesAndRecordsTenantRun(t *testing.T) {
	for _, name := range []string{"remove last source", "unreadable production marker", "missing pod UID", "undersized device"} {
		t.Run(name, func(t *testing.T) {
			fake, _ := newPublicationStore(t)
			fake.put(publicationWest, "v1/bucket-role.json", []byte(`{"role":"production"}`), fake.now())
			if name != "unreadable production marker" {
				fake.put(publicationCentral, "v1/bucket-role.json", []byte(`{"role":"production"}`), fake.now())
			}
			var centralMutations atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasPrefix(r.URL.Path, "/computeMetadata/v1/") {
					storagePath := strings.TrimPrefix(r.URL.EscapedPath(), "/upload")
					if r.Method != http.MethodGet && strings.HasPrefix(storagePath, "/storage/v1/b/"+publicationCentral+"/") {
						centralMutations.Add(1)
					}
					fake.serve(w, r)
					return
				}
				serveBuilderFixtureMetadata(w, r, "example-central")
			}))
			defer server.Close()
			t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
			t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
			t.Setenv("POD_JOB_NAME", "example-production-list")
			t.Setenv("POD_NAMESPACE", "builds")
			t.Setenv("POD_SERVICE_ACCOUNT", "example-builder")
			pod := fixturePodUID
			if name == "missing pod UID" {
				pod = ""
			}
			t.Setenv("POD_UID", pod)
			production := codegraphbases.BucketPair{"example-west": publicationWest, "example-central": publicationCentral}
			req := Request{
				Run: fixtureListRun, Attempt: 1,
				Sources: codegraphbases.Sources{Revision: 2, Sources: []codegraphbases.Source{}},
				Buckets: production, ProductionBuckets: production,
				TestBuckets: codegraphbases.BucketPair{"example-west": "example-test-west", "example-central": "example-test-central"},
			}
			if name == "remove last source" {
				for _, bucket := range production {
					fake.putJSON(bucket, "v1/sources.json", codegraphbases.Sources{
						Revision: 1,
						Sources:  []codegraphbases.Source{{Repo: publicationRepo, RepositoryID: publicationRepositoryID, DefaultBranch: "main"}},
					}, fake.now())
				}
			}
			if name == "undersized device" {
				req.RequiredDiskBytes = math.MaxInt64
			}
			err := Execute(t.Context(), jobspec.List, req, io.Discard)
			prefix := "runs/v1/list/" + fixtureListRun + "/example-production-list/" + fixturePodUID
			if name == "remove last source" {
				if err != nil {
					t.Fatalf("Execute tenant-wide empty list: %v", err)
				}
				if centralMutations.Load() == 0 {
					t.Fatal("the mutation probe missed the verified central bucket's writes")
				}
				for _, bucket := range production {
					got, present := fake.object(bucket, "v1/sources.json")
					var sources codegraphbases.Sources
					if !present || json.Unmarshal(got.body, &sources) != nil ||
						sources.Revision != 2 || sources.Sources == nil || len(sources.Sources) != 0 {
						t.Errorf("%s last source was not removed at revision 2: %s", bucket, got.body)
					}
				}
				finished, present := fake.object(publicationCentral, prefix+".json")
				var receipt codegraphbases.ListRunResult
				if !present || json.Unmarshal(finished.body, &receipt) != nil || receipt.Run != fixtureListRun || receipt.ListRevision != 2 ||
					receipt.Job != "example-production-list" || receipt.Attempt != 1 || receipt.PodUID != fixturePodUID ||
					receipt.Buckets["example-central"].Result != "ok" || receipt.Buckets["example-west"].Result != "ok" {
					t.Fatalf("tenant-wide terminal receipt = %s", finished.body)
				}
				var wireReceipt any
				if err := json.Unmarshal(finished.body, &wireReceipt); err != nil {
					t.Fatal(err)
				}
				if err := receiptSchema(t, "list-run-result.schema.json").Validate(wireReceipt); err != nil {
					t.Fatalf("terminal list receipt disagrees with its published schema: %v", err)
				}
				phase, present := fake.object(publicationCentral, prefix+".phase-1.json")
				var observed listPhaseReceipt
				if !present || json.Unmarshal(phase.body, &observed) != nil || observed.Run != fixtureListRun ||
					observed.Attempt != 1 || observed.ListRevision != 2 || observed.PodUID != fixturePodUID ||
					observed.Sequence != 1 || observed.Event != "start" {
					t.Fatalf("tenant-wide list start receipt = %s", phase.body)
				}
				for _, body := range [][]byte{finished.body, phase.body} {
					var record map[string]json.RawMessage
					if err := json.Unmarshal(body, &record); err != nil {
						t.Fatal(err)
					}
					for _, field := range []string{"repo", "repositoryId", "engine", "engineHash", "generation", "parent"} {
						if _, present := record[field]; present {
							t.Errorf("tenant-wide receipt includes %s: %s", field, body)
						}
					}
				}
				return
			}
			if count := centralMutations.Load(); name == "unreadable production marker" && count != 0 {
				t.Fatalf("attempted %d mutations in the unverified central bucket", count)
			}
			_, healthy := fake.object(publicationWest, "v1/sources.json")
			_, other := fake.object(publicationCentral, "v1/sources.json")
			if err == nil || other || healthy != (name == "unreadable production marker") {
				t.Fatalf("Execute returned %v, source-list writes west=%t central=%t", err, healthy, other)
			}
			switch name {
			case "missing pod UID":
				if !strings.Contains(err.Error(), "POD_UID") {
					t.Fatalf("missing Pod UID error = %v", err)
				}
			case "undersized device":
				if !strings.Contains(err.Error(), "disk-low:") {
					t.Fatalf("undersized-device error = %v", err)
				}
				if _, present := fake.object(publicationCentral, prefix+".phase-2.json"); !present {
					t.Fatal("disk refusal lacked its phase completion receipt")
				}
			case "unreadable production marker":
				finished, present := fake.object(publicationWest, prefix+".json")
				var result codegraphbases.ListRunResult
				if !present || json.Unmarshal(finished.body, &result) != nil ||
					result.Buckets["example-west"].Result != "ok" || result.Buckets["example-central"].Result != "upload" {
					t.Fatalf("verified region did not retain its result: %s", finished.body)
				}
				if _, present := fake.object(publicationCentral, prefix+".json"); present {
					t.Fatal("wrote a terminal receipt in the unverified region")
				}
			}
		})
	}
}

// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process environment.
func TestExecuteInitializeIndexWritesOnlyWithBothRolesVerified(t *testing.T) {
	for _, centralVerified := range []bool{true, false} {
		t.Run(fmt.Sprintf("central_verified=%t", centralVerified), func(t *testing.T) {
			fake, store := newPublicationStore(t)
			fake.put(publicationWest, "v1/bucket-role.json", []byte(`{"role":"production"}`), fake.now())
			if centralVerified {
				fake.put(publicationCentral, "v1/bucket-role.json", []byte(`{"role":"production"}`), fake.now())
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/computeMetadata/v1/") {
					serveBuilderFixtureMetadata(w, r, "example-central")
					return
				}
				fake.serve(w, r)
			}))
			defer server.Close()
			t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
			t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
			t.Setenv("POD_JOB_NAME", "example-initialize-index")
			t.Setenv("POD_NAMESPACE", "builds")
			t.Setenv("POD_SERVICE_ACCOUNT", "example-builder")
			t.Setenv("POD_UID", fixturePodUID)
			t.Setenv("CODEGRAPH_BASES_FAULT", "")
			engine := publicationEngine()
			production := codegraphbases.BucketPair{"example-west": publicationWest, "example-central": publicationCentral}
			req := Request{
				Repo: publicationRepo, RepositoryID: publicationRepositoryID, Attempt: 1, Engine: engine,
				Run: "00000000-0000-4000-8000-000000000041", DefaultBranch: "main",
				Sources: codegraphbases.Sources{Revision: 1, Sources: []codegraphbases.Source{
					{Repo: publicationRepo, RepositoryID: publicationRepositoryID, DefaultBranch: "main"},
				}},
				Buckets: production, ProductionBuckets: production,
				TestBuckets: codegraphbases.BucketPair{"example-west": "example-test-west", "example-central": "example-test-central"},
			}
			err := Execute(t.Context(), jobspec.InitializeIndex, req, io.Discard)
			var indexed []string
			for _, bucket := range []string{publicationWest, publicationCentral} {
				if _, present := fake.object(bucket, publicationIndex(engine)); present {
					indexed = append(indexed, bucket)
				}
			}
			if !centralVerified {
				if err == nil || len(indexed) != 0 {
					t.Fatalf("initialize-index with an unverified central role: indexed %v, error %v", indexed, err)
				}
				return
			}
			if err != nil || len(indexed) != 2 {
				t.Fatalf("initialize-index with both roles verified: indexed %v, error %v", indexed, err)
			}
			for _, bucket := range indexed {
				index, err := store.ReadIndexForEngine(t.Context(), bucket, publicationRepo, publicationRepositoryID, engine)
				if err != nil || len(index.Entries) != 0 || len(index.Retired) != 0 || len(index.Withdrawn) != 0 {
					t.Fatalf("%s initialized index = %+v, %v", bucket, index, err)
				}
			}
		})
	}
}

// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process environment.
func TestExecuteUpdateDistinguishesParentDownloadFailureFromMissingObjects(t *testing.T) {
	const job = "example-parent-update"
	const throttledMessage = "temporary read quota exceeded for this parent generation"
	origin, first, target, _ := sourceFixture(t)
	parentTree := sourceFixtureGit(t, origin, "rev-parse", first+"^{tree}")
	bundlePath := filepath.Join(t.TempDir(), "source.bundle")
	sourceFixtureGit(t, origin, "bundle", "create", bundlePath, "refs/heads/requested")
	bundle, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	engine := publicationEngine()
	runtime := fmt.Sprintf("#!/bin/sh\n[ \"$2 $3\" = 'base engine-id' ] || exit 1\nprintf '%%s\\n' '{\"hash\":\"%s\"}'\n", engine.Hash)
	archive := writeReleaseFixtureWithRuntime(t, "", runtime)
	release := engineFixtureInputs(t, archive, fmt.Sprintf("%x", sha256.Sum256(archive)))
	engine.Release = release.Release
	buckets := codegraphbases.BucketPair{"us-west1": publicationWest, "us-central1": publicationCentral}
	for _, tc := range []struct {
		name, outcome string
		presentBucket string
	}{
		{name: "transient-download", outcome: "source", presentBucket: publicationCentral},
		{name: "objects-missing-in-both-regions", outcome: "parent-missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			fake, store := newPublicationStore(t)
			entry := publicationEntry(1, 1, fake.now())
			entry.Commit, entry.Tree = first, parentTree
			prepared := preparePublicationFixture(t, entry, "verified parent database")
			parents := make(map[string]codegraphbases.Entry, len(buckets))
			checked := make(map[string]*atomic.Bool, len(buckets))
			for _, bucket := range buckets {
				fake.put(bucket, "v1/bucket-role.json", []byte(`{"role":"test"}`), fake.now())
				if err := store.InitializeIndex(ctx, bucket, publicationRepo, publicationRepositoryID, engine); err != nil {
					t.Fatal(err)
				}
				status, listed, err := store.PublishPreparedGeneration(ctx, bucket, publicationRepo, engine, entry, prepared, nil)
				if err != nil || status != "ok" {
					t.Fatalf("seed parent in %s: %s, %v", bucket, status, err)
				}
				if _, err := store.Download(ctx, bucket, publicationRepo, publicationRepositoryID, engine.Hash, listed, t.TempDir()); err != nil {
					t.Fatalf("verify original parent in %s: %v", bucket, err)
				}
				parents[bucket], checked[bucket] = listed, new(atomic.Bool)
				if bucket != tc.presentBucket {
					for _, ref := range []codegraphbases.ObjectRef{listed.Manifest, listed.Database} {
						object := store.Client.Bucket(bucket).Object(ref.Object).Generation(ref.ObjectGeneration)
						if err := object.Delete(ctx); err != nil {
							t.Fatal(err)
						}
						if _, err := object.Attrs(ctx); !errors.Is(err, storage.ErrObjectNotExist) {
							t.Fatalf("%s/%s generation %d: want object not found after deletion, got %v", bucket, ref.Object, ref.ObjectGeneration, err)
						}
					}
				}
				index := readPublicationIndex(t, store, bucket, engine)
				if len(index.Entries) != 1 || index.Entries[0].Generation != entry.Generation || codegraphbases.EntryWithdrawn(index, index.Entries[0]) {
					t.Fatalf("need one listed eligible parent in %s: %+v", bucket, index.Entries)
				}
			}

			req := Request{
				Repo: publicationRepo, RepositoryID: publicationRepositoryID, Engine: engine,
				Commit: target, DefaultBranch: "main", Run: fixtureListRun, RunSequence: 2, Attempt: 1,
				Predecessor: entry.Generation, ReleaseBaseURL: release.ReleaseBaseURL, ArchiveSHA256: release.ArchiveSHA256,
				Test: true, Buckets: buckets, TestBuckets: buckets,
				ProductionBuckets: codegraphbases.BucketPair{"us-west1": "example-prod-west", "us-central1": "example-prod-central"},
				Sources: codegraphbases.Sources{Revision: 1, Sources: []codegraphbases.Source{
					{Repo: publicationRepo, RepositoryID: publicationRepositoryID, DefaultBranch: "main"},
				}},
				Bundle: &SourceBundle{
					Bucket: "example-source", RepositoryID: publicationRepositoryID,
					Object: "acceptance/" + fixtureListRun + "/v1/" + publicationRepo + "/repositories/123456789/source.bundle",
				},
			}
			fake.put(req.Bundle.Bucket, req.Bundle.Object, bundle, fake.now())

			var throttleDownloads, throttled atomic.Bool
			throttleDownloads.Store(tc.presentBucket != "")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/computeMetadata/v1/") {
					serveBuilderFixtureMetadata(w, r, "us-west1")
					return
				}
				bucket, object, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/storage/v1/b/"), "/o/")
				if parent, listed := parents[bucket]; ok && listed && r.Method == http.MethodGet {
					for _, ref := range []codegraphbases.ObjectRef{parent.Manifest, parent.Database} {
						version := strconv.FormatInt(ref.ObjectGeneration, 10)
						if object != ref.Object || r.URL.Query().Get("generation") != version {
							continue
						}
						checked[bucket].Store(true)
						if bucket == tc.presentBucket && object == parent.Database.Object && r.URL.Query().Get("alt") == "media" && throttleDownloads.Load() {
							w.Header().Set("Content-Type", "application/json")
							w.Header().Set("Retry-After", "1")
							w.WriteHeader(http.StatusForbidden)
							_, _ = fmt.Fprintf(w, `{"error":{"code":403,"message":%q,"errors":[{"domain":"usageLimits","reason":"rateLimitExceeded","message":%q}]}}`, throttledMessage, throttledMessage)
							throttled.Store(true)
							return
						}
					}
				}
				fake.serve(w, r)
			}))
			t.Cleanup(server.Close)
			t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
			t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
			t.Setenv("POD_JOB_NAME", job)
			t.Setenv("POD_NAMESPACE", "builds")
			t.Setenv("POD_SERVICE_ACCOUNT", "example-builder")
			t.Setenv("POD_UID", fixturePodUID)
			t.Setenv("CODEGRAPH_BASES_FAULT", "")
			err := Execute(ctx, jobspec.Update, req, io.Discard)
			for bucket, attempted := range checked {
				if !attempted.Load() {
					t.Errorf("update never checked the listed version in %s: %v", bucket, err)
				}
			}
			if tc.presentBucket != "" {
				var injected *googleapi.Error
				if !throttled.Load() || !errors.As(err, &injected) || injected.Code != http.StatusForbidden || !strings.Contains(injected.Error(), throttledMessage) {
					t.Fatalf("update did not receive the injected exact-version download error: %v", err)
				}
				if strings.Contains(err.Error(), throttledMessage) {
					t.Fatalf("the update's error holds the store's text %q: %v", throttledMessage, err)
				}
				throttleDownloads.Store(false)
				client, err := codegraphbases.NewClient(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()
				recovered := codegraphbases.Store{Client: client}
				if _, err := recovered.Download(ctx, tc.presentBucket, publicationRepo, publicationRepositoryID, engine.Hash, parents[tc.presentBucket], t.TempDir()); err != nil {
					t.Fatalf("verify the same parent after lifting the read throttle: %v", err)
				}
			} else if !errors.Is(err, storage.ErrObjectNotExist) {
				t.Fatalf("update did not receive the exact-version absence: %v", err)
			}
			receipt, err := store.ReadRunResult(ctx, publicationWest, publicationRepo, publicationRepositoryID, engine.Hash, job, fixturePodUID)
			if err != nil {
				t.Fatalf("read exact terminal update receipt: %v", err)
			}
			if receipt.Outcome != tc.outcome || receipt.Parent != nil {
				t.Fatalf("terminal update receipt: outcome=%q parent=%+v, want %q and no parent (reason: %s)", receipt.Outcome, receipt.Parent, tc.outcome, receipt.Reason)
			}
		})
	}
}

func serveBuilderFixtureMetadata(w http.ResponseWriter, r *http.Request, region string) {
	w.Header().Set("Metadata-Flavor", "Google")
	switch strings.TrimPrefix(r.URL.Path, "/computeMetadata/v1/") {
	case "instance/attributes/cluster-name":
		_, _ = io.WriteString(w, region)
	case "instance/zone":
		_, _ = io.WriteString(w, "projects/123/zones/"+region+"-b")
	case "instance/service-accounts/default/email":
		_, _ = io.WriteString(w, "builder@example.invalid")
	default:
		http.NotFound(w, r)
	}
}

func TestListWriterRefusesBaseIdentity(t *testing.T) {
	for name, addBase := range map[string]func(*codegraphbases.RunResult){
		"generation": func(result *codegraphbases.RunResult) { result.Generation = fixtureGeneration },
		"parent": func(result *codegraphbases.RunResult) {
			result.Parent = &codegraphbases.RunParent{Generation: fixtureGeneration, Bucket: publicationWest}
		},
	} {
		t.Run(name, func(t *testing.T) {
			fake, store := newPublicationStore(t)
			result := codegraphbases.RunResult{
				Job: "example-production-list", Attempt: 1, PodUID: fixturePodUID, Cluster: "example-west",
				KubernetesServiceAccount: "builds/example-builder", GoogleAccount: "builder@example.invalid",
				Buckets: map[string]codegraphbases.BucketResult{"example-west": {Result: "ok"}, "example-central": {Result: "ok"}},
				Phases:  []codegraphbases.RunPhase{},
			}
			withBase := result
			addBase(&withBase)
			key := "runs/v1/list/" + fixtureListRun + "/" + result.Job + "/" + result.PodUID + ".json"
			if err := store.WriteListRunResult(t.Context(), publicationWest, fixtureListRun, 2, withBase); err == nil {
				t.Fatalf("the list writer accepted a base %s", name)
			}
			if _, present := fake.object(publicationWest, key); present {
				t.Fatalf("the list writer stored a receipt with a base %s", name)
			}
			if err := store.WriteListRunResult(t.Context(), publicationWest, fixtureListRun, 2, result); err != nil {
				t.Fatalf("the same list receipt without a base identity: %v", err)
			}
			if _, present := fake.object(publicationWest, key); !present {
				t.Fatal("the valid list result did not write its exact Pod key")
			}
		})
	}
}

func TestRepositoryMaintenanceRefusesReservedHostsBeforeStorage(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected storage or metadata request", http.StatusBadRequest)
	}))
	defer server.Close()
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
	for _, kind := range []jobspec.Kind{jobspec.Withdraw, jobspec.BucketGC, jobspec.Retire} {
		t.Run(string(kind), func(t *testing.T) {
			if err := sourceBuildRequest().Validate(kind); err != nil {
				t.Fatalf("the ordinary GitHub request did not qualify: %v", err)
			}
			for _, host := range []string{"list", "grant-probe"} {
				t.Run(host, func(t *testing.T) {
					req := sourceBuildRequest()
					req.Repo = host + "/example/source"
					before := requests.Load()
					err := Execute(t.Context(), kind, req, io.Discard)
					want := `reserved repository host "` + host + `"`
					if err == nil || !strings.Contains(err.Error(), want) || requests.Load() != before {
						t.Fatalf("Execute returned %v after %d requests, want %q before contacting storage",
							err, requests.Load()-before, want)
					}
				})
			}
		})
	}
}
