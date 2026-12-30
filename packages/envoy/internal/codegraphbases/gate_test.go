package codegraphbases

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"github.com/google/go-github/v93/github"
	"github.com/sjawhar/envoy/internal/codegraphbases/lag"
	"google.golang.org/api/option"
)

const (
	gateRepo       = "github.com/example/widgets"
	gateNewRepo    = "github.com/example/gadgets"
	gateHash       = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	gateOtherHash  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	gateHead       = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	gateOld        = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	gateGeneration = "d2084eda-0f41-4e56-8a59-4f929336ff49"
	gateNewer      = "94cdec18-faca-40eb-93d7-62db9a23f52e"
	gateBranch     = "release/main"
	gateRelease    = "v1.0.0"
	gateImage      = "example/image@sha256:" + gateHash
	gateDescriptor = `{"cli":"1.0.0"}`
)

var (
	gateBuckets        = BucketPair{"central": "example-bases-central", "west": "example-bases-west"}
	gateRepositoryIDs  = map[string]int64{gateRepo: 101, gateNewRepo: 102}
	gateSettingsDigest = fmt.Sprintf("%x", sha256.Sum256([]byte("{}")))
)

type gateObjectKey struct {
	bucket     string
	object     string
	generation string
}

type gateStorageFixture struct {
	objects map[gateObjectKey][]byte
	denied  map[gateObjectKey]bool
}

func gateEnginePrefix(repo string) string {
	return "v1/" + repo + "/repositories/" + strconv.FormatInt(gateRepositoryIDs[repo], 10) + "/engines/" + gateHash + "/"
}

func gateIndexName(repo string) string {
	return gateEnginePrefix(repo) + "index.json"
}

func gateObjectName(repo, generation, file string) string {
	return gateEnginePrefix(repo) + "generations/" + generation + "/" + file
}

func (f gateStorageFixture) setObject(t *testing.T, key gateObjectKey, value any) {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	f.objects[key] = encoded
}

func (f gateStorageFixture) sources(t *testing.T, bucket string, revision int64, repos ...string) {
	t.Helper()
	sources := make([]Source, 0, len(repos))
	for _, repo := range repos {
		sources = append(sources, Source{RepositoryID: gateRepositoryIDs[repo], Repo: repo, DefaultBranch: gateBranch})
	}
	f.setObject(t, gateObjectKey{bucket, "v1/sources.json", ""}, Sources{Revision: revision, Sources: sources})
}

func (f gateStorageFixture) index(t *testing.T, bucket, repo string, index Index) {
	t.Helper()
	f.setObject(t, gateObjectKey{bucket, gateIndexName(repo), ""}, index)
}

func (f gateStorageFixture) entry(t *testing.T, bucket, repo, generation, commit string, runSequence int64) Entry {
	t.Helper()
	manifest := ObjectRef{Object: gateObjectName(repo, generation, "manifest.json"), ObjectGeneration: 20, Size: 101, SHA256: gateHash}
	database := ObjectRef{Object: gateObjectName(repo, generation, "codegraph.db.zst"), ObjectGeneration: 21, Size: 102, SHA256: gateOtherHash}
	for _, ref := range []ObjectRef{manifest, database} {
		gen := strconv.FormatInt(ref.ObjectGeneration, 10)
		f.setObject(t, gateObjectKey{bucket, ref.Object, gen}, map[string]string{
			"bucket": bucket, "name": ref.Object, "generation": gen, "size": strconv.FormatInt(ref.Size, 10),
		})
	}
	created := time.Now().UTC().Add(-time.Minute)
	return Entry{
		RepositoryID: gateRepositoryIDs[repo], Generation: generation, Commit: commit, Tree: gateOld, Created: created, PublishedAt: created,
		Run: "example-run", RunSequence: runSequence, Kind: "full", Manifest: manifest, Database: database,
		Raw: Digest{Size: 105, SHA256: gateHash},
	}
}

