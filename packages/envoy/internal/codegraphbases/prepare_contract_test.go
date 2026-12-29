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
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"
	"google.golang.org/api/option"
)

type prepareContractRevision struct {
	commit string
	tree   string
	files  []ManifestFile
}

type prepareContractEngine struct {
	index    Engine
	manifest json.RawMessage
}

func prepareContractIdentity(timeout int) prepareContractEngine {
	body := json.RawMessage(fmt.Sprintf(`{"cli":"1.0.0","extraction":9,"schema":8,"search":1,"resolutionInputs":3,"overlay":2,"ambiguousNameCeiling":64,"parseTimeoutMs":%d,"valueReferences":true}`, timeout))
	return prepareContractEngine{
		index:    Engine{Hash: objectTestDigest(body).SHA256, Release: "v1.0.0", Settings: map[string]string{"CODEGRAPH_PARSE_TIMEOUT_MS": strconv.Itoa(timeout)}},
		manifest: body,
	}
}

func seedPrepareContractBase(t *testing.T, fake *objectTestServer, engine prepareContractEngine, sequence int64, rev prepareContractRevision, raw []byte) objectTestGenerationFixture {
	t.Helper()
	generation := fmt.Sprintf("00000000-0000-4000-8000-%012d", sequence)
	manifest, err := json.Marshal(Manifest{
		Repo: objectTestRepo, Generation: generation, Commit: rev.commit, Tree: rev.tree, Engine: engine.manifest, Files: rev.files,
	})
	if err != nil {
		t.Fatal(err)
	}
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	compressed := encoder.EncodeAll(raw, nil)
	if err := encoder.Close(); err != nil {
		t.Fatal(err)
	}
	prefix := "v1/" + objectTestRepo + "/engines/" + engine.index.Hash + "/generations/" + generation + "/"
	put := func(leaf string, body []byte) ObjectRef {
		name := prefix + leaf
		digest := objectTestDigest(body)
		return ObjectRef{Object: name, ObjectGeneration: fake.put(name, body), Size: digest.Size, SHA256: digest.SHA256}
	}
	return objectTestGenerationFixture{
		entry: Entry{
			Generation: generation, Commit: rev.commit, Tree: rev.tree,
			Created: time.Unix(1_700_000_000+sequence, 0).UTC(), Run: fmt.Sprintf("fixture-%d", sequence), RunSequence: sequence, Kind: "full",
			Manifest: put("manifest.json", manifest), Database: put("codegraph.db.zst", compressed), Raw: objectTestDigest(raw),
		},
		engine: engine.index, manifest: manifest, raw: raw, compressed: compressed,
	}
}

func prepareContractIndexName(engine string) string {
	return "v1/" + objectTestRepo + "/engines/" + engine + "/index.json"
}

