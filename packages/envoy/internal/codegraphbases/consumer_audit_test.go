package codegraphbases

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"google.golang.org/api/option"
)

const consumerAuditRepoKey = "v1/github.com/example/widget/repositories/123456789"

func putConsumerAuditSources(fake *objectTestServer, revision, repositoryID int64) {
	fake.putJSON(SourcesObjectName, Sources{
		Revision: revision,
		Sources:  []Source{{Repo: objectTestRepo, RepositoryID: repositoryID, DefaultBranch: "main"}},
	})
}

func consumerAuditReadMedia(fake *objectTestServer, object string) bool {
	return slices.ContainsFunc(fake.history(), func(req storageTestRequest) bool {
		return req.kind == "media" && req.name == object
	})
}

func TestMarksRefreshesInstalledRepositoryIDAfterSourceReplacement(t *testing.T) {
	for _, tc := range []struct {
		name         string
		repositoryID int64
	}{
		{"unchanged identity", objectTestRepositoryID},
		{"replacement identity", objectTestRepositoryID + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			engine := prepareContractIdentity(1000)
			c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"fixture": objectTestBucket}}
			t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(c.Root, "absent-image-list.json"))
			store := filepath.Join(c.Root, engine.index.Hash)
			repoDir := filepath.Join(store, objectTestRepo)
			marksInstalledBase(t, c.Root, engine, objectTestRepo, objectTestGeneration, objectTestBucket, objectTestRepositoryID)
			if err := writeJSONFile(filepath.Join(c.Root, "shared.json"), sharedConfig{
				Store: store, Buckets: c.Buckets, ListRevision: 1,
				Repositories: []Source{{Repo: objectTestRepo, RepositoryID: objectTestRepositoryID, DefaultBranch: "main"}},
			}); err != nil {
				t.Fatal(err)
			}
			putConsumerAuditSources(fake, 2, tc.repositoryID)
			indexName := prepareContractIndexName(engine.index.Hash)
			fake.putJSON(indexName, Index{Engine: engine.index, Withdrawn: []string{objectTestGeneration}})

			if err := c.Marks(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !consumerAuditReadMedia(fake, SourcesObjectName) {
				t.Error("Marks did not read revision 2 of the source list")
			}
			if !consumerAuditReadMedia(fake, indexName) {
				t.Error("Marks did not read the supplying index for installed repository ID 123456789")
			}
			lifecycleExists(t, filepath.Join(repoDir, "withdrawn", objectTestGeneration), true)
			lifecycleExists(t, filepath.Join(repoDir, "bases", objectTestGeneration, "withdrawn"), true)
			if got := marksClock(t, c.Root, engine.index.Hash)[consumerAuditRepoKey][objectTestBucket]; got <= 0 {
				t.Errorf("Marks did not record freshness for installed repository ID 123456789: %d", got)
			}
		})
	}
}

func TestMarksAppliesTopLevelWithdrawalWithMisCasedEntryWithdrawn(t *testing.T) {
	for _, tc := range []struct {
		name, member string
	}{
		{"canonical", "withdrawn"},
		{"mis-cased", "Withdrawn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const previousRead = 1234
			fake, objects := newObjectTestStore(t)
			engine := prepareContractIdentity(1000)
			c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"fixture": objectTestBucket}}
			t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(c.Root, "absent-image-list.json"))
			putConsumerAuditSources(fake, 1, objectTestRepositoryID)
			store := filepath.Join(c.Root, engine.index.Hash)
			repoDir := filepath.Join(store, objectTestRepo)
			for _, generation := range []string{objectTestGeneration, objectTestOtherGeneration} {
				marksInstalledBase(t, c.Root, engine, objectTestRepo, generation, objectTestBucket, objectTestRepositoryID)
			}
			lifecycleWrite(t, filepath.Join(store, "marks-read"), fmt.Sprintf(`{%q:{%q:%d}}`, consumerAuditRepoKey, objectTestBucket, previousRead))
			rev := prepareContractRevision{commit: objectTestCommit, tree: objectTestTree}
			sibling := seedPrepareContractBase(t, fake, engine, 2, rev, []byte("sibling fixture"))
			sibling.entry.Withdrawn = true
			index := Index{
				Engine: engine.index, Entries: []Entry{sibling.entry},
				Withdrawn: []string{objectTestGeneration}, Retired: []RetiredEntry{},
			}
			body, err := json.Marshal(index)
			if err != nil {
				t.Fatal(err)
			}
			field := []byte(`"withdrawn":true`)
			if !bytes.Contains(body, field) {
				t.Fatal("index fixture omitted the entry withdrawal member")
			}
			indexName := prepareContractIndexName(engine.index.Hash)
			fake.put(indexName, bytes.Replace(body, field, []byte(fmt.Sprintf(`%q:true`, tc.member)), 1))

			if err := c.Marks(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !consumerAuditReadMedia(fake, indexName) {
				t.Fatal("Marks did not read the supplying index")
			}
			canonical := tc.member == "withdrawn"
			if got := marksClock(t, c.Root, engine.index.Hash)[consumerAuditRepoKey][objectTestBucket]; (canonical && got <= previousRead) || (!canonical && got != previousRead) {
				t.Errorf("supplying clock = %d after reading %q, previous value %d", got, tc.member, previousRead)
			}
			lifecycleExists(t, filepath.Join(repoDir, "withdrawn", objectTestGeneration), true)
			lifecycleExists(t, filepath.Join(repoDir, "bases", objectTestGeneration, "withdrawn"), true)
			lifecycleExists(t, filepath.Join(repoDir, "withdrawn", objectTestOtherGeneration), canonical)
			lifecycleExists(t, filepath.Join(repoDir, "bases", objectTestOtherGeneration, "withdrawn"), canonical)
		})
	}
}

