//go:build testhooks

package codegraphbases

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestInstalledBaseRetriesBasesDirectorySync(t *testing.T) {
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
	checkout, revision := prepareContractCheckout(t)
	prepareContractGit(t, checkout, "remote", "add", "origin", "https://github.com/example/widget.git")
	engine := prepareContractIdentity(1000)
	cli := lifecycleCLI(t, fmt.Sprintf(`if [ "$*" = "base engine-id" ]; then printf '%%s\n' '{"engine":%s,"hash":%q}'; else test "$*" = "base gc --repo github.com/example/widget"; fi`, engine.manifest, engine.index.Hash))

	for _, method := range []string{"Fetch", "Prepare"} {
		t.Run(method, func(t *testing.T) {
			for _, name := range []string{"ordinary_first_install", "retry_after_sync_failure"} {
				t.Run(name, func(t *testing.T) {
					fake, objects := newObjectTestStore(t)
					fixture := seedPrepareContractBase(t, fake, engine, 1, revision, []byte("sealed database fixture"))
					fake.put(SourcesObjectName, []byte(`{"revision":1,"sources":[{"repo":"github.com/example/widget","repositoryId":123456789,"defaultBranch":"main"}]}`))
					fake.putJSON(prepareContractIndexName(engine.index.Hash), Index{Engine: engine.index, Entries: []Entry{fixture.entry}})
					c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"example": objectTestBucket}, CodeGraph: cli}
					store := filepath.Join(c.Root, engine.index.Hash)
					repoDir := filepath.Join(store, objectTestRepo)
					bases := filepath.Join(repoDir, "bases")
					generation := fixture.entry.Generation
					base := filepath.Join(bases, generation)
					stage := filepath.Join(repoDir, "staging", generation)
					fault := name == "retry_after_sync_failure"
					probe := observeDirectorySync(t, base, fault)
					run := func() (Prepared, error) {
						if method == "Fetch" {
							return c.Fetch(t.Context(), objectTestRepo, engine.index.Hash, generation)
						}
						return c.Prepare(t.Context(), checkout)
					}
					assertResult := func(phase string, result Prepared, err error, downloaded int64) {
						t.Helper()
						if err != nil || result.Generation != generation || result.Store != store || result.DownloadedBytes != downloaded {
							t.Fatalf("%s = %+v, %v, want generation %s in %s with %d downloaded bytes", phase, result, err, generation, store, downloaded)
						}
					}

					var staged os.FileInfo
					var renames int
					previous := installBoundary
					t.Cleanup(func() { installBoundary = previous })
					installBoundary = func(from, to string, renamed bool) {
						if from != stage || to != base {
							t.Fatalf("install rename from %s to %s, want %s to %s", from, to, stage, base)
						}
						if !renamed {
							lifecycleExists(t, base, false)
							var err error
							staged, err = os.Stat(stage)
							if err != nil || !staged.IsDir() {
								t.Fatalf("stage before install rename = %v, %v, want directory %s", staged, err, stage)
							}
							return
						}
						lifecycleExists(t, stage, false)
						if staged == nil {
							t.Fatal("install reported a rename without a staged directory")
						}
						assertPrepareContractSameDir(t, base, staged, "install rename")
						renames++
					}

					result, err := run()
					if renames != 1 || probe.attempts == 0 {
						t.Fatalf("first install did not rename and reach sync of %s: renames=%d syncs=%+v result=%+v err=%v", bases, renames, probe, result, err)
					}
					if fault {
						if !errors.Is(err, errDirectorySync) || result.Generation != "" || result.Store != "" || result.DownloadedBytes != 0 || probe.succeeded != 0 {
							t.Fatalf("first install did not fail at post-rename sync of %s: result=%+v err=%v syncs=%+v", bases, result, err, probe)
						}
					} else {
						assertResult("ordinary install", result, err, fixture.entry.Database.Size)
						if probe.succeeded == 0 {
							t.Fatalf("ordinary install never synced %s", bases)
						}
					}
					assertPrepareContractBase(t, base, fixture)
					assertCapacityDownloads(t, fake.history(), fixture.entry)
					t.Logf("first install renamed %s to %s and attempted sync of %s: syncs=%+v err=%v", stage, base, bases, probe, err)

					if fault {
						priorAttempts := probe.attempts
						result, err = run()
						if !errors.Is(err, errDirectorySync) || result.Generation != "" || result.Store != "" || result.DownloadedBytes != 0 || probe.attempts <= priorAttempts || probe.succeeded != 0 {
							t.Errorf("retry did not refuse unsynced install at %s: result=%+v err=%v sync attempts=%d (previously %d) successes=%d", bases, result, err, probe.attempts, priorAttempts, probe.succeeded)
						}
						assertCapacityDownloads(t, fake.history(), fixture.entry)
						probe.fail = false
					}
					result, err = run()
					assertResult("reuse", result, err, 0)
					if fault && probe.succeeded == 0 {
						t.Errorf("reuse succeeded without recovering sync of %s", bases)
					}
					if renames != 1 {
						t.Fatalf("reuse renamed %d times in total, want one install rename", renames)
					}
					assertPrepareContractSameDir(t, base, staged, "reuse")
					assertPrepareContractBase(t, base, fixture)
					assertCapacityDownloads(t, fake.history(), fixture.entry)
				})
			}
		})
	}
}

