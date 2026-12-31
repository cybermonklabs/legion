package codegraphbases

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/option"
)

func marksFixture(t *testing.T, handler http.HandlerFunc) *storage.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := storage.NewClient(context.Background(), option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication(), storage.WithJSONReads())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	return client
}

func writeMarksIndex(w http.ResponseWriter, engine, withdrawn string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Goog-Generation", "42")
	fmt.Fprintf(w, `{"engine":{"hash":%q,"release":"v1.2.3","settings":{}},"entries":[],"withdrawn":[%q],"retired":[]}`, engine, withdrawn)
}

func writeMarksWithdrawals(w http.ResponseWriter, engine string, withdrawn []string) {
	quoted := make([]string, len(withdrawn))
	for i, generation := range withdrawn {
		quoted[i] = fmt.Sprintf("%q", generation)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Goog-Generation", "42")
	fmt.Fprintf(w, `{"engine":{"hash":%q,"release":"v1.2.3","settings":{}},"entries":[],"withdrawn":[%s],"retired":[]}`, engine, strings.Join(quoted, ","))
}

type marksWithdrawalRecord struct {
	index, generation string
}

func assertMarksWithdrawalLog(t *testing.T, log string, records []marksWithdrawalRecord, unlisted ...string) {
	t.Helper()
	lines := strings.Split(log, "\n")
	for _, record := range records {
		named := 0
		for _, line := range lines {
			if strings.Contains(line, record.index) && strings.Contains(line, record.generation) {
				named++
			}
		}
		if named != 1 {
			t.Errorf("marks logged %d lines naming %s and generation %s, want 1; log %q", named, record.index, record.generation, log)
		}
	}
	for _, generation := range unlisted {
		if strings.Contains(log, generation) {
			t.Errorf("marks logged generation %s that no index lists as withdrawn; log %q", generation, log)
		}
	}
}

func marksScopedTombstone(repoDir, generation string) string {
	return filepath.Join(repoDir, "withdrawn", "by-repository", "123456789", generation)
}

func marksClock(t *testing.T, root, engine string) map[string]map[string]int64 {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, engine, "marks-read"))
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]map[string]int64
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestMarksTracksRepositoryFreshnessIndependentlyInOneBucket(t *testing.T) {
	root := t.TempDir()
	identity := prepareContractIdentity(1000)
	engine := identity.index.Hash
	const bucket = "fixture-west"
	const failedKey = "v1/forge.example/team/project/repositories/123456789"
	const successfulKey = "v1/forge.example/team/other/repositories/123456790"
	marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleGeneration, bucket, objectTestRepositoryID)
	marksInstalledBase(t, root, identity, "forge.example/team/other", lifecycleGeneration, bucket, objectTestRepositoryID+1)
	failedMark := filepath.Join(root, engine, lifecycleRepo, "bases", lifecycleGeneration, "withdrawn")
	lifecycleWrite(t, failedMark, "")
	clockPath := filepath.Join(root, engine, "marks-read")
	lifecycleWrite(t, clockPath, `{"v1/forge.example/team/project/repositories/123456789":{"fixture-west":1234},"v1/forge.example/team/other/repositories/123456790":{"fixture-west":5678}}`)
	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/storage/v1/b/fixture-west/o/" + failedKey + "/engines/" + engine + "/index.json":
			storageTestHTTPError(w, http.StatusForbidden, "one repository is unavailable")
		case "/storage/v1/b/fixture-west/o/" + successfulKey + "/engines/" + engine + "/index.json":
			writeMarksIndex(w, engine, lifecycleGeneration)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	c := Consumer{Root: root, Objects: Store{Client: client}}
	before := time.Now().UnixMilli()
	runErr := c.Marks(t.Context())
	clock, err := readJSONFile[map[string]map[string]int64](clockPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := clock[failedKey][bucket]; got != 1234 {
		t.Errorf("failed repository clock = %d, want unchanged 1234", got)
	}
	if got := clock[successfulKey][bucket]; got <= 5678 || got < before || got > time.Now().UnixMilli() {
		t.Errorf("successful repository clock = %d, want a new Unix millisecond timestamp", got)
	}
	if runErr != nil {
		t.Errorf("marks returned %v", runErr)
	}
	lifecycleExists(t, failedMark, true)
	lifecycleExists(t, filepath.Join(root, engine, "forge.example/team/other", "bases", lifecycleGeneration, "withdrawn"), true)
}

func TestMarksAppliesWithdrawalsWithAnInvalidSiblingGeneration(t *testing.T) {
	const bucket = "fixture-west"
	const repoKey = "v1/forge.example/team/project/repositories/123456789"
	const previousRead = 1234
	for _, tc := range []struct {
		name           string
		generationJSON string
		complete       bool
	}{
		{"canonical", `"` + lifecycleOtherGeneration + `"`, true},
		{"invalid string", `"../outside-staging"`, false},
		{"null", `null`, false},
		{"number", `12`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			identity := prepareContractIdentity(1000)
			engine := identity.index.Hash
			repoDir := filepath.Join(root, engine, lifecycleRepo)
			marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleGeneration, bucket, objectTestRepositoryID)
			lifecycleWrite(t, filepath.Join(root, engine, "marks-read"), `{"`+repoKey+`":{"fixture-west":1234}}`)

			client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/storage/v1/b/"+bucket+"/o/"+repoKey+"/engines/"+engine+"/index.json" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-Goog-Generation", "42")
				fmt.Fprintf(w, `{"engine":{"hash":%q,"release":"v1.2.3","settings":{}},"entries":[{"generation":%s,"repositoryId":123456789,"runSequence":1,"publishedAt":"2026-01-01T00:00:00Z","withdrawn":false,"raw":{"size":1,"sha256":%q}}],"withdrawn":[%q],"retired":[]}`, engine, tc.generationJSON, strings.Repeat("a", 64), lifecycleGeneration)
			})
			c := Consumer{Root: root, Objects: Store{Client: client}}
			before := time.Now().UnixMilli()
			if err := c.Marks(t.Context()); err != nil {
				t.Fatal(err)
			}
			lifecycleExists(t, filepath.Join(repoDir, "withdrawn", lifecycleGeneration), true)
			lifecycleExists(t, filepath.Join(repoDir, "bases", lifecycleGeneration, "withdrawn"), true)
			got := marksClock(t, root, engine)[repoKey][bucket]
			if tc.complete {
				if got < before || got > time.Now().UnixMilli() {
					t.Errorf("complete index clock = %d, want a recent observation", got)
				}
			} else if got != previousRead {
				t.Errorf("incomplete index clock = %d, want unchanged %d", got, previousRead)
			}
		})
	}
}

func TestMarksAppliesWithdrawalFromMalformedEntry(t *testing.T) {
	const bucket = "fixture-west"
	const repoKey = "v1/forge.example/team/project/repositories/123456789"
	const previousRead = 1234
	root := t.TempDir()
	identity := prepareContractIdentity(1000)
	engine := identity.index.Hash
	repoDir := filepath.Join(root, engine, lifecycleRepo)
	base := filepath.Join(repoDir, "bases", lifecycleGeneration)
	marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleGeneration, bucket, objectTestRepositoryID)
	if _, err := localManifest(base, lifecycleRepo, objectTestRepositoryID, engine, lifecycleGeneration); err != nil {
		t.Fatalf("installed base is ineligible before reading the withdrawal: %v", err)
	}
	lifecycleWrite(t, filepath.Join(root, engine, "marks-read"), fmt.Sprintf(`{%q:{%q:%d}}`, repoKey, bucket, previousRead))

	indexPath := "/storage/v1/b/" + bucket + "/o/" + repoKey + "/engines/" + engine + "/index.json"
	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != indexPath {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Goog-Generation", "42")
		fmt.Fprintf(w, `{"engine":{"hash":%q,"release":"v1.2.3","settings":{}},"entries":[{"generation":%q,"repositoryId":%d,"runSequence":1,"publishedAt":12,"withdrawn":true}],"withdrawn":[],"retired":[]}`, engine, lifecycleGeneration, objectTestRepositoryID)
	})
	var log bytes.Buffer
	c := Consumer{Root: root, Objects: Store{Client: client}, Log: &log}
	if err := c.Marks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "skipped malformed entries") {
		t.Errorf("expected an incomplete index read, got log %q", log.String())
	}
	if got := marksClock(t, root, engine)[repoKey][bucket]; got != previousRead {
		t.Errorf("incomplete index clock = %d, want unchanged %d", got, previousRead)
	}
	for _, mark := range []string{filepath.Join(repoDir, "withdrawn", lifecycleGeneration), filepath.Join(base, "withdrawn")} {
		if _, err := os.Stat(mark); err != nil {
			t.Errorf("expected withdrawal mark at %s: %v", mark, err)
		}
	}
}