func prepareContractGit(t *testing.T, checkout string, args ...string) string {
	t.Helper()
	out, err := gitCommand(t.Context(), checkout, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func prepareContractCommit(t *testing.T, checkout, contents, message string) prepareContractRevision {
	t.Helper()
	lifecycleWrite(t, filepath.Join(checkout, "main.go"), contents)
	prepareContractGit(t, checkout, "add", "--", "main.go")
	prepareContractGit(t, checkout, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null", "commit", "--quiet", "-m", message)
	blob := prepareContractGit(t, checkout, "rev-parse", "HEAD:main.go")
	return prepareContractRevision{
		commit: prepareContractGit(t, checkout, "rev-parse", "HEAD"),
		tree:   prepareContractGit(t, checkout, "rev-parse", "HEAD^{tree}"),
		files:  []ManifestFile{{Path: "main.go", Blob: &blob}},
	}
}

func prepareContractCheckout(t *testing.T) (string, prepareContractRevision) {
	t.Helper()
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	initConsumerGitFixture(t, checkout)
	return checkout, prepareContractCommit(t, checkout, "package initial\n", "initial")
}

func prepareContractConsumer(t *testing.T, store Store) Consumer {
	t.Helper()
	return Consumer{
		Root: t.TempDir(), Objects: store, Buckets: BucketPair{"example": objectTestBucket},
		CodeGraph: lifecycleCLI(t, `test "$*" = "base gc --repo github.com/example/widget"`),
	}
}

func prepareContractRepo(c Consumer, engine string) string {
	return filepath.Join(c.Root, engine, objectTestRepo)
}

func prepareContractRun(t *testing.T, c Consumer, checkout string, fixture objectTestGenerationFixture, downloaded int64) {
	t.Helper()
	result, err := c.prepareRepo(t.Context(), checkout, objectTestRepo, fixture.engine.Hash, []string{objectTestBucket})
	if err != nil || result.Generation != fixture.entry.Generation || result.Store != filepath.Join(c.Root, fixture.engine.Hash) || result.DownloadedBytes != downloaded {
		t.Fatalf("prepare returned %+v, %v, want generation %s and %d downloaded bytes", result, err, fixture.entry.Generation, downloaded)
	}
}

func assertPrepareContractBase(t *testing.T, dir string, fixture objectTestGenerationFixture) {
	t.Helper()
	for name, want := range map[string][]byte{
		"manifest.json": fixture.manifest, "codegraph.db": fixture.raw, "lease": nil, "source-bucket": []byte(objectTestBucket + "\n"),
	} {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s/%s = %q, want %q: %v", dir, name, got, want, err)
		}
	}
	mode, err := os.Lstat(filepath.Join(dir, "codegraph.db"))
	if err != nil {
		t.Fatal(err)
	}
	if !mode.Mode().IsRegular() || mode.Mode().Perm() != 0400 {
		t.Fatalf("%s/codegraph.db has mode %s, want a regular read-only database with mode 0400", dir, mode.Mode())
	}
}

func prepareContractRegistrationPath(repoDir, checkout, generation string) string {
	key := objectTestDigest([]byte("prepare\x00" + checkout + "\x00" + generation)).SHA256
	return filepath.Join(repoDir, "overlays", key+".json")
}

func assertPrepareContractRegistration(t *testing.T, repoDir, checkout string, fixture objectTestGenerationFixture) {
	t.Helper()
	var record struct {
		Checkout    string `json:"checkout"`
		Engine      string `json:"engine"`
		Generation  string `json:"generation"`
		LastCommand int64  `json:"lastCommand"`
	}
	path := prepareContractRegistrationPath(repoDir, checkout, fixture.entry.Generation)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &record); err != nil {
		t.Fatalf("read registration %s: %v", path, err)
	}
	if record.Checkout != checkout || record.Engine != fixture.engine.Hash || record.Generation != fixture.entry.Generation || record.LastCommand <= 0 {
		t.Fatalf("wrong registration at %s: %+v", path, record)
	}
}

func assertPrepareContractNoReads(t *testing.T, requests []storageTestRequest, entry Entry) {
	t.Helper()
	for _, req := range requests {
		if req.name == entry.Manifest.Object || req.name == entry.Database.Object {
			t.Errorf("prepare requested excluded generation %s: %+v", entry.Generation, req)
		}
	}
}

func assertPrepareContractNoStaging(t *testing.T, repoDir string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(repoDir, "staging"))
	if len(entries) != 0 || (err != nil && !errors.Is(err, os.ErrNotExist)) {
		t.Fatalf("prepare left staging entries in %s: %v, %v", repoDir, entries, err)
	}
}

