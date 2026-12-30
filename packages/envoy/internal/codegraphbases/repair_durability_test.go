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