func TestMarksIgnoresLegacyBucketClock(t *testing.T) {
	root := t.TempDir()
	identity := prepareContractIdentity(1000)
	engine := identity.index.Hash
	const bucket = "fixture-west"
	const repoKey = "v1/forge.example/team/project/repositories/123456789"
	marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleGeneration, bucket, objectTestRepositoryID)
	clockPath := filepath.Join(root, engine, "marks-read")
	lifecycleWrite(t, clockPath, `{"fixture-west":9223372036854775807}`)
	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/storage/v1/b/fixture-west/o/"+repoKey+"/engines/"+engine+"/index.json" {
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		writeMarksIndex(w, engine, lifecycleOtherGeneration)
	})
	c := Consumer{Root: root, Objects: Store{Client: client}}
	before := time.Now().UnixMilli()
	if err := c.Marks(t.Context()); err != nil {
		t.Fatal(err)
	}
	clock, err := readJSONFile[map[string]map[string]int64](clockPath)
	if err != nil {
		t.Fatalf("cannot read repository clocks after an index read: %v", err)
	}
	if got := clock[repoKey][bucket]; got < before || got > time.Now().UnixMilli() {
		t.Fatalf("repository clock = %d, want a recent observation", got)
	}
}

func TestMarksMaterializesWithdrawalForListedRepositoryWithoutBases(t *testing.T) {
	root := t.TempDir()
	engine := prepareContractIdentity(1000).index.Hash
	engineDir := filepath.Join(root, engine)
	if err := os.Mkdir(engineDir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
	repoDir := filepath.Join(engineDir, lifecycleRepo)
	lifecycleExists(t, repoDir, false)
	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/storage/v1/b/fixture-west/o/v1/sources.json":
			w.Header().Set("X-Goog-Generation", "42")
			_, _ = w.Write([]byte(`{"revision":1,"sources":[{"repo":"forge.example/team/project","repositoryId":123456789,"defaultBranch":"main"}]}`))
		case "/storage/v1/b/fixture-west/o/v1/forge.example/team/project/repositories/123456789/engines/" + engine + "/index.json":
			writeMarksIndex(w, engine, lifecycleGeneration)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	c := Consumer{Root: root, Objects: Store{Client: client}, Buckets: BucketPair{"west": "fixture-west"}}
	if err := c.Marks(t.Context()); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(repoDir, "withdrawn", lifecycleGeneration), true)
	lifecycleExists(t, filepath.Join(repoDir, "bases"), false)
}

func TestMarksUsesVerifiedInstalledIdentityDuringSourceListOutage(t *testing.T) {
	root := t.TempDir()
	engine := prepareContractIdentity(1000)
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
	const bucket = "fixture-west"
	base := filepath.Join(root, engine.index.Hash, lifecycleRepo, "bases", lifecycleGeneration)
	marksInstalledBase(t, root, engine, lifecycleRepo, lifecycleGeneration, bucket, objectTestRepositoryID)
	legacy := filepath.Join(root, engine.index.Hash, lifecycleRepo, "bases", lifecycleOtherGeneration)
	marksInstalledBase(t, root, engine, lifecycleRepo, lifecycleOtherGeneration, bucket, 0)
	lifecycleWrite(t, filepath.Join(base, "selection.json"), `{"repositoryId":123456790}`)
	var verifiedReads atomic.Int32
	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/storage/v1/b/fixture-west/o/v1/sources.json":
			storageTestHTTPError(w, http.StatusForbidden, "source list unavailable")
		case "/storage/v1/b/fixture-west/o/v1/forge.example/team/project/repositories/123456789/engines/" + engine.index.Hash + "/index.json":
			verifiedReads.Add(1)
			writeMarksIndex(w, engine.index.Hash, lifecycleGeneration)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	c := Consumer{Root: root, Objects: Store{Client: client}, Buckets: BucketPair{"west": bucket}}
	if err := c.Marks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if verifiedReads.Load() == 0 {
		t.Fatal("marks never read the index for the repository ID in the installed manifest")
	}
	lifecycleExists(t, filepath.Join(base, "withdrawn"), true)
	lifecycleExists(t, filepath.Join(legacy, "withdrawn"), false)
}

func TestMarksDoesNotRelabelOldInstalledBaseFromCurrentList(t *testing.T) {
	root := t.TempDir()
	engine := prepareContractIdentity(1000)
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
	const bucket = "fixture-west"
	base := filepath.Join(root, engine.index.Hash, lifecycleRepo, "bases", lifecycleGeneration)
	marksInstalledBase(t, root, engine, lifecycleRepo, lifecycleGeneration, bucket, objectTestRepositoryID)
	var currentReads atomic.Int32
	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/storage/v1/b/fixture-west/o/v1/sources.json":
			w.Header().Set("X-Goog-Generation", "42")
			_, _ = w.Write([]byte(`{"revision":8,"sources":[{"repo":"forge.example/team/project","repositoryId":123456790,"defaultBranch":"main"}]}`))
		case "/storage/v1/b/fixture-west/o/v1/forge.example/team/project/repositories/123456790/engines/" + engine.index.Hash + "/index.json":
			currentReads.Add(1)
			writeMarksIndex(w, engine.index.Hash, lifecycleGeneration)
		case "/storage/v1/b/fixture-west/o/v1/forge.example/team/project/repositories/123456789/engines/" + engine.index.Hash + "/index.json":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Goog-Generation", "42")
			fmt.Fprintf(w, `{"engine":{"hash":%q,"release":"v1.2.3","settings":{}},"entries":[],"withdrawn":[],"retired":[]}`, engine.index.Hash)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	c := Consumer{Root: root, Objects: Store{Client: client}, Buckets: BucketPair{"west": bucket}}
	if err := c.Marks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if currentReads.Load() == 0 {
		t.Fatal("marks never read the current repository ID from the verified source list")
	}
	lifecycleExists(t, filepath.Join(base, "withdrawn"), false)
	lifecycleExists(t, filepath.Join(root, engine.index.Hash, lifecycleRepo, "withdrawn", lifecycleGeneration), false)
}

func marksInstalledBase(t *testing.T, root string, engine prepareContractEngine, repo, generation, bucket string, id int64) {
	t.Helper()
	dir := filepath.Join(root, engine.index.Hash, repo, "bases", generation)
	lifecycleWrite(t, filepath.Join(dir, "source-bucket"), bucket+"\n")
	lifecycleWrite(t, filepath.Join(dir, "lease"), "")
	lifecycleWrite(t, filepath.Join(dir, "manifest.json"), fmt.Sprintf(
		`{"repo":%q,"repositoryId":%d,"generation":%q,"commit":%q,"tree":%q,"engine":%s}`,
		repo, id, generation, objectTestCommit, objectTestTree, engine.manifest))
	if err := os.WriteFile(filepath.Join(dir, "codegraph.db"), []byte("sealed graph fixture"), 0400); err != nil {
		t.Fatal(err)
	}
}