func TestEngineStoreEntryOrigins(t *testing.T) {
	engine := prepareContractIdentity(1000).index
	root := t.TempDir()
	engineDir := filepath.Join(root, engine.Hash)
	if err := os.Mkdir(engineDir, 0700); err != nil {
		t.Fatal(err)
	}
	prefix, err := RepositoryObjectPrefix("", objectTestRepo, objectTestRepositoryID)
	if err != nil {
		t.Fatal(err)
	}
	repository, readAt := strings.TrimSuffix(prefix, "/"), time.Now().UnixMilli()
	if err := updateMarksRead(t.Context(), engineDir, marksRead{repository: {objectTestBucket: readAt}}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(engineDir)
	if err != nil {
		t.Fatal(err)
	}
	writerWaitsFor := func(path string) bool {
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		return errors.Is(updateMarksRead(ctx, engineDir, nil), context.DeadlineExceeded)
	}
	var clock, lock string
	for _, entry := range entries {
		path := filepath.Join(engineDir, entry.Name())
		if stored, err := readJSONFile[marksRead](path); err == nil && stored[repository][objectTestBucket] == readAt {
			clock = entry.Name()
		}
		if writerWaitsFor(path) {
			lock = entry.Name()
		}
	}
	if clock == "" || lock == "" {
		t.Fatalf("marks writer entries in %d engine store entries: read clock %q, lock %q", len(entries), clock, lock)
	}
	hosts := []string{"build.lock", "rebuild.lock"}
	written := make(map[string]bool, len(entries))
	for _, entry := range entries {
		hosts = append(hosts, entry.Name())
		written[entry.Name()] = true
	}
	t.Logf("engine store entries: %q", hosts)

	fake, objects := newObjectTestStore(t)
	consumer := Consumer{Root: root, Objects: objects, Buckets: BucketPair{"fixture": objectTestBucket}}
	seed := func(repo string) string {
		fake.putJSON(SourcesObjectName, Sources{Revision: 1, Sources: []Source{
			{Repo: repo, RepositoryID: objectTestRepositoryID, DefaultBranch: "main"},
		}})
		index := fmt.Sprintf("v1/%s/repositories/%d/engines/%s/index.json", repo, objectTestRepositoryID, engine.Hash)
		fake.putJSON(index, Index{Engine: engine, Entries: []Entry{}, Withdrawn: []string{}, Retired: []RetiredEntry{}})
		return index
	}
	for _, host := range hosts {
		t.Run(host, func(t *testing.T) {
			if written[host] && !isEngineStoreEntryHost(strings.ToLower(host)) {
				t.Errorf("Prepare does not reserve engine store entry host %q", host)
			}
			for _, spelling := range []string{host, strings.ToUpper(host)} {
				repo := spelling + "/owner/widget"
				if err := ValidateRepo(repo); err == nil {
					t.Errorf("ValidateRepo accepted engine store origin %q", repo)
				}
				seed(repo)
				before := len(fake.history())
				got, err := consumer.Fetch(t.Context(), repo, engine.Hash, objectTestGeneration)
				if requests := fake.history()[before:]; got != (Prepared{}) || err == nil || len(requests) != 0 {
					t.Errorf("Fetch did not refuse engine store origin before bucket reads: repo=%q result=%+v err=%v newRequests=%v", repo, got, err, requests)
				}
			}
		})
	}
	t.Run("ordinary", func(t *testing.T) {
		const repo = "mirror.lock/owner/widget"
		index := seed(repo)
		got, err := consumer.Fetch(t.Context(), repo, engine.Hash, objectTestGeneration)
		if got != (Prepared{}) || !errors.Is(err, ErrBaseMissing) || !consumerAuditReadMedia(fake, index) {
			t.Fatalf("Fetch ordinary origin %q: result=%+v err=%v bucket reads=%v", repo, got, err, fake.history())
		}
	})
}

func TestFetchRefusesWithdrawalFromAnotherBucket(t *testing.T) {
	const otherBucket = "example-bases-other"
	useUnknownTestRegion(t)
	for _, tc := range []struct {
		name, offeringBucket string
		withdraw             bool
	}{
		{"canonical fallback", otherBucket, false},
		{"preferred bucket withdraws", otherBucket, true},
		{"other bucket withdraws", objectTestBucket, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, objects := newObjectTestStore(t)
			second := publicationTimestampBucket(t, first, otherBucket)
			offering, other := first, second
			if tc.offeringBucket == otherBucket {
				offering, other = second, first
			}
			putConsumerAuditSources(first, 1, objectTestRepositoryID)
			putConsumerAuditSources(second, 1, objectTestRepositoryID)
			fixture := seedObjectTestGeneration(t, offering)
			prepareFixtureIndex(t, offering, fixture, fixture.entry)
			index := Index{Engine: fixture.engine}
			if tc.withdraw {
				index.Withdrawn = []string{fixture.entry.Generation}
			}
			other.putJSON(objectTestIndexName(), index)
			c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"fixture-a": objectTestBucket, "fixture-b": otherBucket}}
			repoDir := prepareContractRepo(c, fixture.engine.Hash)
			base := filepath.Join(repoDir, "bases", fixture.entry.Generation)

			result, err := c.Fetch(t.Context(), objectTestRepo, fixture.engine.Hash, fixture.entry.Generation)
			if !tc.withdraw {
				if err != nil || result.Generation != fixture.entry.Generation || result.DownloadedBytes != fixture.entry.Database.Size {
					t.Fatalf("canonical fallback Fetch = %+v, %v", result, err)
				}
				if got, err := os.ReadFile(filepath.Join(base, "source-bucket")); err != nil || string(got) != otherBucket+"\n" {
					t.Fatalf("fallback installed from %q, want %s: %v", got, otherBucket, err)
				}
				return
			}
			if !errors.Is(err, ErrBaseMissing) || result.Generation != "" {
				t.Errorf("Fetch accepted a withdrawal from another bucket: generation=%q err=%v", result.Generation, err)
			}
			if !consumerAuditReadMedia(other, objectTestIndexName()) {
				t.Error("Fetch did not read the withdrawing bucket's index")
			}
			if consumerAuditReadMedia(offering, fixture.entry.Database.Object) {
				t.Error("Fetch requested the withdrawn generation's database media")
			}
			lifecycleExists(t, base, false)
			assertPrepareContractNoStaging(t, repoDir)
		})
	}
}

func TestFetchDistinguishesDeniedIndexFromAbsentGeneration(t *testing.T) {
	for _, denied := range []bool{false, true} {
		t.Run(strconv.FormatBool(denied), func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			fixture := seedObjectTestGeneration(t, fake)
			putConsumerAuditSources(fake, 1, objectTestRepositoryID)
			const refusal = "named index read refused"
			var reached atomic.Bool
			fake.handleRequest = func(w http.ResponseWriter, req *http.Request) bool {
				if denied && req.Method == http.MethodGet && req.URL.Query().Get("alt") == "media" &&
					strings.HasSuffix(req.URL.Path, "/o/"+objectTestIndexName()) {
					reached.Store(true)
					storageTestHTTPError(w, http.StatusForbidden, refusal)
					return true
				}
				return false
			}
			c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"fixture": objectTestBucket}}
			result, err := c.Fetch(t.Context(), objectTestRepo, fixture.engine.Hash, fixture.entry.Generation)
			if denied {
				if !reached.Load() {
					t.Fatal("fixture did not deny the named index read")
				}
				if err == nil || errors.Is(err, ErrBaseMissing) || !strings.Contains(err.Error(), refusal) || result != (Prepared{}) {
					t.Errorf("Fetch reported denied index as absence: %+v, %v", result, err)
				}
			} else if !errors.Is(err, ErrBaseMissing) || result != (Prepared{}) {
				t.Errorf("Fetch with genuinely absent index = %+v, %v, want base-missing", result, err)
			}
		})
	}
}

func TestFetchRefusesWithdrawalFromMalformedIndexEntry(t *testing.T) {
	const mirrorBucket = "example-bases-mirror"
	const malformedTimestamp = "invalid-publication-time"
	useUnknownTestRegion(t)
	for _, tc := range []struct {
		name                string
		missingIndex        bool
		malformedWithdrawal bool
		danglingTombstone   bool
	}{
		{name: "clean index fallback"},
		{name: "404 index fallback", missingIndex: true},
		{name: "malformed withdrawn entry", malformedWithdrawal: true},
		{name: "dangling repository tombstone", danglingTombstone: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			supplier, objects := newObjectTestStore(t)
			mirror := publicationTimestampBucket(t, supplier, mirrorBucket)
			putConsumerAuditSources(mirror, 1, objectTestRepositoryID)
			fixture := seedObjectTestGeneration(t, mirror)
			prepareFixtureIndex(t, mirror, fixture, fixture.entry)
			indexName := objectTestIndexName()
			index := Index{Engine: fixture.engine, Entries: []Entry{}, Withdrawn: []string{}, Retired: []RetiredEntry{}}
			switch {
			case tc.malformedWithdrawal:
				withdrawn := seedObjectTestGeneration(t, supplier).entry
				withdrawn.Run = "fixture"
				withdrawn.RunSequence = 1
				withdrawn.Created = time.Unix(1_700_000_000, 0).UTC()
				withdrawn.Kind = "full"
				withdrawn.Withdrawn = true
				supplier.putJSON(indexName, publicationTimestampIndex{
					Index:   index,
					Entries: []publicationTimestampEntry{{Entry: withdrawn, PublishedAt: malformedTimestamp}},
				})
			case !tc.missingIndex:
				supplier.putJSON(indexName, index)
			}

			c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"fixture-a": mirrorBucket, "fixture-b": objectTestBucket}}
			generation := fixture.entry.Generation
			repoDir := prepareContractRepo(c, fixture.engine.Hash)
			base := filepath.Join(repoDir, "bases", generation)
			tombstone := filepath.Join(repoDir, "withdrawn", generation)
			missingTarget := filepath.Join(filepath.Dir(tombstone), "missing-target")
			var link os.FileInfo
			if tc.danglingTombstone {
				if err := os.MkdirAll(filepath.Dir(tombstone), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(missingTarget, tombstone); err != nil {
					t.Fatal(err)
				}
				var err error
				link, err = os.Lstat(tombstone)
				if err != nil {
					t.Fatal(err)
				}
				lifecycleExists(t, missingTarget, false)
			}

			result, err := c.Fetch(t.Context(), objectTestRepo, fixture.engine.Hash, generation)
			if !consumerAuditReadMedia(mirror, SourcesObjectName) {
				t.Error("Fetch did not read the mirror's authorized source list")
			}
			if !tc.danglingTombstone && (!consumerAuditReadMedia(mirror, indexName) || !consumerAuditReadMedia(supplier, indexName)) {
				t.Error("Fetch did not request both regional indexes")
			}
			assertPrepareContractNoStaging(t, repoDir)
			refs := []ObjectRef{fixture.entry.Manifest, fixture.entry.Database}
			if !tc.malformedWithdrawal && !tc.danglingTombstone {
				if err != nil || result.Generation != generation || result.DownloadedBytes != fixture.entry.Database.Size {
					t.Fatalf("Fetch from the readable mirror = %+v, %v", result, err)
				}
				for _, ref := range refs {
					if request := consumerAuditExactMedia(ref); !slices.Contains(mirror.history(), request) {
						t.Errorf("Fetch did not read the mirror's exact object version: %+v", request)
					}
				}
				if source, err := os.ReadFile(filepath.Join(base, "source-bucket")); err != nil || string(source) != mirrorBucket+"\n" {
					t.Errorf("installed source bucket = %q, %v, want %q", source, err, mirrorBucket)
				}
				return
			}

			if err == nil || result != (Prepared{}) {
				t.Errorf("Fetch installed a generation with withdrawal evidence: %+v, %v", result, err)
			}
			for _, ref := range refs {
				if consumerAuditReadMedia(mirror, ref.Object) || consumerAuditReadMedia(supplier, ref.Object) {
					t.Errorf("Fetch requested generation media for %s", ref.Object)
				}
			}
			if tc.danglingTombstone {
				if !errors.Is(err, ErrBaseMissing) || !strings.Contains(err.Error(), "withdrawn") {
					t.Errorf("Fetch with a dangling repository tombstone = %v, want a withdrawal refusal", err)
				}
				if after, err := os.Lstat(tombstone); err != nil || !os.SameFile(link, after) {
					t.Errorf("Fetch replaced the dangling tombstone: %v", err)
				}
				if target, err := os.Readlink(tombstone); err != nil || target != missingTarget {
					t.Errorf("tombstone target = %q, %v, want %q", target, err, missingTarget)
				}
				lifecycleExists(t, missingTarget, false)
				lifecycleExists(t, base, false)
				return
			}

			mark, markErr := os.Lstat(tombstone)
			message := strings.ToLower(fmt.Sprint(err))
			incomplete := strings.Contains(message, objectTestBucket) && strings.Contains(message, "index") &&
				(strings.Contains(message, "incomplete") ||
					(strings.Contains(message, "publishedat") && strings.Contains(message, malformedTimestamp)))
			if (markErr != nil || !mark.Mode().IsRegular()) && !incomplete {
				t.Errorf("Fetch reported neither a persisted withdrawal nor an incomplete supplier index: error=%v tombstone=%v (%v)", err, mark, markErr)
			}
			lifecycleExists(t, base, false)
		})
	}
}

