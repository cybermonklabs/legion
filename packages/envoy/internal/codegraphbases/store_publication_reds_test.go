//go:build testhooks

package codegraphbases

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestStoreRootEntryOrigins(t *testing.T) {
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
	fake, objects := newObjectTestStore(t)
	consumer, checkout, index, _ := retireFixture(t)
	consumer.Objects = objects
	consumer.Buckets = BucketPair{"fixture": objectTestBucket}
	engine := prepareContractIdentity(1000).index
	putConsumerAuditSources(fake, 5, objectTestRepositoryID)
	if _, err := consumer.refreshSources(t.Context(), engine.Hash, []string{objectTestBucket}); err != nil {
		t.Fatal(err)
	}
	if err := consumer.GC(t.Context(), engine.Hash); err != nil {
		t.Fatal(err)
	}
	reader := lifecycleFlock(t, filepath.Join(index, "codegraph.db.flock"), unix.LOCK_SH)
	if err := consumer.RetireIndex(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	lifecycleRelease(t, reader)
	lock, err := consumer.engineReadLock(t.Context(), engine.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if err := consumer.ensureRepositoryDirectory(t.Context(), engine.Hash, lifecycleRepo); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(consumer.Root)
	if err != nil || len(entries) == 0 {
		t.Fatalf("store root entries: got %d, err=%v", len(entries), err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	t.Logf("observed store root entries: %q", names)
	const suffix = "/namespace.lock/widget"
	origins := make([]string, 0, len(names)+1)
	for _, name := range names {
		origins = append(origins, name+suffix)
	}
	origins = append(origins, fmt.Sprintf("%x", sha256.Sum256([]byte("synthetic unused engine")))+suffix)

	seedWithdrawal := func(t *testing.T, repo string) {
		t.Helper()
		source := Source{Repo: repo, RepositoryID: objectTestRepositoryID, DefaultBranch: "main"}
		fake.putJSON(SourcesObjectName, Sources{Revision: 6, Sources: []Source{source}})
		const ordinary = "fixture.example" + suffix
		name, err := IndexObjectName(ordinary, source.RepositoryID, engine.Hash)
		if err != nil {
			t.Fatal(err)
		}
		fake.putJSON(strings.Replace(name, ordinary, repo, 1), Index{
			Engine: engine, Entries: []Entry{}, Withdrawn: []string{lifecycleGeneration}, Retired: []RetiredEntry{},
		})
	}

	t.Run("ValidateOrigins", func(t *testing.T) {
		for _, repo := range origins {
			if err := ValidateRepo(repo); err == nil {
				t.Errorf("namespace validation accepted store-owned origin %q", repo)
			}
		}
	})
	t.Run("FetchRefusesOrigins", func(t *testing.T) {
		for _, repo := range origins {
			seedWithdrawal(t, repo)
			before := storePublicationSnapshot(t, consumer.Root)
			reads := len(fake.history())
			got, err := consumer.Fetch(t.Context(), repo, engine.Hash, lifecycleGeneration)
			if got != (Prepared{}) || err == nil || len(fake.history()) != reads {
				t.Errorf("Fetch did not refuse store-owned origin before remote reads: repo=%q result=%+v err=%v newRequests=%d", repo, got, err, len(fake.history())-reads)
			}
			if after := storePublicationSnapshot(t, consumer.Root); !maps.Equal(before, after) {
				t.Errorf("Fetch changed store paths for rejected origin %q: before=%v after=%v", repo, before, after)
			}
		}
	})
	t.Run("OrdinaryOrigins", func(t *testing.T) {
		for _, host := range []string{"plain-node", "mirror.lock"} {
			repo := host + suffix
			seedWithdrawal(t, repo)
			got, err := consumer.Fetch(t.Context(), repo, engine.Hash, lifecycleGeneration)
			var pathErr *os.PathError
			if got != (Prepared{}) || !errors.Is(err, ErrBaseMissing) || errors.As(err, &pathErr) {
				t.Fatalf("Fetch ordinary origin %q: result=%+v err=%v", repo, got, err)
			}
			lifecycleExists(t, filepath.Join(consumer.Root, repo, "fetch.lock"), true)
			lifecycleExists(t, filepath.Join(consumer.Root, engine.Hash, repo, "withdrawn", lifecycleGeneration), true)
			t.Logf("ordinary origin %q produced both its lock and withdrawal record", repo)
		}
	})
}

func storePublicationSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	paths := make(map[string]string)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		var data []byte
		switch {
		case info.Mode().IsRegular():
			data, err = os.ReadFile(path)
		case info.IsDir():
		default:
			return fmt.Errorf("unexpected mode %s for store path %s", info.Mode(), path)
		}
		paths[path] = fmt.Sprintf("%s %s %x", info.Mode(), info.ModTime(), sha256.Sum256(data))
		return err
	})
	if err != nil || len(paths) < 2 {
		t.Fatalf("store snapshot: got %d paths, err=%v", len(paths), err)
	}
	return paths
}

// Not parallel: the fixture uses a package-global directory sync hook.
func TestAtomicWriteNewParentBeforePublication(t *testing.T) {
	for _, writer := range []string{"Registration", "PendingRetirement"} {
		t.Run(writer, func(t *testing.T) {
			for _, scenario := range []string{"ExistingDirectory", "NewDirectoryFaultAndRetry"} {
				t.Run(scenario, func(t *testing.T) {
					var target string
					var publish func() error
					var verify func()
					if writer == "Registration" {
						consumer := Consumer{Root: t.TempDir()}
						checkout := t.TempDir()
						engine := strings.Repeat("c", 64)
						repo := filepath.Join(consumer.Root, engine, lifecycleRepo)
						lifecycleWrite(t, filepath.Join(repo, "bases", lifecycleGeneration, "lease"), "")
						target = filepath.Join(repo, "overlays", fmt.Sprintf("%x.json", sha256.Sum256([]byte("prepare\x00"+checkout+"\x00"+lifecycleGeneration))))
						publish = func() error { return consumer.register(checkout, lifecycleRepo, engine, lifecycleGeneration) }
						verify = func() {
							got, err := readJSONFile[checkoutRegistration](target)
							if err != nil || got.Checkout != checkout || got.Engine != engine || got.Generation != lifecycleGeneration || got.LastCommand <= 0 {
								t.Fatalf("registration after publication: got %+v, err=%v", got, err)
							}
						}
					} else {
						consumer, checkout, index, _ := retireFixture(t)
						reader := lifecycleFlock(t, filepath.Join(index, "codegraph.db.flock"), unix.LOCK_SH)
						t.Cleanup(func() { lifecycleRelease(t, reader) })
						target = retirePendingFile(consumer, checkout)
						publish = func() error {
							err := consumer.RetireIndex(t.Context(), checkout)
							assertLegacyIndex(t, index, true)
							return err
						}
						verify = func() {
							got, err := readJSONFile[pendingIndexDeletion](target)
							if err != nil || got.Checkout != checkout {
								t.Fatalf("pending retirement after publication: got %+v, err=%v", got, err)
							}
						}
					}
					dir := filepath.Dir(target)
					lifecycleExists(t, dir, false)
					if scenario == "ExistingDirectory" {
						if err := os.Mkdir(dir, 0700); err != nil {
							t.Fatal(err)
						}
						if err := publish(); err != nil {
							t.Fatal(err)
						}
						verify()
						return
					}

					parent := filepath.Dir(dir)
					lifecycleExists(t, parent, true)
					fault := true
					var trace []string
					previous := directorySyncForTest
					t.Cleanup(func() { directorySyncForTest = previous })
					directorySyncForTest = func(file *os.File) error {
						if file.Name() == parent {
							info, err := os.Lstat(dir)
							if err != nil || !info.IsDir() {
								return file.Sync()
							}
							_, err = os.Lstat(target)
							if !errors.Is(err, os.ErrNotExist) {
								t.Errorf("parent sync after publication of %s: stat=%v", target, err)
							}
							if fault {
								trace = append(trace, "parent fault")
								return errRepairDirectorySync
							}
							trace = append(trace, "parent sync")
						} else {
							want, err := os.Stat(dir)
							if err != nil {
								return file.Sync()
							}
							observed, err := file.Stat()
							if err != nil {
								return err
							}
							if os.SameFile(want, observed) {
								if _, err := os.Lstat(target); err != nil {
									t.Errorf("writer directory sync before publication of %s: stat=%v", target, err)
								}
								trace = append(trace, "writer directory sync")
							}
						}
						return file.Sync()
					}
					for attempt := 1; attempt <= 2; attempt++ {
						trace = nil
						err := publish()
						t.Logf("attempt %d directory sync trace: %q", attempt, trace)
						if !errors.Is(err, errRepairDirectorySync) || len(trace) == 0 || trace[0] != "parent fault" {
							t.Errorf("writer missed new directory parent sync fault: attempt=%d err=%v trace=%q", attempt, err, trace)
						}
						if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
							t.Errorf("writer published with a faulted parent sync: target=%s stat=%v", target, err)
						}
					}
					fault = false
					trace = nil
					if err := publish(); err != nil {
						t.Fatalf("writer retry: %v", err)
					}
					t.Logf("retry directory sync trace: %q", trace)
					if len(trace) < 2 || trace[0] != "parent sync" || trace[len(trace)-1] != "writer directory sync" {
						t.Errorf("writer retry missed sync before publication: trace=%q", trace)
					}
					verify()
				})
			}
		})
	}
}