func TestMarksUsesEachGenerationsSupplyingBucket(t *testing.T) {
	const repoKey = "v1/forge.example/team/project/repositories/123456789"
	const absentGeneration = "00000000-0000-4000-8000-000000000099"
	root := t.TempDir()
	identity := prepareContractIdentity(1000)
	engine := identity.index.Hash
	indexObject := repoKey + "/engines/" + engine + "/index.json"
	repoDir := filepath.Join(root, engine, lifecycleRepo)
	primary := filepath.Join(repoDir, "bases", lifecycleGeneration)
	fallback := filepath.Join(repoDir, "bases", lifecycleOtherGeneration)
	marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleGeneration, "fixture-west", objectTestRepositoryID)
	marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleOtherGeneration, "fixture-central", objectTestRepositoryID)
	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/o/"+indexObject) || r.Method != http.MethodGet {
			t.Errorf("unexpected index request %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected index", http.StatusBadRequest)
			return
		}
		switch {
		case strings.Contains(r.URL.Path, "/b/fixture-west/"):
			writeMarksIndex(w, engine, absentGeneration)
		case strings.Contains(r.URL.Path, "/b/fixture-central/"):
			writeMarksIndex(w, engine, lifecycleGeneration)
		default:
			t.Errorf("unexpected bucket in %s", r.URL.Path)
			http.Error(w, "unexpected bucket", http.StatusBadRequest)
		}
	})
	var log bytes.Buffer
	c := Consumer{Root: root, Objects: Store{Client: client}, Log: &log}
	before := time.Now().UnixMilli()
	if err := c.Marks(context.Background()); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(primary, "withdrawn"), true)
	lifecycleExists(t, marksScopedTombstone(repoDir, lifecycleGeneration), true)
	lifecycleExists(t, filepath.Join(repoDir, "withdrawn", lifecycleGeneration), true)
	lifecycleExists(t, marksScopedTombstone(repoDir, absentGeneration), true)
	lifecycleExists(t, filepath.Join(fallback, "withdrawn"), false)
	lifecycleExists(t, marksScopedTombstone(repoDir, lifecycleOtherGeneration), false)
	lifecycleExists(t, filepath.Join(repoDir, "withdrawn", lifecycleOtherGeneration), false)
	assertMarksWithdrawalLog(t, log.String(), []marksWithdrawalRecord{
		{"gs://fixture-central/" + indexObject, lifecycleGeneration},
		{"gs://fixture-west/" + indexObject, absentGeneration},
	}, lifecycleOtherGeneration)
	clock := marksClock(t, root, engine)[repoKey]
	for _, bucket := range []string{"fixture-west", "fixture-central"} {
		if clock[bucket] < before || clock[bucket] > time.Now().UnixMilli() {
			t.Errorf("%s clock = %d, want a recent Unix millisecond timestamp", bucket, clock[bucket])
		}
	}

	log.Reset()

	client = marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/b/fixture-central/") {
			writeMarksIndex(w, engine, absentGeneration)
			return
		}
		writeMarksIndex(w, engine, lifecycleOtherGeneration)
	})
	c.Objects.Client = client
	lease, err := lockRepo(context.Background(), root, lifecycleRepo)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if err := c.applyMarks(context.Background(), engine, lifecycleRepo, objectTestRepositoryID); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(primary, "withdrawn"), true)
	lifecycleExists(t, filepath.Join(fallback, "withdrawn"), true)
	lifecycleExists(t, marksScopedTombstone(repoDir, lifecycleOtherGeneration), true)
	assertMarksWithdrawalLog(t, log.String(), []marksWithdrawalRecord{{"gs://fixture-central/" + indexObject, lifecycleOtherGeneration}}, lifecycleGeneration)
	if after := marksClock(t, root, engine)[repoKey]; after["fixture-west"] != clock["fixture-west"] || after["fixture-central"] != clock["fixture-central"] {
		t.Fatalf("selection read advanced the repository clock from %v to %v", clock, after)
	}
}

func TestMarksHonoursWithdrawalFromEveryIndex(t *testing.T) {
	const west, central = "fixture-west", "fixture-central"
	const repoKey = "v1/forge.example/team/project/repositories/123456789"
	const absentGeneration = "00000000-0000-4000-8000-000000000003"
	const priorRead = 1234
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
	for _, tc := range []struct {
		name       string
		suppliers  map[string]string
		buckets    BucketPair
		unreadable string
		listed     map[string][]string
	}{
		{
			name:      "west_lists_central_supplied_generation",
			suppliers: map[string]string{lifecycleGeneration: west, lifecycleOtherGeneration: central},
			listed:    map[string][]string{west: {lifecycleOtherGeneration}, central: {}},
		},
		{
			name:       "central_lists_west_supplied_generation_while_west_is_unreadable",
			suppliers:  map[string]string{lifecycleGeneration: west},
			buckets:    BucketPair{"us-west1": west, "us-central1": central},
			unreadable: west,
			listed:     map[string][]string{central: {lifecycleGeneration}},
		},
		{
			name:      "withdrawn_generation_absent_from_store",
			suppliers: map[string]string{lifecycleGeneration: west, lifecycleOtherGeneration: central},
			listed:    map[string][]string{west: {absentGeneration}, central: {}},
		},
		{
			name:      "no_index_lists_a_generation",
			suppliers: map[string]string{lifecycleGeneration: west, lifecycleOtherGeneration: central},
			listed:    map[string][]string{west: {}, central: {}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			identity := prepareContractIdentity(1000)
			engine := identity.index.Hash
			repoDir := filepath.Join(root, engine, lifecycleRepo)
			indexObject := repoKey + "/engines/" + engine + "/index.json"
			prior := make(map[string]int64)
			for generation, bucket := range tc.suppliers {
				marksInstalledBase(t, root, identity, lifecycleRepo, generation, bucket, objectTestRepositoryID)
				prior[bucket] = priorRead
			}
			if err := writeJSONFile(filepath.Join(root, engine, "marks-read"), map[string]map[string]int64{repoKey: prior}); err != nil {
				t.Fatal(err)
			}
			client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
				bucket, object, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/storage/v1/b/"), "/o/")
				switch {
				case !ok || r.Method != http.MethodGet:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				case object == "v1/sources.json":
					w.Header().Set("X-Goog-Generation", "42")
					fmt.Fprintf(w, `{"revision":1,"sources":[{"repo":%q,"repositoryId":%d,"defaultBranch":"main"}]}`, lifecycleRepo, objectTestRepositoryID)
				case object != indexObject:
					t.Errorf("unexpected object request %s", r.URL.Path)
					http.NotFound(w, r)
				case bucket == tc.unreadable:
					storageTestHTTPError(w, http.StatusForbidden, "supplying index unreadable")
				default:
					withdrawn, known := tc.listed[bucket]
					if !known {
						t.Errorf("unexpected index request %s", r.URL.Path)
						http.NotFound(w, r)
						return
					}
					writeMarksWithdrawals(w, engine, withdrawn)
				}
			})
			var log bytes.Buffer
			c := Consumer{Root: root, Objects: Store{Client: client}, Buckets: tc.buckets, Log: &log}
			before := time.Now().UnixMilli()
			err := c.Marks(t.Context())
			after := time.Now().UnixMilli()
			if tc.unreadable == "" && err != nil {
				t.Fatalf("marks returned %v", err)
			}
			if tc.unreadable != "" && (err == nil || !strings.Contains(err.Error(), tc.unreadable)) {
				t.Errorf("marks hid the unreadable supplying index in %s: %v", tc.unreadable, err)
			}

			listed := make(map[string]bool)
			var records []marksWithdrawalRecord
			for bucket, generations := range tc.listed {
				for _, generation := range generations {
					listed[generation] = true
					records = append(records, marksWithdrawalRecord{"gs://" + bucket + "/" + indexObject, generation})
				}
			}
			for generation := range listed {
				lifecycleExists(t, marksScopedTombstone(repoDir, generation), true)
				lifecycleExists(t, filepath.Join(repoDir, "withdrawn", generation), true)
				if _, held := tc.suppliers[generation]; held {
					lifecycleExists(t, filepath.Join(repoDir, "bases", generation, "withdrawn"), true)
				} else {
					lifecycleExists(t, filepath.Join(repoDir, "bases", generation), false)
				}
			}
			var unlisted []string
			for generation := range tc.suppliers {
				if listed[generation] {
					continue
				}
				unlisted = append(unlisted, generation)
				lifecycleExists(t, marksScopedTombstone(repoDir, generation), false)
				lifecycleExists(t, filepath.Join(repoDir, "withdrawn", generation), false)
				lifecycleExists(t, filepath.Join(repoDir, "bases", generation, "withdrawn"), false)
			}
			assertMarksWithdrawalLog(t, log.String(), records, unlisted...)

			clock := marksClock(t, root, engine)[repoKey]
			if len(clock) != len(prior) {
				t.Errorf("repository clock = %v, want one entry for each supplying bucket in %v", clock, prior)
			}
			for bucket := range prior {
				got := clock[bucket]
				if bucket == tc.unreadable {
					if got != priorRead {
						t.Errorf("unreadable %s clock = %d, want unchanged %d", bucket, got, priorRead)
					}
				} else if got <= priorRead || got < before || got > after {
					t.Errorf("%s clock = %d, want a fresh observation in [%d, %d]", bucket, got, before, after)
				}
			}
		})
	}
}