func TestPrepareTriesAllInvalidCandidatesBeforeInstallingGoodBase(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	checkout, rev := prepareContractCheckout(t)
	engine := prepareContractIdentity(1000)
	seed := func(sequence int64) objectTestGenerationFixture {
		return seedPrepareContractBase(t, fake, engine, sequence, rev, []byte("sealed database fixture"))
	}
	good, badRaw, badCompressed, missing, badSize := seed(1), seed(2), seed(3), seed(4), seed(5)
	badRaw.entry.Raw.SHA256 = strings.Repeat("a", 64)
	badCompressed.entry.Database.SHA256 = strings.Repeat("b", 64)
	missing.entry.Database.ObjectGeneration = 999
	badSize.entry.Database.Size++
	index := Index{Engine: engine.index, Entries: []Entry{good.entry, badRaw.entry, badCompressed.entry, missing.entry, badSize.entry}}
	fake.putJSON(prepareContractIndexName(engine.index.Hash), index)
	for _, entry := range index.Entries {
		fake.put(entry.Manifest.Object, []byte("unlisted live manifest"))
		fake.put(entry.Database.Object, []byte("unlisted live database"))
	}
	c := prepareContractConsumer(t, objects)
	prepareContractRun(t, c, checkout, good, good.entry.Database.Size)

	var got []storageTestRequest
	for _, req := range fake.history() {
		if req.kind == "upload" {
			t.Errorf("prepare wrote a remote object: %+v", req)
		}
		if strings.Contains(req.name, "/generations/") {
			got = append(got, req)
		}
	}
	var want []storageTestRequest
	for _, entry := range []Entry{badSize.entry, missing.entry, badCompressed.entry, badRaw.entry, good.entry} {
		for _, ref := range []ObjectRef{entry.Manifest, entry.Database} {
			want = append(want, storageTestRequest{"media", ref.Object, strconv.FormatInt(ref.ObjectGeneration, 10)})
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("prepare object requests\n got %v\nwant %v", got, want)
	}
	repoDir := prepareContractRepo(c, engine.index.Hash)
	assertPrepareContractBase(t, filepath.Join(repoDir, "bases", good.entry.Generation), good)
	assertPrepareContractRegistration(t, repoDir, checkout, good)
	for _, bad := range []objectTestGenerationFixture{badSize, missing, badCompressed, badRaw} {
		lifecycleExists(t, filepath.Join(repoDir, "bases", bad.entry.Generation), false)
		lifecycleExists(t, prepareContractRegistrationPath(repoDir, checkout, bad.entry.Generation), false)
	}
	assertPrepareContractNoStaging(t, repoDir)
}

func TestPrepareRanksRealGitCheckouts(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	checkout, root := prepareContractCheckout(t)
	main := prepareContractCommit(t, checkout, "package same\n", "main history")
	prepareContractGit(t, checkout, "switch", "--quiet", "--detach", root.commit)
	side := prepareContractCommit(t, checkout, "package same\n", "side history")
	sideHead := prepareContractCommit(t, checkout, "package changed\n", "side head")
	engine := prepareContractIdentity(1000)
	seed := func(sequence int64, rev prepareContractRevision) objectTestGenerationFixture {
		return seedPrepareContractBase(t, fake, engine, sequence, rev, []byte("sealed database fixture"))
	}

	t.Run("ancestor beats nearer non-ancestor", func(t *testing.T) {
		prepareContractGit(t, checkout, "switch", "--quiet", "--detach", main.commit)
		ancestor, nonAncestor := seed(1, root), seed(2, side)
		fake.putJSON(prepareContractIndexName(engine.index.Hash), Index{Engine: engine.index, Entries: []Entry{ancestor.entry, nonAncestor.entry}})
		c := prepareContractConsumer(t, objects)
		start := len(fake.history())
		prepareContractRun(t, c, checkout, ancestor, ancestor.entry.Database.Size)
		assertPrepareContractNoReads(t, fake.history()[start:], nonAncestor.entry)
	})

	t.Run("non-ancestors rank by real diff and tracked blobs", func(t *testing.T) {
		prepareContractGit(t, checkout, "switch", "--quiet", "--detach", sideHead.commit)
		knownCommit := seed(3, main)
		wrongBlobs := seed(4, prepareContractRevision{commit: objectTestCommit, tree: main.tree, files: main.files})
		matchingBlobs := seed(5, prepareContractRevision{commit: strings.Repeat("c", 40), tree: sideHead.tree, files: sideHead.files})
		fake.putJSON(prepareContractIndexName(engine.index.Hash), Index{Engine: engine.index, Entries: []Entry{knownCommit.entry, wrongBlobs.entry, matchingBlobs.entry}})
		c := prepareContractConsumer(t, objects)
		start := len(fake.history())
		prepareContractRun(t, c, checkout, matchingBlobs, matchingBlobs.entry.Database.Size)
		for _, req := range fake.history()[start:] {
			if req.name == knownCommit.entry.Database.Object || req.name == wrongBlobs.entry.Database.Object {
				t.Errorf("prepare downloaded a worse match: %+v", req)
			}
		}
	})
}

func TestPrepareExcludesWithdrawnLocalAndRemoteGenerations(t *testing.T) {
	for _, local := range []bool{false, true} {
		name := "remote"
		if local {
			name = "local"
		}
		t.Run(name, func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			checkout, rev := prepareContractCheckout(t)
			engine := prepareContractIdentity(1000)
			good := seedPrepareContractBase(t, fake, engine, 1, rev, []byte("good"))
			withdrawn := seedPrepareContractBase(t, fake, engine, 2, rev, []byte("withdrawn"))
			c := prepareContractConsumer(t, objects)
			indexName := prepareContractIndexName(engine.index.Hash)
			if local {
				fake.putJSON(indexName, Index{Engine: engine.index, Entries: []Entry{withdrawn.entry}})
				prepareContractRun(t, c, checkout, withdrawn, withdrawn.entry.Database.Size)
			}
			fake.putJSON(indexName, Index{Engine: engine.index, Entries: []Entry{good.entry, withdrawn.entry}, Withdrawn: []string{withdrawn.entry.Generation}})
			start := len(fake.history())
			prepareContractRun(t, c, checkout, good, good.entry.Database.Size)
			assertPrepareContractNoReads(t, fake.history()[start:], withdrawn.entry)
			repoDir := prepareContractRepo(c, engine.index.Hash)
			base := filepath.Join(repoDir, "bases", withdrawn.entry.Generation)
			lifecycleExists(t, base, local)
			lifecycleExists(t, filepath.Join(base, "withdrawn"), local)
			lifecycleExists(t, filepath.Join(repoDir, "withdrawn", withdrawn.entry.Generation), true)
			lifecycleExists(t, prepareContractRegistrationPath(repoDir, checkout, withdrawn.entry.Generation), false)
			assertPrepareContractRegistration(t, repoDir, checkout, good)
		})
	}
}