func consumerAuditExactMedia(ref ObjectRef) storageTestRequest {
	return storageTestRequest{kind: "media", name: ref.Object, generation: strconv.FormatInt(ref.ObjectGeneration, 10)}
}

func TestFetchRechecksSupplierWithdrawalAfterDownload(t *testing.T) {
	supplier, objects := newObjectTestStore(t)
	fixture := seedObjectTestGeneration(t, supplier)
	putConsumerAuditSources(supplier, 1, objectTestRepositoryID)
	prepareFixtureIndex(t, supplier, fixture, fixture.entry)
	c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"fixture": objectTestBucket}}
	engine, generation := fixture.engine.Hash, fixture.entry.Generation
	repoDir := prepareContractRepo(c, engine)
	base := filepath.Join(repoDir, "bases", generation)
	tombstone := filepath.Join(repoDir, "withdrawn", generation)

	started, release := make(chan struct{}), make(chan struct{})
	signalStarted := sync.OnceFunc(func() { close(started) })
	releaseDownload := sync.OnceFunc(func() { close(release) })
	dbRequest := consumerAuditExactMedia(fixture.entry.Database)
	supplier.handleRequest = func(_ http.ResponseWriter, r *http.Request) bool {
		query := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/storage/v1/b/"+objectTestBucket+"/o/"+dbRequest.name ||
			query.Get("alt") != "media" || query.Get("generation") != dbRequest.generation {
			return false
		}
		signalStarted()
		select {
		case <-release:
			return false
		case <-r.Context().Done():
			return true
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	var result Prepared
	var fetchErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		result, fetchErr = c.Fetch(ctx, objectTestRepo, engine, generation)
	}()
	defer func() {
		cancel()
		releaseDownload()
		<-done
	}()
	select {
	case <-started:
	case <-done:
		t.Fatalf("Fetch returned before requesting the supplier's exact database version: %+v, %v", result, fetchErr)
	case <-ctx.Done():
		t.Fatalf("Fetch did not request the supplier's exact database version: %v", ctx.Err())
	}
	indexRequest := storageTestRequest{kind: "media", name: objectTestIndexName()}
	requests := supplier.history()
	sourceRead := slices.Index(requests, storageTestRequest{kind: "media", name: SourcesObjectName})
	indexRead := slices.Index(requests, indexRequest)
	manifestRead := slices.Index(requests, consumerAuditExactMedia(fixture.entry.Manifest))
	if sourceRead < 0 || indexRead <= sourceRead || manifestRead <= indexRead {
		t.Fatalf("before the blocked database GET, want source, index and exact manifest reads in order: %v", requests)
	}
	lifecycleExists(t, base, false)
	lifecycleExists(t, tombstone, false)
	if err := objects.Withdraw(ctx, objectTestBucket, objectTestRepo, objectTestRepositoryID, fixture.engine, generation); err != nil {
		t.Fatalf("publish withdrawal while the named database GET is blocked: %v", err)
	}
	published, _, err := objects.ReadIndex(ctx, objectTestBucket, objectTestRepo, objectTestRepositoryID, engine)
	if err != nil || !slices.Contains(published.Withdrawn, generation) {
		t.Fatalf("read back supplier withdrawal for %s: %+v, %v", generation, published, err)
	}
	afterPublication := len(supplier.history())
	releaseDownload()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatalf("Fetch did not finish after releasing the exact database GET: %v", ctx.Err())
	}

	requests = supplier.history()[afterPublication:]
	if dbRead := slices.Index(requests, dbRequest); dbRead < 0 {
		t.Errorf("Fetch did not read the released database version: %v", requests)
	} else if !slices.Contains(requests[dbRead+1:], indexRequest) {
		t.Errorf("Fetch did not reread the supplier index after the database GET: %v", requests)
	}
	if fetchErr == nil || result != (Prepared{}) || !strings.Contains(fetchErr.Error(), "withdrawn") {
		t.Errorf("Fetch with supplier withdrawal during download = %+v, %v, want a withdrawal refusal", result, fetchErr)
	}
	if mark, err := os.Lstat(tombstone); err != nil || !mark.Mode().IsRegular() {
		t.Errorf("Fetch did not persist a regular repository tombstone: %v (%v)", mark, err)
	}
	lifecycleExists(t, base, false)
	assertPrepareContractNoStaging(t, repoDir)
}