func TestMarksAdvancesClockDespiteMissingNonsupplyingIndexes(t *testing.T) {
	root := t.TempDir()
	identity := prepareContractIdentity(1000)
	engine := identity.index.Hash
	const otherRepo = "forge.example/team/other"
	marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleGeneration, "fixture-west", objectTestRepositoryID)
	marksInstalledBase(t, root, identity, otherRepo, lifecycleGeneration, "fixture-central", objectTestRepositoryID+1)
	lifecycleWrite(t, filepath.Join(root, engine, "marks-read"), `{"v1/forge.example/team/project/repositories/123456789":{"fixture-west":1234},"v1/forge.example/team/other/repositories/123456790":{"fixture-central":5678}}`)

	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/b/fixture-west/o/v1/forge.example/team/project/repositories/123456789/engines/"+engine+"/index.json") ||
			strings.HasSuffix(r.URL.Path, "/b/fixture-central/o/v1/forge.example/team/other/repositories/123456790/engines/"+engine+"/index.json") {
			writeMarksIndex(w, engine, lifecycleOtherGeneration)
			return
		}
		http.NotFound(w, r)
	})
	buckets := BucketPair{"us-west1": "fixture-west", "us-central1": "fixture-central"}
	c := Consumer{Root: root, Objects: Store{Client: client}, Buckets: buckets}
	before := time.Now().UnixMilli()
	if err := c.Marks(t.Context()); err != nil {
		t.Fatal(err)
	}
	clock := marksClock(t, root, engine)
	for key, bucket := range map[string]string{
		"v1/forge.example/team/project/repositories/123456789": "fixture-west",
		"v1/forge.example/team/other/repositories/123456790":   "fixture-central",
	} {
		if got := clock[key][bucket]; got < before || got > time.Now().UnixMilli() {
			t.Errorf("%s %s clock = %d, want a recent Unix millisecond timestamp", key, bucket, got)
		}
		if len(clock[key]) != 1 {
			t.Errorf("%s recorded a clock for a nonsupplying index: %v", key, clock[key])
		}
	}
}

func TestMarksReadsLaterSupplierBeforeOptionalIndexTimeout(t *testing.T) {
	root := t.TempDir()
	identity := prepareContractIdentity(1000)
	engine := identity.index.Hash
	const laterRepo = "forge.example/team/zz-later"
	marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleGeneration, "fixture-west", objectTestRepositoryID)
	marksInstalledBase(t, root, identity, laterRepo, lifecycleGeneration, "fixture-west", objectTestRepositoryID+1)
	var optionalStarted atomic.Bool
	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/b/fixture-east/o/v1/forge.example/team/project/repositories/123456789/engines/"+engine+"/index.json"):
			optionalStarted.Store(true)
			<-r.Context().Done()
		case strings.HasSuffix(r.URL.Path, "/b/fixture-west/o/v1/forge.example/team/zz-later/repositories/123456790/engines/"+engine+"/index.json"):
			writeMarksIndex(w, engine, lifecycleGeneration)
		case strings.HasSuffix(r.URL.Path, "/b/fixture-west/o/v1/forge.example/team/project/repositories/123456789/engines/"+engine+"/index.json"):
			writeMarksIndex(w, engine, lifecycleOtherGeneration)
		default:
			http.NotFound(w, r)
		}
	})
	buckets := BucketPair{"us-west1": "fixture-west", "us-central1": "fixture-east"}
	c := Consumer{Root: root, Objects: Store{Client: client}, Buckets: buckets}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := c.Marks(ctx); err != nil {
		t.Fatal(err)
	}
	if !optionalStarted.Load() {
		t.Fatal("the timed-out optional index was never attempted")
	}
	lifecycleExists(t, filepath.Join(root, engine, laterRepo, "bases", lifecycleGeneration, "withdrawn"), true)
}

func TestMarksAppliesReachableWithdrawalWhileOtherSuppliersTimeOut(t *testing.T) {
	root := t.TempDir()
	identity := prepareContractIdentity(1000)
	engine := identity.index.Hash
	const reachable = "forge.example/team/zz-reachable"
	for i, repo := range []string{"forge.example/team/a", "forge.example/team/b", "forge.example/team/c", reachable} {
		marksInstalledBase(t, root, identity, repo, lifecycleGeneration, "fixture-west", objectTestRepositoryID+int64(i))
	}
	lifecycleWrite(t, filepath.Join(root, engine, "marks-read"), `{"v1/forge.example/team/a/repositories/123456789":{"fixture-west":1234},"v1/forge.example/team/zz-reachable/repositories/123456792":{"fixture-west":5678}}`)
	var unreachableAttempts atomic.Int32
	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/o/v1/forge.example/team/zz-reachable/repositories/123456792/engines/"+engine+"/index.json") {
			writeMarksIndex(w, engine, lifecycleGeneration)
			return
		}
		unreachableAttempts.Add(1)
		<-r.Context().Done()
	})
	c := Consumer{Root: root, Objects: Store{Client: client}}
	before := time.Now().UnixMilli()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := c.Marks(ctx); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(root, engine, reachable, "bases", lifecycleGeneration, "withdrawn"), true)
	if got := unreachableAttempts.Load(); got != 3 {
		t.Errorf("attempted %d unreachable supplying reads, want three", got)
	}
	clock := marksClock(t, root, engine)
	if got := clock["v1/forge.example/team/a/repositories/123456789"]["fixture-west"]; got != 1234 {
		t.Errorf("timed-out repository clock = %d, want unchanged 1234", got)
	}
	if got := clock["v1/forge.example/team/zz-reachable/repositories/123456792"]["fixture-west"]; got < before || got > time.Now().UnixMilli() {
		t.Errorf("reachable repository clock = %d, want a recent observation", got)
	}
}

