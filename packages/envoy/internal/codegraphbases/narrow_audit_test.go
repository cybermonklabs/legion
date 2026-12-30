package codegraphbases

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases/lag"
	"google.golang.org/api/option"
)

func TestPrepareRejectsEqualRevisionRepositoryIdentityConflict(t *testing.T) {
	fake, store := newObjectTestStore(t)
	checkout, rev := prepareContractCheckout(t)
	prepareContractGit(t, checkout, "remote", "add", "origin", "https://"+objectTestRepo+".git")
	engine := prepareContractIdentity(1000)
	consumer := prepareContractConsumer(t, store)
	consumer.CodeGraph = lifecycleCLI(t, fmt.Sprintf(`if [ "$*" = "base engine-id" ]; then
	printf '%%s\n' '{"engine":%s,"hash":%q}'
else
	test "$*" = "base gc --repo %s"
fi`, engine.manifest, engine.index.Hash, objectTestRepo))
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(consumer.Root, "absent-image-list.json"))

	source := Source{Repo: objectTestRepo, RepositoryID: objectTestRepositoryID, DefaultBranch: "main"}
	fake.putJSON(SourcesObjectName, Sources{Revision: 5, Sources: []Source{source}})
	repoDir := prepareContractRepo(consumer, engine.index.Hash)
	writeNarrowAuditBase(t, repoDir, objectTestBucket, engine, rev, objectTestGeneration, time.Now().UTC())
	if got, err := consumer.Prepare(t.Context(), checkout); err != nil || got.Generation != objectTestGeneration {
		t.Fatalf("prepare with the original source = %+v, %v, want generation %s", got, err, objectTestGeneration)
	}
	installed, _, err := consumer.installedSources()
	if err != nil || installed.Revision != 5 || !slices.Equal(installed.Sources, []Source{source}) {
		t.Fatalf("prepare installed source list %+v, %v, want revision 5 with source %+v", installed, err, source)
	}
	sharedFile := filepath.Join(consumer.Root, "shared.json")
	before, err := os.ReadFile(sharedFile)
	if err != nil {
		t.Fatal(err)
	}

	replacement := source
	replacement.RepositoryID++
	fake.putJSON(SourcesObjectName, Sources{Revision: 5, Sources: []Source{replacement}})
	start := len(fake.history())
	got, err := consumer.Prepare(t.Context(), checkout)
	if !slices.ContainsFunc(fake.history()[start:], func(req storageTestRequest) bool {
		return req.kind == "media" && req.name == SourcesObjectName
	}) {
		t.Fatal("prepare did not read the replacement source list")
	}
	if err == nil || !strings.Contains(err.Error(), "conflicting source lists at revision 5") || got.Generation != "" {
		t.Fatalf("prepare with conflicting repository IDs %d and %d at revision 5 = %+v, %v, want a source conflict without a generation",
			source.RepositoryID, replacement.RepositoryID, got, err)
	}
	if after, err := os.ReadFile(sharedFile); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("prepare changed shared.json after a source conflict: %q, %v", after, err)
	}
}