func TestFetchKeepsWithdrawalWhenBucketUnavailable(t *testing.T) {
	const mirrorBucket = "example-bases-mirror"
	useUnknownTestRegion(t)
	withdrawing, objects := newObjectTestStore(t)
	mirror := publicationTimestampBucket(t, withdrawing, mirrorBucket)
	putConsumerAuditSources(withdrawing, 1, objectTestRepositoryID)
	putConsumerAuditSources(mirror, 1, objectTestRepositoryID)
	fixture := seedObjectTestGeneration(t, mirror)
	prepareFixtureIndex(t, mirror, fixture, fixture.entry)
	indexName := objectTestIndexName()
	generation := fixture.entry.Generation
	withdrawing.putJSON(indexName, Index{Engine: fixture.engine, Withdrawn: []string{generation}})

	var unavailable atomic.Bool
	var databaseReads atomic.Int32
	routeToMirror := withdrawing.handleRequest
	withdrawing.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && r.URL.Query().Get("alt") == "media" && strings.HasSuffix(r.URL.Path, "/codegraph.db.zst") {
			databaseReads.Add(1)
		}
		if routeToMirror(w, r) {
			return true
		}
		if unavailable.Load() {
			storageTestHTTPError(w, http.StatusForbidden, "withdrawing bucket unavailable")
			return true
		}
		return false
	}

	root := t.TempDir()
	buckets := BucketPair{"fixture-a": objectTestBucket, "fixture-b": mirrorBucket}
	repoDir := filepath.Join(root, fixture.engine.Hash, objectTestRepo)
	base := filepath.Join(repoDir, "bases", generation)
	tombstone := filepath.Join(repoDir, "withdrawn", generation)
	assertRefused := func(phase string) {
		t.Helper()
		c := Consumer{Root: root, Objects: objects, Buckets: buckets}
		result, err := c.Fetch(t.Context(), objectTestRepo, fixture.engine.Hash, generation)
		if !errors.Is(err, ErrBaseMissing) || result.Generation != "" {
			t.Errorf("Fetch %s = %+v, %v, want ErrBaseMissing and no generation", phase, result, err)
		}
		if reads := databaseReads.Load(); reads != 0 {
			t.Errorf("Fetch %s made %d database media requests, want none", phase, reads)
		}
		lifecycleExists(t, base, false)
		assertPrepareContractNoStaging(t, repoDir)
	}

	assertRefused("with the withdrawal available")
	if !consumerAuditReadMedia(withdrawing, indexName) {
		t.Fatal("first Fetch did not read the withdrawing bucket's index")
	}
	if info, err := os.Lstat(tombstone); err != nil {
		t.Errorf("first Fetch did not persist the repository tombstone: %v", err)
	} else if !info.Mode().IsRegular() {
		t.Errorf("repository tombstone is not a regular file: %v", info.Mode())
	}

	unavailable.Store(true)
	assertRefused("with the withdrawing bucket unavailable")
	lifecycleExists(t, tombstone, true)
}

func TestFetchKeepsWithdrawalForInstalledBaseWithInvalidDatabaseMode(t *testing.T) {
	const mirrorBucket = "example-bases-mirror"
	useUnknownTestRegion(t)
	supplier, objects := newObjectTestStore(t)
	mirror := publicationTimestampBucket(t, supplier, mirrorBucket)
	fixture := seedObjectTestGeneration(t, supplier)
	putConsumerAuditSources(supplier, 1, objectTestRepositoryID)
	putConsumerAuditSources(mirror, 1, objectTestRepositoryID)
	prepareFixtureIndex(t, supplier, fixture, fixture.entry)

	indexRequest := storageTestRequest{kind: "media", name: objectTestIndexName()}
	var unavailable atomic.Bool
	var baseMediaReads atomic.Int32
	routeToMirror := supplier.handleRequest
	supplier.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && r.URL.Query().Get("alt") == "media" &&
			(strings.HasSuffix(r.URL.Path, "/"+fixture.entry.Manifest.Object) ||
				strings.HasSuffix(r.URL.Path, "/"+fixture.entry.Database.Object)) {
			baseMediaReads.Add(1)
		}
		if routeToMirror(w, r) {
			return true
		}
		if unavailable.Load() {
			storageTestHTTPError(w, http.StatusForbidden, "supplying bucket unavailable")
			return true
		}
		return false
	}

	root := t.TempDir()
	engine, generation := fixture.engine.Hash, fixture.entry.Generation
	store := filepath.Join(root, engine)
	repoDir := filepath.Join(store, objectTestRepo)
	base := filepath.Join(repoDir, "bases", generation)
	buckets := BucketPair{"fixture-a": objectTestBucket, "fixture-b": mirrorBucket}
	fetch := func() (Prepared, error) {
		c := Consumer{Root: root, Objects: objects, Buckets: buckets}
		return c.Fetch(t.Context(), objectTestRepo, engine, generation)
	}

	result, err := fetch()
	if err != nil || result.Generation != generation || result.Store != store || result.DownloadedBytes != fixture.entry.Database.Size {
		t.Fatalf("initial supplier Fetch = %+v, %v", result, err)
	}
	assertPrepareContractBase(t, base, fixture)
	for _, ref := range []ObjectRef{fixture.entry.Manifest, fixture.entry.Database} {
		request := storageTestRequest{kind: "media", name: ref.Object, generation: strconv.FormatInt(ref.ObjectGeneration, 10)}
		if !slices.Contains(supplier.history(), request) {
			t.Fatalf("initial Fetch did not download the supplier's exact object version: %+v", request)
		}
	}
	if reads := baseMediaReads.Load(); reads != 2 {
		t.Fatalf("initial Fetch made %d base media requests, want two", reads)
	}

	mirrorEntry := fixture.entry
	mirrorEntry.Manifest.ObjectGeneration = mirror.put(mirrorEntry.Manifest.Object, fixture.manifest)
	mirrorEntry.Database.ObjectGeneration = mirror.put(mirrorEntry.Database.Object, fixture.compressed)
	if mirrorEntry.Manifest.ObjectGeneration == fixture.entry.Manifest.ObjectGeneration ||
		mirrorEntry.Database.ObjectGeneration == fixture.entry.Database.ObjectGeneration {
		t.Fatal("mirror fixture needs distinct object versions for both payloads")
	}
	prepareFixtureIndex(t, mirror, fixture, mirrorEntry)
	supplier.putJSON(objectTestIndexName(), Index{Engine: fixture.engine})
	supplierStart, mirrorStart := len(supplier.history()), len(mirror.history())
	result, err = fetch()
	if err != nil || result != (Prepared{Generation: generation, Store: store}) {
		t.Fatalf("verified supplier index with a mirror-only offer = %+v, %v, want reuse of the installed generation", result, err)
	}
	if !slices.Contains(supplier.history()[supplierStart:], indexRequest) ||
		!slices.Contains(mirror.history()[mirrorStart:], indexRequest) || baseMediaReads.Load() != 2 {
		t.Fatal("mirror reuse must read both indexes without downloading either payload again")
	}
	unavailable.Store(true)
	result, err = fetch()
	if result != (Prepared{}) || err == nil || !strings.Contains(err.Error(), "supplying bucket unavailable") {
		t.Fatalf("mirror reuse with an unavailable installed supplier = %+v, %v, want the supplier read failure", result, err)
	}
	unavailable.Store(false)
	prepareFixtureIndex(t, supplier, fixture, fixture.entry)

	db := filepath.Join(base, "codegraph.db")
	if err := os.Chmod(db, 0600); err != nil {
		t.Fatal(err)
	}
	if err := objects.UpdateIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, fixture.engine, func(index *Index) (bool, error) {
		index.Withdrawn = []string{generation}
		return true, nil
	}); err != nil {
		t.Fatalf("publish supplier withdrawal: %v", err)
	}
	supplierStart = len(supplier.history())
	result, err = fetch()
	if !errors.Is(err, ErrBaseMissing) || result.Generation != "" {
		t.Errorf("Fetch with supplier withdrawal = %+v, %v, want ErrBaseMissing and no generation", result, err)
	}
	if !slices.Contains(supplier.history()[supplierStart:], indexRequest) {
		t.Error("Fetch did not read the supplying bucket's withdrawal index")
	}
	tombstone := filepath.Join(repoDir, "withdrawn", generation)
	if info, err := os.Lstat(tombstone); err != nil {
		t.Errorf("Fetch did not persist the repository tombstone: %v", err)
	} else if !info.Mode().IsRegular() {
		t.Errorf("repository tombstone is not a regular file: %v", info.Mode())
	}

	if err := os.Chmod(db, 0400); err != nil {
		t.Fatal(err)
	}
	assertPrepareContractBase(t, base, fixture)
	unavailable.Store(true)
	mirrorStart = len(mirror.history())
	mediaStart := baseMediaReads.Load()
	result, err = fetch()
	if !errors.Is(err, ErrBaseMissing) || result.Generation != "" {
		t.Errorf("Fetch from stale mirror after restoring database mode = %+v, %v, want ErrBaseMissing and no generation", result, err)
	}
	if !slices.Contains(mirror.history()[mirrorStart:], indexRequest) {
		t.Error("Fetch did not read the stale mirror index")
	}
	if reads := baseMediaReads.Load() - mediaStart; reads != 0 {
		t.Errorf("Fetch with the supplier unavailable made %d base media requests, want none", reads)
	}
	assertPrepareContractNoStaging(t, repoDir)
}