func TestMarksRequiresDurableTombstoneBeforeGenerationFlag(t *testing.T) {
	const bucket = "fixture-west"
	const repoKey = "v1/forge.example/team/project/repositories/123456789"
	const previousRead = 1234
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
	for _, name := range []string{"ordinary_first_write", "retry_after_sync_failure"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			identity := prepareContractIdentity(1000)
			engine := identity.index.Hash
			repoDir := filepath.Join(root, engine, lifecycleRepo)
			tombstone := filepath.Join(repoDir, "withdrawn", lifecycleGeneration)
			flag := filepath.Join(repoDir, "bases", lifecycleGeneration, "withdrawn")
			marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleGeneration, bucket, objectTestRepositoryID)
			lifecycleWrite(t, filepath.Join(root, engine, "marks-read"), `{"`+repoKey+`":{"fixture-west":1234}}`)
			lifecycleExists(t, tombstone, false)
			lifecycleExists(t, flag, false)
			var reads atomic.Int32
			indexPath := "/storage/v1/b/" + bucket + "/o/" + repoKey + "/engines/" + engine + "/index.json"
			client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != indexPath {
					t.Errorf("unexpected supplier request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				reads.Add(1)
				writeMarksIndex(w, engine, lifecycleGeneration)
			})
			c := Consumer{Root: root, Objects: Store{Client: client}}
			fault := name == "retry_after_sync_failure"
			probe := observeDirectorySync(t, tombstone, fault)
			observeSync := directorySyncForTest
			directorySyncForTest = func(dir *os.File) error {
				if dir.Name() == filepath.Dir(tombstone) && probe.attempts == 0 {
					if _, err := os.Lstat(flag); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("generation flag %s was visible or unreadable before tombstone directory sync: %v", flag, err)
					}
				}
				return observeSync(dir)
			}

			wantReads := int32(1)
			if fault {
				for _, phase := range []string{"first marks", "marks retry"} {
					priorAttempts := probe.attempts
					err := c.Marks(t.Context())
					clock := marksClock(t, root, engine)[repoKey][bucket]
					if !errors.Is(err, errDirectorySync) || probe.attempts <= priorAttempts || probe.succeeded != 0 || reads.Load() != wantReads || clock != previousRead {
						t.Fatalf("%s did not stop at tombstone directory sync of %s: err=%v clock=%d reads=%d (want %d) syncs=%+v", phase, filepath.Dir(tombstone), err, clock, reads.Load(), wantReads, probe)
					}
					lifecycleExists(t, tombstone, true)
					if _, err := os.Lstat(flag); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("%s left the generation flag visible or unreadable after failed tombstone directory sync: %s: %v", phase, flag, err)
					}
					wantReads++
				}
				probe.fail = false
			}
			before := time.Now().UnixMilli()
			err := c.Marks(t.Context())
			clock := marksClock(t, root, engine)[repoKey][bucket]
			if err != nil || probe.succeeded == 0 || reads.Load() != wantReads || clock <= previousRead || clock < before || clock > time.Now().UnixMilli() {
				t.Fatalf("marks did not persist a withdrawal and a fresh supplier clock: err=%v clock=%d reads=%d (want %d) syncs=%+v", err, clock, reads.Load(), wantReads, probe)
			}
			for _, path := range []string{tombstone, flag} {
				info, err := os.Lstat(path)
				if err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
					t.Fatalf("withdrawal mark %s = %v, %v, want an empty regular file", path, info, err)
				}
			}
			t.Logf("synced tombstone directory %s, found both withdrawal marks and supplier clock %d", filepath.Dir(tombstone), clock)
		})
	}
}

func TestMarksSyncsRepositoryBeforeRecordingAbsentWithdrawal(t *testing.T) {
	const bucket = "fixture-west"
	const repoKey = "v1/forge.example/team/project/repositories/123456789"
	const previousRead = 1234
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
	for _, name := range []string{"ordinary_first_write", "retry_after_sync_failure"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			identity := prepareContractIdentity(1000)
			engine := identity.index.Hash
			repoDir := filepath.Join(root, engine, lifecycleRepo)
			tombstoneDir := filepath.Join(repoDir, "withdrawn")
			tombstone := filepath.Join(tombstoneDir, lifecycleOtherGeneration)
			absentBase := filepath.Join(repoDir, "bases", lifecycleOtherGeneration)
			marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleGeneration, bucket, objectTestRepositoryID)
			lifecycleWrite(t, filepath.Join(root, engine, "marks-read"), `{"`+repoKey+`":{"fixture-west":1234}}`)
			lifecycleExists(t, absentBase, false)
			lifecycleExists(t, tombstoneDir, false)
			var reads atomic.Int32
			indexPath := "/storage/v1/b/" + bucket + "/o/" + repoKey + "/engines/" + engine + "/index.json"
			client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != indexPath {
					t.Errorf("unexpected supplier request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				reads.Add(1)
				writeMarksIndex(w, engine, lifecycleOtherGeneration)
			})
			c := Consumer{Root: root, Objects: Store{Client: client}}
			fault := name == "retry_after_sync_failure"
			probe := observeDirectorySync(t, tombstoneDir, fault)
			wantReads := int32(1)
			if fault {
				for _, phase := range []string{"first marks", "marks retry"} {
					priorAttempts := probe.attempts
					err := c.Marks(t.Context())
					clock := marksClock(t, root, engine)[repoKey][bucket]
					lifecycleExists(t, tombstone, true)
					lifecycleExists(t, absentBase, false)
					if !errors.Is(err, errDirectorySync) || probe.attempts <= priorAttempts || probe.succeeded != 0 || reads.Load() != wantReads || clock != previousRead {
						t.Errorf("%s did not stop at repository sync for absent withdrawal: err=%v clock=%d (want %d) reads=%d (want %d) syncs=%+v", phase, err, clock, previousRead, reads.Load(), wantReads, probe)
					}
					wantReads++
				}
				probe.fail = false
			}
			err := c.Marks(t.Context())
			clock := marksClock(t, root, engine)[repoKey][bucket]
			if err != nil || reads.Load() != wantReads || clock <= previousRead || (fault && probe.succeeded == 0) {
				t.Fatalf("marks did not record an absent withdrawal after recovery: err=%v clock=%d reads=%d (want %d) syncs=%+v", err, clock, reads.Load(), wantReads, probe)
			}
			lifecycleExists(t, tombstone, true)
			lifecycleExists(t, absentBase, false)
			t.Logf("recorded absent withdrawal with %d repository sync attempts, %d succeeded, supplier clock %d", probe.attempts, probe.succeeded, clock)
		})
	}
}