func TestReadyRejectsSameNameForgeReplacement(t *testing.T) {
	gateTestRegistration(t)
	fixture := gateStorageFixture{objects: make(map[gateObjectKey][]byte)}
	for _, bucket := range gateBuckets {
		fixture.sources(t, bucket, 1, gateRepo)
		entry := fixture.entry(t, bucket, gateRepo, gateGeneration, gateOld, 1)
		fixture.index(t, bucket, gateRepo, gateTestIndex(entry))
	}
	const slug = "/repos/example/widgets"
	expectedID := gateRepositoryIDs[gateRepo]
	numeric := "/repositories/" + strconv.FormatInt(expectedID, 10)
	now := time.Now().UTC()
	for _, tc := range []struct {
		name    string
		forgeID int64
		ready   bool
	}{
		{name: "enrolled_repository", forgeID: expectedID, ready: true},
		{name: "replacement_with_shared_history", forgeID: 201},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/storage/v1/") {
					fixture.serve(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case slug:
					fmt.Fprintf(w, `{"id":%d,"full_name":"example/widgets","default_branch":%q}`, tc.forgeID, gateBranch)
				case slug + "/activity", numeric + "/activity":
					if r.URL.Query().Get("ref") != "refs/heads/"+gateBranch {
						t.Errorf("unexpected GitHub ref %q", r.URL.Query().Get("ref"))
						http.NotFound(w, r)
						return
					}
					fmt.Fprintf(w, `[{"ref":%q,"activity_type":"push","before":%q,"after":%q,"timestamp":%q},`+
						`{"ref":%q,"activity_type":"branch_creation","before":%q,"after":%q,"timestamp":%q}]`,
						"refs/heads/"+gateBranch, gateOld, gateHead, now.Add(-10*time.Minute).Format(time.RFC3339),
						"refs/heads/"+gateBranch, strings.Repeat("0", 40), gateOld, now.Add(-2*time.Hour).Format(time.RFC3339))
				case slug + "/compare/" + gateHead + "..." + gateOld, numeric + "/compare/" + gateHead + "..." + gateOld:
					fmt.Fprint(w, `{"status":"behind"}`)
				default:
					t.Errorf("unexpected GitHub request %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			objects, err := storage.NewClient(t.Context(), option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication(), storage.WithJSONReads())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = objects.Close() })

			var out bytes.Buffer
			image := ImageIdentity{Hash: gateHash, Release: gateRelease, Settings: map[string]string{}}
			err = Ready(t.Context(), Store{Client: objects}, gateBuckets, image, lag.NewClientForURL("", server.URL+"/"), &out)
			if (err == nil) != tc.ready {
				t.Fatalf("Ready for enrolled repository ID %d with forge ID %d = %v, want ready=%t\n%s",
					expectedID, tc.forgeID, err, tc.ready, &out)
			}
			lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
			for _, bucket := range gateBuckets {
				prefix := "repo=" + gateRepo + " bucket=" + bucket
				if tc.ready {
					checkGateLine(t, lines, prefix+" status=ready", "generation="+gateGeneration)
				} else {
					checkGateLine(t, lines, prefix+" status=not-ready",
						fmt.Sprintf("has ID %d, expected %d", tc.forgeID, expectedID))
				}
			}
		})
	}
}

func TestPrepareAdvancesNewestOnEqualPublicationTime(t *testing.T) {
	const otherBucket = "example-bases-other"
	for _, tc := range []struct {
		name        string
		priorBucket string
		prior       string
		winner      string
	}{
		{"preferred_region", otherBucket, objectTestGeneration, objectTestOtherGeneration},
		{"generation_id", objectTestBucket, objectTestOtherGeneration, objectTestGeneration},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			consumer := prepareContractConsumer(t, store)
			order := []string{objectTestBucket}
			if tc.priorBucket == otherBucket {
				publicationTimestampBucket(t, fake, otherBucket)
				consumer.Buckets["other"] = otherBucket
				order = append(order, otherBucket)
			}
			checkout, rev := prepareContractCheckout(t)
			engine := prepareContractIdentity(1000)
			repoDir := prepareContractRepo(consumer, engine.index.Hash)
			publishedAt := time.Now().UTC()
			prepareAndCheckNewest := func(want string) {
				t.Helper()
				got, err := consumer.prepareRepo(t.Context(), checkout, objectTestRepo, objectTestRepositoryID, engine.index.Hash, order, order[0])
				if err != nil || got.Generation != want || got.DownloadedBytes != 0 {
					t.Fatalf("prepare = %+v, %v, want installed generation %s", got, err, want)
				}
				if newest, err := os.ReadFile(filepath.Join(repoDir, "newest")); err != nil || string(newest) != want+"\n" {
					t.Fatalf("prepare selected %s but newest = %q, %v, want %q", got.Generation, newest, err, want+"\n")
				}
			}
			writeNarrowAuditBase(t, repoDir, tc.priorBucket, engine, rev, tc.prior, publishedAt)
			prepareAndCheckNewest(tc.prior)
			writeNarrowAuditBase(t, repoDir, objectTestBucket, engine, rev, tc.winner, publishedAt)
			prepareAndCheckNewest(tc.winner)
		})
	}
}

