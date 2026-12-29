package codegraphbases

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"
)

const capacityCollectorBinary = "CODEGRAPHBASES_CAPACITY_COLLECTOR_BINARY"

func TestPrepareCapacityContract(t *testing.T) {
	if os.Getenv(capacityCollectorBinary) != "" {
		runCapacityCollector(t)
		return
	}
	const mib = 1 << 20
	fake, objects := newObjectTestStore(t)
	checkout, older, current := capacityCheckout(t)
	engine := prepareContractIdentity(1000)
	archive100, raw100 := capacityArchive(t, 100*mib)
	archive80, raw80 := capacityArchive(t, 80*mib)
	a := seedCapacityBase(t, fake, engine, 1, older, archive100, raw100)
	b := seedCapacityBase(t, fake, engine, 2, older, archive100, raw100)
	c := seedCapacityBase(t, fake, engine, 3, current, archive80, raw80)
	if a.entry.Raw.Size != 100*mib || b.entry.Raw.Size != 100*mib || c.entry.Raw.Size != 80*mib ||
		!c.entry.PublishedAt.After(a.entry.PublishedAt) || !c.entry.PublishedAt.After(b.entry.PublishedAt) {
		t.Fatalf("index fixture sizes and publication order: A=%+v B=%+v C=%+v", a.entry, b.entry, c.entry)
	}
	index := Index{Engine: engine.index, Entries: []Entry{a.entry, b.entry, c.entry}}
	indexName := prepareContractIndexName(engine.index.Hash)
	fake.putJSON(indexName, index)

	consumer := capacityConsumer(t, objects)
	repoDir := prepareContractRepo(consumer, engine.index.Hash)
	if room, err := hasFreeSpace(consumer.Root, 180*mib); err != nil || !room {
		t.Fatalf("capacity fixture needs free space for 180 MiB plus the reserve: room=%t, %v", room, err)
	}
	for _, base := range []objectTestGenerationFixture{a, b} {
		installSparseCapacityBase(t, repoDir, base)
		pin := t.TempDir()
		if err := consumer.register(pin, objectTestRepo, engine.index.Hash, base.entry.Generation); err != nil {
			t.Fatal(err)
		}
		assertPrepareContractRegistration(t, repoDir, pin, base)
	}
	assertCapacityStore(t, repoDir, map[string]int64{a.entry.Generation: 100 * mib, b.entry.Generation: 100 * mib}, 200*mib)

	start := len(fake.history())
	result, err := consumer.prepareRepo(t.Context(), checkout, objectTestRepo, objectTestRepositoryID, engine.index.Hash, []string{objectTestBucket}, objectTestBucket)
	if err != nil || (result.Generation != a.entry.Generation && result.Generation != b.entry.Generation) ||
		result.Store != filepath.Join(consumer.Root, engine.index.Hash) || result.DownloadedBytes != 0 {
		t.Fatalf("prepare with 200 MiB held = %+v, %v, want A or B with zero downloaded bytes", result, err)
	}
	assertCapacityDownloads(t, fake.history()[start:])
	assertCapacityStore(t, repoDir, map[string]int64{a.entry.Generation: 100 * mib, b.entry.Generation: 100 * mib}, 200*mib)

	expireCapacityRegistrations(t, repoDir, a.entry.Generation)
	start = len(fake.history())
	prepareContractRun(t, consumer, checkout, c, int64(len(archive80)))
	assertCapacityDownloads(t, fake.history()[start:], c.entry)
	assertCapacityStore(t, repoDir, map[string]int64{b.entry.Generation: 100 * mib, c.entry.Generation: 80 * mib}, 180*mib)

	bDir := filepath.Join(repoDir, "bases", b.entry.Generation)
	cDir := filepath.Join(repoDir, "bases", c.entry.Generation)
	bLease := lifecycleFlock(t, filepath.Join(bDir, "lease"), unix.LOCK_SH)
	cLease := lifecycleFlock(t, filepath.Join(cDir, "lease"), unix.LOCK_SH)
	index.Withdrawn = []string{b.entry.Generation, c.entry.Generation}
	fake.putJSON(indexName, index)
	start = len(fake.history())
	prepareContractRun(t, consumer, checkout, a, int64(len(archive100)))
	assertCapacityDownloads(t, fake.history()[start:], a.entry)
	lifecycleExists(t, filepath.Join(bDir, "withdrawn"), true)
	lifecycleExists(t, filepath.Join(cDir, "withdrawn"), true)
	assertCapacityStore(t, repoDir, map[string]int64{a.entry.Generation: 100 * mib, b.entry.Generation: 100 * mib, c.entry.Generation: 80 * mib}, 280*mib)

	start = len(fake.history())
	prepareContractRun(t, consumer, checkout, a, 0)
	assertCapacityDownloads(t, fake.history()[start:])
	lifecycleRelease(t, bLease)
	lifecycleRelease(t, cLease)
	if err := consumer.GC(t.Context(), engine.index.Hash); err != nil {
		t.Fatal(err)
	}
	assertCapacityStore(t, repoDir, map[string]int64{a.entry.Generation: 100 * mib}, 100*mib)
}