func TestMarksLogsEachFailedReadAndPreservesMarksAndClock(t *testing.T) {
	root := t.TempDir()
	identity := prepareContractIdentity(1000)
	engine := identity.index.Hash
	otherRepo := "forge.example/team/other"
	thirdRepo := "forge.example/team/third"
	base := filepath.Join(root, engine, lifecycleRepo, "bases", lifecycleGeneration)
	other := filepath.Join(root, engine, otherRepo, "bases", lifecycleGeneration)
	third := filepath.Join(root, engine, thirdRepo, "bases", lifecycleGeneration)
	for i, repo := range []string{lifecycleRepo, otherRepo, thirdRepo} {
		marksInstalledBase(t, root, identity, repo, lifecycleGeneration, "fixture-west", objectTestRepositoryID+int64(i))
	}
	marksInstalledBase(t, root, identity, "forge.example/team/malformed", lifecycleGeneration, "fixture-west", 0)
	lifecycleWrite(t, filepath.Join(other, "withdrawn"), "")
	lifecycleWrite(t, filepath.Join(root, engine, "marks-read"), `{"v1/forge.example/team/other/repositories/123456790":{"fixture-west":1234},"v1/forge.example/team/third/repositories/123456791":{"fixture-west":5678}}`)
	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/o/v1/forge.example/team/project/repositories/123456789/engines/"+engine+"/index.json") {
			writeMarksIndex(w, engine, lifecycleGeneration)
			return
		}
		http.Error(w, "index outage", http.StatusForbidden)
	})
	var log bytes.Buffer
	c := Consumer{Root: root, Objects: Store{Client: client}, Log: &log}
	before := time.Now().UnixMilli()
	if err := c.Marks(context.Background()); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(base, "withdrawn"), true)
	lifecycleExists(t, filepath.Join(other, "withdrawn"), true)
	lifecycleExists(t, filepath.Join(third, "withdrawn"), false)
	clock := marksClock(t, root, engine)
	if clock["v1/forge.example/team/other/repositories/123456790"]["fixture-west"] != 1234 ||
		clock["v1/forge.example/team/third/repositories/123456791"]["fixture-west"] != 5678 {
		t.Errorf("failed index reads changed their repository clocks: %v", clock)
	}
	if got := clock["v1/forge.example/team/project/repositories/123456789"]["fixture-west"]; got < before || got > time.Now().UnixMilli() {
		t.Errorf("successful repository clock = %d, want a recent observation despite unreadable metadata and indexes", got)
	}
	if len(clock) != 3 {
		t.Errorf("expected observations for just the three verified repositories, got %v", clock)
	}
	for _, repo := range []string{otherRepo, thirdRepo} {
		if !strings.Contains(log.String(), repo) || !strings.Contains(log.String(), "fixture-west") || !strings.Contains(log.String(), "index outage") {
			t.Errorf("missing failed read of %s from fixture-west in %s", repo, log.String())
		}
	}
	c.Objects.Client = marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		writeMarksIndex(w, engine, lifecycleOtherGeneration)
	})
	if err := c.Marks(context.Background()); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(base, "withdrawn"), true)
	lifecycleExists(t, filepath.Join(other, "withdrawn"), true)
}

func TestMarksPersistsWithdrawalAfterTheBaseIsGone(t *testing.T) {
	root := t.TempDir()
	identity := prepareContractIdentity(1000)
	engine := identity.index.Hash
	repoDir := filepath.Join(root, engine, lifecycleRepo)
	base := filepath.Join(repoDir, "bases", lifecycleGeneration)
	marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleGeneration, "example-west", objectTestRepositoryID)
	var next atomic.Value
	next.Store(lifecycleGeneration)
	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/storage/v1/b/example-west/o/v1/sources.json":
			w.Header().Set("X-Goog-Generation", "42")
			_, _ = w.Write([]byte(`{"revision":1,"sources":[{"repo":"forge.example/team/project","repositoryId":123456789,"defaultBranch":"main"}]}`))
		case "/storage/v1/b/example-west/o/v1/forge.example/team/project/repositories/123456789/engines/" + engine + "/index.json":
			writeMarksIndex(w, engine, next.Load().(string))
		default:
			http.NotFound(w, r)
		}
	})
	c := Consumer{Root: root, Objects: Store{Client: client}, Buckets: BucketPair{"west": "example-west", "east": "example-east"}}
	if err := c.Marks(t.Context()); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(base, "withdrawn"), true)
	if err := os.RemoveAll(base); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(repoDir, "withdrawn", lifecycleGeneration), true)

	next.Store(lifecycleOtherGeneration)
	if err := c.Marks(t.Context()); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(repoDir, "withdrawn", lifecycleGeneration), true)
	lifecycleExists(t, filepath.Join(repoDir, "withdrawn", lifecycleOtherGeneration), true)
	lifecycleExists(t, filepath.Join(repoDir, "bases", lifecycleOtherGeneration), false)
}

func TestReadRepoMarksRefusesUnreadableInstalledIdentity(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		t.Run(fmt.Sprintf("corrupt=%t", corrupt), func(t *testing.T) {
			c := Consumer{Root: t.TempDir()}
			identity := prepareContractIdentity(1000)
			engine := identity.index.Hash
			const bucket = "fixture-west"
			marksInstalledBase(t, c.Root, identity, lifecycleRepo, lifecycleGeneration, bucket, objectTestRepositoryID)
			manifest := filepath.Join(c.Root, engine, lifecycleRepo, "bases", lifecycleGeneration, "manifest.json")
			if corrupt {
				lifecycleWrite(t, manifest, "{")
			}
			var requests atomic.Int32
			c.Objects.Client = marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				writeMarksIndex(w, engine, lifecycleGeneration)
			})
			result := c.readRepoMarks(t.Context(), engine, lifecycleRepo, 0, true, supplyingMarks)
			reads, err := result.reads, errors.Join(result.unavailable, result.err)
			if corrupt {
				if err == nil || !strings.Contains(err.Error(), "manifest.json") || len(reads) != 0 || requests.Load() != 0 {
					t.Errorf("unreadable installed identity returned a clean Marks observation: %v, %v, requests=%d", reads, err, requests.Load())
				}
			} else {
				if err != nil || len(reads) != 1 || requests.Load() != 1 {
					t.Errorf("readable installed identity did not refresh its supplier: %v, %v, requests=%d", reads, err, requests.Load())
				}
				lifecycleExists(t, filepath.Join(filepath.Dir(manifest), "withdrawn"), true)
			}
		})
	}
}

func TestMarkEngineDistinguishesOutageFromEmptyPopulation(t *testing.T) {
	for _, state := range []string{"empty", "healthy", "denied"} {
		t.Run(state, func(t *testing.T) {
			c := Consumer{Root: t.TempDir()}
			identity := prepareContractIdentity(1000)
			engine := identity.index.Hash
			if err := os.Mkdir(filepath.Join(c.Root, engine), 0700); err != nil {
				t.Fatal(err)
			}
			if state != "empty" {
				marksInstalledBase(t, c.Root, identity, lifecycleRepo, lifecycleGeneration, "fixture-west", objectTestRepositoryID)
			}
			var requests atomic.Int32
			c.Objects.Client = marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if state == "denied" {
					storageTestHTTPError(w, http.StatusForbidden, "observed supplier outage")
					return
				}
				writeMarksIndex(w, engine, lifecycleGeneration)
			})
			err := c.markEngine(t.Context(), engine, Sources{}, true, supplyingMarks)
			clock := filepath.Join(c.Root, engine, "marks-read")
			switch state {
			case "empty":
				if err != nil || requests.Load() != 0 {
					t.Errorf("readable empty engine was classified as an outage: %v, requests=%d", err, requests.Load())
				}
				lifecycleExists(t, clock, false)
			case "healthy":
				if err != nil || requests.Load() != 1 {
					t.Errorf("healthy supplier was not observed: %v, requests=%d", err, requests.Load())
				}
				lifecycleExists(t, clock, true)
			case "denied":
				if err == nil || !strings.Contains(err.Error(), "observed supplier outage") || requests.Load() != 1 {
					t.Errorf("supplier outage reported an empty engine as healthy: %v, requests=%d", err, requests.Load())
				}
				lifecycleExists(t, clock, false)
			}
		})
	}
}