// Not parallel: the fixture uses a package-global directory sync hook.
func TestRetirementResyncsAVisibleTerminalReceiptBeforeRemovingLinks(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	receipt := retirePendingFile(c, checkout)
	queue, err := os.Stat(filepath.Dir(receipt))
	if err != nil {
		t.Fatal(err)
	}
	previous := directorySyncForTest
	t.Cleanup(func() { directorySyncForTest = previous })
	fault, attempts := true, 0
	directorySyncForTest = func(file *os.File) error {
		info, err := file.Stat()
		if err != nil {
			return err
		}
		if fault && os.SameFile(queue, info) {
			record, err := readJSONFile[pendingIndexDeletion](receipt)
			if err != nil {
				return err
			}
			if record.Removals[filepath.Base(index)].Complete {
				attempts++
				return errRepairDirectorySync
			}
		}
		return file.Sync()
	}
	if err := c.RetireIndex(t.Context(), checkout); !errors.Is(err, errRepairDirectorySync) || attempts == 0 {
		t.Fatalf("terminal publication did not reach the fault: err=%v, syncs=%d", err, attempts)
	}
	record, err := readJSONFile[pendingIndexDeletion](receipt)
	if err != nil {
		t.Fatal(err)
	}
	removal := record.Removals[filepath.Base(index)]
	if !removal.Complete || len(removal.Files) == 0 {
		t.Fatalf("no visible terminal receipt with recovery links: %+v", removal)
	}
	for _, file := range removal.Files {
		lifecycleExists(t, filepath.Join(index, file.Link), true)
	}
	before, err := os.Stat(receipt)
	if err != nil {
		t.Fatal(err)
	}
	firstAttempts := attempts
	if err := c.RetireIndex(t.Context(), checkout); !errors.Is(err, errRepairDirectorySync) || attempts <= firstAttempts {
		t.Fatalf("replay skipped the queue directory sync: err=%v, faulted syncs before=%d after=%d", err, firstAttempts, attempts)
	}
	after, err := os.Stat(receipt)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("replay replaced its unchanged receipt: %v", err)
	}
	for _, file := range removal.Files {
		lifecycleExists(t, filepath.Join(index, file.Link), true)
	}
	fault = false
	if err := c.RetireIndex(t.Context(), checkout); err != nil {
		t.Fatalf("replay after successful directory sync: %v", err)
	}
	lifecycleExists(t, receipt, false)
	lifecycleExists(t, filepath.Join(index, retirementMarker), false)
	for _, file := range removal.Files {
		lifecycleExists(t, filepath.Join(index, file.Link), false)
	}
	assertLegacyIndex(t, index, false)
}