func TestAdvanceNewestRefusesUnreadableMetadata(t *testing.T) {
	for _, tc := range []struct {
		name, leaf, contents string
		selected             bool
		legacy               bool
		omitLegacyReceipts   bool
	}{
		{name: "canonical tie"},
		{name: "readable unbound legacy prior", legacy: true},
		{name: "unbound legacy prior without optional receipts", legacy: true, omitLegacyReceipts: true},
		{name: "unbound legacy prior with invalid selection", legacy: true, leaf: "selection.json", contents: "{"},
		{name: "unbound legacy prior with invalid source", legacy: true, leaf: "source-bucket", contents: "invalid bucket"},
		{name: "invalid newest pointer", leaf: "newest", contents: "not-a-generation\n"},
		{name: "invalid prior manifest", leaf: "manifest.json", contents: "{"},
		{name: "missing prior manifest", leaf: "manifest.json"},
		{name: "invalid prior selection", leaf: "selection.json", contents: "{"},
		{name: "invalid prior source", leaf: "source-bucket", contents: "invalid bucket"},
		{name: "invalid selected source", leaf: "source-bucket", contents: "invalid bucket", selected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			consumer := Consumer{Root: t.TempDir()}
			_, rev := prepareContractCheckout(t)
			engine := prepareContractIdentity(1000)
			repoDir := prepareContractRepo(consumer, engine.index.Hash)
			publishedAt := time.Now().UTC()
			const prior, selected = objectTestOtherGeneration, objectTestGeneration
			for _, generation := range []string{prior, selected} {
				writeNarrowAuditBase(t, repoDir, objectTestBucket, engine, rev, generation, publishedAt)
			}
			newest := filepath.Join(repoDir, "newest")
			priorBytes := prior + "\n"
			if tc.leaf == "newest" {
				priorBytes = tc.contents
			}
			lifecycleWrite(t, newest, priorBytes)
			entry, err := readJSONFile[Entry](filepath.Join(repoDir, "bases", selected, "selection.json"))
			if err != nil {
				t.Fatal(err)
			}
			if tc.leaf != "" && tc.leaf != "newest" {
				generation := prior
				if tc.selected {
					generation = selected
				}
				path := filepath.Join(repoDir, "bases", generation, tc.leaf)
				if tc.contents == "" {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				} else {
					lifecycleWrite(t, path, tc.contents)
				}
			}
			if tc.legacy {
				path := filepath.Join(repoDir, "bases", prior, "manifest.json")
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(data, &fields); err != nil || len(fields["repositoryId"]) == 0 {
					t.Fatalf("fixture did not encode a readable bound manifest: %v", err)
				}
				delete(fields, "repositoryId")
				body, err := json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				lifecycleWrite(t, path, string(body))
			}
			if tc.omitLegacyReceipts {
				for _, leaf := range []string{"selection.json", "source-bucket"} {
					if err := os.Remove(filepath.Join(repoDir, "bases", prior, leaf)); err != nil {
						t.Fatal(err)
					}
				}
			}
			err = consumer.advanceNewest(objectTestRepo, objectTestRepositoryID, engine.index.Hash, objectTestBucket, candidate{id: selected, entry: entry})
			got, readErr := os.ReadFile(newest)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.leaf == "" {
				if err != nil || string(got) != selected+"\n" {
					t.Fatalf("%s: verified selection did not replace newest: newest = %q, %v, want %s", tc.name, got, err, selected)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.leaf) || string(got) != priorBytes {
				t.Errorf("advanceNewest treated unreadable %s as absence: newest = %q, %v, want %q and a read failure", tc.leaf, got, err, priorBytes)
			}
		})
	}
}

