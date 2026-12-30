//go:build testhooks

package codegraphbases

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type prepareMarkerContender struct {
	context.Context
	cancel    context.CancelFunc
	t         *testing.T
	file      *os.File
	mu        sync.Mutex
	competing bool
	acquired  bool
	waited    bool
}

func (c *prepareMarkerContender) compete() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.competing = true
}

func (c *prepareMarkerContender) stop() (acquired, waited bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.competing = false
	return c.acquired, c.waited
}

func (c *prepareMarkerContender) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.competing && !c.acquired {
		err := unix.Flock(int(c.file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		switch {
		case err == nil:
			c.acquired = true
			c.t.Logf("competing fetch.lock acquired after Prepare released it at %s", time.Now().UTC().Format(time.RFC3339Nano))
		case !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR):
			c.t.Errorf("independent fetch.lock holder after publication: %v", err)
		}
	}
	return c.Context.Err()
}

func (c *prepareMarkerContender) Done() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.competing && c.acquired && !c.waited {
		var stack [8192]byte
		trace := string(stack[:runtime.Stack(stack[:], false)])
		if strings.Contains(trace, ".awaitLockMode(") {
			c.waited = true
			c.t.Logf("production lock retry with competing fetch.lock held at %s; canceling its context\n%s", time.Now().UTC().Format(time.RFC3339Nano), trace)
			c.cancel()
		}
	}
	return c.Context.Done()
}

// Not parallel: the directory sync and install hooks are package globals.
func TestPrepareReturnsPublishedGeneration(t *testing.T) {
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
	for _, name := range []string{"Unblocked", "CompetingHolder", "MarkerRemovalFailure"} {
		t.Run(name, func(t *testing.T) {
			f := newRepositoryAncestorFixture(t, prepareInstall, true)
			checkout, err := filepath.EvalSymlinks(f.checkout)
			if err != nil {
				t.Fatal(err)
			}
			generation := f.install.entry.Generation
			base := filepath.Join(f.dirs[4], "bases", generation)
			marker := filepath.Join(f.dirs[4], "disk-low", fmt.Sprintf("%x", sha256.Sum256([]byte(checkout))))
			if name == "MarkerRemovalFailure" {
				lifecycleWrite(t, filepath.Join(marker, "retained"), "fixture")
			} else {
				lifecycleWrite(t, marker, "")
			}
			lockPath := filepath.Join(f.consumer.Root, objectTestRepo, "fetch.lock")
			if err := os.MkdirAll(filepath.Dir(lockPath), 0700); err != nil {
				t.Fatal(err)
			}
			file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			probe := &prepareMarkerContender{Context: ctx, cancel: cancel, t: t, file: file}
			newest := filepath.Join(f.dirs[4], "newest")
			previous := directorySyncForTest
			defer func() { directorySyncForTest = previous }()
			var published bool
			directorySyncForTest = func(dir *os.File) error {
				if err := dir.Sync(); err != nil {
					return err
				}
				if published || dir.Name() != f.dirs[4] {
					return nil
				}
				body, err := os.ReadFile(newest)
				if errors.Is(err, os.ErrNotExist) {
					return nil
				}
				if err != nil || string(body) != generation+"\n" {
					t.Fatalf("newest = %q, %v, want %s", body, err, generation)
				}
				assertPrepareContractBase(t, base, f.install)
				overlays := filepath.Join(f.dirs[4], "overlays")
				entries, err := os.ReadDir(overlays)
				if err != nil || len(entries) != 1 {
					t.Fatalf("published checkout registrations = %v, %v, want one", entries, err)
				}
				body, err = os.ReadFile(filepath.Join(overlays, entries[0].Name()))
				if err != nil {
					t.Fatal(err)
				}
				var record checkoutRegistration
				if err := json.Unmarshal(body, &record); err != nil || record.Checkout != checkout ||
					record.Generation != generation || record.Engine != f.install.engine.Hash || record.LastCommand <= 0 {
					t.Fatalf("published checkout registration = %+v, %v", record, err)
				}
				if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
					t.Fatalf("independent fetch.lock probe during publication = %v, want EWOULDBLOCK", err)
				}
				if err := ctx.Err(); err != nil {
					t.Fatalf("context ended before publication: %v", err)
				}
				published = true
				t.Logf("installed and registered newest generation=%s under fetch.lock with live context at %s", generation, time.Now().UTC().Format(time.RFC3339Nano))
				if name == "CompetingHolder" {
					probe.compete()
				}
				return nil
			}

			got, err := f.consumer.Prepare(probe, checkout)
			acquired, waited := probe.stop()
			if !published {
				t.Fatalf("Prepare returned before publishing a generation: %+v, %v", got, err)
			}
			_, markerErr := os.Stat(marker)
			t.Logf("Prepare returned generation=%s downloaded=%d seconds=%.3f error=%v canceled=%t competing=%t waited=%t markerPresent=%t at %s",
				got.Generation, got.DownloadedBytes, got.Seconds, err, errors.Is(err, context.Canceled), acquired, waited, markerErr == nil, time.Now().UTC().Format(time.RFC3339Nano))
			if name == "CompetingHolder" && !acquired {
				t.Fatalf("no competing holder took fetch.lock between publication and the return of Prepare: %+v, %v", got, err)
			}
			if name == "MarkerRemovalFailure" {
				var pathErr *os.PathError
				if !errors.As(err, &pathErr) || pathErr.Op != "unlink" || pathErr.Path != marker {
					t.Fatalf("Prepare did not report the marker removal error: %+v, %v", got, err)
				}
				return
			}
			if err != nil || got.Generation != generation || got.Store != f.dirs[1] || got.DownloadedBytes != f.install.entry.Database.Size {
				t.Fatalf("Prepare did not return the published generation successfully: %+v, %v", got, err)
			}
			lifecycleExists(t, marker, false)
		})
	}
}
