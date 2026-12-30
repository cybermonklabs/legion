//go:build testhooks

package codegraphbases

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/unix"
)

var errDirectorySync = errors.New("injected directory sync failure after rename")

type directorySyncProbe struct {
	fail      bool
	attempts  int
	succeeded int
}

func observeDirectorySync(t *testing.T, target string, fail bool) *directorySyncProbe {
	t.Helper()
	probe := &directorySyncProbe{fail: fail}
	previous := directorySyncForTest
	t.Cleanup(func() { directorySyncForTest = previous })
	directorySyncForTest = func(dir *os.File) error {
		if dir.Name() != filepath.Dir(target) {
			return dir.Sync()
		}
		if _, err := os.Stat(target); err != nil {
			return fmt.Errorf("directory sync ran before %q was visible: %w", target, err)
		}
		probe.attempts++
		if probe.fail {
			return errDirectorySync
		}
		if err := dir.Sync(); err != nil {
			return err
		}
		probe.succeeded++
		return nil
	}
	return probe
}

func holdsLock(t *testing.T, name string) bool {
	t.Helper()
	file, err := os.Open(name)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Errorf("open lock %s: %v", name, err)
		return false
	}
	defer file.Close()
	err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return true
	}
	if err != nil {
		t.Errorf("probe lock %s: %v", name, err)
	}
	return false
}

func TestSourceRefreshRetriesDirectorySync(t *testing.T) {
	for _, name := range []string{"ordinary_first_write", "retry_after_sync_failure"} {
		t.Run(name, func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
			c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"test": objectTestBucket}}
			engine := prepareContractIdentity(1000).index.Hash
			fake.put(SourcesObjectName, []byte(`{"revision":5,"sources":[]}`))
			path := filepath.Join(c.Root, "shared.json")
			fault := name == "retry_after_sync_failure"
			probe := observeDirectorySync(t, path, fault)
			publication := directorySyncForTest
			directorySyncForTest = func(dir *os.File) error {
				if dir.Name() == c.Root && !holdsLock(t, filepath.Join(c.Root, "sources.lock")) {
					return dir.Sync()
				}
				return publication(dir)
			}
			refresh := func() (Sources, error) {
				return c.refreshSources(t.Context(), engine, []string{objectTestBucket})
			}

			list, err := refresh()
			if fault {
				if !errors.Is(err, errDirectorySync) || probe.attempts != 1 || probe.succeeded != 0 {
					t.Fatalf("first write did not fail at directory sync: revision=%d err=%v syncs=%+v", list.Revision, err, probe)
				}
			} else if err != nil || list.Revision != 5 || probe.attempts != 1 || probe.succeeded != 1 {
				t.Fatalf("ordinary first write returned revision=%d err=%v syncs=%+v", list.Revision, err, probe)
			}
			config, err := readJSONFile[sharedConfig](path)
			if err != nil || config.ListRevision != 5 {
				t.Fatalf("renamed shared.json did not contain revision 5: %+v, %v", config, err)
			}
			if fault {
				list, err := refresh()
				if !errors.Is(err, errDirectorySync) || probe.attempts != 2 || probe.succeeded != 0 {
					t.Fatalf("same-revision retry bypassed directory sync: revision=%d err=%v syncs=%+v", list.Revision, err, probe)
				}
				probe.fail = false
			}
			list, err = refresh()
			if err != nil || list.Revision != 5 || (fault && (probe.attempts != 3 || probe.succeeded != 1)) {
				t.Fatalf("recovered refresh returned revision=%d err=%v syncs=%+v", list.Revision, err, probe)
			}
			t.Logf("shared.json visible at revision %d, directory sync attempts=%d succeeded=%d", list.Revision, probe.attempts, probe.succeeded)
		})
	}
}