func TestFetchVerifiesExistingBaseBytes(t *testing.T) {
	for _, leaf := range []string{"codegraph.db", "manifest.json"} {
		t.Run(leaf, func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			fixture := seedObjectTestGeneration(t, fake)
			prepareFixtureIndex(t, fake, fixture, fixture.entry)
			putConsumerAuditSources(fake, 1, objectTestRepositoryID)
			c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"fixture": objectTestBucket}}
			fetch := func() (Prepared, error) {
				return c.Fetch(t.Context(), objectTestRepo, fixture.engine.Hash, fixture.entry.Generation)
			}
			repoDir := prepareContractRepo(c, fixture.engine.Hash)
			base := filepath.Join(repoDir, "bases", fixture.entry.Generation)
			if result, err := fetch(); err != nil || result.Generation != fixture.entry.Generation || result.DownloadedBytes != fixture.entry.Database.Size {
				t.Fatalf("initial Fetch = %+v, %v", result, err)
			}
			if result, err := fetch(); err != nil || result.Generation != fixture.entry.Generation {
				t.Fatalf("Fetch of intact installed bytes = %+v, %v", result, err)
			}
			assertPrepareContractBase(t, base, fixture)

			changed := bytes.Clone(fixture.raw)
			if leaf == "codegraph.db" {
				changed[0] ^= 1
			} else {
				changed = bytes.Replace(fixture.manifest, []byte(`"src/main.go"`), []byte(`"src/next.go"`), 1)
				if bytes.Equal(changed, fixture.manifest) {
					t.Fatal("manifest fixture omitted the original file path")
				}
			}
			file := filepath.Join(base, leaf)
			if err := os.Chmod(file, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, changed, 0600); err != nil {
				t.Fatal(err)
			}
			if leaf == "codegraph.db" {
				if err := os.Chmod(file, 0400); err != nil {
					t.Fatal(err)
				}
			}

			result, err := fetch()
			if err == nil {
				if got, readErr := os.ReadFile(file); readErr == nil && bytes.Equal(got, changed) {
					t.Fatalf("Fetch accepted altered installed %s: generation=%q downloaded=%d", leaf, result.Generation, result.DownloadedBytes)
				}
				if result.Generation != fixture.entry.Generation {
					t.Fatalf("Fetch after replacing %s returned generation %q", leaf, result.Generation)
				}
				assertPrepareContractBase(t, base, fixture)
			} else if result.Generation != "" {
				t.Errorf("Fetch returned a generation with unverified %s: %+v, %v", leaf, result, err)
			}
			assertPrepareContractNoStaging(t, repoDir)
		})
	}
}

func TestFetchStagesFreshDownloadWithoutCapacityReservation(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	fixture := seedObjectTestGeneration(t, fake)
	prepareFixtureIndex(t, fake, fixture, fixture.entry)
	putConsumerAuditSources(fake, 1, objectTestRepositoryID)
	c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"fixture": objectTestBucket}}
	repoDir := prepareContractRepo(c, fixture.engine.Hash)
	reservedSize := filepath.Join(repoDir, "staging", fixture.entry.Generation, "raw-size")
	var databaseReads atomic.Int32
	fake.handleRequest = func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && r.URL.Query().Get("alt") == "media" && r.URL.Path == "/storage/v1/b/"+objectTestBucket+"/o/"+fixture.entry.Database.Object {
			databaseReads.Add(1)
			if raw, err := os.ReadFile(reservedSize); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("fresh Fetch held a capacity reservation during database media GET: raw-size=%q err=%v", raw, err)
			}
		}
		return false
	}

	result, err := c.Fetch(t.Context(), objectTestRepo, fixture.engine.Hash, fixture.entry.Generation)
	if err != nil || result.Generation != fixture.entry.Generation || result.DownloadedBytes != fixture.entry.Database.Size {
		t.Fatalf("fresh Fetch = %+v, %v", result, err)
	}
	wantRead := storageTestRequest{"media", fixture.entry.Database.Object, strconv.FormatInt(fixture.entry.Database.ObjectGeneration, 10)}
	if reads := databaseReads.Load(); reads != 1 || !slices.Contains(fake.history(), wantRead) {
		t.Fatalf("fresh Fetch reservation observation saw %d database media requests, history %v, want one %v", reads, fake.history(), wantRead)
	}
	assertPrepareContractBase(t, filepath.Join(repoDir, "bases", fixture.entry.Generation), fixture)
	assertPrepareContractNoStaging(t, repoDir)
	lifecycleExists(t, filepath.Join(repoDir, "newest"), false)
}

func TestPrepareFallsBackPastNewerZeroRawSize(t *testing.T) {
	for _, tc := range []struct {
		name    string
		zeroRaw bool
	}{
		{"both valid", false},
		{"newer raw size zero", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			checkout, rev := prepareContractCheckout(t)
			prepareContractGit(t, checkout, "remote", "add", "origin", "https://github.com/example/widget.git")
			engine := prepareContractIdentity(1000)
			older := seedPrepareContractBase(t, fake, engine, 1, rev, []byte("older database"))
			newer := seedPrepareContractBase(t, fake, engine, 2, rev, []byte("newer database"))
			want := newer
			if tc.zeroRaw {
				newer.entry.Raw.Size = 0
				want = older
			}
			putConsumerAuditSources(fake, 1, objectTestRepositoryID)
			fake.putJSON(prepareContractIndexName(engine.index.Hash), Index{Engine: engine.index, Entries: []Entry{older.entry, newer.entry}})
			c := prepareContractConsumer(t, objects)
			c.CodeGraph = lifecycleCLI(t, fmt.Sprintf(`if [ "$*" = "base engine-id" ]; then printf '%%s\n' '{"engine":%s,"hash":%q}'; else test "$*" = "base gc --repo github.com/example/widget"; fi`, engine.manifest, engine.index.Hash))
			t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(c.Root, "absent-image-list.json"))
			repoDir := prepareContractRepo(c, engine.index.Hash)
			if room, err := hasFreeSpace(c.Root, older.entry.Raw.Size); err != nil || !room {
				t.Fatalf("fixture requires enough disk to install a valid base: room=%t err=%v", room, err)
			}

			result, err := c.Prepare(t.Context(), checkout)
			marker := filepath.Join(repoDir, "disk-low", checkoutHash(checkout))
			if err != nil || result.Generation != want.entry.Generation || result.DownloadedBytes != want.entry.Database.Size {
				_, markerErr := os.Stat(marker)
				t.Fatalf("Prepare did not install %s: generation=%q downloaded=%d err=%v wanted_database_media=%t disk_low_marker=%t", want.entry.Generation, result.Generation, result.DownloadedBytes, err, consumerAuditReadMedia(fake, want.entry.Database.Object), markerErr == nil)
			}
			if tc.zeroRaw && consumerAuditReadMedia(fake, newer.entry.Database.Object) {
				t.Error("Prepare requested database media for the zero-size entry")
			}
			lifecycleExists(t, marker, false)
			assertPrepareContractBase(t, filepath.Join(repoDir, "bases", want.entry.Generation), want)
			assertPrepareContractRegistration(t, repoDir, checkout, want)
			assertPrepareContractNoStaging(t, repoDir)
		})
	}
}

