package codegraphbases

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/fixtureenv"
)

func initConsumerGitFixture(t *testing.T, checkout string) {
	t.Helper()
	fixtureenv.Unset(t,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_CONFIG", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT",
		"GIT_OBJECT_DIRECTORY", "GIT_DIR", "GIT_WORK_TREE", "GIT_IMPLICIT_WORK_TREE",
		"GIT_GRAFT_FILE", "GIT_INDEX_FILE", "GIT_NO_REPLACE_OBJECTS", "GIT_REPLACE_REF_BASE",
		"GIT_PREFIX", "GIT_SHALLOW_FILE", "GIT_COMMON_DIR",
	)
	cmd := exec.CommandContext(t.Context(), "git", "init", "--quiet")
	cmd.Dir = checkout
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
}

func prepareFixtureIndex(t *testing.T, fake *objectTestServer, fixture objectTestGenerationFixture, entry Entry) {
	t.Helper()
	entry.Run = "fixture"
	entry.RunSequence = 1
	entry.Created = time.Now().UTC()
	entry.Kind = "full"
	fake.putJSON(objectTestIndexName(), Index{Engine: fixture.engine, Entries: []Entry{entry}})
}

func TestPrepareInstallsTheVersionNamedByTheIndex(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	fixture := seedObjectTestGeneration(t, fake)
	prepareFixtureIndex(t, fake, fixture, fixture.entry)
	fake.put(fixture.entry.Database.Object, []byte("wrong live version"))
	fake.put(fixture.entry.Manifest.Object, []byte("different live manifest"))
	checkout := t.TempDir()
	initConsumerGitFixture(t, checkout)
	c := Consumer{Root: t.TempDir(), Objects: objects}
	result, err := c.prepareRepo(t.Context(), checkout, objectTestRepo, fixture.engine.Hash, []string{objectTestBucket})
	if err != nil {
		t.Fatal(err)
	}
	if result.Generation != fixture.entry.Generation || result.DownloadedBytes != fixture.entry.Database.Size {
		t.Fatalf("prepare returned %+v", result)
	}
	repoDir := filepath.Join(result.Store, objectTestRepo)
	baseDir := filepath.Join(repoDir, "bases", result.Generation)
	if got, err := os.ReadFile(filepath.Join(baseDir, "codegraph.db")); err != nil || !bytes.Equal(got, fixture.raw) {
		t.Fatalf("installed %q, expected named version: %v", got, err)
	}
	var registration struct{ Generation string }
	pins, err := filepath.Glob(filepath.Join(repoDir, "overlays", "*.json"))
	if err != nil || len(pins) != 1 {
		t.Fatalf("expected a single prepare registration, got %v: %v", pins, err)
	}
	body, err := os.ReadFile(pins[0])
	if err != nil || json.Unmarshal(body, &registration) != nil || registration.Generation != result.Generation {
		t.Fatalf("missing or wrong checkout registration: %s %v", body, err)
	}
}

func TestPrepareRefusesLocalFallbackWithdrawnInTheOtherBucket(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	fixture := seedObjectTestGeneration(t, fake)
	prepareFixtureIndex(t, fake, fixture, fixture.entry)
	const regionalBucket = "example-west"
	c := Consumer{
		Root: t.TempDir(), Objects: objects,
		Buckets: BucketPair{"us-west1": regionalBucket, "us-central1": objectTestBucket},
	}
	repoDir := filepath.Join(c.Root, fixture.engine.Hash, objectTestRepo)
	base := filepath.Join(repoDir, "bases", fixture.entry.Generation)
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	var regionalReads atomic.Int32
	fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/b/"+regionalBucket+"/o/"+objectTestIndexName()) {
			if regionalReads.Add(1) == 1 {
				writeMarksIndex(w, fixture.engine.Hash, fixture.entry.Generation)
			} else {
				storageTestHTTPError(w, http.StatusForbidden, "regional index became unavailable")
			}
			return true
		}
		return false
	}
	if _, err := objects.Download(t.Context(), objectTestBucket, objectTestRepo, fixture.engine.Hash, fixture.entry, base); err != nil {
		t.Fatal(err)
	}
	checkout := t.TempDir()
	initConsumerGitFixture(t, checkout)
	result, err := c.prepareRepo(t.Context(), checkout, objectTestRepo, fixture.engine.Hash, []string{regionalBucket, objectTestBucket})
	if !errors.Is(err, ErrBaseMissing) {
		t.Errorf("prepare returned generation %q with %v after reading its withdrawal", result.Generation, err)
	}
	if got := regionalReads.Load(); got != 2 {
		t.Errorf("prepare made %d regional reads, want one withdrawal and one refusal", got)
	}
	lifecycleExists(t, filepath.Join(repoDir, "withdrawn", fixture.entry.Generation), true)
}

