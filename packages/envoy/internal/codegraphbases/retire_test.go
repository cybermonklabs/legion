package codegraphbases

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func retireFixture(t *testing.T) (Consumer, string, string, string) {
	t.Helper()
	checkout, err := os.MkdirTemp("", "retire-checkout-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(checkout) })
	if err := os.Chmod(checkout, 0755); err != nil {
		t.Fatal(err)
	}
	checkout, err = filepath.EvalSymlinks(checkout)
	if err != nil {
		t.Fatal(err)
	}
	initConsumerGitFixture(t, checkout)
	index := filepath.Join(checkout, ".fixture-index")
	for _, suffix := range []string{"", "-wal", "-shm", ".flock"} {
		lifecycleWrite(t, filepath.Join(index, "codegraph.db"+suffix), "legacy")
	}
	indexed := filepath.Join(checkout, "indexed.go")
	if err := os.WriteFile(indexed, []byte("original\n"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LIFECYCLE_CHECKOUT", checkout)
	t.Setenv("LIFECYCLE_INDEX_PATH", index)
	store := t.TempDir()
	t.Setenv("LIFECYCLE_GC_LOCK", filepath.Join(store, "gc.lock"))
	c := Consumer{Root: store, CodeGraph: lifecycleCLI(t, `
[ "$PWD" = "$LIFECYCLE_CHECKOUT" ] && [ "$1" = status ] && [ "$2" = --json ] || exit 11
if [ "$#" -eq 2 ]; then
  printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
  exit 0
fi
[ "$#" -eq 3 ] && [ "$3" = --verify-content ] || exit 12
result=0
flock -s -n -E 77 "$LIFECYCLE_INDEX_PATH/codegraph.db.flock" true || result=$?
[ "$result" -eq 77 ] || exit 13
if [ -f "$LIFECYCLE_GC_LOCK" ]; then
  flock -n "$LIFECYCLE_GC_LOCK" true || exit 14
fi
if [ "$(id -u)" -eq 0 ]; then
  result=0
  contents=$(setpriv --reuid=65534 --regid=65534 --clear-groups sh -c '[ "$(id -u)" -ne 0 ] && exec cat indexed.go') || result=$?
else
  result=0
  contents=$(cat indexed.go) || result=$?
fi
if [ "$result" -ne 0 ]; then
  printf 'unreadable indexed.go\n' >&2
  printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"mismatch","unreadable":["indexed.go"]}\n' "$LIFECYCLE_INDEX_PATH"
elif [ "$contents" != original ]; then
  printf 'changed indexed.go\n' >&2
  printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"mismatch","mismatched":["indexed.go"]}\n' "$LIFECYCLE_INDEX_PATH"
else
  printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"
fi
`)}
	return c, checkout, index, indexed
}

func retirePendingFile(c Consumer, checkout string) string {
	return filepath.Join(c.Root, "pending-index-deletions", fmt.Sprintf("%x.json", sha256.Sum256([]byte(checkout))))
}

func assertLegacyIndex(t *testing.T, index string, exists bool) {
	t.Helper()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		lifecycleExists(t, filepath.Join(index, "codegraph.db"+suffix), exists)
	}
	lifecycleExists(t, filepath.Join(index, "codegraph.db.flock"), true)
}

func TestRetireIndexWaitsForLegacyReaderAndReleasesBytes(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	var log bytes.Buffer
	c.Log = &log
	lockPath := filepath.Join(index, legacyLock)
	lock := lifecycleFlock(t, lockPath, unix.LOCK_SH)
	if err := os.Chmod(lockPath, 0400); err != nil {
		t.Fatal(err)
	}
	if err := c.RetireIndex(context.Background(), checkout); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, true)
	lifecycleExists(t, retirePendingFile(c, checkout), true)
	lifecycleRelease(t, lock)
	if err := c.GC(context.Background(), strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, false)
	lifecycleExists(t, retirePendingFile(c, checkout), false)
	if !strings.Contains(log.String(), "18 bytes") {
		t.Fatalf("missing freed bytes in %s", log.String())
	}
}

func TestRetireIndexFindsTheLegacyWorktreeDirectoryBesideTheOverlay(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(checkout)))
	legacy := filepath.Join(checkout, ".codegraph-worktree-"+sum[:24])
	for _, suffix := range []string{"", "-wal", "-shm", ".flock"} {
		lifecycleWrite(t, filepath.Join(legacy, "codegraph.db"+suffix), "legacy")
	}
	c.CodeGraph = lifecycleCLI(t, `
[ "$1" = status ] && [ "$2" = --json ] || exit 11
printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"
`)
	busy := lifecycleFlock(t, filepath.Join(legacy, "codegraph.db.flock"), unix.LOCK_SH)
	if err := c.RetireIndex(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, false)
	assertLegacyIndex(t, legacy, true)
	lifecycleExists(t, retirePendingFile(c, checkout), true)
	lifecycleRelease(t, busy)
	if err := c.GC(t.Context(), strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, legacy, false)
	lifecycleExists(t, retirePendingFile(c, checkout), false)
}