func TestFetchSyncsRepositoryScopedTombstone(t *testing.T) {
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
	for _, name := range []string{"ordinary_first_write", "repository_identity_sync_failure", "scope_directory_sync_failure", "repository_sync_failure"} {
		t.Run(name, func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			engine := prepareContractIdentity(1000)
			putConsumerAuditSources(fake, 1, objectTestRepositoryID)
			fake.putJSON(prepareContractIndexName(engine.index.Hash), Index{
				Engine: engine.index, Entries: []Entry{}, Withdrawn: []string{lifecycleGeneration}, Retired: []RetiredEntry{},
			})
			c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"example": objectTestBucket}}
			repoDir := filepath.Join(c.Root, engine.index.Hash, objectTestRepo)
			tombstoneDir := filepath.Join(repoDir, "withdrawn")
			scopeDir := filepath.Join(tombstoneDir, "by-repository")
			repoScope := filepath.Join(scopeDir, "123456789")
			tombstone := filepath.Join(repoScope, lifecycleGeneration)
			legacy := filepath.Join(tombstoneDir, lifecycleGeneration)
			lifecycleExists(t, tombstoneDir, false)
			target := map[string]string{
				"repository_identity_sync_failure": repoScope,
				"scope_directory_sync_failure":     scopeDir,
				"repository_sync_failure":          tombstoneDir,
			}[name]
			if target != "" {
				probe := observeDirectorySync(t, target, true)
				got, err := c.Fetch(t.Context(), objectTestRepo, engine.index.Hash, lifecycleGeneration)
				lifecycleExists(t, tombstone, true)
				if got != (Prepared{}) || !errors.Is(err, ErrBaseMissing) || !errors.Is(err, errDirectorySync) || probe.attempts == 0 || probe.succeeded != 0 {
					t.Errorf("fetch did not report scoped tombstone parent sync fault at %s: got=%+v err=%v syncs=%+v", filepath.Dir(target), got, err, probe)
				}
				if _, err := os.Lstat(legacy); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("fetch left legacy tombstone visible or unreadable after scoped tombstone sync failure: %v", err)
				}
				probe.fail = false
			}
			got, err := c.Fetch(t.Context(), objectTestRepo, engine.index.Hash, lifecycleGeneration)
			if got != (Prepared{}) || !errors.Is(err, ErrBaseMissing) || errors.Is(err, errDirectorySync) {
				t.Fatalf("fetch should refuse withdrawn generation after tombstone sync: got=%+v err=%v", got, err)
			}
			lifecycleExists(t, tombstone, true)
			lifecycleExists(t, legacy, true)
			lifecycleExists(t, filepath.Join(repoDir, "bases", lifecycleGeneration), false)
		})
	}
}

var errRepositoryAncestorSync = errors.New("injected repository ancestor sync failure")

type repositoryAncestorRoute string

const (
	prepareInstall             repositoryAncestorRoute = "PrepareInstall"
	marksListedWithdrawal      repositoryAncestorRoute = "MarksListedWithdrawal"
	prepareSelectionWithdrawal repositoryAncestorRoute = "PrepareSelectionWithdrawal"
	fetchNamedWithdrawal       repositoryAncestorRoute = "FetchNamedWithdrawal"
)