func TestReadyRejectsZeroRawSize(t *testing.T) {
	gateTestRegistration(t)
	for _, tc := range []struct {
		name               string
		withOlder, zeroRaw bool
	}{
		{name: "both entries valid", withOlder: true},
		{name: "only zero raw size", zeroRaw: true},
		{name: "zero raw size beside older valid base", withOlder: true, zeroRaw: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := gateStorageFixture{objects: make(map[gateObjectKey][]byte)}
			for _, bucket := range gateBuckets {
				fixture.sources(t, bucket, 1, gateRepo)
				newer := fixture.entry(t, bucket, gateRepo, gateNewer, gateHead, 2)
				if tc.zeroRaw {
					newer.Raw.Size = 0
				}
				entries := []Entry{newer}
				if tc.withOlder {
					older := fixture.entry(t, bucket, gateRepo, gateGeneration, gateHead, 1)
					older.Created = newer.Created.Add(-time.Second)
					older.PublishedAt = newer.PublishedAt.Add(-time.Second)
					entries = []Entry{older, newer}
				}
				fixture.index(t, bucket, gateRepo, gateTestIndex(entries...))
			}

			store, lagClient := gateTestClients(t, fixture, true, time.Now().Add(-2*time.Hour))
			var out bytes.Buffer
			err := Ready(t.Context(), store, gateBuckets, ImageIdentity{Hash: gateHash, Release: gateRelease, Settings: map[string]string{}}, lagClient, &out)
			if tc.zeroRaw && err == nil {
				t.Errorf("Ready accepted a zero-size raw database:\n%s", &out)
			} else if !tc.zeroRaw && err != nil {
				t.Fatalf("Ready with valid entries: %v\n%s", err, &out)
			}
			lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
			if len(lines) != len(gateBuckets) {
				t.Fatalf("Ready returned %d lines for %d buckets:\n%s", len(lines), len(gateBuckets), &out)
			}
			for _, region := range gateBuckets.Regions() {
				prefix := "repo=" + gateRepo + " bucket=" + gateBuckets[region] + " status="
				if tc.zeroRaw {
					checkGateLine(t, lines, prefix+"not-ready", "raw database")
				} else {
					checkGateLine(t, lines, prefix+"ready", "generation="+gateNewer)
				}
			}
		})
	}
}

func TestFetchDoesNotRetryObservedWithdrawalWhenTombstoneWriteFails(t *testing.T) {
	for _, denied := range []bool{false, true} {
		t.Run(fmt.Sprintf("denied=%t", denied), func(t *testing.T) {
			useUnknownTestRegion(t)
			const mirrorBucket = "example-bases-mirror"
			supplier, objects := newObjectTestStore(t)
			mirror := publicationTimestampBucket(t, supplier, mirrorBucket)
			fixture := seedObjectTestGeneration(t, supplier)
			putConsumerAuditSources(supplier, 1, objectTestRepositoryID)
			putConsumerAuditSources(mirror, 1, objectTestRepositoryID)
			prepareFixtureIndex(t, supplier, fixture, fixture.entry)
			mirrorEntry := fixture.entry
			mirrorEntry.Manifest.ObjectGeneration = mirror.put(mirrorEntry.Manifest.Object, fixture.manifest)
			mirrorEntry.Database.ObjectGeneration = mirror.put(mirrorEntry.Database.Object, fixture.compressed)
			prepareFixtureIndex(t, mirror, fixture, mirrorEntry)
			c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"fixture-a": objectTestBucket, "fixture-b": mirrorBucket}}
			engine, generation := fixture.engine.Hash, fixture.entry.Generation
			repoDir := filepath.Join(c.Root, engine, objectTestRepo)
			mark := repositoryWithdrawalPath(repoDir, generation, objectTestRepositoryID)
			markDir := filepath.Dir(mark)
			if err := os.MkdirAll(markDir, 0700); err != nil {
				t.Fatal(err)
			}
			if denied {
				if err := os.Chmod(markDir, 0500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(markDir, 0700) })
				probe, err := os.CreateTemp(markDir, ".probe-*")
				if err == nil {
					probe.Close()
					t.Fatal("fixture allowed a marker write")
				}
				if !errors.Is(err, os.ErrPermission) {
					t.Fatalf("fixture did not deny a marker write: %v", err)
				}
			}
			lifecycleExists(t, mark, false)
			db := consumerAuditExactMedia(fixture.entry.Database)
			var sawSupplierDatabase atomic.Bool
			routeToMirror := supplier.handleRequest
			supplier.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
				if routeToMirror(w, r) {
					return true
				}
				if r.URL.Path == "/storage/v1/b/"+objectTestBucket+"/o/"+db.name && r.URL.Query().Get("generation") == db.generation {
					sawSupplierDatabase.Store(true)
					supplier.putJSON(objectTestIndexName(), Index{Engine: fixture.engine, Entries: []Entry{fixture.entry}, Withdrawn: []string{generation}})
				}
				return false
			}
			got, err := c.Fetch(t.Context(), objectTestRepo, engine, generation)
			history := supplier.history()
			download := slices.Index(history, db)
			if !sawSupplierDatabase.Load() || download < 0 ||
				!slices.Contains(history[download+1:], storageTestRequest{kind: "media", name: objectTestIndexName()}) {
				t.Fatalf("fixture missed the pinned download and final withdrawal lookup: %v", history)
			}
			if got != (Prepared{}) || !errors.Is(err, ErrBaseMissing) || !strings.Contains(err.Error(), "withdrawn") ||
				(denied && !errors.Is(err, os.ErrPermission)) {
				t.Errorf("observed withdrawal was replaced by a stale mirror result: %+v, %v", got, err)
			}
			if consumerAuditReadMedia(mirror, fixture.entry.Database.Object) {
				t.Error("Fetch attempted the stale mirror download after observing a withdrawal")
			}
			lifecycleExists(t, mark, !denied)
			lifecycleExists(t, filepath.Join(repoDir, "bases", generation), false)
		})
	}
}