func TestReadRepoMarksDistinguishesMissingIndexFromDeniedRead(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusForbidden} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var log bytes.Buffer
			c := Consumer{Root: t.TempDir(), Log: &log}
			identity := prepareContractIdentity(1000)
			engine := identity.index.Hash
			marksInstalledBase(t, c.Root, identity, lifecycleRepo, lifecycleGeneration, "fixture-west", objectTestRepositoryID)
			var requests atomic.Int32
			c.Objects.Client = marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				storageTestHTTPError(w, status, "expected index response")
			})
			result := c.readRepoMarks(t.Context(), engine, lifecycleRepo, 0, true, supplyingMarks)
			reads, err := result.reads, errors.Join(result.unavailable, result.err)
			if requests.Load() != 1 || len(reads) != 0 {
				t.Fatalf("wrong Marks input or freshness: requests=%d, reads=%v", requests.Load(), reads)
			}
			if status == http.StatusNotFound {
				if !errors.Is(err, storage.ErrObjectNotExist) ||
					!strings.Contains(log.String(), "read index for "+lifecycleRepo) ||
					!strings.Contains(log.String(), "fixture-west") ||
					!strings.Contains(log.String(), storage.ErrObjectNotExist.Error()) {
					t.Errorf("missing supplying index was not diagnosed: %v, %q", err, log.String())
				}
			} else if err == nil || !strings.Contains(err.Error(), "expected index response") {
				t.Errorf("denied index was indistinguishable from absence: %v, %q", err, log.String())
			}
		})
	}
}

func TestMarksDistinguishesMissingSupplierAuthorityFromOptionalIndex(t *testing.T) {
	for _, state := range []string{"healthy", "supplier-index-404", "missing-source-bucket"} {
		t.Run(state, func(t *testing.T) {
			t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
			fake, objects := newObjectTestStore(t)
			checkout, revision := prepareContractCheckout(t)
			identity := prepareContractIdentity(1000)
			engine := identity.index.Hash
			fixture := seedPrepareContractBase(t, fake, identity, 1, revision, []byte("installed fixture"))
			fake.putJSON(prepareContractIndexName(engine), Index{Engine: fixture.engine, Entries: []Entry{fixture.entry}})
			c := prepareContractConsumer(t, objects)
			prepareContractRun(t, c, checkout, fixture, fixture.entry.Database.Size)

			generation := fixture.entry.Generation
			repoDir := filepath.Join(c.Root, engine, objectTestRepo)
			base := filepath.Join(repoDir, "bases", generation)
			assertPrepareContractBase(t, base, fixture)
			oldTombstone := filepath.Join(repoDir, "withdrawn", generation)
			oldMark := filepath.Join(base, "withdrawn")
			lifecycleWrite(t, oldTombstone, "")
			lifecycleWrite(t, oldMark, "")
			marksInstalledBase(t, c.Root, identity, lifecycleRepo, lifecycleGeneration, objectTestBucket, objectTestRepositoryID+1)

			const optionalRepo = "forge.example/team/initial"
			const priorSupplierRead, priorHealthyRead = 1234, 5678
			supplierKey := fmt.Sprintf("v1/%s/repositories/%d", objectTestRepo, objectTestRepositoryID)
			healthyKey := fmt.Sprintf("v1/%s/repositories/%d", lifecycleRepo, objectTestRepositoryID+1)
			optionalKey := fmt.Sprintf("v1/%s/repositories/%d", optionalRepo, objectTestRepositoryID+2)
			if err := writeJSONFile(filepath.Join(c.Root, engine, "marks-read"), map[string]map[string]int64{
				supplierKey: {objectTestBucket: priorSupplierRead},
				healthyKey:  {objectTestBucket: priorHealthyRead},
			}); err != nil {
				t.Fatal(err)
			}

			var wantDiagnostic, wantLocation, wantCause string
			switch state {
			case "supplier-index-404":
				wantDiagnostic = "read index for " + objectTestRepo
				wantLocation = objectTestBucket
				wantCause = storage.ErrObjectNotExist.Error()
			case "missing-source-bucket":
				receipt := filepath.Join(base, "source-bucket")
				if err := os.Remove(receipt); err != nil {
					t.Fatal(err)
				}
				_, err := os.Lstat(receipt)
				var absent *os.PathError
				if !errors.As(err, &absent) || !errors.Is(absent, os.ErrNotExist) {
					t.Fatalf("source-bucket receipt must be absent before Marks: %v", err)
				}
				wantDiagnostic = "source bucket for " + objectTestRepo
				wantLocation = "generation " + generation
				wantCause = absent.Err.Error()
			}

			var supplierReads, optionalReads atomic.Int32
			var log bytes.Buffer
			c.Log = &log
			prefix := "/storage/v1/b/" + objectTestBucket + "/o/"
			indexSuffix := "/engines/" + engine + "/index.json"
			c.Objects.Client = marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				switch r.URL.Path {
				case prefix + "v1/sources.json":
					w.Header().Set("X-Goog-Generation", "42")
					fmt.Fprintf(w, `{"revision":1,"sources":[{"repo":%q,"repositoryId":%d,"defaultBranch":"main"},{"repo":%q,"repositoryId":%d,"defaultBranch":"main"}]}`,
						optionalRepo, objectTestRepositoryID+2, lifecycleRepo, objectTestRepositoryID+1)
				case prefix + supplierKey + indexSuffix:
					supplierReads.Add(1)
					if state == "supplier-index-404" {
						storageTestHTTPError(w, http.StatusNotFound, "supplying index absent")
						return
					}
					writeMarksIndex(w, engine, generation)
				case prefix + healthyKey + indexSuffix:
					writeMarksIndex(w, engine, lifecycleGeneration)
				case prefix + optionalKey + indexSuffix:
					optionalReads.Add(1)
					storageTestHTTPError(w, http.StatusNotFound, "first optional index absent")
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					http.NotFound(w, r)
				}
			})
			before := time.Now().UnixMilli()
			runErr := c.Marks(t.Context())
			after := time.Now().UnixMilli()
			clock := marksClock(t, c.Root, engine)

			wantSupplierReads := int32(1)
			if state == "missing-source-bucket" {
				wantSupplierReads = 0
			}
			if got := supplierReads.Load(); got != wantSupplierReads {
				t.Errorf("supplying index reads = %d, want %d", got, wantSupplierReads)
			}
			if got := optionalReads.Load(); got != 1 {
				t.Errorf("initial optional index reads = %d, want one real 404", got)
			}
			if len(clock) != 2 || len(clock[supplierKey]) != 1 || len(clock[healthyKey]) != 1 {
				t.Errorf("expected clocks for just the two supplying indexes, got %v", clock)
			}
			if got := clock[healthyKey][objectTestBucket]; got <= priorHealthyRead || got < before || got > after {
				t.Errorf("healthy repository clock = %d, want a fresh observation in [%d, %d]", got, before, after)
			}
			if got := clock[supplierKey][objectTestBucket]; state == "healthy" {
				if got <= priorSupplierRead || got < before || got > after {
					t.Errorf("supplying index clock = %d, want a fresh observation in [%d, %d]", got, before, after)
				}
			} else if got != priorSupplierRead {
				t.Errorf("supplying index clock = %d, want exact prior observation %d", got, priorSupplierRead)
			}

			healthyDir := filepath.Join(c.Root, engine, lifecycleRepo)
			for _, marker := range []string{
				oldTombstone,
				oldMark,
				filepath.Join(healthyDir, "withdrawn", lifecycleGeneration),
				filepath.Join(healthyDir, "bases", lifecycleGeneration, "withdrawn"),
			} {
				body, err := os.ReadFile(marker)
				if err != nil || len(body) != 0 {
					t.Errorf("withdrawal marker %s = %q, want an empty file: %v", marker, body, err)
				}
			}
			lifecycleExists(t, filepath.Join(c.Root, engine, optionalRepo, "withdrawn"), false)
			if strings.Contains(log.String(), optionalRepo) || strings.Contains(fmt.Sprint(runErr), optionalRepo) {
				t.Errorf("initial optional index 404 should be silent: %v, %q", runErr, log.String())
			}
			if state == "healthy" {
				if runErr != nil {
					t.Errorf("healthy suppliers with an initial optional 404: %v", runErr)
				}
				records := []marksWithdrawalRecord{
					{"gs://" + objectTestBucket + "/" + supplierKey + indexSuffix, generation},
					{"gs://" + objectTestBucket + "/" + healthyKey + indexSuffix, lifecycleGeneration},
				}
				assertMarksWithdrawalLog(t, log.String(), records)
				for line := range strings.SplitSeq(strings.TrimSuffix(log.String(), "\n"), "\n") {
					if line != "" && !strings.Contains(line, records[0].index) && !strings.Contains(line, records[1].index) {
						t.Errorf("healthy marks logged %q, want only withdrawal records", line)
					}
				}
				return
			}
			for line := range strings.SplitSeq(log.String(), "\n") {
				if strings.Contains(line, wantDiagnostic) && strings.Contains(line, wantLocation) && strings.Contains(line, wantCause) {
					return
				}
			}
			t.Errorf("want diagnostic containing %q, %q and %q: %v, %q", wantDiagnostic, wantLocation, wantCause, runErr, log.String())
		})
	}
}