func TestLocalCandidatesRefuseUnreadableInstalledRecords(t *testing.T) {
	for _, leaf := range []string{"", "manifest.json", "selection.json", "source-bucket"} {
		t.Run(leaf, func(t *testing.T) {
			consumer := Consumer{Root: t.TempDir()}
			checkout, rev := prepareContractCheckout(t)
			engine := prepareContractIdentity(1000)
			repoDir := prepareContractRepo(consumer, engine.index.Hash)
			writeNarrowAuditBase(t, repoDir, objectTestBucket, engine, rev, objectTestGeneration, time.Now().UTC())
			if leaf != "" {
				lifecycleWrite(t, filepath.Join(repoDir, "bases", objectTestGeneration, leaf), "{")
			}
			guess := estimates{checkout: checkout, byCommit: make(map[string]candidate)}
			got, err := consumer.localCandidates(t.Context(), objectTestRepo, objectTestRepositoryID, engine.index.Hash, objectTestBucket, &guess)
			if leaf == "" {
				if err != nil || len(got) != 1 || got[0].id != objectTestGeneration {
					t.Errorf("readable local base = %+v, %v", got, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), leaf) || len(got) != 0 {
				t.Errorf("localCandidates treated unreadable %s as absence: %+v, %v", leaf, got, err)
			}
		})
	}
}

func TestLocalCandidatesHonorRepositoryScopedWithdrawal(t *testing.T) {
	consumer := Consumer{Root: t.TempDir()}
	checkout, rev := prepareContractCheckout(t)
	engine := prepareContractIdentity(1000)
	repoDir := prepareContractRepo(consumer, engine.index.Hash)
	writeNarrowAuditBase(t, repoDir, objectTestBucket, engine, rev, objectTestGeneration, time.Now().UTC())
	candidates := func() ([]candidate, error) {
		guess := estimates{checkout: checkout, byCommit: make(map[string]candidate)}
		return consumer.localCandidates(t.Context(), objectTestRepo, objectTestRepositoryID, engine.index.Hash, objectTestBucket, &guess)
	}
	otherID := strconv.FormatInt(objectTestRepositoryID+1, 10)
	lifecycleWrite(t, filepath.Join(repoDir, "withdrawn", "by-repository", otherID, objectTestGeneration), "")
	if got, err := candidates(); err != nil || len(got) != 1 || got[0].id != objectTestGeneration {
		t.Fatalf("another identity's withdrawal refused this base: %+v, %v", got, err)
	}
	currentID := strconv.FormatInt(objectTestRepositoryID, 10)
	lifecycleWrite(t, filepath.Join(repoDir, "withdrawn", "by-repository", currentID, objectTestGeneration), "")
	if got, err := candidates(); err != nil || len(got) != 0 {
		t.Errorf("localCandidates accepted the repository-scoped withdrawal: %+v, %v", got, err)
	}
}

func TestPrepareKeepsNewestWhenRegionBecomesUnknown(t *testing.T) {
	const regionalBucket = "example-bases-west"
	const regionalGeneration = objectTestOtherGeneration
	const fallbackGeneration = objectTestGeneration

	var zoneUnavailable atomic.Bool
	var zoneReads atomic.Int32
	metadataServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/computeMetadata/v1/instance/zone" {
			t.Errorf("unexpected metadata request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		zoneReads.Add(1)
		w.Header().Set("Metadata-Flavor", "Google")
		if zoneUnavailable.Load() {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, "projects/123456789/zones/us-west1-b")
	}))
	t.Cleanup(metadataServer.Close)
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(metadataServer.URL, "http://"))

	fallback, store := newObjectTestStore(t)
	regional := publicationTimestampBucket(t, fallback, regionalBucket)
	putConsumerAuditSources(regional, 1, objectTestRepositoryID)
	putConsumerAuditSources(fallback, 2, objectTestRepositoryID)
	checkout, rev := prepareContractCheckout(t)
	prepareContractGit(t, checkout, "remote", "add", "origin", "https://"+objectTestRepo+".git")
	engine := prepareContractIdentity(1000)
	consumer := prepareContractConsumer(t, store)
	consumer.Buckets = BucketPair{"us-central1": objectTestBucket, "us-west1": regionalBucket}
	consumer.CodeGraph = lifecycleCLI(t, fmt.Sprintf(`if [ "$*" = "base engine-id" ]; then
	printf '%%s\n' '{"engine":%s,"hash":%q}'
else
	test "$*" = "base gc --repo %s"
fi`, engine.manifest, engine.index.Hash, objectTestRepo))
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(consumer.Root, "absent-image-list.json"))

	repoDir := prepareContractRepo(consumer, engine.index.Hash)
	publishedAt := time.Now().UTC()
	writeNarrowAuditBase(t, repoDir, regionalBucket, engine, rev, regionalGeneration, publishedAt)
	writeNarrowAuditBase(t, repoDir, objectTestBucket, engine, rev, fallbackGeneration, publishedAt)

	prepare := func(phase string, wantSourceRevision int64) Prepared {
		t.Helper()
		before := zoneReads.Load()
		got, err := consumer.Prepare(t.Context(), checkout)
		if zoneReads.Load() == before {
			t.Fatalf("%s: Prepare did not fetch fresh zone metadata", phase)
		}
		if err != nil || got.Store != filepath.Join(consumer.Root, engine.index.Hash) || got.DownloadedBytes != 0 {
			t.Fatalf("%s: Prepare = %+v, %v, want an installed base", phase, got, err)
		}
		if sources, _, err := consumer.installedSources(); err != nil || sources.Revision != wantSourceRevision {
			t.Fatalf("%s: Prepare installed source revision %d, %v, want %d", phase, sources.Revision, err, wantSourceRevision)
		}
		return got
	}

	if got := prepare("resolved region", 1); got.Generation != regionalGeneration {
		t.Fatalf("resolved region: Prepare selected %q, want regional generation %q", got.Generation, regionalGeneration)
	}
	newestPath := filepath.Join(repoDir, "newest")
	before, err := os.ReadFile(newestPath)
	if err != nil || string(before) != regionalGeneration+"\n" {
		t.Fatalf("resolved region: newest = %q, %v, want %q", before, err, regionalGeneration+"\n")
	}

	zoneUnavailable.Store(true)
	got := prepare("unknown region", 2)
	if got.Generation != regionalGeneration && got.Generation != fallbackGeneration {
		t.Fatalf("unknown region: Prepare selected %q, want one of the two installed generations", got.Generation)
	}
	if after, err := os.ReadFile(newestPath); err != nil || !bytes.Equal(after, before) {
		t.Fatalf("unknown region: Prepare selected %q and changed newest from %q to %q: %v", got.Generation, before, after, err)
	}
}