func TestPrepareDoesNotInstallWhenFinalIndexReadFailsDuringMarks(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	fixture := seedObjectTestGeneration(t, fake)
	const otherRepo = "github.com/example/zz-other"
	c := Consumer{Root: t.TempDir(), Objects: objects}
	repoDir := filepath.Join(c.Root, fixture.engine.Hash, objectTestRepo)
	lifecycleWrite(t, filepath.Join(c.Root, fixture.engine.Hash, otherRepo, "bases", fixture.entry.Generation, "source-bucket"), objectTestBucket)
	checkout := t.TempDir()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	downloadStarted, releaseDownload := make(chan struct{}), make(chan struct{})
	otherIndexStarted, releaseOtherIndex := make(chan struct{}), make(chan struct{})
	var finalIndexRead atomic.Bool
	fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case strings.HasSuffix(r.URL.Path, "/o/"+fixture.entry.Database.Object):
			close(downloadStarted)
			select {
			case <-releaseDownload:
			case <-r.Context().Done():
			}
			return false
		case strings.HasSuffix(r.URL.Path, "/o/"+objectTestIndexName()):
			finalIndexRead.Store(true)
			storageTestHTTPError(w, http.StatusForbidden, "final supplying index read failed")
			return true
		case strings.Contains(r.URL.Path, "/o/v1/"+otherRepo+"/"):
			close(otherIndexStarted)
			select {
			case <-releaseOtherIndex:
				writeMarksIndex(w, fixture.engine.Hash, lifecycleOtherGeneration)
			case <-r.Context().Done():
			}
			return true
		default:
			return false
		}
	}
	lock, err := lockRepo(ctx, c.Root, objectTestRepo)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	type outcome struct {
		result Prepared
		resume bool
		err    error
	}
	prepared := make(chan outcome, 1)
	go func() {
		best := candidate{id: fixture.entry.Generation, bucket: objectTestBucket, entry: fixture.entry}
		result, resume, err := c.tryRemote(ctx, checkout, objectTestRepo, fixture.engine.Hash, best, candidate{}, lock)
		prepared <- outcome{result, resume, err}
	}()
	select {
	case <-downloadStarted:
	case got := <-prepared:
		t.Fatalf("prepare exited before starting the download: %+v", got)
	case <-ctx.Done():
		t.Fatal("prepare did not start the download")
	}
	marked := make(chan error, 1)
	go func() { marked <- c.Marks(ctx) }()
	select {
	case <-otherIndexStarted:
	case <-ctx.Done():
		t.Fatal("marks did not reach the other repository while the download was staged")
	}
	close(releaseDownload)
	var got outcome
	select {
	case got = <-prepared:
	case <-ctx.Done():
		t.Fatal("prepare did not attempt the final supplying index read")
	}
	close(releaseOtherIndex)
	if err := <-marked; err != nil {
		t.Fatal(err)
	}
	if !finalIndexRead.Load() {
		t.Fatal("fixture never refused the final supplying index read")
	}
	if clock := marksClock(t, c.Root, fixture.engine.Hash); clock[objectTestBucket] == 0 {
		t.Fatal("the other repository did not advance the shared bucket clock")
	}
	if got.err == nil || !got.resume || !strings.Contains(got.err.Error(), "final supplying index read failed") {
		t.Errorf("prepare must try another candidate after the final index read fails: %+v", got)
	}
	lifecycleExists(t, filepath.Join(repoDir, "bases", fixture.entry.Generation), false)
	lifecycleExists(t, filepath.Join(repoDir, "staging", fixture.entry.Generation), false)
	lifecycleExists(t, filepath.Join(repoDir, "overlays"), false)
}