// Not parallel: the directory sync and install hooks are package globals.
func TestRepositoryAncestorDurability(t *testing.T) {
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
	for _, route := range []repositoryAncestorRoute{prepareInstall, marksListedWithdrawal, prepareSelectionWithdrawal, fetchNamedWithdrawal} {
		t.Run(string(route), func(t *testing.T) {
			firstParent := 0
			if route == marksListedWithdrawal {
				firstParent = 1
			}
			t.Run("ColdTrace", func(t *testing.T) {
				f := newRepositoryAncestorFixture(t, route, false)
				attempt := f.call(t, nil)
				f.assertOrdinary(t, attempt)
				for _, dir := range f.dirs {
					requireRepositoryAncestorDirectory(t, dir)
				}
				t.Logf("first call created repository directories %q", f.dirs[firstParent+1:])
				var missing []string
				for _, parent := range f.dirs[firstParent:4] {
					if !attempt.syncedParent(parent) {
						missing = append(missing, parent)
					}
				}
				if len(missing) != 0 {
					t.Fatalf("missing syncs for created repository parent directories %v; sync trace: %+v", missing, attempt.syncs)
				}
			})
			for n, name := range []string{"FaultRoot", "FaultEngine", "FaultHost", "FaultOwner"} {
				if n < firstParent {
					continue
				}
				t.Run(name, func(t *testing.T) {
					f := newRepositoryAncestorFixture(t, route, false)
					parent := f.dirs[n]
					attempt := f.call(t, []string{parent})
					var injected bool
					for _, sync := range attempt.syncs {
						if sync.path == parent && sync.err == errRepositoryAncestorSync {
							injected = true
							if !sync.childDirectory {
								t.Fatalf("parent sync at %s ran before the new directory %s was visible; sync trace: %+v", parent, f.dirs[n+1], attempt.syncs)
							}
						}
					}
					if !injected {
						f.assertOrdinary(t, attempt)
						t.Fatalf("did not reach injected repository parent sync at %s; sync trace: %+v", parent, attempt.syncs)
					}
					f.assertFault(t, attempt)
					retry := f.call(t, nil)
					f.assertOrdinary(t, retry)
					if !retry.syncedParent(parent) {
						t.Fatalf("retry did not sync failed repository parent %s; sync trace: %+v", parent, retry.syncs)
					}
				})
			}
			t.Run("ExistingRepository", func(t *testing.T) {
				f := newRepositoryAncestorFixture(t, route, true)
				repo := requireRepositoryAncestorDirectory(t, f.dirs[4])
				attempt := f.call(t, f.dirs[:4])
				for _, sync := range attempt.syncs {
					if sync.err == errRepositoryAncestorSync {
						t.Fatalf("attempted to sync existing repository parent %s; sync trace: %+v", sync.path, attempt.syncs)
					}
				}
				f.assertOrdinary(t, attempt)
				assertPrepareContractSameDir(t, f.dirs[4], repo, "existing repository")
			})
		})
	}
}

type repositoryAncestorFixture struct {
	route         repositoryAncestorRoute
	consumer      Consumer
	storage       *objectTestServer
	dirs          [5]string
	indexName     string
	checkout      string
	clock         string
	withdrawn     string
	install       objectTestGenerationFixture
	installedFrom os.FileInfo
	renames       int
}

func newRepositoryAncestorFixture(t *testing.T, route repositoryAncestorRoute, existing bool) *repositoryAncestorFixture {
	t.Helper()
	fake, objects := newObjectTestStore(t)
	engine := prepareContractIdentity(1000)
	root := t.TempDir()
	store := filepath.Join(root, engine.index.Hash)
	host := filepath.Join(store, "github.com")
	owner := filepath.Join(host, "example")
	f := &repositoryAncestorFixture{
		route:     route,
		consumer:  Consumer{Root: root, Objects: objects, Buckets: BucketPair{"example": objectTestBucket}},
		storage:   fake,
		dirs:      [5]string{root, store, host, owner, filepath.Join(owner, "widget")},
		indexName: prepareContractIndexName(engine.index.Hash),
	}
	putConsumerAuditSources(fake, 1, objectTestRepositoryID)
	index := Index{Engine: engine.index, Entries: []Entry{}, Withdrawn: []string{}, Retired: []RetiredEntry{}}
	if route == marksListedWithdrawal {
		fake.putJSON(f.indexName, index)
		f.clock = f.recordMarksSupplier(t, engine)
	}
	if route == prepareInstall || route == prepareSelectionWithdrawal {
		checkout, revision := prepareContractCheckout(t)
		prepareContractGit(t, checkout, "remote", "add", "origin", "https://github.com/example/widget.git")
		f.checkout = checkout
		f.consumer.CodeGraph = lifecycleCLI(t, fmt.Sprintf("if [ \"$*\" = \"base engine-id\" ]; then printf '%%s\\n' '{\"engine\":%s,\"hash\":%q}'; else test \"$*\" = \"base gc --repo github.com/example/widget\"; fi", engine.manifest, engine.index.Hash))
		f.install = seedPrepareContractBase(t, fake, engine, 1, revision, []byte("sealed database fixture"))
		index.Entries = append(index.Entries, f.install.entry)
		if route == prepareSelectionWithdrawal {
			withdrawn := seedPrepareContractBase(t, fake, engine, 2, revision, []byte("withdrawn database fixture"))
			index.Entries = append(index.Entries, withdrawn.entry)
		}
		f.observeInstall(t)
	}
	switch route {
	case marksListedWithdrawal, fetchNamedWithdrawal:
		f.withdrawn = objectTestGeneration
	case prepareSelectionWithdrawal:
		f.withdrawn = objectTestOtherGeneration
	}
	if f.withdrawn != "" {
		index.Withdrawn = []string{f.withdrawn}
	}
	fake.putJSON(f.indexName, index)

	if existing {
		if err := os.MkdirAll(f.dirs[4], 0700); err != nil {
			t.Fatal(err)
		}
	}
	for n, dir := range f.dirs {
		if n == 0 || existing || (n == 1 && route == marksListedWithdrawal) {
			requireRepositoryAncestorDirectory(t, dir)
		} else {
			lifecycleExists(t, dir, false)
		}
	}
	return f
}