func TestPrepareConcurrentRecoveryReusesFirstDownload(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("checking the staging lock handoff requires Linux procfs")
	}
	const mib = 1 << 20
	fake, objects := newObjectTestStore(t)
	fCheckout, initial := prepareContractCheckout(t)
	gCheckout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prepareContractGit(t, fCheckout, "-c", "core.hooksPath=/dev/null", "worktree", "add", "--quiet", "--detach", gCheckout, initial.commit)
	fRevision := prepareContractCommit(t, fCheckout, "package first\n", "first recovery candidate")
	gRevision := prepareContractCommit(t, gCheckout, "package second\n", "second recovery candidate")
	engine := prepareContractIdentity(1000)
	archive100, raw100 := capacityArchive(t, 100*mib)
	archive80, raw80 := capacityArchive(t, 80*mib)
	a := seedCapacityBase(t, fake, engine, 1, initial, archive100, raw100)
	e := seedCapacityBase(t, fake, engine, 5, initial, archive100, raw100)
	f := seedCapacityBase(t, fake, engine, 6, fRevision, archive80, raw80)
	g := seedCapacityBase(t, fake, engine, 7, gRevision, archive80, raw80)
	index := Index{Engine: engine.index, Entries: []Entry{f.entry, g.entry}, Withdrawn: []string{a.entry.Generation, e.entry.Generation}}
	indexName := prepareContractIndexName(engine.index.Hash)
	fake.putJSON(indexName, index)

	consumer := capacityConsumer(t, objects)
	repoDir := prepareContractRepo(consumer, engine.index.Hash)
	if room, err := hasFreeSpace(consumer.Root, 160*mib); err != nil || !room {
		t.Fatalf("recovery fixture needs room for two 80 MiB downloads plus the reserve: room=%t, %v", room, err)
	}
	held := map[string]int64{a.entry.Generation: 100 * mib, e.entry.Generation: 100 * mib}
	for _, base := range []objectTestGenerationFixture{a, e} {
		installSparseCapacityBase(t, repoDir, base)
		if err := consumer.register(t.TempDir(), objectTestRepo, engine.index.Hash, base.entry.Generation); err != nil {
			t.Fatal(err)
		}
	}
	assertCapacityStore(t, repoDir, held, 200*mib)
	aLease := lifecycleFlock(t, filepath.Join(repoDir, "bases", a.entry.Generation, "lease"), unix.LOCK_SH)
	eLease := lifecycleFlock(t, filepath.Join(repoDir, "bases", e.entry.Generation, "lease"), unix.LOCK_SH)

	fTransfer, releaseF := make(chan struct{}), make(chan struct{})
	gIndex, gTransfer := make(chan struct{}), make(chan struct{})
	var firstF, firstGIndex, firstG sync.Once
	fake.handleRequest = func(_ http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Get("alt") != "media" {
			return false
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/o/"+f.entry.Database.Object):
			firstF.Do(func() { close(fTransfer) })
			select {
			case <-releaseF:
			case <-r.Context().Done():
			}
		case strings.HasSuffix(r.URL.Path, "/o/"+g.entry.Database.Object):
			firstG.Do(func() { close(gTransfer) })
			<-r.Context().Done()
		case strings.HasSuffix(r.URL.Path, "/o/"+indexName):
			select {
			case <-fTransfer:
				firstGIndex.Do(func() { close(gIndex) })
			default:
			}
		}
		return false
	}
	for _, fixture := range []struct {
		checkout string
		want     Entry
	}{{fCheckout, f.entry}, {gCheckout, g.entry}} {
		guess := estimates{checkout: fixture.checkout, byCommit: make(map[string]candidate)}
		candidates, err := consumer.remoteCandidates(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine.index.Hash, 0, index, nil, &guess)
		if err != nil {
			t.Fatal(err)
		}
		if len(candidates) != 2 || chooseBase(candidates).id != fixture.want.Generation || fixture.want.Raw.Size != 80*mib {
			t.Fatalf("checkout %s candidates = %+v, want two candidates with preferred 80 MiB generation %s", fixture.checkout, candidates, fixture.want.Generation)
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	var prepares sync.WaitGroup
	defer func() {
		cancel()
		prepares.Wait()
	}()
	type outcome struct {
		prepared Prepared
		err      error
	}
	startPrepare := func(checkout string) <-chan outcome {
		finished := make(chan outcome, 1)
		prepares.Go(func() {
			result, err := consumer.prepareRepo(ctx, checkout, objectTestRepo, objectTestRepositoryID, engine.index.Hash, []string{objectTestBucket}, objectTestBucket)
			finished <- outcome{result, err}
		})
		return finished
	}
	fOwner := startPrepare(fCheckout)
	select {
	case <-fTransfer:
	case got := <-fOwner:
		t.Fatalf("first prepare exited before starting F: %+v", got)
	case <-ctx.Done():
		t.Fatal("first prepare did not start F's download")
	}
	for generation := range held {
		lifecycleExists(t, filepath.Join(repoDir, "bases", generation, "withdrawn"), true)
	}
	assertCapacityRecoveryReservation(t, repoDir, held, f.entry.Generation)

	beforeG := len(fake.history())
	gWaiter := startPrepare(gCheckout)
	select {
	case <-gIndex:
	case got := <-gWaiter:
		t.Fatalf("second prepare exited before reading its index: %+v", got)
	case <-ctx.Done():
		t.Fatal("second prepare did not read the index")
	}
	fetchLock, err := lockRepo(ctx, consumer.Root, objectTestRepo)
	if err != nil {
		t.Fatalf("second prepare did not release fetch.lock while F was paused: %v", err)
	}
	defer fetchLock.Close()
	if _, err := os.Stat(filepath.Join(repoDir, "staging", g.entry.Generation)); err == nil {
		select {
		case <-gTransfer:
			t.Fatal("second prepare started G's database download while F's recovery reservation was live")
		case got := <-gWaiter:
			t.Fatalf("second prepare started a G reservation and returned before F was released: %+v", got)
		case <-ctx.Done():
			t.Fatal("second prepare reserved G while F's recovery reservation was live")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	assertPrepareContractStageWaiter(t, fetchLock, filepath.Join(repoDir, "staging", f.entry.Generation, "staging.lock"))
	assertCapacityDownloads(t, fake.history()[beforeG:])
	assertCapacityRecoveryReservation(t, repoDir, held, f.entry.Generation)

	close(releaseF)
	for _, prepare := range []struct {
		checkout  string
		finished  <-chan outcome
		wantBytes int64
	}{{fCheckout, fOwner, int64(len(archive80))}, {gCheckout, gWaiter, 0}} {
		select {
		case got := <-prepare.finished:
			want := Prepared{Generation: f.entry.Generation, Store: filepath.Join(consumer.Root, engine.index.Hash), DownloadedBytes: prepare.wantBytes}
			if got.err != nil || got.prepared != want {
				t.Fatalf("prepare for %s returned %+v, %v, want %+v", prepare.checkout, got.prepared, got.err, want)
			}
			assertPrepareContractRegistration(t, repoDir, prepare.checkout, f)
		case <-ctx.Done():
			t.Fatalf("prepare for %s did not finish after releasing F", prepare.checkout)
		}
	}
	assertCapacityDownloads(t, fake.history(), f.entry)
	assertCapacityStore(t, repoDir, map[string]int64{a.entry.Generation: 100 * mib, e.entry.Generation: 100 * mib, f.entry.Generation: 80 * mib}, 280*mib)

	lifecycleRelease(t, aLease)
	lifecycleRelease(t, eLease)
	if err := consumer.GC(ctx, engine.index.Hash); err != nil {
		t.Fatal(err)
	}
	assertCapacityStore(t, repoDir, map[string]int64{f.entry.Generation: 80 * mib}, 80*mib)
}

func TestPrepareTwoBaseCountWhenBytesFit(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	checkout, revision := prepareContractCheckout(t)
	engine := prepareContractIdentity(1000)
	a := seedPrepareContractBase(t, fake, engine, 1, revision, make([]byte, 100))
	b := seedPrepareContractBase(t, fake, engine, 2, revision, make([]byte, 100))
	c := seedPrepareContractBase(t, fake, engine, 3, revision, make([]byte, 200))
	fake.putJSON(prepareContractIndexName(engine.index.Hash), Index{Engine: engine.index, Entries: []Entry{a.entry, b.entry, c.entry}})
	consumer := prepareContractConsumer(t, objects)
	repoDir := prepareContractRepo(consumer, engine.index.Hash)
	installSparseCapacityBase(t, repoDir, a)
	installSparseCapacityBase(t, repoDir, b)
	assertCapacityStore(t, repoDir, map[string]int64{a.entry.Generation: 100, b.entry.Generation: 100}, 200)
	if c.entry.Raw.Size != 200 {
		t.Fatalf("C has %d raw bytes, want 200", c.entry.Raw.Size)
	}
	lock, err := lockRepo(t.Context(), consumer.Root, objectTestRepo)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	best := candidate{id: c.entry.Generation, bucket: objectTestBucket, entry: c.entry}
	local := candidate{id: b.entry.Generation, entry: b.entry, local: true}
	result, _, err := consumer.tryRemote(t.Context(), checkout, objectTestRepo, objectTestRepositoryID, engine.index.Hash, objectTestBucket, best, local, lock)
	if err != nil || result.Generation != b.entry.Generation || result.DownloadedBytes != 0 {
		t.Fatalf("prepare with two bases and 400 bytes of room = %+v, %v, want held B with zero downloaded bytes", result, err)
	}
	assertCapacityDownloads(t, fake.history())
	assertCapacityStore(t, repoDir, map[string]int64{a.entry.Generation: 100, b.entry.Generation: 100}, 200)
}

func capacityConsumer(t *testing.T, objects Store) Consumer {
	t.Helper()
	consumer := prepareContractConsumer(t, objects)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(capacityCollectorBinary, binary)
	consumer.CodeGraph = lifecycleCLI(t, `unset TEST_TOTAL_SHARDS
exec "$CODEGRAPHBASES_CAPACITY_COLLECTOR_BINARY" '-test.run=^TestPrepareCapacityContract$' -- "$@"`)
	return consumer
}

func capacityCheckout(t *testing.T) (string, prepareContractRevision, prepareContractRevision) {
	t.Helper()
	checkout, current := prepareContractCheckout(t)
	blob := current.files[0].Blob
	files := slices.Clone(current.files)
	var input strings.Builder
	for i := range 2000 {
		path := fmt.Sprintf("old-%04d.go", i)
		files = append(files, ManifestFile{Path: path, Blob: blob})
	}
	for _, file := range files {
		fmt.Fprintf(&input, "100644 blob %s\t%s\n", *file.Blob, file.Path)
	}
	cmd := gitCommand(t.Context(), checkout, "mktree")
	cmd.Stdin = strings.NewReader(input.String())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git mktree: %v: %s", err, out)
	}
	oldTree := strings.TrimSpace(string(out))
	commitTree := func(args ...string) string {
		return prepareContractGit(t, checkout, append([]string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit-tree"}, args...)...)
	}
	older := prepareContractRevision{commit: commitTree(oldTree, "-m", "older base"), tree: oldTree, files: files}
	current.commit = commitTree(current.tree, "-p", older.commit, "-m", "current base")
	prepareContractGit(t, checkout, "switch", "--quiet", "--detach", current.commit)
	changed := prepareContractGit(t, checkout, "diff", "--name-only", "--no-renames", older.commit, "--")
	if got := strings.Count(changed, "\n") + 1; changed == "" || got != 2000 {
		t.Fatalf("older base differs from checkout by %d paths, want 2000", got)
	}
	return checkout, older, current
}

func capacityArchive(t *testing.T, size int64) ([]byte, Digest) {
	t.Helper()
	var archive bytes.Buffer
	encoder, err := zstd.NewWriter(&archive, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	writer := io.MultiWriter(encoder, hash)
	zeros := make([]byte, 1<<20)
	for remaining := size; remaining > 0; {
		n, err := writer.Write(zeros[:min(remaining, int64(len(zeros)))])
		if err != nil {
			t.Fatal(err)
		}
		remaining -= int64(n)
	}
	if err := encoder.Close(); err != nil {
		t.Fatal(err)
	}
	if archive.Len() == 0 || archive.Len() > 64<<10 {
		t.Fatalf("archive of %d raw bytes occupies %d compressed bytes, want 1 to 65536", size, archive.Len())
	}
	return archive.Bytes(), Digest{Size: size, SHA256: fmt.Sprintf("%x", hash.Sum(nil))}
}

func seedCapacityBase(t *testing.T, fake *objectTestServer, engine prepareContractEngine, sequence int64, rev prepareContractRevision, archive []byte, raw Digest) objectTestGenerationFixture {
	t.Helper()
	generation := fmt.Sprintf("00000000-0000-4000-8000-%012d", sequence)
	manifest, err := json.Marshal(Manifest{Repo: objectTestRepo, RepositoryID: objectTestRepositoryID, Generation: generation, Commit: rev.commit, Tree: rev.tree, Engine: engine.manifest, Files: rev.files})
	if err != nil {
		t.Fatal(err)
	}
	prefix := "v1/" + objectTestRepo + "/repositories/123456789/engines/" + engine.index.Hash + "/generations/" + generation + "/"
	put := func(leaf string, data []byte) ObjectRef {
		name := prefix + leaf
		digest := objectTestDigest(data)
		return ObjectRef{Object: name, ObjectGeneration: fake.put(name, data), Size: digest.Size, SHA256: digest.SHA256}
	}
	created := time.Unix(1_700_000_000+sequence, 0).UTC()
	return objectTestGenerationFixture{
		engine: engine.index, manifest: manifest,
		entry: Entry{
			RepositoryID: objectTestRepositoryID, Generation: generation, Commit: rev.commit, Tree: rev.tree,
			Created: created, PublishedAt: created.Add(time.Minute), Run: fmt.Sprintf("capacity-%d", sequence), RunSequence: sequence, Kind: "full",
			Manifest: put("manifest.json", manifest), Database: put("codegraph.db.zst", archive), Raw: raw,
		},
	}
}

func installSparseCapacityBase(t *testing.T, repoDir string, fixture objectTestGenerationFixture) {
	t.Helper()
	dir := filepath.Join(repoDir, "bases", fixture.entry.Generation)
	lifecycleWrite(t, filepath.Join(dir, "manifest.json"), string(fixture.manifest))
	lifecycleWrite(t, filepath.Join(dir, "lease"), "")
	lifecycleWrite(t, filepath.Join(dir, "source-bucket"), objectTestBucket+"\n")
	db := filepath.Join(dir, "codegraph.db")
	lifecycleWrite(t, db, "")
	if err := os.Truncate(db, fixture.entry.Raw.Size); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(db, 0400); err != nil {
		t.Fatal(err)
	}
	if err := writeSelection(dir, fixture.entry); err != nil {
		t.Fatal(err)
	}
}

func assertCapacityStore(t *testing.T, repoDir string, want map[string]int64, wantTotal int64) {
	t.Helper()
	assertCapacityInstalled(t, repoDir, want, wantTotal)
	assertPrepareContractNoStaging(t, repoDir)
}

func assertCapacityRecoveryReservation(t *testing.T, repoDir string, held map[string]int64, generation string) {
	t.Helper()
	const mib = 1 << 20
	installed := assertCapacityInstalled(t, repoDir, held, 200*mib)
	staging := filepath.Join(repoDir, "staging")
	entries, err := os.ReadDir(staging)
	if err != nil || len(entries) != 1 || entries[0].Name() != generation || !entries[0].IsDir() {
		t.Fatalf("staging entries = %v, %v, want just F (%s)", entries, err, generation)
	}
	stage := filepath.Join(staging, generation)
	raw, err := os.ReadFile(filepath.Join(stage, "raw-size"))
	if err != nil {
		t.Fatal(err)
	}
	reserved, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || reserved != 80*mib || installed+reserved != 280*mib {
		t.Fatalf("installed=%d and F reserved=%d raw bytes (%v), want 200 MiB plus one 80 MiB reservation", installed, reserved, err)
	}
	lifecycleExists(t, filepath.Join(stage, "recovery"), true)
}

func assertCapacityInstalled(t *testing.T, repoDir string, want map[string]int64, wantTotal int64) int64 {
	t.Helper()
	bases := filepath.Join(repoDir, "bases")
	entries, err := os.ReadDir(bases)
	if err != nil || len(entries) != len(want) {
		t.Fatalf("installed bases = %v, %v, want %v", entries, err, want)
	}
	var total int64
	for _, dir := range entries {
		size, ok := want[dir.Name()]
		if !dir.IsDir() || !ok {
			t.Fatalf("unexpected base entry %s, want %v", dir.Name(), want)
		}
		base := filepath.Join(bases, dir.Name())
		db, err := os.Lstat(filepath.Join(base, "codegraph.db"))
		if err != nil || !db.Mode().IsRegular() || db.Mode().Perm() != 0400 || db.Size() != size {
			t.Fatalf("base %s database = %v, %v, want a read-only file of %d bytes", dir.Name(), db, err, size)
		}
		lifecycleExists(t, filepath.Join(base, "lease"), true)
		total += db.Size()
	}
	if total != wantTotal {
		t.Fatalf("installed database bytes = %d, want %d", total, wantTotal)
	}
	return total
}

func assertCapacityDownloads(t *testing.T, requests []storageTestRequest, entries ...Entry) {
	t.Helper()
	var got, want []storageTestRequest
	for _, req := range requests {
		if req.kind == "media" && strings.Contains(req.name, "/generations/") {
			got = append(got, req)
		}
	}
	for _, entry := range entries {
		for _, ref := range []ObjectRef{entry.Manifest, entry.Database} {
			want = append(want, storageTestRequest{"media", ref.Object, strconv.FormatInt(ref.ObjectGeneration, 10)})
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("generation object downloads = %v, want %v", got, want)
	}
}

func expireCapacityRegistrations(t *testing.T, repoDir, generation string) {
	t.Helper()
	registrations := capacityRegistrations(t, repoDir)
	expired := time.Now().Add(-8 * 24 * time.Hour).UnixMilli()
	found := false
	for path, record := range registrations {
		if record.Generation == generation {
			found = true
			record.LastCommand = expired
			if err := writeJSONFile(path, record); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !found {
		t.Fatalf("fixture has no registration for %s to expire", generation)
	}
}

func capacityRegistrations(t *testing.T, repoDir string) map[string]checkoutRegistration {
	t.Helper()
	dir := filepath.Join(repoDir, "overlays")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	records := make(map[string]checkoutRegistration, len(entries))
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		record, err := readJSONFile[checkoutRegistration](path)
		if err != nil {
			t.Fatal(err)
		}
		records[path] = record
	}
	return records
}

func runCapacityCollector(t *testing.T) {
	t.Helper()
	if want := []string{"--", "base", "gc", "--repo", objectTestRepo}; !slices.Equal(os.Args[2:], want) {
		t.Fatalf("collector arguments = %q, want %q", os.Args[2:], want)
	}
	repoDir := filepath.Join(os.Getenv("CODEGRAPH_SHARED_DIR"), objectTestRepo)
	pinned := make(map[string]bool)
	cutoff := time.Now().Add(-7 * 24 * time.Hour).UnixMilli()
	for _, record := range capacityRegistrations(t, repoDir) {
		if record.LastCommand >= cutoff {
			pinned[record.Generation] = true
		}
	}
	bases := filepath.Join(repoDir, "bases")
	entries, err := os.ReadDir(bases)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		base := filepath.Join(bases, entry.Name())
		_, markErr := os.Stat(filepath.Join(base, "withdrawn"))
		if markErr != nil && !errors.Is(markErr, os.ErrNotExist) {
			t.Fatal(markErr)
		}
		if pinned[entry.Name()] && errors.Is(markErr, os.ErrNotExist) {
			continue
		}
		lease, err := tryGenerationLock(filepath.Join(base, "lease"))
		if errors.Is(err, unix.EWOULDBLOCK) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(os.RemoveAll(base), unix.Close(lease)); err != nil {
			t.Fatal(err)
		}
	}
}