func writeNarrowAuditBase(t *testing.T, repoDir, bucket string, engine prepareContractEngine, rev prepareContractRevision, generation string, publishedAt time.Time) {
	t.Helper()
	base := filepath.Join(repoDir, "bases", generation)
	manifest := Manifest{
		Repo: objectTestRepo, RepositoryID: objectTestRepositoryID, Generation: generation, Commit: rev.commit, Tree: rev.tree,
		Engine: engine.manifest, ResolutionInputs: json.RawMessage(`[]`), Files: rev.files,
	}
	if err := writeJSONFile(filepath.Join(base, "manifest.json"), manifest); err != nil {
		t.Fatal(err)
	}
	lifecycleWrite(t, filepath.Join(base, "source-bucket"), bucket+"\n")
	lifecycleWrite(t, filepath.Join(base, "lease"), "")
	raw := []byte("sealed graph fixture")
	if err := os.WriteFile(filepath.Join(base, "codegraph.db"), raw, 0400); err != nil {
		t.Fatal(err)
	}
	entry := Entry{
		RepositoryID: objectTestRepositoryID, Generation: generation, Commit: rev.commit, Tree: rev.tree,
		Created: publishedAt.Add(-time.Minute), PublishedAt: publishedAt, Run: "fixture", RunSequence: 1, Kind: "full", Raw: objectTestDigest(raw),
	}
	if err := writeSelection(base, entry); err != nil {
		t.Fatal(err)
	}
}