func (f *repositoryAncestorFixture) recordMarksSupplier(t *testing.T, engine prepareContractEngine) string {
	t.Helper()
	marksInstalledBase(t, f.dirs[0], engine, objectTestRepo, objectTestOtherGeneration, objectTestBucket, objectTestRepositoryID)
	clockPath := filepath.Join(f.dirs[1], "marks-read")
	lifecycleWrite(t, clockPath, fmt.Sprintf("{%q:{%q:1}}", consumerAuditRepoKey, objectTestBucket))
	before := time.Now().UnixMilli()
	if err := f.consumer.Marks(t.Context()); err != nil {
		t.Fatalf("observe initial supplying index: %v", err)
	}
	clock := marksClock(t, f.dirs[0], engine.index.Hash)[consumerAuditRepoKey][objectTestBucket]
	if clock < before || clock > time.Now().UnixMilli() || !consumerAuditReadMedia(f.storage, f.indexName) {
		t.Fatalf("initial supplying index did not advance the repository clock: %d", clock)
	}
	body, err := os.ReadFile(clockPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.dirs[2], filepath.Join(t.TempDir(), "former-supplier")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(time.UnixMilli(clock + 1)))
	return string(body)
}

func requireRepositoryAncestorDirectory(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		t.Fatalf("%s = %v, %v, want a directory", path, info, err)
	}
	return info
}

func (f *repositoryAncestorFixture) observeInstall(t *testing.T) {
	t.Helper()
	generation := f.install.entry.Generation
	stage := filepath.Join(f.dirs[4], "staging", generation)
	base := filepath.Join(f.dirs[4], "bases", generation)
	var staged os.FileInfo
	previous := installBoundary
	t.Cleanup(func() { installBoundary = previous })
	installBoundary = func(from, to string, renamed bool) {
		if from != stage || to != base {
			t.Fatalf("install rename from %s to %s, want %s to %s", from, to, stage, base)
		}
		if !renamed {
			lifecycleExists(t, base, false)
			staged = requireRepositoryAncestorDirectory(t, stage)
			return
		}
		lifecycleExists(t, stage, false)
		if staged == nil {
			t.Fatal("install reported a rename without a staged directory")
		}
		assertPrepareContractSameDir(t, base, staged, "install rename")
		f.renames++
		f.installedFrom = staged
		staged = nil
	}
}

type repositoryAncestorSync struct {
	path           string
	sharedConfig   bool
	childDirectory bool
	err            error
}

type repositoryAncestorAttempt struct {
	result   Prepared
	err      error
	syncs    []repositoryAncestorSync
	requests []storageTestRequest
	renames  int
}

func (a repositoryAncestorAttempt) syncedParent(parent string) bool {
	for _, sync := range a.syncs {
		if sync.path == parent && !sync.sharedConfig && sync.childDirectory && sync.err == nil {
			return true
		}
	}
	return false
}

func (f *repositoryAncestorFixture) call(t *testing.T, faultParents []string) repositoryAncestorAttempt {
	t.Helper()
	priorRequests := len(f.storage.history())
	priorRenames := f.renames
	var attempt repositoryAncestorAttempt
	var configSynced bool
	previous := directorySyncForTest
	defer func() { directorySyncForTest = previous }()
	directorySyncForTest = func(dir *os.File) error {
		event := repositoryAncestorSync{path: dir.Name()}
		if f.checkout != "" && event.path == f.dirs[0] && !configSynced {
			requests := f.storage.history()[priorRequests:]
			_, cfgErr := os.Lstat(filepath.Join(f.dirs[0], "shared.json"))
			event.sharedConfig = cfgErr == nil && repositoryAncestorMediaReads(requests, SourcesObjectName) > 0 && repositoryAncestorMediaReads(requests, f.indexName) == 0
			configSynced = event.sharedConfig
		}
		for i, parent := range f.dirs[:4] {
			if event.path == parent {
				child, err := os.Lstat(f.dirs[i+1])
				event.childDirectory = err == nil && child.IsDir()
				break
			}
		}
		for _, parent := range faultParents {
			if event.path == parent && !event.sharedConfig {
				event.err = errRepositoryAncestorSync
				break
			}
		}
		if event.err == nil {
			event.err = dir.Sync()
		}
		attempt.syncs = append(attempt.syncs, event)
		return event.err
	}
	switch f.route {
	case prepareInstall, prepareSelectionWithdrawal:
		attempt.result, attempt.err = f.consumer.Prepare(t.Context(), f.checkout)
	case marksListedWithdrawal:
		attempt.err = f.consumer.Marks(t.Context())
	case fetchNamedWithdrawal:
		attempt.result, attempt.err = f.consumer.Fetch(t.Context(), objectTestRepo, filepath.Base(f.dirs[1]), f.withdrawn)
	}
	attempt.requests = f.storage.history()[priorRequests:]
	attempt.renames = f.renames - priorRenames
	t.Logf("directory sync trace: %+v", attempt.syncs)
	return attempt
}