func TestMarkSourcesReturnsWinningRevisionConflict(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprintf("conflict=%t", conflict), func(t *testing.T) {
			t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
			fake, objects := newObjectTestStore(t)
			c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"fixture": objectTestBucket}}
			repositoryID := int64(objectTestRepositoryID)
			installed := sharedConfig{
				Store: filepath.Join(c.Root, strings.Repeat("a", 64)), ListRevision: 9, Buckets: c.Buckets,
				Repositories: []Source{{Repo: objectTestRepo, RepositoryID: repositoryID, DefaultBranch: "main"}},
			}
			if err := writeJSONFile(filepath.Join(c.Root, "shared.json"), installed); err != nil {
				t.Fatal(err)
			}
			if conflict {
				repositoryID++
			}
			putConsumerAuditSources(fake, 9, repositoryID)
			got, _, err := c.markSources(t.Context())
			if !consumerAuditReadMedia(fake, SourcesObjectName) || len(got.Sources) != 1 || got.Sources[0].RepositoryID != installed.Repositories[0].RepositoryID {
				t.Fatalf("fixture did not read live and return validated installed identity: %+v, %v", got, err)
			}
			if conflict {
				if !errors.Is(err, errSourceConflict) {
					t.Errorf("Marks silently accepted conflicting source lists: %v", err)
				}
			} else if err != nil {
				t.Errorf("matching source lists rejected: %v", err)
			}
		})
	}
}

func TestMarksReportsUnreadableSupplierAuthority(t *testing.T) {
	for _, state := range []string{"healthy", "malformed provenance", "entirely malformed index"} {
		t.Run(state, func(t *testing.T) {
			c := Consumer{Root: t.TempDir()}
			identity := prepareContractIdentity(1000)
			engine := identity.index.Hash
			marksInstalledBase(t, c.Root, identity, lifecycleRepo, lifecycleGeneration, "fixture-west", objectTestRepositoryID)
			base := filepath.Join(c.Root, engine, lifecycleRepo, "bases", lifecycleGeneration)
			if state == "malformed provenance" {
				lifecycleWrite(t, filepath.Join(base, "source-bucket"), "invalid bucket\n")
			}
			var requests atomic.Int32
			c.Objects.Client = marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if state == "entirely malformed index" {
					w.Header().Set("X-Goog-Generation", "42")
					fmt.Fprintf(w, `{"engine":{"hash":%q,"release":"v1.2.3","settings":{}},"entries":[{"generation":null}],"withdrawn":[],"retired":[]}`, engine)
					return
				}
				writeMarksIndex(w, engine, lifecycleGeneration)
			})
			err := c.Marks(t.Context())
			switch state {
			case "healthy":
				if err != nil || requests.Load() != 1 {
					t.Errorf("known supplier did not refresh: %v, requests=%d", err, requests.Load())
				}
			case "malformed provenance":
				if err == nil || !strings.Contains(err.Error(), "source bucket") || requests.Load() != 0 {
					t.Errorf("Marks reported malformed provenance as empty: %v, requests=%d", err, requests.Load())
				}
			case "entirely malformed index":
				if !errors.Is(err, ErrObjectIntegrity) || requests.Load() != 1 {
					t.Errorf("Marks reported an entirely malformed supplier index as empty: %v, requests=%d", err, requests.Load())
				}
			}
			lifecycleExists(t, filepath.Join(c.Root, engine, "marks-read"), state == "healthy")
			lifecycleExists(t, filepath.Join(base, "withdrawn"), state == "healthy")
		})
	}
}

func TestMarksPreservesLocalAuthorityErrorsAlongsideSuccessfulRefresh(t *testing.T) {
	for _, name := range []string{"healthy", "unreadable_identity_and_malformed_supplier"} {
		t.Run(name, func(t *testing.T) {
			const bucket = "fixture-west"
			root := t.TempDir()
			identity := prepareContractIdentity(1000)
			engine := identity.index.Hash
			repos := []string{lifecycleRepo, "forge.example/team/other", "forge.example/team/reachable"}
			bases := make([]string, len(repos))
			keys := make([]string, len(repos))
			reads := make([]atomic.Int32, len(repos))
			indexes := make(map[string]int, len(repos))
			priorClock := make(map[string]map[string]int64, len(repos))
			for i, repo := range repos {
				id := objectTestRepositoryID + int64(i)
				marksInstalledBase(t, root, identity, repo, lifecycleGeneration, bucket, id)
				bases[i] = filepath.Join(root, engine, repo, "bases", lifecycleGeneration)
				keys[i] = fmt.Sprintf("v1/%s/repositories/%d", repo, id)
				indexes["/storage/v1/b/"+bucket+"/o/"+keys[i]+"/engines/"+engine+"/index.json"] = i
				priorClock[keys[i]] = map[string]int64{bucket: 1234 + int64(i)}
			}
			if err := writeJSONFile(filepath.Join(root, engine, "marks-read"), priorClock); err != nil {
				t.Fatal(err)
			}

			diagnostics := make([]string, len(repos))
			if name != "healthy" {
				path := filepath.Join(bases[0], "manifest.json")
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
				diagnostics[0] = "UNKNOWN: installed identity for " + repos[0]
				lifecycleWrite(t, filepath.Join(bases[1], "source-bucket"), "invalid bucket\n")
				diagnostics[1] = "UNKNOWN: source bucket for " + repos[1]
			}

			client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
				i, known := indexes[r.URL.Path]
				if !known {
					t.Errorf("unexpected request %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				reads[i].Add(1)
				writeMarksIndex(w, engine, lifecycleGeneration)
			})
			var log bytes.Buffer
			c := Consumer{Root: root, Objects: Store{Client: client}, Log: &log}
			before := time.Now().UnixMilli()
			err := c.Marks(t.Context())
			after := time.Now().UnixMilli()
			clock := marksClock(t, root, engine)

			for i, diagnostic := range diagnostics {
				fresh := diagnostic == ""
				lifecycleExists(t, filepath.Join(bases[i], "withdrawn"), fresh)
				readCount := reads[i].Load()
				observation := clock[keys[i]][bucket]
				if fresh {
					if readCount != 1 || observation < before || observation > after {
						t.Fatalf("reachable repository %s had %d index reads and clock %d, want one fresh observation", repos[i], readCount, observation)
					}
				} else {
					if readCount != 0 || observation != priorClock[keys[i]][bucket] {
						t.Fatalf("unreadable authority for %s had %d index reads and clock %d, want zero reads and unchanged clock", repos[i], readCount, observation)
					}
					if !strings.Contains(log.String(), diagnostic) {
						t.Fatalf("did not reach local authority fault %q in %s", diagnostic, log.String())
					}
				}
			}
			if name == "healthy" && err != nil {
				t.Fatalf("healthy Marks = %v", err)
			}
			for _, diagnostic := range diagnostics {
				if diagnostic != "" && (err == nil || !strings.Contains(err.Error(), diagnostic)) {
					t.Errorf("Marks lost the local authority error %q after a successful refresh: %v", diagnostic, err)
				}
			}
		})
	}
}

