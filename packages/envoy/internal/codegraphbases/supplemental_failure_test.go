package codegraphbases

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestPublishFixtureReportsCancellationBeforeDatabaseRead(t *testing.T) {
	engineStore := t.TempDir()
	dir := filepath.Join(engineStore, objectTestRepo, "bases", objectTestGeneration)
	lifecycleWrite(t, filepath.Join(dir, "manifest.json"), string(readObjectGolden(t, "manifest")))
	if err := os.Mkdir(filepath.Join(dir, "codegraph.db"), 0700); err != nil {
		t.Fatal(err)
	}
	fake, objects := newObjectTestStore(t)
	c := Consumer{Objects: objects, Buckets: BucketPair{fixtureTestRegion: objectTestBucket}}
	_, err := c.PublishFixture(t.Context(), objectTestRepo, engineStore, objectTestGeneration, nil)
	if err == nil || errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "codegraph.db") {
		t.Fatalf("live fixture did not reach its unreadable database: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.PublishFixture(ctx, objectTestRepo, engineStore, objectTestGeneration, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled fixture read reported a database failure: %v", err)
	}
	if requests := fake.history(); len(requests) != 0 {
		t.Errorf("unreadable fixture performed object requests: %v", requests)
	}
}

func TestRegisterRefusesOpaqueOverlayDirectory(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprintf("linked=%t", linked), func(t *testing.T) {
			c := Consumer{Root: t.TempDir()}
			checkout := t.TempDir()
			engine := strings.Repeat("b", 64)
			repo := filepath.Join(c.Root, engine, lifecycleRepo)
			if err := os.MkdirAll(repo, 0700); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(repo, "overlays")
			target := dir
			if linked {
				target = t.TempDir()
				if err := os.Symlink(target, dir); err != nil {
					t.Fatal(err)
				}
			}
			err := c.register(checkout, lifecycleRepo, engine, lifecycleGeneration)
			if linked {
				if !errors.Is(err, ErrObjectIntegrity) {
					t.Errorf("register followed an opaque overlays directory: %v", err)
				}
			} else if err != nil {
				t.Errorf("register refused to create an ordinary overlays directory: %v", err)
			}
			lifecycleExists(t, filepath.Join(target, prepareRegistrationName(checkout, lifecycleGeneration)), !linked)
		})
	}
}

func TestTryRemoteDoesNotWaitOnOpaqueStagingGeneration(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprintf("linked=%t", linked), func(t *testing.T) {
			c := Consumer{Root: t.TempDir()}
			engine := strings.Repeat("b", 64)
			stage := filepath.Join(c.Root, engine, lifecycleRepo, "staging", lifecycleGeneration)
			target := stage
			if linked {
				target = t.TempDir()
				if err := os.MkdirAll(filepath.Dir(stage), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, stage); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(target, "staging.lock")
			lifecycleWrite(t, path, "")
			lifecycleFlock(t, path, unix.LOCK_EX)
			repoLock, err := lockRepo(t.Context(), c.Root, lifecycleRepo)
			if err != nil {
				t.Fatal(err)
			}
			defer repoLock.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			got, _, err := c.tryRemote(ctx, t.TempDir(), lifecycleRepo, objectTestRepositoryID, engine, "", candidate{id: lifecycleGeneration}, candidate{}, repoLock)
			if linked {
				if !errors.Is(err, ErrObjectIntegrity) || !strings.Contains(err.Error(), stage) || got != (Prepared{}) {
					t.Errorf("tryRemote waited on a staging symlink: %+v, %v", got, err)
				}
			} else if !errors.Is(err, context.DeadlineExceeded) || got != (Prepared{}) {
				t.Errorf("valid held staging lock did not end at the deadline: %+v, %v", got, err)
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