func TestFetchRefusesUnknownInstalledSupplier(t *testing.T) {
	for _, state := range []string{"intact", "missing", "malformed"} {
		t.Run(state, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			fixture := seedObjectTestGeneration(t, fake)
			putConsumerAuditSources(fake, 1, objectTestRepositoryID)
			prepareFixtureIndex(t, fake, fixture, fixture.entry)
			c := Consumer{Root: t.TempDir(), Objects: store, Buckets: BucketPair{"fixture": objectTestBucket}}
			fetch := func() (Prepared, error) {
				return c.Fetch(t.Context(), objectTestRepo, fixture.engine.Hash, fixture.entry.Generation)
			}
			if result, err := fetch(); err != nil || result.Generation != fixture.entry.Generation {
				t.Fatalf("initial verified Fetch = %+v, %v", result, err)
			}
			bucket := filepath.Join(c.Root, fixture.engine.Hash, objectTestRepo, "bases", fixture.entry.Generation, "source-bucket")
			if state == "missing" {
				if err := os.Remove(bucket); err != nil {
					t.Fatal(err)
				}
			}
			if state == "malformed" {
				lifecycleWrite(t, bucket, "not a bucket\n")
			}
			result, err := fetch()
			if state == "intact" {
				if err != nil || result.Generation != fixture.entry.Generation || result.DownloadedBytes != 0 {
					t.Fatalf("verified named reuse = %+v, %v", result, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "source-bucket") || result != (Prepared{}) {
				t.Errorf("Fetch reused installed bytes with unknown supplier: %+v, %v", result, err)
			}
		})
	}
}

func TestFetchRequiresInstalledSupplierIndex(t *testing.T) {
	useUnknownTestRegion(t)
	const mirrorBucket, otherBucket = "example-mirror-bases", "example-other-bases"
	for _, tc := range []struct {
		name       string
		status     int
		cause      string
		configured bool
		withdrawn  bool
	}{
		{name: "configured_supplier_403", status: http.StatusForbidden, cause: "forbidden", configured: true},
		{name: "unconfigured_supplier_404", status: http.StatusNotFound, cause: "object doesn't exist"},
		{name: "checked_supplier_reuse"},
		{name: "checked_supplier_withdrawal", withdrawn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			supplier, store := newObjectTestStore(t)
			mirror := publicationTimestampBucket(t, supplier, mirrorBucket)
			routeMirror := supplier.handleRequest
			other := publicationTimestampBucket(t, supplier, otherBucket)
			routeOther := supplier.handleRequest
			indexName := objectTestIndexName()
			var injectFailure, sawFailure atomic.Bool
			supplier.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
				if routeMirror(w, r) || routeOther(w, r) {
					return true
				}
				if injectFailure.Load() && r.Method == http.MethodGet && r.URL.Query().Get("alt") == "media" &&
					r.URL.Path == "/storage/v1/b/"+objectTestBucket+"/o/"+indexName {
					sawFailure.Store(true)
					storageTestHTTPError(w, tc.status, http.StatusText(tc.status))
					return true
				}
				return false
			}

			fixture := seedObjectTestGeneration(t, supplier)
			entry := fixture.entry
			entry.Run, entry.RunSequence, entry.Kind = "fixture", 1, "full"
			entry.Created = time.Now().UTC()
			entry.PublishedAt = entry.Created
			offer := Index{Engine: fixture.engine, Entries: []Entry{entry}}
			supplier.putJSON(indexName, offer)
			putConsumerAuditSources(supplier, 1, objectTestRepositoryID)
			c := Consumer{Root: t.TempDir(), Objects: store, Buckets: BucketPair{"fixture-a": objectTestBucket}}
			engine, generation := fixture.engine.Hash, entry.Generation
			engineDir := filepath.Join(c.Root, engine)
			repoDir := prepareContractRepo(c, engine)
			base := filepath.Join(repoDir, "bases", generation)
			fetch := func() (Prepared, error) {
				return c.Fetch(t.Context(), objectTestRepo, engine, generation)
			}
			if got, err := fetch(); err != nil || got != (Prepared{Generation: generation, Store: engineDir, DownloadedBytes: entry.Database.Size}) {
				t.Fatalf("initial supplier Fetch = %+v, %v", got, err)
			}
			assertPrepareContractBase(t, base, fixture)
			installed := make(map[string]os.FileInfo)
			for _, path := range []string{base, filepath.Join(base, "source-bucket")} {
				info, err := os.Lstat(path)
				if err != nil {
					t.Fatal(err)
				}
				installed[path] = info
			}
			supplierRequests := len(supplier.history())

			manifestVersion := mirror.put(entry.Manifest.Object, fixture.manifest)
			databaseVersion := mirror.put(entry.Database.Object, fixture.compressed)
			if manifestVersion != entry.Manifest.ObjectGeneration || databaseVersion != entry.Database.ObjectGeneration {
				t.Fatalf("mirror must serve the same pinned versions, got manifest %d and database %d", manifestVersion, databaseVersion)
			}
			mirror.putJSON(indexName, offer)
			putConsumerAuditSources(mirror, 1, objectTestRepositoryID)
			other.putJSON(indexName, Index{Engine: fixture.engine})
			c.Buckets = BucketPair{"fixture-a": mirrorBucket, "fixture-b": otherBucket}
			if tc.configured {
				c.Buckets["fixture-b"] = objectTestBucket
			}
			if tc.withdrawn {
				offer.Withdrawn = []string{generation}
				supplier.putJSON(indexName, offer)
			}
			injectFailure.Store(tc.status != 0)

			got, err := fetch()
			indexRead := storageTestRequest{kind: "media", name: indexName}
			mirrorRequests := mirror.history()
			sourceRead := slices.Index(mirrorRequests, storageTestRequest{kind: "media", name: SourcesObjectName})
			if sourceRead < 0 || slices.Index(mirrorRequests, indexRead) <= sourceRead {
				t.Fatalf("fixture missed the healthy mirror's source list or named index: %v", mirrorRequests)
			}
			if tc.status != 0 {
				if !sawFailure.Load() {
					t.Fatalf("fixture did not return HTTP %d for the installed supplier's named index", tc.status)
				}
			} else if !slices.Contains(supplier.history()[supplierRequests:], indexRead) {
				t.Fatal("Fetch did not read the installed supplier's named index outside the configured pair")
			}
			if consumerAuditReadMedia(mirror, entry.Manifest.Object) || consumerAuditReadMedia(mirror, entry.Database.Object) {
				t.Errorf("Fetch downloaded through the mirror: %v", mirrorRequests)
			}
			assertPrepareContractNoStaging(t, repoDir)

			mark := repositoryWithdrawalPath(repoDir, generation, objectTestRepositoryID)
			if tc.withdrawn {
				if got != (Prepared{}) || !errors.Is(err, ErrBaseMissing) ||
					!strings.Contains(err.Error(), "withdrawn") || !strings.Contains(err.Error(), objectTestBucket) {
					t.Errorf("Fetch with observed supplier withdrawal = %+v, %v", got, err)
				}
				lifecycleExists(t, mark, true)
				return
			}
			if tc.status != 0 {
				if got != (Prepared{}) || err == nil {
					t.Errorf("Fetch accepted an unavailable installed supplier index: %+v, %v", got, err)
				} else if text := strings.ToLower(err.Error()); !strings.Contains(text, objectTestBucket) ||
					(!strings.Contains(text, tc.cause) && !strings.Contains(text, "uncertain") && !strings.Contains(text, "unavailable")) {
					t.Errorf("Fetch error does not identify the installed supplier and its index read failure: %v", err)
				}
			} else if err != nil || got != (Prepared{Generation: generation, Store: engineDir}) {
				t.Errorf("Fetch with checked supplier reuse = %+v, %v", got, err)
			}
			for _, path := range []string{mark, filepath.Join(repoDir, "withdrawn", generation), filepath.Join(base, "withdrawn")} {
				lifecycleExists(t, path, false)
			}
			assertPrepareContractBase(t, base, fixture)
			for path, before := range installed {
				if after, err := os.Lstat(path); err != nil || !os.SameFile(before, after) {
					t.Errorf("Fetch replaced %s: %v", path, err)
				}
			}
		})
	}
}

func TestFetchRefusesCorruptNamedOfferBesideHealthyMirror(t *testing.T) {
	for _, state := range []string{"initial 404", "wrong index engine", "wrong object version"} {
		t.Run(state, func(t *testing.T) {
			useUnknownTestRegion(t)
			const mirrorBucket = "example-bases-mirror"
			fake, store := newObjectTestStore(t)
			mirror := publicationTimestampBucket(t, fake, mirrorBucket)
			fixture := seedObjectTestGeneration(t, mirror)
			putConsumerAuditSources(fake, 1, objectTestRepositoryID)
			putConsumerAuditSources(mirror, 1, objectTestRepositoryID)
			prepareFixtureIndex(t, mirror, fixture, fixture.entry)
			if state != "initial 404" {
				entry := fixture.entry
				entry.Manifest.ObjectGeneration = fake.put(entry.Manifest.Object, fixture.manifest)
				entry.Database.ObjectGeneration = fake.put(entry.Database.Object, fixture.compressed)
				prepareFixtureIndex(t, fake, fixture, entry)
				switch state {
				case "wrong index engine":
					wrong := fixture.engine
					wrong.Hash = strings.Repeat("f", 64)
					fake.putJSON(objectTestIndexName(), Index{Engine: wrong, Entries: []Entry{entry}})
				case "wrong object version":
					fake.mediaGeneration[entry.Database.Object] = entry.Database.ObjectGeneration + 1
				}
			}
			c := Consumer{Root: t.TempDir(), Objects: store, Buckets: BucketPair{"fixture-a": objectTestBucket, "fixture-b": mirrorBucket}}
			got, err := c.Fetch(t.Context(), objectTestRepo, fixture.engine.Hash, fixture.entry.Generation)
			if !consumerAuditReadMedia(fake, objectTestIndexName()) {
				t.Fatal("fixture did not read the original named offer")
			}
			if state == "initial 404" {
				if err != nil || got.Generation != fixture.entry.Generation {
					t.Errorf("true initial 404 rejected independently verified mirror: %+v, %v", got, err)
				}
			} else if !errors.Is(err, ErrObjectIntegrity) || got != (Prepared{}) {
				t.Errorf("Fetch used a mirror after a corrupt named offer: %+v, %v", got, err)
			}
		})
	}
}

type auditTransport func(*http.Request) (*http.Response, error)

func (transport auditTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return transport(r)
}

type auditBody struct {
	io.ReadCloser
	beforeClose func()
}

func (b auditBody) Close() error {
	err := b.ReadCloser.Close()
	if b.beforeClose != nil {
		b.beforeClose()
	}
	return err
}

func auditStoreWithBodyFault(t *testing.T, fake *objectTestServer, want string, wrap func(io.ReadCloser) io.ReadCloser) Store {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(server.Close)
	httpClient := server.Client()
	baseTransport := httpClient.Transport
	httpClient.Transport = auditTransport(func(r *http.Request) (*http.Response, error) {
		response, err := baseTransport.RoundTrip(r)
		if err == nil && response.StatusCode == http.StatusOK && r.URL.Path == want && r.URL.Query().Get("alt") == "media" {
			response.Body = wrap(response.Body)
		}
		return response, err
	})
	client, err := NewClient(t.Context(), option.WithEndpoint(server.URL+"/storage/v1/"), option.WithHTTPClient(httpClient))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return Store{Client: client}
}