func repositoryAncestorMediaReads(requests []storageTestRequest, object string) int {
	var count int
	for _, request := range requests {
		if request.kind == "media" && request.name == object {
			count++
		}
	}
	return count
}

func (f *repositoryAncestorFixture) assertReadWithdrawal(t *testing.T, a repositoryAncestorAttempt) {
	t.Helper()
	sources := repositoryAncestorMediaReads(a.requests, SourcesObjectName)
	indexes := repositoryAncestorMediaReads(a.requests, f.indexName)
	if sources != 1 || indexes != 1 {
		t.Fatalf("withdrawal read %d source lists and %d indexes for %s, want one each; requests: %+v", sources, indexes, f.indexName, a.requests)
	}
}

func (f *repositoryAncestorFixture) assertClock(t *testing.T) {
	t.Helper()
	path := filepath.Join(f.dirs[1], "marks-read")
	if f.route != marksListedWithdrawal {
		lifecycleExists(t, path, false)
		return
	}
	body, err := os.ReadFile(path)
	if err != nil || string(body) != f.clock {
		t.Fatalf("optional Marks changed the observed supplier clock: got %q, %v, want %q", body, err, f.clock)
	}
}

func (f *repositoryAncestorFixture) assertOrdinary(t *testing.T, a repositoryAncestorAttempt) {
	t.Helper()
	repoDir := f.dirs[4]
	if f.route == fetchNamedWithdrawal {
		if a.result != (Prepared{}) || !errors.Is(a.err, ErrBaseMissing) || errors.Is(a.err, errRepositoryAncestorSync) {
			t.Fatalf("named Fetch for withdrawn generation: got %+v, %v, want ErrBaseMissing", a.result, a.err)
		}
	} else if a.err != nil {
		t.Fatalf("ordinary %s: %v", f.route, a.err)
	}
	if f.withdrawn != "" {
		legacy := filepath.Join(repoDir, "withdrawn", f.withdrawn)
		scoped := filepath.Join(repoDir, "withdrawn", "by-repository", "123456789", f.withdrawn)
		markers := []string{legacy}
		if f.route == marksListedWithdrawal {
			lifecycleExists(t, scoped, false)
		} else {
			markers = append(markers, scoped)
		}
		for _, path := range markers {
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
				t.Fatalf("withdrawal mark %s = %v, %v, want an empty regular file", path, info, err)
			}
		}
		lifecycleExists(t, filepath.Join(repoDir, "bases", f.withdrawn), false)
	}
	newest := filepath.Join(repoDir, "newest")
	if f.checkout == "" {
		f.assertReadWithdrawal(t, a)
		assertCapacityDownloads(t, a.requests)
		lifecycleExists(t, filepath.Join(repoDir, "bases"), false)
		lifecycleExists(t, newest, false)
	} else {
		generation := f.install.entry.Generation
		if a.result.Generation != generation || a.result.Store != f.dirs[1] {
			t.Fatalf("ordinary Prepare = %+v, want %s in %s", a.result, generation, f.dirs[1])
		}
		if a.renames == 1 && a.result.DownloadedBytes == f.install.entry.Database.Size {
			assertCapacityDownloads(t, a.requests, f.install.entry)
		} else if f.route == prepareInstall && a.renames == 0 && f.renames == 1 && a.result.DownloadedBytes == 0 {
			assertCapacityDownloads(t, a.requests)
		} else {
			t.Fatalf("Prepare: downloaded %d bytes and performed %d renames (%d so far), want a verified install", a.result.DownloadedBytes, a.renames, f.renames)
		}
		base := filepath.Join(repoDir, "bases", generation)
		assertPrepareContractSameDir(t, base, f.installedFrom, "verified install")
		assertPrepareContractBase(t, base, f.install)
		assertPrepareContractRegistration(t, repoDir, f.checkout, f.install)
		assertPrepareContractNoStaging(t, repoDir)
		body, err := os.ReadFile(newest)
		if err != nil || string(body) != generation+"\n" {
			t.Fatalf("newest = %q, %v, want %s", body, err, generation)
		}
	}
	f.assertClock(t)
	for _, sync := range a.syncs {
		if sync.path == repoDir && sync.err == nil {
			return
		}
	}
	t.Fatalf("ordinary %s never synced repoDir %s; sync trace: %+v", f.route, repoDir, a.syncs)
}

func (f *repositoryAncestorFixture) assertFault(t *testing.T, a repositoryAncestorAttempt) {
	t.Helper()
	if !errors.Is(a.err, errRepositoryAncestorSync) || a.result.Generation != "" || a.result.Store != "" || a.result.DownloadedBytes != 0 {
		t.Fatalf("%s did not propagate the parent sync fault: result=%+v err=%v; sync trace: %+v", f.route, a.result, a.err, a.syncs)
	}
	if f.route == fetchNamedWithdrawal && (!errors.Is(a.err, ErrBaseMissing) || a.result != (Prepared{})) {
		t.Fatalf("named Fetch did not preserve ErrBaseMissing with the parent sync fault: result=%+v err=%v", a.result, a.err)
	}
	if f.route != prepareInstall {
		f.assertReadWithdrawal(t, a)
		assertCapacityDownloads(t, a.requests)
		lifecycleExists(t, filepath.Join(f.dirs[4], "bases"), false)
	}
	if f.route == prepareSelectionWithdrawal {
		assertPrepareContractNoReads(t, a.requests, f.install.entry)
		lifecycleExists(t, prepareContractRegistrationPath(f.dirs[4], f.checkout, f.install.entry.Generation), false)
		assertPrepareContractNoStaging(t, f.dirs[4])
	}
	lifecycleExists(t, filepath.Join(f.dirs[4], "newest"), false)
	f.assertClock(t)
}