// Not parallel: the fixture uses a package-global directory sync hook.
func TestRetirementDoesNotQueueBeforeSyncingTheReaderHeldDirectoryToken(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	directory, err := os.Stat(index)
	if err != nil {
		t.Fatal(err)
	}
	reader := lifecycleFlock(t, index, unix.LOCK_SH)
	defer lifecycleRelease(t, reader)
	receipt := retirePendingFile(c, checkout)
	tokenPath := filepath.Join(index, retirementDirectoryToken)
	lifecycleExists(t, tokenPath, false)
	previous := directorySyncForTest
	t.Cleanup(func() { directorySyncForTest = previous })
	fault, attempts := true, 0
	directorySyncForTest = func(file *os.File) error {
		info, err := file.Stat()
		if err != nil {
			return err
		}
		if os.SameFile(directory, info) {
			token, err := os.ReadFile(tokenPath)
			if err != nil || !validRetirementDirectoryToken(string(token)) {
				t.Errorf("canonical token at first directory sync = %q, %v", token, err)
			}
			lifecycleExists(t, receipt, false)
			attempts++
			if fault {
				return errRepairDirectorySync
			}
		}
		return file.Sync()
	}
	if err := c.QueueRetirement(t.Context(), checkout); !errors.Is(err, errRepairDirectorySync) || attempts == 0 {
		t.Fatalf("enqueue missed the directory sync fault: err=%v, attempts=%d", err, attempts)
	}
	lifecycleExists(t, receipt, false)
	lifecycleExists(t, filepath.Join(index, retirementMarker), false)
	assertLegacyIndex(t, index, true)
	token, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	fault = false
	before := attempts
	if err := c.QueueRetirement(t.Context(), checkout); err != nil || attempts <= before {
		t.Fatalf("retry did not confirm the existing token: err=%v, attempts=%d", err, attempts-before)
	}
	record, err := readJSONFile[pendingIndexDeletion](receipt)
	if err != nil || record.Removals[filepath.Base(index)].DirectoryToken != string(token) {
		t.Fatalf("retry receipt did not bind the synced token: %+v, %v", record, err)
	}
	lifecycleExists(t, filepath.Join(index, retirementMarker), false)
	assertLegacyIndex(t, index, true)
}
