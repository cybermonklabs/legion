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