func TestPrepareDoesNotInstallPreviouslyAbsentGenerationTombstonedByMarks(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	checkout, rev := prepareContractCheckout(t)
	engine := prepareContractIdentity(1000)
	fixture := seedPrepareContractBase(t, fake, engine, 1, rev, []byte("valid database"))
	indexName := prepareContractIndexName(engine.index.Hash)
	unmarked := Index{Engine: engine.index, Entries: []Entry{fixture.entry}}
	fake.putJSON(indexName, unmarked)
	prepareContractRun(t, prepareContractConsumer(t, objects), checkout, fixture, fixture.entry.Database.Size)

	c := prepareContractConsumer(t, objects)
	repoDir := prepareContractRepo(c, engine.index.Hash)
	base := filepath.Join(repoDir, "bases", fixture.entry.Generation)
	if err := os.MkdirAll(filepath.Dir(base), 0700); err != nil {
		t.Fatal(err)
	}
	fake.putJSON(indexName, Index{Engine: engine.index, Withdrawn: []string{fixture.entry.Generation}})
	lifecycleExists(t, base, false)
	if err := c.Marks(t.Context()); err != nil {
		t.Fatal(err)
	}
	tombstone := filepath.Join(repoDir, "withdrawn", fixture.entry.Generation)
	lifecycleExists(t, tombstone, true)
	fake.putJSON(indexName, unmarked)
	start := len(fake.history())
	result, err := c.prepareRepo(t.Context(), checkout, objectTestRepo, engine.index.Hash, []string{objectTestBucket})
	if !errors.Is(err, ErrBaseMissing) || result.Generation != "" {
		t.Fatalf("after marks, prepare returned %+v, %v, want base-missing", result, err)
	}
	assertPrepareContractNoReads(t, fake.history()[start:], fixture.entry)
	lifecycleExists(t, tombstone, true)
	lifecycleExists(t, base, false)
	lifecycleExists(t, prepareContractRegistrationPath(repoDir, checkout, fixture.entry.Generation), false)
	assertPrepareContractNoStaging(t, repoDir)
}