func TestRetireIndexKeepsUnreadableChangedFileOnDirectAndPendingChecks(t *testing.T) {
	c, checkout, index, indexed := retireFixture(t)
	var log bytes.Buffer
	c.Log = &log
	lock := lifecycleFlock(t, filepath.Join(index, "codegraph.db.flock"), unix.LOCK_SH)
	if err := c.RetireIndex(context.Background(), checkout); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, retirePendingFile(c, checkout), true)
	lifecycleRelease(t, lock)
	if err := os.WriteFile(indexed, []byte("changed\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(indexed, 0000); err != nil {
		t.Fatal(err)
	}
	if err := c.GC(context.Background(), strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, true)
	lifecycleExists(t, retirePendingFile(c, checkout), false)
	if err := c.RetireIndex(context.Background(), checkout); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, true)
	if strings.Count(log.String(), "unreadable indexed.go") != 2 {
		t.Fatalf("both locked content checks must report unreadable indexed.go, got %s", log.String())
	}
}

func TestRetireIndexRequiresExactReadySharedContentMatch(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	for _, status := range []string{
		`"mode":"local","state":"ready","contentCheck":"match"`,
		`"mode":"shared","state":"base-withdrawn","contentCheck":"match"`,
		`"mode":"shared","state":"ready","contentCheck":"mismatch"`,
		`"mode":"shared","state":"ready"`,
	} {
		t.Run(status, func(t *testing.T) {
			c.CodeGraph = lifecycleCLI(t, fmt.Sprintf("printf '{\"indexPath\":\"%%s\",%s}\\n' \"$LIFECYCLE_INDEX_PATH\"\n", status))
			if err := c.RetireIndex(context.Background(), checkout); err != nil {
				t.Fatal(err)
			}
			assertLegacyIndex(t, index, true)
		})
	}
}

func TestRetireIndexPreservesDatabaseWhenStatusPathIsOutsideCheckout(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	outside := filepath.Join(t.TempDir(), ".fixture-index")
	for _, suffix := range []string{"", "-wal", "-shm", ".flock"} {
		lifecycleWrite(t, filepath.Join(outside, "codegraph.db"+suffix), "other index")
	}
	t.Setenv("LIFECYCLE_INDEX_PATH", outside)
	if err := c.RetireIndex(context.Background(), checkout); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, outside, true)
	assertLegacyIndex(t, index, true)
}

func TestRetirementPreservesPendingRecordOnReadFailure(t *testing.T) {
	for _, phase := range []string{"checkout cancellation", "status", "verification", "pending record"} {
		t.Run(phase, func(t *testing.T) {
			c, checkout, index, _ := retireFixture(t)
			pending := retirePendingFile(c, checkout)
			content := fmt.Sprintf(`{"checkout":%q}`, checkout)
			if phase == "pending record" {
				content = "{"
			}
			lifecycleWrite(t, pending, content)
			var err error
			switch phase {
			case "checkout cancellation":
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				err = c.RetireIndex(ctx, checkout)
				if !errors.Is(err, context.Canceled) {
					t.Errorf("RetireIndex canceled checkout returned %v, want context canceled", err)
				}
			case "status":
				c.CodeGraph = lifecycleCLI(t, "exit 17\n")
				err = c.RetireIndex(t.Context(), checkout)
			case "verification":
				c.CodeGraph = lifecycleCLI(t, `if [ "$#" -ne 2 ]; then exit 17; fi
printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
`)
				err = c.RetireIndex(t.Context(), checkout)
			case "pending record":
				err = c.retryPendingRetirements(t.Context())
			}
			if err == nil {
				t.Errorf("retirement hid %s failure", phase)
			}
			if got, err := os.ReadFile(pending); err != nil || string(got) != content {
				t.Errorf("pending retirement after %s = %q, %v, want %q", phase, got, err, content)
			}
			assertLegacyIndex(t, index, true)
		})
	}
}