func TestMarksRetriesDirectorySync(t *testing.T) {
	const bucket = "fixture-west"
	const repoKey = "v1/forge.example/team/project/repositories/123456789"
	const previousRead = 1234
	for _, name := range []string{"ordinary_first_write", "retry_after_sync_failure"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
			identity := prepareContractIdentity(1000)
			engine := identity.index.Hash
			marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleGeneration, bucket, objectTestRepositoryID)
			lifecycleWrite(t, filepath.Join(root, engine, "marks-read"), `{"`+repoKey+`":{"fixture-west":1234}}`)
			marker := filepath.Join(root, engine, lifecycleRepo, "bases", lifecycleGeneration, "withdrawn")
			var reads atomic.Int32
			objects := Store{Client: marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/storage/v1/b/"+bucket+"/o/"+repoKey+"/engines/"+engine+"/index.json" {
					t.Errorf("unexpected supplier request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				reads.Add(1)
				writeMarksIndex(w, engine, lifecycleGeneration)
			})}
			c := Consumer{Root: root, Objects: objects}
			fault := name == "retry_after_sync_failure"
			probe := observeDirectorySync(t, marker, fault)

			err := c.Marks(t.Context())
			clock := marksClock(t, root, engine)[repoKey][bucket]
			if fault {
				if !errors.Is(err, errDirectorySync) || reads.Load() != 1 || clock != previousRead || probe.attempts != 1 || probe.succeeded != 0 {
					t.Fatalf("first withdrawal did not fail at directory sync: err=%v clock=%d reads=%d syncs=%+v", err, clock, reads.Load(), probe)
				}
			} else if err != nil || reads.Load() != 1 || clock <= previousRead || probe.attempts != 1 || probe.succeeded != 1 {
				t.Fatalf("ordinary first withdrawal returned err=%v clock=%d reads=%d syncs=%+v", err, clock, reads.Load(), probe)
			}
			lifecycleExists(t, marker, true)
			wantReads := int32(2)
			if fault {
				err := c.Marks(t.Context())
				clock := marksClock(t, root, engine)[repoKey][bucket]
				if !errors.Is(err, errDirectorySync) || clock != previousRead || reads.Load() != 2 || probe.attempts != 2 || probe.succeeded != 0 {
					t.Fatalf("withdrawal retry bypassed directory sync: err=%v clock=%d (was %d) reads=%d syncs=%+v", err, clock, previousRead, reads.Load(), probe)
				}
				probe.fail = false
				wantReads++
			}
			err = c.Marks(t.Context())
			clock = marksClock(t, root, engine)[repoKey][bucket]
			if err != nil || clock <= previousRead || reads.Load() != wantReads || (fault && (probe.attempts != 3 || probe.succeeded != 1)) {
				t.Fatalf("recovered withdrawal returned err=%v clock=%d reads=%d syncs=%+v", err, clock, reads.Load(), probe)
			}
			lifecycleExists(t, marker, true)
			t.Logf("withdrawal visible, supplier reads=%d clock=%d directory sync attempts=%d succeeded=%d", reads.Load(), clock, probe.attempts, probe.succeeded)
		})
	}
}

var errStoreRootSync = errors.New("injected store root sync failure")

func recordStoreRootSyncs(t *testing.T, fail string) *[]string {
	t.Helper()
	trace := new([]string)
	previous := directorySyncForTest
	t.Cleanup(func() { directorySyncForTest = previous })
	directorySyncForTest = func(dir *os.File) error {
		*trace = append(*trace, dir.Name())
		if dir.Name() == fail {
			return errStoreRootSync
		}
		return dir.Sync()
	}
	return trace
}

func syncedOnly(trace []string, allowed ...string) bool {
	for _, path := range trace {
		if !slices.Contains(allowed, path) {
			return false
		}
	}
	return true
}