func gateTestIndex(entries ...Entry) Index {
	return Index{Engine: Engine{Hash: gateHash, Release: gateRelease, Settings: map[string]string{}},
		Entries: entries, Withdrawn: []string{}, Retired: []RetiredEntry{}}
}

func (f gateStorageFixture) serve(w http.ResponseWriter, r *http.Request) {
	p, ok := strings.CutPrefix(r.URL.Path, "/storage/v1/b/")
	bucket, object, split := strings.Cut(p, "/o/")
	if r.Method != http.MethodGet || !ok || !split {
		http.Error(w, `{"error":{"code":400,"message":"unexpected storage route"}}`, http.StatusBadRequest)
		return
	}
	generation := r.URL.Query().Get("generation")
	key := gateObjectKey{bucket, object, generation}
	data, found := f.objects[key]
	media := r.URL.Query().Get("alt") == "media"
	isJSON := object == "v1/sources.json" || strings.HasSuffix(object, "/index.json")
	w.Header().Set("Content-Type", "application/json")
	switch {
	case f.denied[key]:
		http.Error(w, `{"error":{"code":403,"message":"storage permission denied"}}`, http.StatusForbidden)
	case !found:
		http.Error(w, `{"error":{"code":404,"message":"storage object not found"}}`, http.StatusNotFound)
	case isJSON && !media:
		fmt.Fprintf(w, `{"bucket":%q,"name":%q,"generation":"1","size":"%d"}`, bucket, object, len(data))
	case !isJSON && media:
		http.Error(w, `{"error":{"code":400,"message":"gate must read metadata"}}`, http.StatusBadRequest)
	default:
		w.Header().Set("X-Goog-Generation", "1")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Write(data)
	}
}