func TestRetryPendingRetirementsDistinguishesAbsenceFromOpaquePaths(t *testing.T) {
	for _, state := range []string{
		"missing_queue", "empty_queue", "valid_receipt", "receipt_symlink",
		"receipt_directory", "queue_symlink", "dangling_queue_symlink",
	} {
		t.Run(state, func(t *testing.T) {
			c, checkout, index, indexed := retireFixture(t)
			pending := retirePendingFile(c, checkout)
			queue := filepath.Dir(pending)
			var invalidPath, linkPath, linkTarget, backingReceipt, unrelated string
			var receipt []byte
			switch state {
			case "missing_queue":
				lifecycleExists(t, queue, false)
			case "empty_queue":
				if err := os.Mkdir(queue, 0700); err != nil {
					t.Fatal(err)
				}
			case "dangling_queue_symlink":
				invalidPath, linkPath = queue, queue
				linkTarget = filepath.Join(t.TempDir(), "missing-queue")
				lifecycleExists(t, linkTarget, false)
			default:
				lock := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
				if err := c.RetireIndex(t.Context(), checkout); err != nil {
					t.Fatalf("record pending retirement: %v", err)
				}
				lifecycleRelease(t, lock)
				var err error
				receipt, err = os.ReadFile(pending)
				if err != nil {
					t.Fatalf("read receipt from RetireIndex: %v", err)
				}
				assertLegacyIndex(t, index, true)
				switch state {
				case "valid_receipt":
					unrelated = filepath.Join(queue, "scratch")
					if err := os.Mkdir(unrelated, 0700); err != nil {
						t.Fatal(err)
					}
				case "receipt_symlink", "receipt_directory":
					invalidPath = pending
					backingReceipt = filepath.Join(t.TempDir(), filepath.Base(pending))
					if err := os.Rename(pending, backingReceipt); err != nil {
						t.Fatal(err)
					}
					if state == "receipt_symlink" {
						linkPath, linkTarget = pending, backingReceipt
					} else if err := os.Mkdir(pending, 0700); err != nil {
						t.Fatal(err)
					}
				case "queue_symlink":
					invalidPath, linkPath = queue, queue
					linkTarget = filepath.Join(t.TempDir(), "backing-queue")
					if err := os.Rename(queue, linkTarget); err != nil {
						t.Fatal(err)
					}
					backingReceipt = filepath.Join(linkTarget, filepath.Base(pending))
				}
			}
			if linkPath != "" {
				if err := os.Symlink(linkTarget, linkPath); err != nil {
					t.Fatal(err)
				}
			}

			err := c.retryPendingRetirements(t.Context())
			if invalidPath != "" {
				if err == nil || errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), invalidPath) {
					t.Errorf("retryPendingRetirements accepted opaque path %s: %v", invalidPath, err)
				}
			} else if err != nil {
				t.Errorf("retryPendingRetirements rejected %s: %v", state, err)
			}
			if linkPath != "" {
				if target, err := os.Readlink(linkPath); err != nil || target != linkTarget {
					t.Errorf("retirement link %s = %q, %v, want %q", linkPath, target, err, linkTarget)
				}
			}
			if backingReceipt != "" {
				if got, err := os.ReadFile(backingReceipt); err != nil || !bytes.Equal(got, receipt) {
					t.Errorf("backing retirement receipt %s changed: %q, %v", backingReceipt, got, err)
				}
			}
			if state == "receipt_directory" {
				if info, err := os.Lstat(pending); err != nil || !info.IsDir() {
					t.Errorf("retirement receipt directory %s changed: %v", pending, err)
				}
			}
			if state == "valid_receipt" {
				lifecycleExists(t, pending, false)
				lifecycleExists(t, unrelated, true)
			}
			if state == "missing_queue" {
				lifecycleExists(t, queue, false)
			}
			if got, err := os.ReadFile(indexed); err != nil || string(got) != "original\n" {
				t.Errorf("backing checkout file changed: %q, %v", got, err)
			}
			assertLegacyIndex(t, index, state != "valid_receipt")
		})
	}
}