// Not parallel: the directory sync and install hooks are package globals.
func TestRepositoryAncestorPublicDurability(t *testing.T) {
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
	for _, route := range []string{"FetchNamedInstall", "PrepareDiskLow"} {
		t.Run(route, func(t *testing.T) {
			diskLow := route == "PrepareDiskLow"
			t.Run("ColdTrace", func(t *testing.T) {
				f := newRepositoryAncestorPublicFixture(t, diskLow, false)
				attempt := f.callPublic(t, nil, true)
				f.assertPublicResult(t, attempt, true)
				for _, dir := range f.dirs {
					requireRepositoryAncestorDirectory(t, dir)
				}
				t.Logf("first call created repository directories %q", f.dirs[1:])
				var missing []string
				for _, parent := range f.dirs[:4] {
					if !attempt.syncedParent(parent) {
						missing = append(missing, parent)
					}
				}
				if len(missing) != 0 {
					t.Fatalf("missing syncs for created repository parent directories %v; sync trace: %+v", missing, attempt.syncs)
				}
			})
			for n, name := range []string{"FaultRoot", "FaultEngine", "FaultHost", "FaultOwner"} {
				t.Run(name, func(t *testing.T) {
					f := newRepositoryAncestorPublicFixture(t, diskLow, false)
					parent := f.dirs[n]
					attempt := f.callPublic(t, []string{parent}, true)
					var injected int
					for _, event := range attempt.syncs {
						if event.err != errRepositoryAncestorSync {
							continue
						}
						injected++
						if event.path != parent || !event.childDirectory {
							t.Fatalf("parent sync did not observe the new child %s at %s; sync trace: %+v", f.dirs[n+1], parent, attempt.syncs)
						}
					}
					if injected == 0 {
						f.assertPublicResult(t, attempt, true)
						t.Fatalf("did not reach injected repository parent sync at %s; sync trace: %+v", parent, attempt.syncs)
					}
					if injected != 1 || !errors.Is(attempt.err, errRepositoryAncestorSync) || (diskLow && !errors.Is(attempt.err, ErrDiskLow)) {
						t.Fatalf("first parent sync fault at %s: injected %d times, result=%+v err=%v; sync trace: %+v", parent, injected, attempt.result, attempt.err, attempt.syncs)
					}
					if attempt.result.Generation != "" || attempt.result.Store != "" || attempt.result.DownloadedBytes != 0 || attempt.renames != 0 {
						t.Fatalf("parent sync fault returned an install: result=%+v renames=%d", attempt.result, attempt.renames)
					}
					assertCapacityDownloads(t, attempt.requests)
					assertPrepareContractNoReads(t, attempt.requests, f.install.entry)
					f.assertPublicUnpublished(t)
					retry := f.callPublic(t, nil, true)
					f.assertPublicResult(t, retry, true)
					if !retry.syncedParent(parent) {
						t.Fatalf("retry did not sync failed repository parent %s; sync trace: %+v", parent, retry.syncs)
					}
					f.assertPublicWarm(t, false)
				})
			}
			t.Run("ExistingRepository", func(t *testing.T) {
				f := newRepositoryAncestorPublicFixture(t, diskLow, true)
				f.assertPublicWarm(t, true)
				f.assertPublicWarm(t, false)
			})
		})
	}
}

type repositoryAncestorPublicFixture struct {
	*repositoryAncestorFixture
	marker string
}

func newRepositoryAncestorPublicFixture(t *testing.T, diskLow, existing bool) repositoryAncestorPublicFixture {
	t.Helper()
	f := repositoryAncestorPublicFixture{repositoryAncestorFixture: newRepositoryAncestorFixture(t, prepareInstall, existing)}
	if diskLow {
		f.marker = filepath.Join(f.dirs[4], "disk-low", checkoutHash(f.checkout))
		f.install.entry.Raw.Size = 1<<63 - 2
		f.storage.putJSON(f.indexName, Index{Engine: f.install.engine, Entries: []Entry{f.install.entry}, Withdrawn: []string{}, Retired: []RetiredEntry{}})
	}
	f.assertPublicUnpublished(t)
	return f
}