func TestFetchPreservesCancellationAfterEmptyIndexRead(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("canceled=%t", canceled), func(t *testing.T) {
			fake, _ := newObjectTestStore(t)
			fixture := seedObjectTestGeneration(t, fake)
			putConsumerAuditSources(fake, 1, objectTestRepositoryID)
			fake.putJSON(objectTestIndexName(), Index{Engine: fixture.engine})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var closed atomic.Bool
			store := auditStoreWithBodyFault(t, fake, "/storage/v1/b/"+objectTestBucket+"/o/"+objectTestIndexName(), func(body io.ReadCloser) io.ReadCloser {
				return auditBody{ReadCloser: body, beforeClose: func() {
					closed.Store(true)
					if canceled {
						cancel()
					}
				}}
			})
			c := Consumer{Root: t.TempDir(), Objects: store, Buckets: BucketPair{"fixture": objectTestBucket}}
			result, err := c.Fetch(ctx, objectTestRepo, fixture.engine.Hash, fixture.entry.Generation)
			if !closed.Load() || result != (Prepared{}) {
				t.Fatalf("fixture did not close the successful empty index response: %+v, %v", result, err)
			}
			if canceled {
				if !errors.Is(err, context.Canceled) || errors.Is(err, ErrBaseMissing) {
					t.Errorf("empty named fetch classified cancellation as absence: %v", err)
				}
			} else if !errors.Is(err, ErrBaseMissing) {
				t.Errorf("uncanceled empty chain did not report no base: %v", err)
			}
		})
	}
}

func TestPrepareRetainsLocalRecheckFailureAfterDownloadENOSPC(t *testing.T) {
	for _, state := range []string{"healthy", "disappeared", "unreadable"} {
		t.Run(state, func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			checkout, revision := prepareContractCheckout(t)
			engine := prepareContractIdentity(1000)
			local := seedPrepareContractBase(t, fake, engine, 1, revision, []byte("installed"))
			remote := seedPrepareContractBase(t, fake, engine, 2, revision, []byte("download"))
			prepareFixtureIndex(t, fake, local, local.entry)
			putConsumerAuditSources(fake, 1, objectTestRepositoryID)
			c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"fixture": objectTestBucket}}
			if _, err := c.Fetch(t.Context(), objectTestRepo, engine.index.Hash, local.entry.Generation); err != nil {
				t.Fatalf("install verified fallback before the failed download: %v", err)
			}
			repoDir := filepath.Join(c.Root, engine.index.Hash, objectTestRepo)
			base := filepath.Join(repoDir, "bases", local.entry.Generation)
			stageDB := filepath.Join(repoDir, "staging", remote.entry.Generation, "codegraph.db")
			var faulted atomic.Bool
			fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/storage/v1/b/"+objectTestBucket+"/o/"+remote.entry.Database.Object || r.URL.Query().Get("alt") != "media" {
					return false
				}
				if err := auditFailStagingWrite(stageDB); err != nil {
					t.Errorf("inject kernel ENOSPC at the open staging database: %v", err)
					return false
				}
				faulted.Store(true)
				switch state {
				case "disappeared":
					if err := os.RemoveAll(base); err != nil {
						t.Errorf("remove local candidate: %v", err)
					}
				case "unreadable":
					if err := os.WriteFile(filepath.Join(base, "manifest.json"), []byte("{"), 0600); err != nil {
						t.Errorf("damage local candidate manifest: %v", err)
					}
				}
				return false
			}
			lock, err := lockRepo(t.Context(), c.Root, objectTestRepo)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			best := candidate{id: remote.entry.Generation, bucket: objectTestBucket, entry: remote.entry}
			fallback := candidate{id: local.entry.Generation, entry: local.entry, local: true}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			got, retry, err := c.tryRemote(ctx, checkout, objectTestRepo, objectTestRepositoryID, engine.index.Hash, objectTestBucket, best, fallback, lock)
			if !faulted.Load() || retry {
				t.Fatalf("fixture did not reach the terminal download space failure: %+v, retry=%t, %v", got, retry, err)
			}
			switch state {
			case "healthy":
				if err != nil || got.Generation != local.entry.Generation {
					t.Errorf("healthy local fallback refused: %+v, %v", got, err)
				}
			case "disappeared":
				if !errors.Is(err, ErrDiskLow) || got != (Prepared{}) {
					t.Errorf("disappeared fallback should report low disk: %+v, %v", got, err)
				}
			case "unreadable":
				if err == nil || !strings.Contains(err.Error(), "manifest.json") || got != (Prepared{}) {
					t.Errorf("local recheck failure was reduced to disk-low: %+v, %v", got, err)
				}
			}
		})
	}
}

func auditFailStagingWrite(path string) error {
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	const fdDir = "/proc/self/fd"
	files, err := os.ReadDir(fdDir)
	if err != nil {
		return err
	}
	var matches []string
	for _, file := range files {
		if target, err := os.Readlink(filepath.Join(fdDir, file.Name())); err == nil && target == path {
			matches = append(matches, file.Name())
		}
	}
	if len(matches) != 1 {
		return fmt.Errorf("expected one open staging database %s, found %d", path, len(matches))
	}
	targetFD, err := strconv.Atoi(matches[0])
	if err != nil {
		return err
	}
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer full.Close()
	if n, err := full.Write([]byte{1}); n != 0 || !errors.Is(err, unix.ENOSPC) {
		return fmt.Errorf("kernel /dev/full control wrote %d bytes with error %v", n, err)
	}
	return unix.Dup3(int(full.Fd()), targetFD, unix.O_CLOEXEC)
}

func TestFetchDistinguishesMalformedCompressedDataFromDeniedMedia(t *testing.T) {
	for _, state := range []string{"healthy primary", "denied media", "invalid zstd"} {
		t.Run(state, func(t *testing.T) {
			useUnknownTestRegion(t)
			const mirrorBucket = "example-bases-mirror"
			primary, store := newObjectTestStore(t)
			mirror := publicationTimestampBucket(t, primary, mirrorBucket)
			fixture := seedObjectTestGeneration(t, mirror)
			putConsumerAuditSources(primary, 1, objectTestRepositoryID)
			putConsumerAuditSources(mirror, 1, objectTestRepositoryID)
			prepareFixtureIndex(t, mirror, fixture, fixture.entry)
			entry := fixture.entry
			body := bytes.Clone(fixture.compressed)
			if state == "invalid zstd" {
				body[0] ^= 0xff
			}
			entry.Manifest.ObjectGeneration = primary.put(entry.Manifest.Object, fixture.manifest)
			entry.Database.ObjectGeneration = primary.put(entry.Database.Object, body)
			entry.Database.SHA256 = objectTestDigest(body).SHA256
			prepareFixtureIndex(t, primary, fixture, entry)
			var mediaReads atomic.Int32
			route := primary.handleRequest
			primary.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
				if route(w, r) {
					return true
				}
				if r.URL.Path == "/storage/v1/b/"+objectTestBucket+"/o/"+entry.Database.Object &&
					r.URL.Query().Get("generation") == strconv.FormatInt(entry.Database.ObjectGeneration, 10) {
					mediaReads.Add(1)
					if state == "denied media" {
						storageTestHTTPError(w, http.StatusForbidden, "named payload temporarily inaccessible")
						return true
					}
				}
				return false
			}
			c := Consumer{Root: t.TempDir(), Objects: store, Buckets: BucketPair{"fixture-a": objectTestBucket, "fixture-b": mirrorBucket}}
			got, err := c.Fetch(t.Context(), objectTestRepo, fixture.engine.Hash, entry.Generation)
			if mediaReads.Load() != 1 {
				t.Fatalf("fixture reached %d requests for the primary exact version, want one", mediaReads.Load())
			}
			fromMirror := consumerAuditReadMedia(mirror, fixture.entry.Database.Object)
			if state == "invalid zstd" {
				if !errors.Is(err, ErrObjectIntegrity) || got != (Prepared{}) || fromMirror {
					t.Errorf("Fetch erased malformed compressed media behind mirror success: %+v, %v, mirror=%t", got, err, fromMirror)
				}
			} else if err != nil || got.Generation != entry.Generation || fromMirror != (state == "denied media") {
				t.Errorf("verified media result = %+v, %v, mirror=%t", got, err, fromMirror)
			}
		})
	}
}