func TestRetirementWaitsOnDatabaseInodeUnderDistinctSidecarLocks(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	alias := t.TempDir()
	targetDB := filepath.Join(index, legacyDatabase)
	aliasDB := filepath.Join(alias, legacyDatabase)
	if err := os.Link(targetDB, aliasDB); err != nil {
		t.Fatal(err)
	}
	aliasLock, targetLock := filepath.Join(alias, legacyLock), filepath.Join(index, legacyLock)
	lifecycleWrite(t, aliasLock, "")
	for _, pair := range []struct {
		first, second string
		same          bool
	}{{aliasDB, targetDB, true}, {aliasLock, targetLock, false}} {
		first, firstErr := os.Stat(pair.first)
		second, secondErr := os.Stat(pair.second)
		if err := errors.Join(firstErr, secondErr); err != nil || os.SameFile(first, second) != pair.same {
			t.Fatalf("inode control %s and %s, want same=%t: %v", pair.first, pair.second, pair.same, err)
		}
	}
	readerSidecar := lifecycleFlock(t, aliasLock, unix.LOCK_SH)
	probe := lifecycleFlock(t, targetLock, unix.LOCK_EX|unix.LOCK_NB)
	lifecycleRelease(t, probe)
	t.Log("both distinct sidecar locks were held at once")
	readerDB := lifecycleFlock(t, aliasDB, unix.LOCK_SH)
	if err := c.RetireIndex(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, true)
	lifecycleExists(t, retirePendingFile(c, checkout), true)
	lifecycleRelease(t, readerDB)
	lifecycleRelease(t, readerSidecar)
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, false)
	lifecycleExists(t, retirePendingFile(c, checkout), false)
}

func TestRetirementKeepsPendingWhenCheckoutCannotBeResolved(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	reader := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
	if err := c.RetireIndex(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	lifecycleRelease(t, reader)
	pending := retirePendingFile(c, checkout)
	before, err := os.ReadFile(pending)
	if err != nil {
		t.Fatal(err)
	}
	hidden := checkout + "-hidden"
	if err := os.Rename(checkout, hidden); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Rename(hidden, checkout) })
	var log bytes.Buffer
	c.Log = &log
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(pending)
	if err != nil || !bytes.Equal(before, after) || !strings.Contains(log.String(), "UNKNOWN") {
		t.Fatalf("unresolvable checkout: pending %q, read %v, log %q", after, err, log.String())
	}
	assertLegacyIndex(t, filepath.Join(hidden, filepath.Base(index)), true)
	if err := os.Rename(hidden, checkout); err != nil {
		t.Fatal(err)
	}
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, false)
	lifecycleExists(t, pending, false)
}

func TestRetirementKeepsPendingWhenLockedEnumerationLosesTheIndex(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	parked := t.TempDir()
	t.Setenv("PARKED", parked)
	c.CodeGraph = lifecycleCLI(t, `
if [ "$#" = 3 ] && [ "$DRAIN" = 1 ]; then
  for name in codegraph.db codegraph.db-wal codegraph.db-shm; do
    mv "$LIFECYCLE_INDEX_PATH/$name" "$PARKED/$name"
  done
fi
printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"
`)
	var log bytes.Buffer
	c.Log = &log
	t.Setenv("DRAIN", "1")
	if err := c.RetireIndex(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	lifecycleExists(t, pending, true)
	if output := log.String(); !strings.Contains(output, "UNKNOWN") || strings.Contains(output, "bytes unlinked") || strings.Contains(output, "freed") {
		t.Fatalf("disappearing index reported %q", output)
	}
	t.Setenv("DRAIN", "0")
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, pending, true)
	for _, name := range []string{legacyDatabase, legacyDatabase + "-wal", legacyDatabase + "-shm"} {
		if err := os.Rename(filepath.Join(parked, name), filepath.Join(index, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, false)
	lifecycleExists(t, pending, false)
	if output := log.String(); !strings.Contains(output, "18 bytes unlinked (logical file sizes") {
		t.Fatalf("completed unlink reported %q", output)
	}
}

func TestRetirementKeepsPendingWhenCollectionIsCanceledDuringVerification(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	reader := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
	if err := c.RetireIndex(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	lifecycleRelease(t, reader)
	pending := retirePendingFile(c, checkout)
	before, err := os.ReadFile(pending)
	if err != nil {
		t.Fatal(err)
	}
	regular := c.CodeGraph
	c.CodeGraph = lifecycleCLI(t, `
if [ "$#" = 3 ]; then
  touch verifying
  exec sleep 60
fi
printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- c.retryPendingRetirements(ctx) }()
	verifyMarker := filepath.Join(checkout, "verifying")
	deadline := time.After(10 * time.Second)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(verifyMarker); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		select {
		case err := <-finished:
			t.Fatalf("collector ended before starting locked verification: %v", err)
		case <-deadline:
			t.Fatal("collector did not start locked verification")
		case <-ticker.C:
		}
	}
	cancel()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("collector returned %v after cancellation", err)
		}
	case <-deadline:
		t.Fatal("collector did not stop after cancellation")
	}
	after, err := os.ReadFile(pending)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("pending record changed after cancellation: %q, %v", after, err)
	}
	assertLegacyIndex(t, index, true)
	c.CodeGraph = regular
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, false)
	lifecycleExists(t, pending, false)
}