func (f repositoryAncestorPublicFixture) callPublic(t *testing.T, faultParents []string, unpublished bool) repositoryAncestorAttempt {
	t.Helper()
	priorRequests := len(f.storage.history())
	priorRenames := f.renames
	var attempt repositoryAncestorAttempt
	var configSynced bool
	previous := directorySyncForTest
	defer func() { directorySyncForTest = previous }()
	directorySyncForTest = func(dir *os.File) error {
		event := repositoryAncestorSync{path: dir.Name()}
		if f.marker != "" && event.path == f.dirs[0] && !configSynced {
			requests := f.storage.history()[priorRequests:]
			_, cfgErr := os.Lstat(filepath.Join(f.dirs[0], "shared.json"))
			event.sharedConfig = cfgErr == nil && repositoryAncestorMediaReads(requests, SourcesObjectName) > 0 && repositoryAncestorMediaReads(requests, f.indexName) == 0
			configSynced = event.sharedConfig
		}
		for n, parent := range f.dirs[:4] {
			if event.path != parent || event.sharedConfig {
				continue
			}
			child, err := os.Lstat(f.dirs[n+1])
			event.childDirectory = err == nil && child.IsDir()
			if unpublished {
				f.assertPublicUnpublished(t)
			}
			for _, fault := range faultParents {
				if event.path == fault {
					event.err = errRepositoryAncestorSync
					break
				}
			}
			break
		}
		if event.err == nil {
			event.err = dir.Sync()
		}
		attempt.syncs = append(attempt.syncs, event)
		return event.err
	}
	if f.marker == "" {
		attempt.result, attempt.err = f.consumer.Fetch(t.Context(), objectTestRepo, f.install.engine.Hash, f.install.entry.Generation)
	} else {
		attempt.result, attempt.err = f.consumer.Prepare(t.Context(), f.checkout)
	}
	attempt.requests = f.storage.history()[priorRequests:]
	attempt.renames = f.renames - priorRenames
	t.Logf("directory sync trace: %+v", attempt.syncs)
	if repositoryAncestorMediaReads(attempt.requests, SourcesObjectName) != 1 || repositoryAncestorMediaReads(attempt.requests, f.indexName) == 0 {
		t.Fatalf("public call did not read the supplying source list and index; requests: %+v", attempt.requests)
	}
	return attempt
}

func (f repositoryAncestorPublicFixture) assertPublicUnpublished(t *testing.T) {
	t.Helper()
	repo := f.dirs[4]
	if f.marker != "" {
		lifecycleExists(t, f.marker, false)
	}
	lifecycleExists(t, filepath.Join(repo, "bases"), false)
	lifecycleExists(t, filepath.Join(repo, "staging", f.install.entry.Generation), false)
	lifecycleExists(t, filepath.Join(repo, "newest"), false)
	lifecycleExists(t, filepath.Join(repo, "overlays"), false)
}

func (f repositoryAncestorPublicFixture) assertPublicResult(t *testing.T, attempt repositoryAncestorAttempt, first bool) {
	t.Helper()
	repo := f.dirs[4]
	lifecycleExists(t, filepath.Join(repo, "newest"), false)
	lifecycleExists(t, filepath.Join(repo, "overlays"), false)
	assertPrepareContractNoStaging(t, repo)
	if f.marker != "" {
		if !errors.Is(attempt.err, ErrDiskLow) || errors.Is(attempt.err, errRepositoryAncestorSync) || attempt.result.Generation != "" || attempt.result.Store != "" || attempt.result.DownloadedBytes != 0 || attempt.renames != 0 {
			t.Fatalf("Prepare = %+v, %v, with %d renames, want ErrDiskLow", attempt.result, attempt.err, attempt.renames)
		}
		assertCapacityDownloads(t, attempt.requests)
		assertPrepareContractNoReads(t, attempt.requests, f.install.entry)
		lifecycleExists(t, filepath.Join(repo, "bases"), false)
		info, err := os.Lstat(f.marker)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() != 0 {
			t.Fatalf("disk-low marker %s = %v, %v, want an empty regular file with mode 0600", f.marker, info, err)
		}
		t.Logf("Prepare returned ErrDiskLow for %d raw bytes and wrote marker %s with no generation reads", f.install.entry.Raw.Size, f.marker)
		return
	}
	entry := f.install.entry
	want := Prepared{Generation: entry.Generation, Store: f.dirs[1]}
	wantRenames := 0
	if first {
		want.DownloadedBytes = entry.Database.Size
		wantRenames = 1
		assertCapacityDownloads(t, attempt.requests, entry)
	} else {
		assertCapacityDownloads(t, attempt.requests)
	}
	if attempt.err != nil || attempt.result != want || attempt.renames != wantRenames {
		t.Fatalf("Fetch = %+v, %v, with %d renames, want %+v and %d renames", attempt.result, attempt.err, attempt.renames, want, wantRenames)
	}
	base := filepath.Join(repo, "bases", entry.Generation)
	assertPrepareContractSameDir(t, base, f.installedFrom, "verified named install")
	assertPrepareContractBase(t, base, f.install)
	t.Logf("Fetch verified generation %s with %d downloaded bytes and %d renames", entry.Generation, attempt.result.DownloadedBytes, attempt.renames)
}

func (f repositoryAncestorPublicFixture) assertPublicWarm(t *testing.T, first bool) {
	t.Helper()
	repo := requireRepositoryAncestorDirectory(t, f.dirs[4])
	attempt := f.callPublic(t, f.dirs[:4], first)
	for _, event := range attempt.syncs {
		if event.err == errRepositoryAncestorSync {
			t.Fatalf("attempted to sync existing repository parent %s; sync trace: %+v", event.path, attempt.syncs)
		}
	}
	f.assertPublicResult(t, attempt, first)
	assertPrepareContractSameDir(t, f.dirs[4], repo, "existing repository")
}