func TestMarksPreservesOpaqueClockWhileApplyingWithdrawal(t *testing.T) {
	for _, state := range []string{"absent", "dangling", "linked"} {
		t.Run(state, func(t *testing.T) {
			c := Consumer{Root: t.TempDir()}
			identity := prepareContractIdentity(1000)
			engine := identity.index.Hash
			marksInstalledBase(t, c.Root, identity, lifecycleRepo, lifecycleGeneration, "fixture-west", objectTestRepositoryID)
			base := filepath.Join(c.Root, engine, lifecycleRepo, "bases", lifecycleGeneration)
			clock := filepath.Join(c.Root, engine, "marks-read")
			target := filepath.Join(t.TempDir(), "unrelated-clock")
			const original = `{"v1/other.example/team/project/repositories/5":{"fixture-west":1234}}`
			if state != "absent" {
				if state == "linked" {
					lifecycleWrite(t, target, original)
				}
				if err := os.Symlink(target, clock); err != nil {
					t.Fatal(err)
				}
			}
			c.Objects.Client = marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
				writeMarksIndex(w, engine, lifecycleGeneration)
			})
			err := c.Marks(t.Context())
			lifecycleExists(t, filepath.Join(base, "withdrawn"), true)
			if state == "absent" {
				if err != nil || len(marksClock(t, c.Root, engine)) != 1 {
					t.Errorf("initial clock failed after a complete observation: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrObjectIntegrity) {
				t.Errorf("opaque clock did not report an integrity error: %v", err)
			}
			if got, err := os.Readlink(clock); err != nil || got != target {
				t.Errorf("Marks overwrote an opaque freshness clock: target=%q, %v", got, err)
			}
			if state == "linked" {
				if body, err := os.ReadFile(target); err != nil || string(body) != original {
					t.Errorf("unexpected mutation of the unrelated clock: %q, %v", body, err)
				}
			} else {
				lifecycleExists(t, target, false)
			}
		})
	}
}

type marksSendClock struct {
	base   *http.Transport
	sentAt atomic.Int64
}

func (s *marksSendClock) RoundTrip(r *http.Request) (*http.Response, error) {
	s.sentAt.CompareAndSwap(0, time.Now().UnixMilli())
	return s.base.RoundTrip(r)
}

type marksHeldRead struct {
	err                error
	before, sentAt     int64
	publishedAt, after int64
	observation        int64
	requests           int32
	base, repoDir      string
}

func runMarksAcrossWithdrawal(t *testing.T, hold, answerAtRelease bool) marksHeldRead {
	t.Helper()
	const bucket = "fixture-west"
	const repoKey = "v1/forge.example/team/project/repositories/123456789"
	root := t.TempDir()
	identity := prepareContractIdentity(1000)
	engine := identity.index.Hash
	marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleGeneration, bucket, objectTestRepositoryID)
	lifecycleWrite(t, filepath.Join(root, engine, "marks-read"), fmt.Sprintf(`{%q:{%q:1234}}`, repoKey, bucket))
	indexPath := "/storage/v1/b/" + bucket + "/o/" + repoKey + "/engines/" + engine + "/index.json"
	var withdrawn atomic.Bool
	var requests atomic.Int32
	received := make(chan struct{}, 1)
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != indexPath {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		requests.Add(1)
		published := withdrawn.Load()
		if hold {
			select {
			case received <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			if answerAtRelease {
				published = withdrawn.Load()
			}
		}
		list := ""
		if published {
			list = fmt.Sprintf("%q", lifecycleGeneration)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Goog-Generation", "42")
		fmt.Fprintf(w, `{"engine":{"hash":%q,"release":"v1.2.3","settings":{}},"entries":[],"withdrawn":[%s],"retired":[]}`, engine, list)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(releaseOnce)
	transport := &marksSendClock{base: http.DefaultTransport.(*http.Transport).Clone()}
	t.Cleanup(transport.base.CloseIdleConnections)
	client, err := storage.NewClient(context.Background(), option.WithEndpoint(server.URL+"/storage/v1/"), option.WithHTTPClient(&http.Client{Transport: transport}), storage.WithJSONReads())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	c := Consumer{Root: root, Objects: Store{Client: client}}
	result := marksHeldRead{
		base:    filepath.Join(root, engine, lifecycleRepo, "bases", lifecycleGeneration),
		repoDir: filepath.Join(root, engine, lifecycleRepo),
		before:  time.Now().UnixMilli(),
	}
	done := make(chan error, 1)
	go func() { done <- c.Marks(t.Context()) }()
	if hold {
		select {
		case <-received:
		case err := <-done:
			t.Fatalf("marks returned %v before the index request arrived", err)
		}
		for time.Now().UnixMilli() <= transport.sentAt.Load() {
			time.Sleep(time.Millisecond)
		}
		withdrawn.Store(true)
		result.publishedAt = time.Now().UnixMilli()
		for time.Now().UnixMilli() <= result.publishedAt {
			time.Sleep(time.Millisecond)
		}
		releaseOnce()
	}
	result.err = <-done
	result.after = time.Now().UnixMilli()
	result.sentAt = transport.sentAt.Load()
	result.requests = requests.Load()
	result.observation = marksClock(t, root, engine)[repoKey][bucket]
	return result
}

func TestMarksStampsObservationAtIndexRequestStart(t *testing.T) {
	t.Run("ordinary_read_records_fresh_observation", func(t *testing.T) {
		got := runMarksAcrossWithdrawal(t, false, false)
		if got.err != nil || got.requests != 1 {
			t.Fatalf("marks returned %v after %d index requests, want nil after 1", got.err, got.requests)
		}
		if got.observation < got.before || got.observation > got.after {
			t.Errorf("marks-read observation = %d, want a fresh observation within this run [%d, %d]", got.observation, got.before, got.after)
		}
		lifecycleExists(t, filepath.Join(got.base, "withdrawn"), false)
	})
	t.Run("clean_response_held_across_withdrawal", func(t *testing.T) {
		got := runMarksAcrossWithdrawal(t, true, false)
		if got.err != nil || got.requests != 1 {
			t.Fatalf("marks returned %v after %d index requests, want nil after 1", got.err, got.requests)
		}
		if got.sentAt == 0 || got.sentAt >= got.publishedAt {
			t.Fatalf("withdrawal published at %d, want it after the index request start %d", got.publishedAt, got.sentAt)
		}
		lifecycleExists(t, filepath.Join(got.base, "withdrawn"), false)
		lifecycleExists(t, filepath.Join(got.repoDir, "withdrawn", lifecycleGeneration), false)
		if got.observation < got.before {
			t.Errorf("marks-read observation = %d, want a fresh observation of this run, which began at %d", got.observation, got.before)
		}
		if got.observation > got.sentAt {
			t.Errorf("marks-read observation %d is after the index request start %d: the clean response predates the withdrawal published at %d, so the fork would trust it %d ms past one hour after that withdrawal", got.observation, got.sentAt, got.publishedAt, max(got.observation-got.publishedAt, 0))
		}
	})
	t.Run("held_response_carrying_withdrawal_reports_it", func(t *testing.T) {
		got := runMarksAcrossWithdrawal(t, true, true)
		if got.err != nil || got.requests != 1 {
			t.Fatalf("marks returned %v after %d index requests, want nil after 1", got.err, got.requests)
		}
		lifecycleExists(t, filepath.Join(got.repoDir, "withdrawn", lifecycleGeneration), true)
		lifecycleExists(t, filepath.Join(got.base, "withdrawn"), true)
		if got.observation < got.before || got.observation > got.after {
			t.Errorf("marks-read observation = %d, want a fresh observation within this run [%d, %d]", got.observation, got.before, got.after)
		}
	})
}