func gateTestClients(t *testing.T, fixture gateStorageFixture, githubAvailable bool, pushedAt time.Time) (Store, *lag.Client) {
	t.Helper()
	objects := httptest.NewServer(http.HandlerFunc(fixture.serve))
	t.Cleanup(objects.Close)
	storageClient, err := storage.NewClient(t.Context(), option.WithEndpoint(objects.URL+"/storage/v1/"), option.WithoutAuthentication(), storage.WithJSONReads())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = storageClient.Close() })
	githubServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !githubAvailable {
			http.Error(w, `{"message":"permission denied"}`, http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if name, named := strings.CutPrefix(r.URL.Path, "/repos/"); named && r.Method == http.MethodGet {
			if id := gateRepositoryIDs["github.com/"+name]; id != 0 {
				fmt.Fprintf(w, `{"id":%d}`, id)
				return
			}
		}
		tail, numeric := strings.CutPrefix(r.URL.Path, "/repositories/")
		id, operation, ok := strings.Cut(tail, "/")
		if r.Method != http.MethodGet || !numeric || !ok || (id != "101" && id != "102") {
			t.Errorf("unexpected GitHub request %s", r.URL)
			http.NotFound(w, r)
			return
		}
		switch operation {
		case "activity":
			if r.URL.Query().Get("ref") != "refs/heads/"+gateBranch {
				t.Errorf("unexpected GitHub ref %q", r.URL.Query().Get("ref"))
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `[{"ref":"refs/heads/release/main","activity_type":"pr_merge","before":%q,"after":%q,"timestamp":%q}]`,
				gateOld, gateHead, pushedAt.UTC().Format(time.RFC3339))
		case "compare/" + gateHead + "..." + gateOld:
			fmt.Fprint(w, `{"status":"behind"}`)
		default:
			t.Errorf("unexpected GitHub request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(githubServer.Close)
	baseURL := githubServer.URL + "/"
	githubClient, err := github.NewClient(github.WithHTTPClient(githubServer.Client()), github.WithURLs(&baseURL, nil), github.WithDisableRateLimitCheck())
	if err != nil {
		t.Fatal(err)
	}
	return Store{Client: storageClient}, &lag.Client{GitHub: githubClient}
}

func gateTestRegistration(t *testing.T) {
	t.Helper()
	gateServeRegistration(t, nil)
}

func gateServeRegistration(t *testing.T, override map[string]any) {
	t.Helper()
	response := map[string]any{
		"buckets": gateBuckets, "hash": gateHash, "release": gateRelease,
		"settings_digest": gateSettingsDigest, "state": "active", "test": false,
	}
	maps.Copy(response, override)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Errorf("write registration response: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv("CODEGRAPH_BASES_REGISTRATION_URL", server.URL+"/api/v1/codegraph-engine/registration")
	t.Setenv("CODEGRAPH_BASES_REGISTRATION_TOKEN", "")
	t.Setenv("CODEGRAPH_BASES_REGISTRATION_TEST", "false")
}

func gateImageEnv(t *testing.T, descriptor string, lines ...string) string {
	t.Helper()
	dir := t.TempDir()
	identity := `{"engine":` + descriptor + `,"hash":"` + gateHash + `"}`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\nprintf '%s\\n' '"+identity+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	envFile := filepath.Join(dir, "consumer.env")
	if err := os.WriteFile(envFile, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return envFile
}

func TestReadyChecksEachRepositoryInBothBuckets(t *testing.T) {
	gateTestRegistration(t)
	for _, region := range []string{"central", "west"} {
		for _, test := range []struct {
			name     string
			failure  string
			bothFail bool
		}{
			{name: "usable"},
			{name: "malformed generation alongside usable", failure: "entry that cannot be read"},
			{name: "withdrawn newer alongside usable"},
			{name: "index missing", failure: "index"},
			{name: "base missing", failure: "usable"},
			{name: "stale commit", failure: "lag"},
			{name: "entry withdrawn", failure: "withdrawn"},
			{name: "withdrawal list", failure: "withdrawn"},
			{name: "wrong index hash", failure: "engine"},
			{name: "wrong index repository ID", failure: "repository ID"},
			{name: "missing publication timestamp", failure: "publishedAt"},
			{name: "conflicting source repository ID", failure: "repository ID", bothFail: true},
			{name: "manifest generation missing", failure: "manifest"},
			{name: "database generation missing", failure: "codegraph.db.zst"},
			{name: "metadata unavailable", failure: "permission denied"},
			{name: "source unavailable", failure: "source"},
			{name: "incomplete source list", failure: "source"},
			{name: "newly listed repo", failure: "index"},
			{name: "repo missing from newer list", failure: "index"},
			{name: "GitHub unavailable", failure: "permission denied", bothFail: true},
		} {
			t.Run(region+"/"+test.name, func(t *testing.T) {
				fixture := gateStorageFixture{objects: make(map[gateObjectKey][]byte), denied: make(map[gateObjectKey]bool)}
				badBucket := gateBuckets[region]
				for _, bucket := range gateBuckets {
					fixture.sources(t, bucket, 1, gateRepo)
					entry := fixture.entry(t, bucket, gateRepo, gateGeneration, gateHead, 1)
					fixture.index(t, bucket, gateRepo, gateTestIndex(entry))
				}
				entry := fixture.entry(t, badBucket, gateRepo, gateGeneration, gateHead, 1)
				failedRepo := gateRepo
				wantLines := 2
				switch test.name {
				case "malformed generation alongside usable":
					newer := fixture.entry(t, badBucket, gateRepo, gateNewer, gateHead, 2)
					fixture.index(t, badBucket, gateRepo, gateTestIndex(entry, newer))
					key := gateObjectKey{badBucket, gateIndexName(gateRepo), ""}
					member := []byte(`"generation":"` + gateNewer + `"`)
					if !bytes.Contains(fixture.objects[key], member) {
						t.Fatal("fixture omitted the newer generation")
					}
					fixture.objects[key] = bytes.Replace(fixture.objects[key], member, []byte(`"generation":null`), 1)
				case "withdrawn newer alongside usable":
					newer := fixture.entry(t, badBucket, gateRepo, gateNewer, gateHead, 2)
					newer.Withdrawn = true
					fixture.index(t, badBucket, gateRepo, gateTestIndex(entry, newer))
				case "index missing":
					delete(fixture.objects, gateObjectKey{badBucket, gateIndexName(gateRepo), ""})
				case "base missing":
					index := gateTestIndex()
					index.Entries = []Entry{}
					fixture.index(t, badBucket, gateRepo, index)
				case "stale commit":
					older := fixture.entry(t, badBucket, gateRepo, gateNewer, gateHead, 1)
					entry.Commit, entry.RunSequence = gateOld, 2
					entry.Created = older.Created.Add(time.Second)
					entry.PublishedAt = older.PublishedAt.Add(time.Second)
					fixture.index(t, badBucket, gateRepo, gateTestIndex(older, entry))
				case "entry withdrawn":
					entry.Withdrawn = true
					fixture.index(t, badBucket, gateRepo, gateTestIndex(entry))
				case "withdrawal list":
					index := gateTestIndex(entry)
					index.Withdrawn = []string{entry.Generation}
					fixture.index(t, badBucket, gateRepo, index)
				case "wrong index hash":
					index := gateTestIndex(entry)
					index.Engine.Hash = gateOtherHash
					fixture.index(t, badBucket, gateRepo, index)
				case "wrong index repository ID":
					entry.RepositoryID = gateRepositoryIDs[gateNewRepo]
					fixture.index(t, badBucket, gateRepo, gateTestIndex(entry))
				case "missing publication timestamp":
					entry.PublishedAt = time.Time{}
					fixture.index(t, badBucket, gateRepo, gateTestIndex(entry))
				case "conflicting source repository ID":
					fixture.setObject(t, gateObjectKey{badBucket, "v1/sources.json", ""}, Sources{
						Revision: 1,
						Sources:  []Source{{RepositoryID: gateRepositoryIDs[gateNewRepo], Repo: gateRepo, DefaultBranch: gateBranch}},
					})
				case "manifest generation missing", "database generation missing":
					ref := entry.Manifest
					if test.name == "database generation missing" {
						ref = entry.Database
					}
					key := gateObjectKey{badBucket, ref.Object, strconv.FormatInt(ref.ObjectGeneration, 10)}
					delete(fixture.objects, key)
					fixture.setObject(t, gateObjectKey{badBucket, ref.Object, ""}, map[string]string{
						"bucket": badBucket, "name": ref.Object, "generation": "99", "size": strconv.FormatInt(ref.Size, 10),
					})
				case "metadata unavailable":
					older := fixture.entry(t, badBucket, gateRepo, gateNewer, gateHead, 1)
					entry.RunSequence = 2
					entry.Created = older.Created.Add(time.Second)
					entry.PublishedAt = older.PublishedAt.Add(time.Second)
					fixture.index(t, badBucket, gateRepo, gateTestIndex(older, entry))
					fixture.denied[gateObjectKey{badBucket, entry.Manifest.Object, "20"}] = true
				case "source unavailable":
					fixture.denied[gateObjectKey{badBucket, "v1/sources.json", ""}] = true
				case "incomplete source list":
					fixture.setObject(t, gateObjectKey{badBucket, "v1/sources.json", ""}, map[string]int{"revision": 2})
				case "newly listed repo", "repo missing from newer list":
					oldRevision, newRevision := int64(1), int64(2)
					if test.name == "repo missing from newer list" {
						oldRevision, newRevision = newRevision, oldRevision
					}
					fixture.sources(t, badBucket, oldRevision, gateRepo)
					for _, bucket := range gateBuckets {
						if bucket != badBucket {
							fixture.sources(t, bucket, newRevision, gateRepo, gateNewRepo)
							newEntry := fixture.entry(t, bucket, gateNewRepo, gateGeneration, gateHead, 1)
							fixture.index(t, bucket, gateNewRepo, gateTestIndex(newEntry))
						}
					}
					failedRepo, wantLines = gateNewRepo, 4
				}
				store, lagClient := gateTestClients(t, fixture, test.name != "GitHub unavailable", time.Now().Add(-2*time.Hour))
				image, err := ImageEngine(t.Context(), gateImage, gateImageEnv(t, gateDescriptor))
				if err != nil {
					t.Fatal(err)
				}
				var out bytes.Buffer
				err = Ready(t.Context(), store, gateBuckets, image, lagClient, &out)
				if (err != nil) != (test.failure != "") {
					t.Fatalf("Ready error = %v, want failure %q\n%s", err, test.failure, &out)
				}
				lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
				if len(lines) != wantLines {
					t.Fatalf("ready output = %q, want %d lines", &out, wantLines)
				}
				repos := []string{gateRepo}
				if wantLines == 4 {
					repos = append(repos, gateNewRepo)
				}
				for _, repo := range repos {
					for _, bucket := range gateBuckets {
						prefix := "repo=" + repo + " bucket=" + bucket + " status="
						if test.failure != "" && (test.bothFail || (repo == failedRepo && bucket == badBucket)) {
							checkGateLine(t, lines, prefix+"not-ready", test.failure)
						} else {
							checkGateLine(t, lines, prefix+"ready", "generation="+gateGeneration)
						}
					}
				}
			})
		}
	}
}

func checkGateLine(t *testing.T, lines []string, prefix, detail string) {
	t.Helper()
	for _, line := range lines {
		if strings.HasPrefix(line, prefix+" ") && strings.Contains(line, detail) {
			return
		}
	}
	t.Errorf("no line starting with %q and containing %q in %v", prefix, detail, lines)
}

func TestReadyFallsBackWithinOneIndex(t *testing.T) {
	gateTestRegistration(t)
	for _, failure := range []string{"withdrawn", "missing manifest", "missing database"} {
		t.Run(failure, func(t *testing.T) {
			fixture := gateStorageFixture{objects: make(map[gateObjectKey][]byte)}
			for _, bucket := range gateBuckets {
				fixture.sources(t, bucket, 1, gateRepo)
				older := fixture.entry(t, bucket, gateRepo, gateGeneration, gateHead, 1)
				newer := fixture.entry(t, bucket, gateRepo, gateNewer, gateHead, 2)
				newer.Created = older.Created.Add(time.Second)
				newer.PublishedAt = older.PublishedAt.Add(time.Second)
				index := gateTestIndex(older, newer)
				if bucket == gateBuckets["west"] {
					switch failure {
					case "withdrawn":
						index.Withdrawn = []string{newer.Generation}
					case "missing manifest":
						delete(fixture.objects, gateObjectKey{bucket, newer.Manifest.Object, "20"})
					case "missing database":
						delete(fixture.objects, gateObjectKey{bucket, newer.Database.Object, "21"})
					}
				}
				fixture.index(t, bucket, gateRepo, index)
			}
			store, lagClient := gateTestClients(t, fixture, true, time.Now().Add(-2*time.Hour))
			image, err := ImageEngine(t.Context(), gateImage, gateImageEnv(t, gateDescriptor))
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			if err := Ready(t.Context(), store, gateBuckets, image, lagClient, &out); err != nil {
				t.Fatalf("Ready: %v\n%s", err, &out)
			}
			lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
			checkGateLine(t, lines, "repo="+gateRepo+" bucket="+gateBuckets["west"]+" status=ready", "generation="+gateGeneration)
			checkGateLine(t, lines, "repo="+gateRepo+" bucket="+gateBuckets["central"]+" status=ready", "generation="+gateNewer)
		})
	}
}

func TestReadyRejectsMalformedEntryBesideHealthyBase(t *testing.T) {
	gateTestRegistration(t)
	for _, tc := range []struct {
		name, reason, generation string
	}{
		{name: "both entries valid"},
		{name: "wrong repository ID", reason: "repository ID"},
		{name: "missing publication timestamp", reason: "publishedAt"},
		{name: "mis-cased withdrawal", reason: "Withdrawn", generation: gateNewer},
		{name: "zero database object generation", reason: "expected a named version of " + gateObjectName(gateRepo, gateNewer, "codegraph.db.zst"), generation: gateNewer},
		{name: "database metadata size mismatch", reason: "with 103 bytes, expected 102 bytes", generation: gateNewer},
		{name: "null generation", reason: "entry that cannot be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := gateStorageFixture{objects: make(map[gateObjectKey][]byte)}
			for _, bucket := range gateBuckets {
				fixture.sources(t, bucket, 1, gateRepo)
				older := fixture.entry(t, bucket, gateRepo, gateGeneration, gateHead, 1)
				newer := fixture.entry(t, bucket, gateRepo, gateNewer, gateHead, 2)
				newer.Created = older.Created.Add(time.Second)
				newer.PublishedAt = older.PublishedAt.Add(time.Second)
				switch tc.name {
				case "wrong repository ID":
					newer.RepositoryID = gateRepositoryIDs[gateNewRepo]
				case "missing publication timestamp":
					newer.PublishedAt = time.Time{}
				case "zero database object generation":
					newer.Database.ObjectGeneration = 0
				case "database metadata size mismatch":
					ref := newer.Database
					version := strconv.FormatInt(ref.ObjectGeneration, 10)
					fixture.setObject(t, gateObjectKey{bucket, ref.Object, version}, map[string]string{
						"bucket": bucket, "name": ref.Object, "generation": version, "size": "103",
					})
				}
				fixture.index(t, bucket, gateRepo, gateTestIndex(older, newer))
				if tc.name == "mis-cased withdrawal" {
					key := gateObjectKey{bucket, gateIndexName(gateRepo), ""}
					member := []byte(`"withdrawn":false`)
					body := fixture.objects[key]
					if bytes.Count(body, member) != 2 {
						t.Fatalf("expected one canonical withdrawal field per entry: %s", body)
					}
					start := bytes.LastIndex(body, member)
					copy(body[start:], []byte(`"Withdrawn":false`))
				}
				if tc.name == "null generation" {
					key := gateObjectKey{bucket, gateIndexName(gateRepo), ""}
					member := []byte(`"generation":"` + gateNewer + `"`)
					if !bytes.Contains(fixture.objects[key], member) {
						t.Fatal("fixture omitted the newer generation")
					}
					fixture.objects[key] = bytes.Replace(fixture.objects[key], member, []byte(`"generation":null`), 1)
				}
			}
			store, lagClient := gateTestClients(t, fixture, true, time.Now().Add(-2*time.Hour))
			for _, bucket := range gateBuckets {
				entry, err := store.NewestUsable(t.Context(), bucket, gateRepo, gateRepositoryIDs[gateRepo], gateHash)
				if tc.reason == "" {
					if err != nil || entry.Generation != gateNewer {
						t.Errorf("NewestUsable in %s = %q, %v, want %q", bucket, entry.Generation, err, gateNewer)
					}
				} else if err == nil || !strings.Contains(err.Error(), tc.reason) {
					t.Errorf("NewestUsable in %s = %q, %v, want reason %q", bucket, entry.Generation, err, tc.reason)
				}
				if tc.generation != "" && (entry.Generation != "" || err == nil || !strings.Contains(err.Error(), "generation "+tc.generation)) {
					t.Errorf("NewestUsable in %s = %q, %v, want no selection and diagnostic for generation %s", bucket, entry.Generation, err, tc.generation)
				}
			}
			image, err := ImageEngine(t.Context(), gateImage, gateImageEnv(t, gateDescriptor))
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			err = Ready(t.Context(), store, gateBuckets, image, lagClient, &out)
			if (err != nil) != (tc.reason != "") {
				t.Fatalf("Ready = %v, want reason %q for both buckets\n%s", err, tc.reason, &out)
			}
			lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
			if len(lines) != len(gateBuckets) {
				t.Fatalf("Ready returned %d lines for %d buckets:\n%s", len(lines), len(gateBuckets), &out)
			}
			for _, bucket := range gateBuckets {
				prefix := "repo=" + gateRepo + " bucket=" + bucket + " status="
				if tc.reason == "" {
					checkGateLine(t, lines, prefix+"ready", "generation="+gateNewer)
				} else {
					checkGateLine(t, lines, prefix+"not-ready", tc.reason)
					if tc.generation != "" {
						checkGateLine(t, lines, prefix+"not-ready", "generation "+tc.generation)
					}
				}
			}
		})
	}
}

func TestReadyFailsAtExactCutoff(t *testing.T) {
	fixture := gateStorageFixture{objects: make(map[gateObjectKey][]byte)}
	bucket := gateBuckets["west"]
	entry := fixture.entry(t, bucket, gateRepo, gateGeneration, gateOld, 1)
	fixture.index(t, bucket, gateRepo, gateTestIndex(entry))
	pushedAt := time.Date(2026, 4, 15, 12, 0, 0, 0, time.UTC)
	store, lagClient := gateTestClients(t, fixture, true, pushedAt)
	source := readySource{branch: gateBranch, repositoryID: gateRepositoryIDs[gateRepo]}
	registration := engineRegistration{Hash: gateHash, Release: gateRelease, SettingsDigest: gateSettingsDigest}
	for _, age := range []time.Duration{time.Hour - time.Nanosecond, time.Hour} {
		_, _, err := readyBase(t.Context(), store, bucket, gateRepo, source, registration, lagClient, pushedAt.Add(age))
		if (err != nil) != (age == time.Hour) {
			t.Errorf("readiness at lag %s returned %v", age, err)
		}
	}
}

func TestReadyComparesRegistrationWithImageIdentity(t *testing.T) {
	settings := map[string]string{"CODEGRAPH_PARSE_TIMEOUT_MS": "15000"}
	encoded, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(encoded))
	consumerEnv := []string{"# consumer settings", "CODEGRAPH_SHARED_CONFIG=/store/shared.json", "  CODEGRAPH_PARSE_TIMEOUT_MS=15000"}
	for _, tc := range []struct {
		name, descriptor, release, gateSetting, failure string
		env                                             []string
		override                                        map[string]any
	}{
		{name: "matching image", env: consumerEnv},
		{name: "setting passed through from the gate environment", env: []string{"CODEGRAPH_PARSE_TIMEOUT_MS"}, gateSetting: "15000"},
		{name: "release differs from image", env: consumerEnv, release: "v1.0.1", failure: "image engine release"},
		{name: "setting differs from image", env: []string{"CODEGRAPH_PARSE_TIMEOUT_MS=20000"}, failure: "image engine settings"},
		{name: "setting missing from image", env: []string{"CODEGRAPH_SHARED_CONFIG=/store/shared.json"}, failure: "image engine settings"},
		{name: "image without CLI version", descriptor: `{"version":"1.0.0"}`, env: consumerEnv, failure: "no CLI version"},
		{name: "malformed environment file", env: []string{"CODEGRAPH_PARSE_TIMEOUT_MS =15000"}, failure: "contains whitespace"},
		{name: "row set differs from request", env: consumerEnv, override: map[string]any{"test": true}, failure: "row set"},
		{name: "bucket pair differs from request", env: consumerEnv, failure: "bucket pair",
			override: map[string]any{"buckets": BucketPair{"central": gateBuckets["west"], "west": gateBuckets["central"]}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release := tc.release
			if release == "" {
				release = gateRelease
			}
			descriptor := tc.descriptor
			if descriptor == "" {
				descriptor = gateDescriptor
			}
			if tc.gateSetting != "" {
				t.Setenv("CODEGRAPH_PARSE_TIMEOUT_MS", tc.gateSetting)
			}
			fixture := gateStorageFixture{objects: make(map[gateObjectKey][]byte)}
			for _, bucket := range gateBuckets {
				fixture.sources(t, bucket, 1, gateRepo)
				index := gateTestIndex(fixture.entry(t, bucket, gateRepo, gateGeneration, gateHead, 1))
				index.Engine.Release, index.Engine.Settings = release, settings
				fixture.index(t, bucket, gateRepo, index)
			}
			registration := map[string]any{"release": release, "settings_digest": digest}
			maps.Copy(registration, tc.override)
			gateServeRegistration(t, registration)
			store, lagClient := gateTestClients(t, fixture, true, time.Now().Add(-2*time.Hour))
			var out bytes.Buffer
			image, err := ImageEngine(t.Context(), gateImage, gateImageEnv(t, descriptor, tc.env...))
			if err == nil {
				err = Ready(t.Context(), store, gateBuckets, image, lagClient, &out)
			}
			if tc.failure == "" {
				if err != nil {
					t.Fatalf("gate = %v, want ready\n%s", err, &out)
				}
				lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
				for _, bucket := range gateBuckets {
					checkGateLine(t, lines, "repo="+gateRepo+" bucket="+bucket+" status=ready", "generation="+gateGeneration)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.failure) {
				t.Fatalf("gate = %v, want refusal naming %q\n%s", err, tc.failure, &out)
			}
			if strings.Contains(out.String(), "status=ready") {
				t.Errorf("refused gate reported a ready base:\n%s", &out)
			}
		})
	}
}

func TestImageEngineUsesConsumerEnvironment(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	argv := filepath.Join(dir, "received")
	t.Setenv("DOCKER_TEST_ARGS", argv)
	fake := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$DOCKER_TEST_ARGS\"\nprintf '%s\\n' \"$DOCKER_TEST_STDOUT\"\nexit \"$DOCKER_TEST_STATUS\"\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	image := "example/image@sha256:" + gateHash
	envFile := filepath.Join(dir, "consumer env")
	if err := os.WriteFile(envFile, []byte("CODEGRAPH_PARSE_TIMEOUT_MS=15000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_TEST_STATUS", "0")
	t.Setenv("DOCKER_TEST_STDOUT", `{"engine":{"cli":"1.0.0"},"hash":"`+gateHash+`"}`)
	if got, err := ImageEngine(t.Context(), image, envFile); err != nil || !strings.Contains(fmt.Sprint(got), gateHash) {
		t.Fatalf("ImageEngine = %v, %v", got, err)
	}
	bytes, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	if want := "run\n--rm\n--env-file\n" + envFile + "\n--entrypoint\ncodegraph\n" + image + "\nbase\nengine-id\n"; string(bytes) != want {
		t.Fatalf("Docker arguments = %q, want %q", bytes, want)
	}
	t.Setenv("DOCKER_TEST_STDOUT", `{"engine":{},"hash":"wrong-hash"}`)
	if got, err := ImageEngine(t.Context(), image, envFile); err == nil || strings.Contains(fmt.Sprint(got), gateHash) {
		t.Fatalf("invalid engine identity = %v, %v", got, err)
	}
	t.Setenv("DOCKER_TEST_STDOUT", `{"engine":{},"hash":"`+gateHash+`"}`)
	t.Setenv("DOCKER_TEST_STATUS", "1")
	if got, err := ImageEngine(t.Context(), image, envFile); err == nil || strings.Contains(fmt.Sprint(got), gateHash) {
		t.Fatalf("failed Docker process = %v, %v", got, err)
	}
}
