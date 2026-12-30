package codegraphbases

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"
)

func (c Consumer) tryRemote(ctx context.Context, checkout, repo string, repositoryID int64, engine, regionalBucket string, best, local candidate, initial *os.File) (Prepared, bool, error) {
	lock := prepareRepoLock{file: initial}
	defer func() {
		if lock.file != initial {
			lock.release()
		}
	}()
	return c.tryRemoteLocked(ctx, checkout, repo, repositoryID, engine, regionalBucket, best, local, &lock)
}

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
	return seedPrepareRepositoryBase(t, fake, engine, Source{Repo: objectTestRepo, RepositoryID: objectTestRepositoryID}, sequence, rev, raw)
}

func seedPrepareRepositoryBase(t *testing.T, fake *objectTestServer, engine prepareContractEngine, source Source, sequence int64, rev prepareContractRevision, raw []byte) objectTestGenerationFixture {
	t.Helper()
	generation := fmt.Sprintf("00000000-0000-4000-8000-%012d", sequence)
	manifest, err := json.Marshal(Manifest{
		Repo: source.Repo, RepositoryID: source.RepositoryID, Generation: generation, Commit: rev.commit, Tree: rev.tree, Engine: engine.manifest, Files: rev.files,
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
	prefix := fmt.Sprintf("v1/%s/repositories/%d/engines/%s/generations/%s/", source.Repo, source.RepositoryID, engine.index.Hash, generation)
	put := func(leaf string, body []byte) ObjectRef {
		name := prefix + leaf
		digest := objectTestDigest(body)
		return ObjectRef{Object: name, ObjectGeneration: fake.put(name, body), Size: digest.Size, SHA256: digest.SHA256}
	}
	created := time.Unix(1_700_000_000+sequence, 0).UTC()
	return objectTestGenerationFixture{
		entry: Entry{
			RepositoryID: source.RepositoryID, Generation: generation, Commit: rev.commit, Tree: rev.tree,
			Created: created, PublishedAt: created.Add(time.Minute), Run: fmt.Sprintf("fixture-%d", sequence), RunSequence: sequence, Kind: "full",
			Manifest: put("manifest.json", manifest), Database: put("codegraph.db.zst", compressed), Raw: objectTestDigest(raw),
		},
		engine: engine.index, manifest: manifest, raw: raw, compressed: compressed,
	}
}

func prepareContractIndexName(engine string) string {
	return "v1/" + objectTestRepo + "/repositories/123456789/engines/" + engine + "/index.json"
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
	result, err := c.prepareRepo(t.Context(), checkout, objectTestRepo, objectTestRepositoryID, fixture.engine.Hash, []string{objectTestBucket}, objectTestBucket)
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
	badGeneration := seed(6).entry
	badGeneration.Generation = "../outside-staging"
	nullGeneration, numericGeneration := seed(7).entry, seed(8).entry
	index := Index{Engine: engine.index, Entries: []Entry{
		good.entry, badRaw.entry, badCompressed.entry, missing.entry, badSize.entry, badGeneration, nullGeneration, numericGeneration,
	}}
	body, err := jsonv2.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []struct{ id, value string }{
		{nullGeneration.Generation, `null`},
		{numericGeneration.Generation, `42`},
	} {
		name := []byte(`"generation":"` + field.id + `"`)
		if !bytes.Contains(body, name) {
			t.Fatalf("fixture omitted generation %s", field.id)
		}
		body = bytes.Replace(body, name, []byte(`"generation":`+field.value), 1)
	}
	fake.put(prepareContractIndexName(engine.index.Hash), body)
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

func TestPrepareTriesOtherBucketCopyWhenDownloadFails(t *testing.T) {
	primary, objects := newObjectTestStore(t)
	const otherBucket = "example-bases-other"
	fallback := publicationTimestampBucket(t, primary, otherBucket)
	checkout, rev := prepareContractCheckout(t)
	engine := prepareContractIdentity(1000)
	bad := seedPrepareContractBase(t, primary, engine, 1, rev, []byte("primary graph"))
	good := seedPrepareContractBase(t, fallback, engine, 1, rev, []byte("fallback graph"))
	bad.entry.Raw.SHA256 = strings.Repeat("0", 64)
	key := prepareContractIndexName(engine.index.Hash)
	primary.putJSON(key, Index{Engine: engine.index, Entries: []Entry{bad.entry}})
	fallback.putJSON(key, Index{Engine: engine.index, Entries: []Entry{good.entry}})
	c := prepareContractConsumer(t, objects)
	c.Buckets["other"] = otherBucket
	result, err := c.prepareRepo(t.Context(), checkout, objectTestRepo, objectTestRepositoryID, engine.index.Hash, []string{objectTestBucket, otherBucket}, objectTestBucket)
	if err != nil || result.Generation != good.entry.Generation {
		t.Fatalf("prepare = %+v, %v, want the other bucket's copy of %s", result, err, good.entry.Generation)
	}
	if !slices.ContainsFunc(primary.history(), func(req storageTestRequest) bool {
		return req.kind == "media" && req.name == bad.entry.Database.Object
	}) {
		t.Fatal("prepare did not try the regional copy first on the timestamp tie")
	}
	dir := filepath.Join(result.Store, objectTestRepo, "bases", result.Generation)
	if raw, err := os.ReadFile(filepath.Join(dir, "codegraph.db")); err != nil || !bytes.Equal(good.raw, raw) {
		t.Fatalf("installed database = %q, %v, want %q", raw, err, good.raw)
	}
	if bucket, err := os.ReadFile(filepath.Join(dir, "source-bucket")); err != nil || string(bucket) != otherBucket+"\n" {
		t.Fatalf("installed supplying bucket = %q, %v, want %s", bucket, err, otherBucket)
	}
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

func TestEstimateUsesManifestOnlyForMissingCommit(t *testing.T) {
	t.Setenv("LC_ALL", "C")
	checkout, revision := prepareContractCheckout(t)
	revision.commit = prepareContractGit(t, checkout,
		"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false",
		"commit-tree", revision.tree, "-p", revision.commit, "-m", "estimate candidate")
	commitSpec := revision.commit + "^{commit}"
	prepareContractGit(t, checkout, "cat-file", "-e", commitSpec)
	objectPath := prepareContractGit(t, checkout, "rev-parse", "--path-format=absolute", "--git-path",
		"objects/"+revision.commit[:2]+"/"+revision.commit[2:])
	if err := os.Remove(objectPath); err != nil {
		t.Fatal(err)
	}
	lifecycleWrite(t, filepath.Join(checkout, "main.go"), "package changed\n")
	prepareContractGit(t, checkout, "add", "--", "main.go")

	fake, objects := newObjectTestStore(t)
	engine := prepareContractIdentity(1000)
	fixture := seedPrepareContractBase(t, fake, engine, 1, revision, []byte("sealed database fixture"))
	probe := func(t *testing.T) string {
		t.Helper()
		output, err := gitCommand(t.Context(), checkout, "cat-file", "-e", commitSpec).CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 128 {
			t.Fatalf("git cat-file -e %s = %v, want exit 128\n%s", commitSpec, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	measure := func(t *testing.T) (candidate, int, error) {
		guess := estimates{checkout: checkout, byCommit: make(map[string]candidate)}
		reads := 0
		got, err := guess.measure(t.Context(), fixture.entry, func() (Manifest, error) {
			reads++
			return objects.ReadManifest(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine.index.Hash, fixture.entry)
		})
		return got, reads, err
	}

	t.Run("missing commit", func(t *testing.T) {
		if output := probe(t); output != "fatal: Not a valid object name "+commitSpec {
			t.Fatalf("git cat-file -e %s returned %q, want only the missing-object diagnostic", commitSpec, output)
		}
		got, reads, err := measure(t)
		if err != nil || got.difference != 1 || got.ancestor || reads != 1 {
			t.Fatalf("measure missing commit = %+v, %v, manifest reads = %d, want one changed blob, no ancestry, and one verified manifest read", got, err, reads)
		}
	})

	if err := os.WriteFile(objectPath, []byte("invalid loose Git object\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Run("corrupt commit", func(t *testing.T) {
		if output := probe(t); !strings.Contains(output, "fatal: loose object "+revision.commit+" ") || !strings.Contains(output, " is corrupt") {
			t.Fatalf("git cat-file -e %s returned %q, want a corrupt loose object diagnostic", commitSpec, output)
		}
		got, reads, err := measure(t)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 128 {
			t.Errorf("measure corrupt commit = %+v, %v, want Git lookup error with exit 128", got, err)
		}
		if reads != 0 {
			t.Errorf("measure corrupt commit made %d manifest reads, want zero", reads)
		}
	})
}

func TestEstimateRefusesEmptyComparisonWithMissingCheckoutIndex(t *testing.T) {
	checkout, rev := prepareContractCheckout(t)
	blobs, err := checkoutBlobs(t.Context(), checkout)
	if err != nil || len(blobs) == 0 {
		t.Fatalf("control checkout has no readable index entries: %v", err)
	}
	entry := Entry{Commit: strings.Repeat("a", len(rev.commit))}
	estimate := func() (candidate, error) {
		guess := estimates{checkout: checkout, byCommit: make(map[string]candidate)}
		return guess.measure(t.Context(), entry, func() (Manifest, error) {
			return Manifest{Files: []ManifestFile{}}, nil
		})
	}
	if got, err := estimate(); err != nil || got.difference != len(blobs) {
		t.Fatalf("verified checkout and explicit empty manifest = %+v, %v, want %d differences", got, err, len(blobs))
	}
	index := filepath.Join(t.TempDir(), "absent-index")
	t.Setenv("GIT_INDEX_FILE", index)
	if body, err := gitCommand(t.Context(), checkout, "ls-files", "--stage", "-z").Output(); err != nil || len(body) != 0 {
		t.Fatalf("fixture did not make Git enumerate zero entries: %q, %v", body, err)
	}
	lifecycleExists(t, index, false)
	if got, err := estimate(); err == nil || !strings.Contains(err.Error(), "UNKNOWN") ||
		!strings.Contains(err.Error(), "checkout index") || !strings.Contains(err.Error(), "manifest files") {
		t.Errorf("missing checkout index and empty manifest reported a comparison: %+v, %v", got, err)
	}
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

func TestPrepareRetainsIndependentCandidateBesideWithdrawnReceipt(t *testing.T) {
	for _, tc := range []struct {
		name      string
		withdrawn bool
		malformed bool
	}{
		{name: "withdrawn_healthy_receipt", withdrawn: true},
		{name: "withdrawn_malformed_receipt", withdrawn: true, malformed: true},
		{name: "active_malformed_receipt", malformed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			checkout, rev := prepareContractCheckout(t)
			engine := prepareContractIdentity(1000)
			eligible := seedPrepareContractBase(t, fake, engine, 1, rev, []byte("independent eligible graph"))
			prior := seedPrepareContractBase(t, fake, engine, 2, rev, []byte("previously installed graph"))
			c := prepareLateAbsenceConsumer(t, fake, objects, checkout, engine)
			index := prepareContractIndexName(engine.index.Hash)
			fake.putJSON(index, Index{Engine: engine.index, Entries: []Entry{prior.entry}})
			result, err := c.Prepare(t.Context(), checkout)
			assertPrepareLateAbsenceInstall(t, c.Root, checkout, prior, result, err)

			repoDir := prepareContractRepo(c, engine.index.Hash)
			base := filepath.Join(repoDir, "bases", prior.entry.Generation)
			tombstone := repositoryWithdrawalPath(repoDir, prior.entry.Generation, objectTestRepositoryID)
			if tc.withdrawn {
				if err := markWithdrawal(repoDir, objectTestRepo, engine.index.Hash, prior.entry.Generation, objectTestRepositoryID, allWithdrawalSuppliers); err != nil {
					t.Fatal(err)
				}
				lifecycleExists(t, filepath.Join(base, "withdrawn"), true)
			}
			lifecycleExists(t, tombstone, tc.withdrawn)
			if tc.malformed {
				lifecycleWrite(t, filepath.Join(base, "source-bucket"), "invalid bucket\n")
			}
			fake.putJSON(index, Index{Engine: engine.index, Entries: []Entry{eligible.entry}})
			start := len(fake.history())
			result, err = c.Prepare(t.Context(), checkout)
			requests := fake.history()[start:]
			assertPrepareContractNoReads(t, requests, prior.entry)
			if tc.withdrawn {
				if err != nil || result.Generation != eligible.entry.Generation {
					t.Fatalf("Prepare hid the eligible generation after a durable withdrawal: selected=%q err=%v", result.Generation, err)
				}
				assertPrepareLateAbsenceInstall(t, c.Root, checkout, eligible, result, err)
				lifecycleExists(t, tombstone, true)
				return
			}
			if result.Generation != "" || err == nil || !strings.Contains(err.Error(), "bucket") {
				t.Fatalf("Prepare accepted a base with a malformed active receipt: selected=%q err=%v", result.Generation, err)
			}
			assertPrepareContractNoReads(t, requests, eligible.entry)
			lifecycleExists(t, prepareContractRegistrationPath(repoDir, checkout, eligible.entry.Generation), false)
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
	fake.put(SourcesObjectName, []byte(`{"revision":1,"sources":[{"repo":"github.com/example/widget","repositoryId":123456789,"defaultBranch":"main"}]}`))
	lifecycleExists(t, base, false)
	if err := c.Marks(t.Context()); err != nil {
		t.Fatal(err)
	}
	tombstone := filepath.Join(repoDir, "withdrawn", fixture.entry.Generation)
	lifecycleExists(t, tombstone, true)
	fake.putJSON(indexName, unmarked)
	start := len(fake.history())
	result, err := c.prepareRepo(t.Context(), checkout, objectTestRepo, objectTestRepositoryID, engine.index.Hash, []string{objectTestBucket}, objectTestBucket)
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
	if _, err := objects.Download(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, two.index.Hash, local.entry, localDir); err != nil {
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
		result, err := c.prepareRepo(ctx, checkout, objectTestRepo, objectTestRepositoryID, one.index.Hash, []string{objectTestBucket}, objectTestBucket)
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
	receipt, err := readJSONFile[Entry](filepath.Join(stage, "selection.json"))
	if err != nil || receipt.RepositoryID != objectTestRepositoryID || !receipt.PublishedAt.Equal(stageCandidate.entry.PublishedAt) {
		t.Fatalf("staged receipt = %+v, %v, want the source ID and index publication time", receipt, err)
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

	second, err := c.prepareRepo(ctx, otherCheckout, objectTestRepo, objectTestRepositoryID, two.index.Hash, []string{objectTestBucket}, objectTestBucket)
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

func TestPrepareContinuesAfterOrdinaryStageFails(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("checking the staging lock handoff requires Linux procfs")
	}
	for _, held := range []bool{true, false} {
		name := "next remote base"
		if held {
			name = "held local base"
		}
		t.Run(name, func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			checkout, revision := prepareContractCheckout(t)
			otherCheckout := t.TempDir()
			prepareContractGit(t, checkout, "-c", "core.hooksPath=/dev/null", "worktree", "add", "--quiet", "--detach", otherCheckout)
			engine := prepareContractIdentity(1000)
			c := prepareContractConsumer(t, objects)
			repoDir := prepareContractRepo(c, engine.index.Hash)
			fallbackRevision := revision
			if held {
				fallbackRevision = prepareContractRevision{commit: objectTestCommit, tree: objectTestTree}
				for i := range 2000 {
					fallbackRevision.files = append(fallbackRevision.files, ManifestFile{Path: fmt.Sprintf("old/%04d.go", i)})
				}
			}
			fallback := seedPrepareContractBase(t, fake, engine, 1, fallbackRevision, []byte("fallback"))
			remote := seedPrepareContractBase(t, fake, engine, 2, revision, []byte("new base"))
			indexName := prepareContractIndexName(engine.index.Hash)
			entries := []Entry{fallback.entry, remote.entry}
			wantBytes := fallback.entry.Database.Size
			if held {
				base := filepath.Join(repoDir, "bases", fallback.entry.Generation)
				if err := os.MkdirAll(base, 0700); err != nil {
					t.Fatal(err)
				}
				if _, err := objects.Download(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine.index.Hash, fallback.entry, base); err != nil {
					t.Fatal(err)
				}
				lifecycleFlock(t, filepath.Join(base, "lease"), unix.LOCK_SH)
				entries = []Entry{remote.entry}
				wantBytes = 0
			}
			fake.putJSON(indexName, Index{Engine: engine.index, Entries: entries})
			downloadStarted, releaseDownload := make(chan struct{}), make(chan struct{})
			indexRead := make(chan struct{})
			var signalIndex sync.Once
			var downloads atomic.Int32
			fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
				switch {
				case strings.HasSuffix(r.URL.Path, "/o/"+indexName) && r.URL.Query().Get("alt") == "media":
					signalIndex.Do(func() { close(indexRead) })
				case strings.HasSuffix(r.URL.Path, "/o/"+remote.entry.Database.Object) && r.URL.Query().Get("alt") == "media":
					if downloads.Add(1) == 1 {
						close(downloadStarted)
						select {
						case <-releaseDownload:
						case <-r.Context().Done():
						}
					}
					storageTestHTTPError(w, http.StatusForbidden, "ordinary stage owner download failed")
					return true
				}
				return false
			}

			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			var consumers sync.WaitGroup
			defer func() {
				cancel()
				consumers.Wait()
			}()
			ownerLock, err := lockRepo(ctx, c.Root, objectTestRepo)
			if err != nil {
				t.Fatal(err)
			}
			type outcome struct {
				prepared Prepared
				resume   bool
				err      error
			}
			owner, waiter := make(chan outcome, 1), make(chan outcome, 1)
			consumers.Go(func() {
				defer ownerLock.Close()
				best := candidate{id: remote.entry.Generation, entry: remote.entry, bucket: objectTestBucket}
				prepared, resume, err := c.tryRemote(ctx, checkout, objectTestRepo, objectTestRepositoryID, engine.index.Hash, objectTestBucket, best, candidate{}, ownerLock)
				owner <- outcome{prepared, resume, err}
			})
			select {
			case <-downloadStarted:
			case got := <-owner:
				t.Fatalf("owner exited before starting its ordinary stage: %+v", got)
			case <-ctx.Done():
				t.Fatal("owner never began downloading")
			}
			stage := filepath.Join(repoDir, "staging", remote.entry.Generation)
			lifecycleExists(t, filepath.Join(stage, "recovery"), false)
			consumers.Go(func() {
				prepared, err := c.prepareRepo(ctx, otherCheckout, objectTestRepo, objectTestRepositoryID, engine.index.Hash, []string{objectTestBucket}, objectTestBucket)
				waiter <- outcome{prepared: prepared, err: err}
			})
			select {
			case <-indexRead:
			case <-ctx.Done():
				t.Fatal("waiter never read the index")
			}
			waitLock, err := lockRepo(ctx, c.Root, objectTestRepo)
			if err != nil {
				t.Fatalf("waiter did not release the repository lock: %v", err)
			}
			stageLock := filepath.Join(stage, "staging.lock")
			assertPrepareContractStageWaiter(t, waitLock, stageLock)
			close(releaseDownload)
			if got := <-owner; !got.resume || got.err == nil || !strings.Contains(got.err.Error(), "ordinary stage owner download failed") {
				t.Fatalf("owner returned resume=%t, error=%v after its download failed", got.resume, got.err)
			}
			if got := <-waiter; got.err != nil || got.prepared.Generation != fallback.entry.Generation || got.prepared.DownloadedBytes != wantBytes {
				t.Fatalf("waiter returned %+v, %v, want generation %s with %d downloaded bytes", got.prepared, got.err, fallback.entry.Generation, wantBytes)
			}
			if got := downloads.Load(); got != 1 {
				t.Fatalf("failed generation had %d media requests, want one request from the owner", got)
			}
			assertPrepareContractRegistration(t, repoDir, otherCheckout, fallback)
			assertPrepareContractBase(t, filepath.Join(repoDir, "bases", fallback.entry.Generation), fallback)
			lifecycleExists(t, filepath.Join(repoDir, "bases", remote.entry.Generation), false)
			assertPrepareContractNoStaging(t, repoDir)
		})
	}
}

func assertPrepareContractStageWaiter(t *testing.T, repoLock *os.File, stagingLock string) {
	t.Helper()
	defer repoLock.Close()
	info, err := os.Stat(stagingLock)
	if err != nil {
		t.Fatal(err)
	}
	descriptors, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	var opens int
	for _, descriptor := range descriptors {
		if file, err := os.Stat(filepath.Join("/proc/self/fd", descriptor.Name())); err == nil && os.SameFile(info, file) {
			opens++
		}
	}
	if opens != 2 {
		t.Fatalf("staging lock has %d open descriptors, want one for the owner and one for the waiting prepare", opens)
	}
}