func TestPrepareConcurrentEnginesShareFetchLockAndCountSlots(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	checkout, rev := prepareContractCheckout(t)
	otherCheckout, otherRevision := prepareContractCheckout(t)
	one, two := prepareContractIdentity(1000), prepareContractIdentity(2000)
	stageCandidate := seedPrepareContractBase(t, fake, one, 1, rev, []byte("first tiny"))
	remote := seedPrepareContractBase(t, fake, two, 3, otherRevision, []byte("other tiny"))
	oldRevision := prepareContractRevision{commit: objectTestCommit, tree: objectTestTree}
	for i := range 2000 {
		oldRevision.files = append(oldRevision.files, ManifestFile{Path: fmt.Sprintf("old/%04d.go", i)})
	}
	local := seedPrepareContractBase(t, fake, two, 2, oldRevision, bytes.Repeat([]byte{'x'}, 100))
	firstIndex, secondIndex := prepareContractIndexName(one.index.Hash), prepareContractIndexName(two.index.Hash)
	fake.putJSON(firstIndex, Index{Engine: one.index, Entries: []Entry{stageCandidate.entry}})
	fake.putJSON(secondIndex, Index{Engine: two.index, Entries: []Entry{remote.entry}})
	c := prepareContractConsumer(t, objects)
	oneRepo, twoRepo := prepareContractRepo(c, one.index.Hash), prepareContractRepo(c, two.index.Hash)
	localDir := filepath.Join(twoRepo, "bases", local.entry.Generation)
	lockPath := filepath.Join(c.Root, objectTestRepo, "fetch.lock")
	started, release := make(chan struct{}), make(chan struct{})
	var signal sync.Once
	fake.handleRequest = func(_ http.ResponseWriter, r *http.Request) bool {
		switch {
		case strings.HasSuffix(r.URL.Path, "/o/"+firstIndex), strings.HasSuffix(r.URL.Path, "/o/"+secondIndex):
			fd, err := tryGenerationLock(lockPath)
			if err == nil {
				_ = unix.Close(fd)
			}
			if !errors.Is(err, unix.EWOULDBLOCK) {
				t.Errorf("index read %s did not hold %s: flock returned %v", r.URL.Path, lockPath, err)
			}
		case strings.HasSuffix(r.URL.Path, "/o/"+stageCandidate.entry.Database.Object):
			signal.Do(func() { close(started) })
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
		return false
	}

	if err := os.MkdirAll(localDir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := objects.Download(t.Context(), objectTestBucket, objectTestRepo, two.index.Hash, local.entry, localDir); err != nil {
		t.Fatal(err)
	}
	lifecycleFlock(t, filepath.Join(localDir, "lease"), unix.LOCK_SH)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	type outcome struct {
		result Prepared
		err    error
	}
	first := make(chan outcome, 1)
	go func() {
		result, err := c.prepareRepo(ctx, checkout, objectTestRepo, one.index.Hash, []string{objectTestBucket})
		first <- outcome{result, err}
	}()
	select {
	case <-started:
	case res := <-first:
		t.Fatalf("first prepare exited before staging its download: %+v", res)
	case <-ctx.Done():
		t.Fatal("first prepare did not reach the gated database read")
	}
	stage := filepath.Join(oneRepo, "staging", stageCandidate.entry.Generation)
	stageSize, err := os.ReadFile(filepath.Join(stage, "raw-size"))
	if err != nil || strings.TrimSpace(string(stageSize)) != "10" {
		t.Fatalf("staged size = %q, want 10: %v", stageSize, err)
	}
	lifecycleExists(t, filepath.Join(stage, "recovery"), false)
	if db, err := os.Stat(filepath.Join(localDir, "codegraph.db")); err != nil || db.Size() != 100 || remote.entry.Raw.Size != 10 {
		t.Fatalf("want a 100-byte held base, a 10-byte stage and a 10-byte candidate, got %v, %v, %d bytes", db, err, remote.entry.Raw.Size)
	}
	fd, err := tryGenerationLock(lockPath)
	if err != nil {
		t.Fatalf("first prepare kept the repository lock during the gated download: %v", err)
	}
	_ = unix.Close(fd)

	second, err := c.prepareRepo(ctx, otherCheckout, objectTestRepo, two.index.Hash, []string{objectTestBucket})
	if err != nil || second.Generation != local.entry.Generation || second.Store != filepath.Join(c.Root, two.index.Hash) || second.DownloadedBytes != 0 {
		t.Errorf("second prepare returned %+v, %v with two slots occupied and 120 of 200 bytes needed, want local generation %s", second, err, local.entry.Generation)
	}
	assertPrepareContractNoReads(t, fake.history(), remote.entry)
	lifecycleExists(t, stage, true)
	lifecycleExists(t, filepath.Join(twoRepo, "bases", remote.entry.Generation), false)
	assertPrepareContractNoStaging(t, twoRepo)
	close(release)
	select {
	case res := <-first:
		if res.err != nil || res.result.Generation != stageCandidate.entry.Generation || res.result.Store != filepath.Join(c.Root, one.index.Hash) || res.result.DownloadedBytes != stageCandidate.entry.Database.Size {
			t.Fatalf("first prepare failed to install its reservation: %+v", res)
		}
	case <-ctx.Done():
		t.Fatal("first prepare did not finish after releasing its download")
	}
	assertPrepareContractBase(t, filepath.Join(oneRepo, "bases", stageCandidate.entry.Generation), stageCandidate)
	assertPrepareContractRegistration(t, twoRepo, otherCheckout, local)
	assertPrepareContractNoStaging(t, oneRepo)
}

const prepareContractStopEnv = "CODEGRAPHBASES_PREPARE_RENAME_STOP"

type prepareContractStopRequest struct {
	Root, Checkout, Engine, CodeGraph, Endpoint string
	AfterRename                                 bool
}

type prepareContractStopEvent struct {
	Stage, Base string
	Renamed     bool
}

func TestPrepareStopsAtRenameWithRegistrationAlreadyVisible(t *testing.T) {
	if request := os.Getenv(prepareContractStopEnv); request != "" {
		prepareContractStopChild(t, []byte(request))
		return
	}
	fake, objects := newObjectTestStore(t)
	server := httptest.NewServer(http.HandlerFunc(fake.serve))
	defer server.Close()
	checkout, rev := prepareContractCheckout(t)
	engine := prepareContractIdentity(1000)
	fixture := seedPrepareContractBase(t, fake, engine, 1, rev, []byte("sealed database fixture"))
	fake.putJSON(prepareContractIndexName(engine.index.Hash), Index{Engine: engine.index, Entries: []Entry{fixture.entry}})
	for _, after := range []bool{false, true} {
		name := "before rename"
		if after {
			name = "after rename"
		}
		t.Run(name, func(t *testing.T) {
			c := prepareContractConsumer(t, objects)
			repoDir := prepareContractRepo(c, engine.index.Hash)
			stage := filepath.Join(repoDir, "staging", fixture.entry.Generation)
			base := filepath.Join(repoDir, "bases", fixture.entry.Generation)
			request := prepareContractStopRequest{
				Root: c.Root, Checkout: checkout, Engine: engine.index.Hash, CodeGraph: c.CodeGraph,
				Endpoint: server.URL + "/storage/v1/", AfterRename: after,
			}
			event := stopPrepareContractChild(t, request)
			if want := (prepareContractStopEvent{Stage: stage, Base: base, Renamed: after}); event != want {
				t.Fatalf("stopped at %+v, want %+v", event, want)
			}
			assertPrepareContractRegistration(t, repoDir, checkout, fixture)
			lifecycleExists(t, stage, !after)
			lifecycleExists(t, base, after)
			lifecycleExists(t, filepath.Join(repoDir, "newest"), false)
			if after {
				assertPrepareContractBase(t, base, fixture)
			} else {
				assertPrepareContractBase(t, stage, fixture)
			}
			if err := c.GC(t.Context(), engine.index.Hash); err != nil {
				t.Fatal(err)
			}
			assertPrepareContractNoStaging(t, repoDir)
			lifecycleExists(t, base, after)
			var wantDownload int64
			if !after {
				wantDownload = fixture.entry.Database.Size
			}
			prepareContractRun(t, c, checkout, fixture, wantDownload)
			assertPrepareContractBase(t, base, fixture)
		})
	}
}

func stopPrepareContractChild(t *testing.T, request prepareContractStopRequest) prepareContractStopEvent {
	t.Helper()
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestPrepareStopsAtRenameWithRegistrationAlreadyVisible$")
	cmd.Dir = request.Checkout
	cmd.Env = append(cmd.Environ(), prepareContractStopEnv+"="+string(data))
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	readEvent, writeEvent, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer readEvent.Close()
	defer writeEvent.Close()
	cmd.ExtraFiles = []*os.File{writeEvent}
	if _, err := cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = writeEvent.Close()
	var event prepareContractStopEvent
	eventErr := json.NewDecoder(readEvent).Decode(&event)
	if eventErr != nil {
		_ = cmd.Process.Kill()
		waitErr := cmd.Wait()
		t.Fatalf("prepare did not reach the requested rename boundary: %v (child exit %v)\n%s", eventErr, waitErr, output.String())
	}
	killErr := cmd.Process.Kill()
	waitErr := cmd.Wait()
	if killErr != nil {
		t.Fatalf("kill child at %+v: %v (child exit %v)\n%s", event, killErr, waitErr, output.String())
	}
	var exit *exec.ExitError
	if !errors.As(waitErr, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("prepare child exit = %v, want SIGKILL at %+v\n%s", waitErr, event, output.String())
	}
	return event
}

func prepareContractStopChild(t *testing.T, data []byte) {
	t.Helper()
	var request prepareContractStopRequest
	if err := json.Unmarshal(data, &request); err != nil {
		t.Fatal(err)
	}
	events := os.NewFile(3, "rename-boundary")
	unix.CloseOnExec(3)
	defer events.Close()
	client, err := NewClient(t.Context(), option.WithEndpoint(request.Endpoint), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	c := Consumer{
		Root: request.Root, Objects: Store{Client: client}, CodeGraph: request.CodeGraph,
		Buckets: BucketPair{"example": objectTestBucket},
		installBoundary: func(stage, base string, renamed bool) {
			if renamed != request.AfterRename {
				return
			}
			if err := json.NewEncoder(events).Encode(prepareContractStopEvent{Stage: stage, Base: base, Renamed: renamed}); err != nil {
				t.Fatal(err)
			}
			var block [1]byte
			_, err := os.Stdin.Read(block[:])
			t.Fatalf("rename boundary was released before the parent killed prepare: %v", err)
		},
	}
	result, err := c.prepareRepo(t.Context(), request.Checkout, objectTestRepo, request.Engine, []string{objectTestBucket})
	t.Fatalf("prepare returned %+v, %v before the requested process stop", result, err)
}