// Not parallel: the directory sync hook is a package global.
func TestEnsureStoreRootSync(t *testing.T) {
	t.Run("root_sync_fault_fails_setup", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "store")
		trace := recordStoreRootSyncs(t, root)
		err := ensureStoreRoot(t.Context(), root)
		if !errors.Is(err, errStoreRootSync) || !strings.Contains(err.Error(), root) {
			t.Fatalf("ensureStoreRoot returned %v with syncs %q; want the injected store root sync failure naming the root %s", err, *trace, root)
		}
		if len(*trace) != 1 {
			t.Fatalf("ensureStoreRoot synced %q after the store root sync failed; want only the root %s", *trace, root)
		}
	})
	t.Run("root_synced_before_ancestors", func(t *testing.T) {
		parent := filepath.Join(t.TempDir(), "parent")
		root := filepath.Join(parent, "store")
		trace := recordStoreRootSyncs(t, "")
		for _, call := range []string{"new", "existing"} {
			*trace = nil
			err := ensureStoreRoot(t.Context(), root)
			if err != nil || len(*trace) < 2 || (*trace)[0] != root || (*trace)[1] != parent {
				t.Fatalf("ensureStoreRoot on the %s root returned %v with syncs %q; want the store root %s synced first and its parent %s next", call, err, *trace, root, parent)
			}
		}
	})
	t.Run("sources_root_sync_fault_publishes_nothing", func(t *testing.T) {
		fake, objects := newObjectTestStore(t)
		t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
		c := Consumer{Root: filepath.Join(t.TempDir(), "store"), Objects: objects, Buckets: BucketPair{"test": objectTestBucket}}
		fake.put(SourcesObjectName, []byte(`{"revision":5,"sources":[]}`))
		trace := recordStoreRootSyncs(t, c.Root)
		list, err := c.refreshSources(t.Context(), prepareContractIdentity(1000).index.Hash, []string{objectTestBucket})
		_, statErr := os.Lstat(filepath.Join(c.Root, "shared.json"))
		if !errors.Is(err, errStoreRootSync) || !strings.Contains(err.Error(), c.Root) || !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("sources returned revision %d and %v with syncs %q and shared.json stat %v; want the store root sync failure naming %s before shared.json is published", list.Revision, err, *trace, statErr, c.Root)
		}
	})
	t.Run("fault_seam_matches_root_name", func(t *testing.T) {
		root := t.TempDir()
		trace := recordStoreRootSyncs(t, root)
		err := writeJSONInDirectory(filepath.Join(root, "probe.json"), 1)
		if !errors.Is(err, errStoreRootSync) {
			t.Fatalf("the injected sync failure for %s did not reach an atomic write in it: %v with syncs %q", root, err, *trace)
		}
	})
	t.Run("ancestor_sync_fault_names_ancestor", func(t *testing.T) {
		parent := filepath.Join(t.TempDir(), "parent")
		root := filepath.Join(parent, "store")
		trace := recordStoreRootSyncs(t, parent)
		err := ensureStoreRoot(t.Context(), root)
		if !errors.Is(err, errStoreRootSync) || !strings.Contains(err.Error(), "sync store ancestor "+parent) {
			t.Fatalf("ensureStoreRoot returned %v with syncs %q; want the injected sync failure of ancestor %s", err, *trace, parent)
		}
	})
	t.Run("search_only_ancestor_stops_walk", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("UNKNOWN: a privileged process may write and open a search-only directory")
		}
		outer := filepath.Join(t.TempDir(), "outer")
		inner := filepath.Join(outer, "inner")
		root := filepath.Join(inner, "store")
		if err := os.MkdirAll(inner, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(outer, 0111); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Chmod(outer, 0700); err != nil {
				t.Error(err)
			}
		})
		trace := recordStoreRootSyncs(t, "")
		err := ensureStoreRoot(t.Context(), root)
		if err != nil || !slices.Contains(*trace, inner) || !syncedOnly(*trace, root, inner) {
			t.Fatalf("ensureStoreRoot under search-only %s returned %v with syncs %q; want %s synced and no sync at or above %s", outer, err, *trace, inner, outer)
		}
	})
	t.Run("other_device_ancestor_stops_walk", func(t *testing.T) {
		base := t.TempDir()
		target, err := os.MkdirTemp("/dev/shm", "codegraph-bases-store-")
		if err != nil {
			t.Skipf("UNKNOWN: no directory on another device: %v", err)
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(target); err != nil {
				t.Error(err)
			}
		})
		var baseStat, targetStat unix.Stat_t
		if err := errors.Join(unix.Stat(base, &baseStat), unix.Stat(target, &targetStat)); err != nil {
			t.Fatal(err)
		}
		if baseStat.Dev == targetStat.Dev {
			t.Skipf("UNKNOWN: %s and %s share device %d", base, target, baseStat.Dev)
		}
		if err := unix.Faccessat(unix.AT_FDCWD, base, unix.W_OK|unix.X_OK, unix.AT_EACCESS); err != nil {
			t.Fatalf("the other-device ancestor %s must be writable for this control: %v", base, err)
		}
		link := filepath.Join(base, "link")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		root := filepath.Join(link, "store")
		trace := recordStoreRootSyncs(t, "")
		err = ensureStoreRoot(t.Context(), root)
		if err != nil || !slices.Contains(*trace, link) || !syncedOnly(*trace, root, link) {
			t.Fatalf("ensureStoreRoot through %s on device %d returned %v with syncs %q; want %s synced and no sync of the writable ancestor %s on device %d", link, targetStat.Dev, err, *trace, link, base, baseStat.Dev)
		}
	})
}