func TestFetchLeavesNoGenerationOrStageOnIntegrityError(t *testing.T) {
	for _, kind := range []string{"compressed digest", "object version"} {
		t.Run(kind, func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			fixture := seedObjectTestGeneration(t, fake)
			entry := fixture.entry
			if kind == "compressed digest" {
				entry.Database.SHA256 = strings.Repeat("f", 64)
			} else {
				fake.mediaGeneration[entry.Database.Object] = entry.Database.ObjectGeneration + 1
			}
			prepareFixtureIndex(t, fake, fixture, entry)
			c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"example": objectTestBucket}}
			if _, err := c.Fetch(t.Context(), objectTestRepo, fixture.engine.Hash, entry.Generation); err == nil {
				t.Fatal("unverified test generation was accepted")
			}
			repoDir := filepath.Join(c.Root, fixture.engine.Hash, objectTestRepo)
			for _, path := range []string{"bases", "staging"} {
				if items, err := listDirs(filepath.Join(repoDir, path)); err != nil || len(items) != 0 {
					t.Fatalf("%s contains %v: %v", path, items, err)
				}
			}
			for _, request := range fake.history() {
				if request.kind == "media" && request.name == entry.Database.Object {
					return
				}
			}
			t.Fatal("test never reached the corrupt database object")
		})
	}
}

func TestPrepareReportsDiskLowBeforeStartingTheDownload(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	fixture := seedObjectTestGeneration(t, fake)
	// Use the largest valid object size so the control also exceeds gVisor's synthetic tmpfs capacity.
	fixture.entry.Raw.Size = math.MaxInt64 - 1
	prepareFixtureIndex(t, fake, fixture, fixture.entry)
	checkout := t.TempDir()
	initConsumerGitFixture(t, checkout)
	c := Consumer{Root: t.TempDir(), Objects: objects}
	_, err := c.prepareRepo(t.Context(), checkout, objectTestRepo, fixture.engine.Hash, []string{objectTestBucket})
	if !errors.Is(err, ErrDiskLow) {
		t.Fatalf("prepare returned %v, want disk-low", err)
	}
	for _, request := range fake.history() {
		if request.name == fixture.entry.Database.Object {
			t.Fatalf("prepare fetched the database with insufficient disk: %+v", request)
		}
	}
}

func TestSecondRecoveryWaitsAndReusesInstalledBase(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	fixture := seedObjectTestGeneration(t, fake)
	c := Consumer{Root: t.TempDir(), Objects: objects}
	repoDir := filepath.Join(c.Root, fixture.engine.Hash, objectTestRepo)
	first, err := reserve(repoDir, fixture.entry.Generation, fixture.entry.Raw.Size, true)
	if err != nil {
		t.Fatal(err)
	}
	defer first.close()
	second, err := lockRepo(t.Context(), c.Root, objectTestRepo)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	type outcome struct {
		result Prepared
		err    error
	}
	finished := make(chan outcome, 1)
	checkout := t.TempDir()
	go func() {
		entry := fixture.entry
		entry.Generation = objectTestOtherGeneration
		other := candidate{id: entry.Generation, bucket: objectTestBucket, entry: entry}
		result, _, err := c.tryRemote(ctx, checkout, objectTestRepo, fixture.engine.Hash, other, candidate{}, second)
		finished <- outcome{result, err}
	}()
	installationLock, err := lockRepo(ctx, c.Root, objectTestRepo)
	if err != nil {
		t.Fatalf("the waiting prepare held the repository lock: %v", err)
	}
	if got := fake.history(); len(got) != 0 {
		t.Errorf("the second prepare started storage traffic while the first held a reservation: %v", got)
	}
	if _, err := objects.Download(ctx, objectTestBucket, objectTestRepo, fixture.engine.Hash, fixture.entry, first.dir); err != nil {
		installationLock.Close()
		t.Fatal(err)
	}
	if err := install(repoDir, fixture.entry, first.dir, nil); err != nil {
		installationLock.Close()
		t.Fatal(err)
	}
	first.close()
	installationLock.Close()
	select {
	case got := <-finished:
		if got.err != nil || got.result.Generation != fixture.entry.Generation || got.result.DownloadedBytes != 0 {
			t.Fatalf("waiting prepare returned %+v", got)
		}
	case <-ctx.Done():
		t.Fatal("waiting prepare did not complete after install")
	}
}
