package codegraphbases

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
	"golang.org/x/sys/unix"
)

func retireFixture(t *testing.T) (Consumer, string, string, string) {
	t.Helper()
	parent, err := os.MkdirTemp("", "retire-parent-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(parent) })
	checkout, err := os.MkdirTemp(parent, "retire-checkout-")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{parent, checkout} {
		if err := os.Chmod(dir, 0755); err != nil {
			t.Fatal(err)
		}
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
	c := Consumer{Root: store, CodeGraph: retirementStatusCLI(t, `
[ "$PWD" = "$LIFECYCLE_CHECKOUT" ] || exit 11
if [ "$*" = 'status --json' ]; then
  printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
  exit 0
fi
[ "$*" = 'retirement-verifier --native-root-fd 3' ] || exit 12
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

func retirementStatusCLI(t *testing.T, script string) string {
	t.Helper()
	return lifecycleCLI(t, `
if [ "$*" = 'retirement-verifier --native-root-fd 3' ]; then
  IFS= read -r retirement_request
  cd -P "/proc/$$/fd/3"
  case "$retirement_request" in
    *"\"checkout\":\"$PWD\""*) ;;
    *) exit 16 ;;
  esac
fi
`+script)
}

func retirePendingFile(c Consumer, checkout string) string {
	return filepath.Join(c.Root, "pending-index-deletions", fmt.Sprintf("%x.json", sha256.Sum256([]byte(checkout))))
}

func retirementLogDigest(paths ...string) string {
	sorted := slices.Sorted(slices.Values(paths))
	return fmt.Sprintf("count=%d sha256=%x", len(paths), sha256.Sum256([]byte(strings.Join(sorted, "\x00")+"\x00")))
}

func watchRetirementOpens(t *testing.T, paths ...string) func(path string) int {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	watched := make(map[int32]string, len(paths))
	for _, path := range paths {
		wd, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN)
		if err != nil {
			unix.Close(fd)
			t.Fatalf("watch %s for opens: %v", path, err)
		}
		watched[int32(wd)] = path
	}
	events := os.NewFile(uintptr(fd), "inotify")
	var mu sync.Mutex
	counts := make(map[string]int, len(paths))
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		buf := make([]byte, 64*(unix.SizeofInotifyEvent+unix.NAME_MAX+1))
		for {
			n, err := events.Read(buf)
			if err != nil {
				return
			}
			for off := 0; off+unix.SizeofInotifyEvent <= n; {
				wd := int32(binary.NativeEndian.Uint32(buf[off:]))
				mask := binary.NativeEndian.Uint32(buf[off+4:])
				off += unix.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(buf[off+12:]))
				if mask&unix.IN_OPEN != 0 {
					mu.Lock()
					counts[watched[wd]]++
					mu.Unlock()
				}
			}
		}
	}()
	t.Cleanup(func() {
		events.Close()
		<-stopped
	})
	return func(path string) int {
		mu.Lock()
		defer mu.Unlock()
		return counts[path]
	}
}

func recordRetirementCalls(t *testing.T, c *Consumer) func() []string {
	t.Helper()
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("RETIREMENT_CALLS", calls)
	t.Setenv("RETIREMENT_RECORDED_CLI", c.CodeGraph)
	c.CodeGraph = lifecycleCLI(t, `printf '%s\n' "$*" >> "$RETIREMENT_CALLS"
exec "$RETIREMENT_RECORDED_CLI" "$@"
`)
	return func() []string {
		body, err := os.ReadFile(calls)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return strings.FieldsFunc(string(body), func(r rune) bool { return r == '\n' })
	}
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

func TestRetirementKeepsKnownDirectoryTokens(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	tokens := map[string]string{
		filepath.Join(checkout, ".codegraph-directory-id"): "0123456789abcdef0123456789abcdef",
		filepath.Join(index, ".codegraph-directory-id"):    "abcdef0123456789abcdef0123456789",
	}
	inodes := make(map[string]os.FileInfo)
	for path, token := range tokens {
		lifecycleWrite(t, path, token)
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		inodes[path] = info
	}
	var log bytes.Buffer
	c.Log = &log
	if err := c.RetireIndex(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, false)
	for path, want := range tokens {
		info, err := os.Lstat(path)
		if err != nil || !os.SameFile(info, inodes[path]) {
			t.Fatalf("retirement changed the token inode at %q: %v", path, err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("retirement changed the token at %q: %v", path, err)
		}
	}
	if !strings.Contains(log.String(), "retained 1 known CodeGraph directory token") {
		t.Fatalf("cleanup inventory did not count the retained directory token: %q", log.String())
	}
}

func TestRetireIndexFindsTheLegacyWorktreeDirectoryBesideTheOverlay(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(checkout)))
	legacy := filepath.Join(checkout, ".codegraph-worktree-"+sum[:24])
	for _, suffix := range []string{"", "-wal", "-shm", ".flock"} {
		lifecycleWrite(t, filepath.Join(legacy, "codegraph.db"+suffix), "legacy")
	}
	c.CodeGraph = retirementStatusCLI(t, `
case "$*" in
  'status --json'|'retirement-verifier --native-root-fd 3') ;;
  *) exit 11 ;;
esac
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
	lifecycleExists(t, retirePendingFile(c, checkout), true)
	if err := c.RetireIndex(context.Background(), checkout); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, true)
	if text := log.String(); strings.Count(text, "could not read its paths (count=1 sha256=") != 2 ||
		strings.Count(text, "UNKNOWN") != 2 || strings.Contains(text, "indexed.go") {
		t.Fatalf("both locked checks should summarize the unreadable file: %s", text)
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
			c.CodeGraph = retirementStatusCLI(t, fmt.Sprintf("printf '{\"indexPath\":\"%%s\",%s}\\n' \"$LIFECYCLE_INDEX_PATH\"\n", status))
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
				if err := c.QueueRetirement(t.Context(), checkout); err != nil {
					t.Fatal(err)
				}
				before, readErr := os.ReadFile(pending)
				if readErr != nil {
					t.Fatal(readErr)
				}
				content = string(before)
				c.CodeGraph = retirementStatusCLI(t, `[ "$*" = 'status --json' ] || exit 17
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

func TestRetirementDoesNotAdoptAnUnwitnessedReceiptOnRetry(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	pending := retirePendingFile(c, checkout)
	original := fmt.Sprintf(`{"checkout":%q}`, checkout)
	lifecycleWrite(t, pending, original)
	var log bytes.Buffer
	c.Log = &log
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, true)
	if got, err := os.ReadFile(pending); err != nil || string(got) != original || !strings.Contains(log.String(), "UNKNOWN") {
		t.Fatalf("retry adopted an unverified historical target: pending %q, read %v, log %q", got, err, log.String())
	}
	if err := c.RetireIndex(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, false)
	lifecycleExists(t, pending, false)
}

func TestRetirementFirstEnqueueCanRetryAReaderHeldDirectoryWithoutAToken(t *testing.T) {
	for _, tokenized := range []bool{false, true} {
		t.Run(fmt.Sprintf("tokenized=%t", tokenized), func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			c, checkout, index, _ := retireFixture(t)
			if tokenized {
				writer := lifecycleFlock(t, index, unix.LOCK_EX)
				_, err := ensureRetirementDirectoryToken(int(writer.Fd()))
				lifecycleRelease(t, writer)
				if err != nil {
					t.Fatal(err)
				}
			}
			lifecycleExists(t, filepath.Join(index, retirementDirectoryToken), tokenized)
			reader := lifecycleFlock(t, index, unix.LOCK_SH)
			defer reader.Close()
			if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			pending := retirePendingFile(c, checkout)
			lifecycleExists(t, pending, true)
			token, err := os.ReadFile(filepath.Join(index, retirementDirectoryToken))
			if err != nil || !validRetirementDirectoryToken(string(token)) {
				t.Fatalf("reader-held directory token = %q, %v", token, err)
			}
			assertLegacyIndex(t, index, true)
			lifecycleRelease(t, reader)
			if !tokenized {
				original, err := readJSONFile[pendingIndexDeletion](pending)
				target := original.Removals[filepath.Base(index)]
				if err != nil || len(original.Removals) != 1 || !validRetirementDirectoryToken(original.CheckoutToken) ||
					target.DirectoryPath != index || target.DirectoryToken != string(token) ||
					target.Database != nil || target.Marker != "" || len(target.Files) != 0 {
					t.Fatalf("expected only a checkout and directory witness, got %+v: %v", original, err)
				}
				foreign := original
				foreign.CheckoutToken = strings.Repeat("a", 32)
				if foreign.CheckoutToken == original.CheckoutToken {
					foreign.CheckoutToken = strings.Repeat("b", 32)
				}
				if err := writeJSONFile(pending, foreign); err != nil {
					t.Fatal(err)
				}
				if err := c.retryPendingRetirements(t.Context()); err != nil {
					t.Fatal(err)
				}
				lifecycleExists(t, pending, true)
				if after, err := os.ReadFile(filepath.Join(index, retirementDirectoryToken)); err != nil || !bytes.Equal(after, token) {
					t.Fatalf("forged checkout token changed the directory witness: %q, %v", after, err)
				}
				assertLegacyIndex(t, index, true)
				if err := writeJSONFile(pending, original); err != nil {
					t.Fatal(err)
				}
			}
			if err := c.retryPendingRetirements(t.Context()); err != nil {
				t.Fatal(err)
			}
			lifecycleExists(t, pending, false)
			assertLegacyIndex(t, index, false)
		})
	}
}

func TestRetirementFirstEnqueueRejectsAReplacementInsideTheSameCheckout(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		replaced, copy, opaque bool
		checkoutOnly           bool
	}{
		{name: "replaced=false"},
		{name: "replaced=true", replaced: true},
		{name: "copied-token", replaced: true, copy: true},
		{name: "copied-token-with-opaque-original", replaced: true, copy: true, opaque: true},
		{name: "checkout-witness-only", replaced: true, checkoutOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			c, checkout, fixtureIndex, _ := retireFixture(t)
			legacy := filepath.Join(checkout, ".codegraph")
			if err := os.Rename(fixtureIndex, legacy); err != nil {
				t.Fatal(err)
			}
			shared := filepath.Join(checkout, ".codegraph-worktree-"+checkoutHash(checkout)[:24])
			lifecycleWrite(t, filepath.Join(shared, "ready"), "")
			t.Setenv("LIFECYCLE_INDEX_PATH", shared)
			c.CodeGraph = retirementStatusCLI(t, `
[ "$PWD" = "$LIFECYCLE_CHECKOUT" ] && [ -f "$LIFECYCLE_INDEX_PATH/ready" ]
case "$*" in
  'status --json')
    printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
    ;;
  'retirement-verifier --native-root-fd 3')
    printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"
    ;;
  *) exit 11 ;;
esac
`)
			lifecycleExists(t, filepath.Join(legacy, retirementDirectoryToken), false)
			reader := lifecycleFlock(t, legacy, unix.LOCK_SH)
			defer reader.Close()
			pending := retirePendingFile(c, checkout)
			if tc.checkoutOnly {
				var current unix.Stat_t
				if err := unix.Stat(checkout, &current); err != nil {
					t.Fatal(err)
				}
				record := pendingIndexDeletion{Checkout: checkout, CheckoutIdentity: &retirementIdentity{uint64(current.Dev), current.Ino}}
				if err := os.MkdirAll(filepath.Dir(pending), 0700); err != nil {
					t.Fatal(err)
				}
				if err := writeJSONFile(pending, record); err != nil {
					t.Fatal(err)
				}
			} else if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			lifecycleExists(t, pending, true)
			assertLegacyIndex(t, legacy, true)
			if !tc.replaced {
				lifecycleRelease(t, reader)
				if err := c.retryPendingRetirements(t.Context()); err != nil {
					t.Fatal(err)
				}
				assertLegacyIndex(t, legacy, false)
				lifecycleExists(t, pending, false)
				return
			}

			parked := filepath.Join(checkout, ".parked-index")
			if !tc.copy {
				parked = filepath.Join(t.TempDir(), "parked")
			}
			if err := os.Rename(legacy, parked); err != nil {
				t.Fatal(err)
			}
			replacement := filepath.Join(legacy, legacyDatabase)
			lifecycleWrite(t, replacement, "different legacy database")
			lifecycleWrite(t, filepath.Join(legacy, legacyLock), "")
			if tc.copy {
				originalToken := filepath.Join(parked, retirementDirectoryToken)
				body, err := os.ReadFile(originalToken)
				if err != nil || !validRetirementDirectoryToken(string(body)) {
					t.Fatalf("original directory token: %q, %v", body, err)
				}
				lifecycleWrite(t, filepath.Join(legacy, retirementDirectoryToken), string(body))
				if tc.opaque {
					if err := os.Link(originalToken, filepath.Join(t.TempDir(), "foreign-link")); err != nil {
						t.Fatal(err)
					}
					lifecycleExists(t, filepath.Join(parked, retirementDirectoryTokenStage(string(body))), false)
				}
			}
			var log bytes.Buffer
			c.Log = &log
			if err := c.retryPendingRetirements(t.Context()); err != nil {
				t.Fatal(err)
			}
			if body, err := os.ReadFile(replacement); err != nil || string(body) != "different legacy database" {
				t.Fatalf("replay did not preserve the replacement database: %q, %v\n%s", body, err, &log)
			}
			refused := retirementLogDigest(legacy)
			if tc.copy {
				refused = retirementLogDigest(legacy, parked)
			}
			if tc.opaque {
				refused = retirementLogDigest(parked)
			}
			if tc.checkoutOnly {
				refused = pending
			}
			if !strings.Contains(log.String(), "UNKNOWN") || !strings.Contains(log.String(), refused) {
				t.Fatalf("replacement was not reported as UNKNOWN with %q: %s", refused, &log)
			}
			lifecycleExists(t, filepath.Join(legacy, retirementDirectoryToken), tc.copy)
			lifecycleExists(t, pending, true)
			assertLegacyIndex(t, parked, true)
		})
	}
}

func TestRetirementOwnerRetriesATokenlessWriterHeldDirectory(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sibling  bool
		replaced bool
	}{
		{name: "unchanged"},
		{name: "witnessed-sibling", sibling: true},
		{name: "replaced", replaced: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			c, checkout, target, _ := retireFixture(t)
			writer := lifecycleFlock(t, target, unix.LOCK_EX)
			defer writer.Close()
			sibling := filepath.Join(checkout, ".codegraph")
			var siblingReader *os.File
			if tc.sibling {
				lifecycleWrite(t, filepath.Join(sibling, legacyDatabase), "sibling database")
				siblingReader = lifecycleFlock(t, sibling, unix.LOCK_SH)
				defer siblingReader.Close()
			}

			if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Errorf("first enqueue: %v", err)
			}
			pending := retirePendingFile(c, checkout)
			record, err := readJSONFile[pendingIndexDeletion](pending)
			if err != nil || record.QueuedAt.IsZero() || retirementLatestHolder(record).Before(record.QueuedAt) {
				t.Errorf("first enqueue did not durably record the retry's queue time and its exclusive holder: %+v, %v", record, err)
			}
			removal, witnessedTarget := record.Removals[filepath.Base(target)]
			if witnessedTarget {
				t.Fatalf("lock contention created an unlink witness: %+v", removal)
			}
			if tc.sibling && !completeRetirementDirectoryIdentity(record.Removals[filepath.Base(sibling)]) {
				t.Fatalf("first enqueue did not keep the witnessed sibling: %+v", record)
			}
			lifecycleExists(t, filepath.Join(target, retirementDirectoryToken), false)
			assertLegacyIndex(t, target, true)

			var diagnostic bytes.Buffer
			owner := Consumer{Root: c.Root, CodeGraph: c.CodeGraph, Log: &diagnostic}
			if err := owner.retryPendingRetirements(t.Context()); err != nil {
				t.Fatal(err)
			}
			assertLegacyIndex(t, target, true)
			held, err := readJSONFile[pendingIndexDeletion](pending)
			if err != nil || !held.QueuedAt.Equal(record.QueuedAt) || retirementLatestHolder(held).Before(retirementLatestHolder(record)) {
				t.Errorf("held retry changed its queue time or lost its holder: %v, %v, %v", held.QueuedAt, retirementLatestHolder(held), err)
			}
			if tc.replaced {
				if err := os.Rename(target, filepath.Join(t.TempDir(), "parked")); err != nil {
					t.Fatal(err)
				}
				lifecycleWrite(t, filepath.Join(target, legacyDatabase), "replacement database")
			}
			lifecycleRelease(t, writer)
			if err := owner.retryPendingRetirements(t.Context()); err != nil {
				t.Fatal(err)
			}
			if tc.replaced {
				body, err := os.ReadFile(filepath.Join(target, legacyDatabase))
				if err != nil || string(body) != "replacement database" {
					t.Fatalf("retry changed the replacement database: %q, %v", body, err)
				}
				lifecycleExists(t, filepath.Join(target, retirementDirectoryToken), false)
				if !strings.Contains(diagnostic.String(), "UNKNOWN") || !strings.Contains(diagnostic.String(), target) {
					t.Fatalf("substitution was not reported as UNKNOWN: %s", &diagnostic)
				}
			} else {
				assertLegacyIndex(t, target, false)
			}
			lifecycleExists(t, pending, tc.sibling)
		})
	}
}

// TestRetirementEnqueueStartsDeadlineAtTheLastObservedReader checks ruling 198
// items 1 and 2 and reviewer finding M2: the hour starts at the last lock attempt
// that found the reader, and -wal and -shm files left after the last close do not
// move the deadline to the first later attempt that finds the index free.
func TestRetirementEnqueueStartsDeadlineAtTheLastObservedReader(t *testing.T) {
	for _, tc := range []struct{ name, lock string }{
		{"directory", "."},
		{"sidecar", "codegraph.db.flock"},
		{"database", "codegraph.db"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, _ := retireFixture(t)
			fake := clocktest.New(time.Date(2000, 1, 2, 1, 0, 0, 0, time.UTC))
			c.retirementClock = fake
			var log bytes.Buffer
			c.Log = &log
			c.CodeGraph = retirementStatusCLI(t, `
case "$*" in
  'status --json') printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH" ;;
  'retirement-verifier --native-root-fd 3')
    printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"pending","verificationCheckpoint":{"cursor":"%s","checkedFiles":1,"reason":"time-cap"}}\n' "$LIFECYCLE_INDEX_PATH" "$R8_DEADLINE_TEST_CURSOR"
    ;;
  *) exit 11 ;;
esac
`)
			t.Setenv("R8_DEADLINE_TEST_CURSOR", "first-pass")
			reader := lifecycleFlock(t, filepath.Join(index, tc.lock), unix.LOCK_SH)
			pending := retirePendingFile(c, checkout)
			readReceipt := func() pendingIndexDeletion {
				t.Helper()
				record, err := readJSONFile[pendingIndexDeletion](pending)
				if err != nil {
					t.Fatal(err)
				}
				return record
			}
			for range 2 {
				if err := c.QueueRetirement(t.Context(), checkout); err != nil {
					t.Fatal(err)
				}
				record := readReceipt()
				if len(record.Removals) != 1 || len(record.RetryTargets) != 0 {
					t.Fatalf("expected one witnessed index while the reader held the %s lock: %+v", tc.name, record)
				}
				fake.Advance(time.Hour)
			}
			lastHeld := fake.Now()
			if err := c.GC(t.Context(), strings.Repeat("a", 64)); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(log.String(), "still pending past its retirement deadline") {
				t.Fatalf("the hour ran while a reader held the %s lock: %s", tc.name, &log)
			}
			assertLegacyIndex(t, index, true)
			if err := reader.Close(); err != nil {
				t.Fatal(err)
			}
			lifecycleWrite(t, filepath.Join(index, legacyDatabase+"-wal"), "left after the last close")
			deadline := lastHeld.Add(time.Hour)
			want := "still pending past its retirement deadline " + deadline.Format(time.RFC3339)

			fake.Advance(15 * time.Minute)
			collector := c
			collect := func() {
				t.Helper()
				if err := collector.GC(t.Context(), strings.Repeat("a", 64)); err != nil {
					t.Fatal(err)
				}
			}
			checkReceipt := func(cursor string) {
				t.Helper()
				record := readReceipt()
				if record.VerificationCheckpoint == nil || record.VerificationCheckpoint.Cursor != cursor {
					t.Fatalf("retry did not persist checkpoint %q: %+v", cursor, record.VerificationCheckpoint)
				}
			}
			collect()
			checkReceipt("first-pass")
			collector = Consumer{Root: c.Root, CodeGraph: c.CodeGraph, Log: &log, retirementClock: fake}

			t.Setenv("R8_DEADLINE_TEST_CURSOR", "second-pass")
			fake.Advance(deadline.Sub(fake.Now()) - time.Second)
			collect()
			checkReceipt("second-pass")
			if strings.Contains(log.String(), "still pending past its retirement deadline") {
				t.Fatalf("deadline reported before %s: %s", deadline.Format(time.RFC3339), &log)
			}

			fake.Advance(time.Second)
			collect()
			if !strings.Contains(log.String(), want) {
				t.Fatalf("overdue deadline did not report %q: %s", want, &log)
			}
			checkReceipt("second-pass")
			assertLegacyIndex(t, index, true)
		})
	}
}

func TestRetirementCompletesWitnessedSiblingWithoutDiscardingAnUnwitnessedTarget(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	c, checkout, witnessed, _ := retireFixture(t)
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	record, err := readJSONFile[map[string]json.RawMessage](pending)
	if err != nil {
		t.Fatal(err)
	}
	unwitnessed := filepath.Join(checkout, ".codegraph")
	legacyDB := filepath.Join(unwitnessed, legacyDatabase)
	lifecycleWrite(t, legacyDB, "unwitnessed database")
	record["discovery"] = json.RawMessage(`[".codegraph"]`)
	if err := writeJSONFile(pending, record); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	c.Log = &log
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, witnessed, false)
	lifecycleExists(t, legacyDB, true)
	lifecycleExists(t, filepath.Join(unwitnessed, retirementDirectoryToken), false)
	remaining, err := readJSONFile[map[string]json.RawMessage](pending)
	if err != nil || !bytes.Equal(remaining["discovery"], record["discovery"]) || len(remaining["removals"]) != 0 {
		t.Fatalf("replay did not retain only the unverified target: %+v, %v", remaining, err)
	}
	if want := retirementLogDigest(".codegraph"); !strings.Contains(log.String(), "UNKNOWN") || !strings.Contains(log.String(), want) {
		t.Fatalf("unwitnessed target lacked an UNKNOWN diagnostic with %q: %s", want, &log)
	}

	alias := filepath.Join(checkout, ".codegraph-worktree-"+checkoutHash(checkout)[:24])
	if err := os.Symlink(filepath.Base(unwitnessed), alias); err != nil {
		t.Fatal(err)
	}
	if err := c.QueueRetirement(t.Context(), checkout); !errors.Is(err, errRetirementUnknown) {
		t.Fatalf("reenqueue accepted an aliased target without a saved witness: %v", err)
	}
	remaining, err = readJSONFile[map[string]json.RawMessage](pending)
	if err != nil || !bytes.Equal(remaining["discovery"], record["discovery"]) || len(remaining["removals"]) != 0 {
		t.Fatalf("reenqueue recorded an alias for the unverified target: %+v, %v", remaining, err)
	}
	lifecycleExists(t, filepath.Join(unwitnessed, retirementDirectoryToken), false)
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
	hidden := filepath.Join(t.TempDir(), "hidden-checkout")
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

func TestRetirementKeepsPendingWhenTheBusyIndexIsHidden(t *testing.T) {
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
	hidden := filepath.Join(t.TempDir(), "hidden-index")
	if err := os.Rename(index, hidden); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	c.Log = &log
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(pending)
	if err != nil || !bytes.Equal(before, after) || !strings.Contains(log.String(), "UNKNOWN") {
		t.Errorf("hidden index with the original checkout still visible: pending %q, read %v, log %q", after, err, log.String())
	}
	assertLegacyIndex(t, hidden, true)
	if err := os.Rename(hidden, index); err != nil {
		t.Fatal(err)
	}
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, false)
	lifecycleExists(t, pending, false)
}

func TestRetirementCollectsTheVisibleIndexWhileAnotherIsHidden(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	other := filepath.Join(checkout, ".codegraph")
	for _, name := range legacyIndexNames {
		lifecycleWrite(t, filepath.Join(other, name), "legacy")
	}
	lifecycleWrite(t, filepath.Join(other, legacyLock), "")
	c.CodeGraph = retirementStatusCLI(t, `printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"`)
	first := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
	second := lifecycleFlock(t, filepath.Join(other, legacyLock), unix.LOCK_SH)
	if err := c.RetireIndex(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	lifecycleRelease(t, first)
	lifecycleRelease(t, second)
	hidden := filepath.Join(t.TempDir(), "hidden-index")
	if err := os.Rename(other, hidden); err != nil {
		t.Fatal(err)
	}
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, false)
	assertLegacyIndex(t, hidden, true)
	pending := retirePendingFile(c, checkout)
	lifecycleExists(t, pending, true)
	lifecycleExists(t, pending+".attempt", false)
	if err := os.Rename(hidden, other); err != nil {
		t.Fatal(err)
	}
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, other, false)
	lifecycleExists(t, pending, false)
}

func TestRetirementScopesDiscoveryAroundMarkedSiblings(t *testing.T) {
	for _, scenario := range []string{"distinct", "equal-token", "missing-token", "visible", "visible-alias"} {
		t.Run(scenario, func(t *testing.T) {
			t.Setenv("CODEGRAPH_DIR", "")
			c, checkout, index, _ := retireFixture(t)
			sibling := filepath.Join(checkout, ".codegraph")
			for _, name := range legacyIndexNames {
				lifecycleWrite(t, filepath.Join(sibling, name), "legacy")
			}
			lifecycleWrite(t, filepath.Join(sibling, legacyLock), "")
			normal := retirementStatusCLI(t, `printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"`)
			c.CodeGraph = normal
			visibleReader := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
			siblingReader := lifecycleFlock(t, filepath.Join(sibling, legacyLock), unix.LOCK_SH)
			if err := c.RetireIndex(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			lifecycleRelease(t, siblingReader)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			db := filepath.Join(sibling, legacyDatabase)
			if err := c.RetireIndex(cancelAfterLegacyDatabaseUnlink{Context: ctx, cancel: cancel, database: db}, checkout); !errors.Is(err, context.Canceled) {
				t.Fatalf("interrupt retirement of the sibling after main unlink: %v", err)
			}
			lifecycleRelease(t, visibleReader)
			pending := retirePendingFile(c, checkout)
			collect := func() error { return c.retryPendingRetirements(t.Context()) }
			if scenario == "visible" {
				reader := lifecycleFlock(t, filepath.Join(sibling, legacyLock), unix.LOCK_SH)
				c.CodeGraph = lifecycleCLI(t, ": > discovery\nexit 17")
				if err := collect(); err != nil {
					t.Fatal(err)
				}
				assertLegacyIndex(t, index, true)
				lifecycleExists(t, filepath.Join(checkout, "discovery"), false)
				if _, err := os.Stat(pending + ".attempt"); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("visible unresolved recovery stamped a shared attempt: stat %v", err)
				}
				lifecycleRelease(t, reader)
			}
			held := filepath.Join(t.TempDir(), "hidden-marked-index")
			if err := os.Rename(sibling, held); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(held, retirementMarker)
			lifecycleExists(t, marker, true)
			lifecycleExists(t, filepath.Join(held, retirementAlias), true)
			lifecycleExists(t, filepath.Join(held, legacyDatabase), false)
			name := filepath.Base(sibling)
			if scenario == "equal-token" || scenario == "missing-token" || scenario == "visible-alias" {
				receipt, err := readJSONFile[map[string]json.RawMessage](pending)
				if err != nil {
					t.Fatal(err)
				}
				var removals map[string]map[string]json.RawMessage
				if err := json.Unmarshal(receipt["removals"], &removals); err != nil {
					t.Fatal(err)
				}
				switch scenario {
				case "equal-token":
					removals[name]["directoryToken"] = removals[filepath.Base(index)]["directoryToken"]
				case "missing-token":
					delete(removals[name], "directoryToken")
				case "visible-alias":
					alias := ".codegraph-alias"
					if err := os.Symlink(held, filepath.Join(checkout, alias)); err != nil {
						t.Fatal(err)
					}
					removals[name]["aliases"] = json.RawMessage(`[".codegraph",".codegraph-alias"]`)
					reader := lifecycleFlock(t, filepath.Join(held, legacyLock), unix.LOCK_SH)
					defer lifecycleRelease(t, reader)
				}
				receipt["removals"], err = json.Marshal(removals)
				if err != nil {
					t.Fatal(err)
				}
				if err := writeJSONFile(pending, receipt); err != nil {
					t.Fatal(err)
				}
			}
			before := readRetirementRemovalBytes(t, pending, name)
			c.CodeGraph = retirementStatusCLI(t, `
: > discovery
case "$retirement_request" in
  *'"directory":".fixture-index"'*) ;;
  *) exit 11 ;;
esac
test "$*" = 'retirement-verifier --native-root-fd 3' || exit 12
if flock -s -n "$LIFECYCLE_INDEX_PATH/codegraph.db.flock" -c true; then exit 13; fi
printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"
`)
			var log bytes.Buffer
			c.Log = &log
			if err := collect(); err != nil {
				t.Fatal(err)
			}
			lifecycleExists(t, pending+".attempt", false)
			lifecycleExists(t, marker, true)
			lifecycleExists(t, filepath.Join(held, retirementAlias), true)
			if scenario != "distinct" && scenario != "visible" {
				assertLegacyIndex(t, index, true)
				lifecycleExists(t, filepath.Join(checkout, "discovery"), false)
				lifecycleExists(t, pending, true)
				if want := retirementLogDigest(name, filepath.Base(index)); scenario == "equal-token" && (!strings.Contains(log.String(), "directory token") || !strings.Contains(log.String(), want)) {
					t.Fatalf("equal directory tokens were not refused as shared by %s: %q", want, log.String())
				}
				return
			}
			if _, err := os.Stat(filepath.Join(index, legacyDatabase)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("distinct hidden marked sibling blocked scoped retirement: stat %v, log %q", err, log.String())
			}
			assertLegacyIndex(t, index, false)
			lifecycleExists(t, filepath.Join(checkout, "discovery"), true)
			if after := readRetirementRemovalBytes(t, pending, name); !bytes.Equal(before, after) {
				t.Fatalf("visible retirement rewrote hidden recovery: was %s, got %s", before, after)
			}
			if !strings.Contains(log.String(), "one-hour retirement deadline at risk") || !strings.Contains(log.String(), sibling) {
				t.Fatalf("hidden marked recovery did not report the deadline risk for %q: %q", sibling, log.String())
			}
			record, err := readJSONFile[pendingIndexDeletion](pending)
			if err != nil || record.ConservativeRollbacks != 1 {
				t.Fatalf("hidden marked recovery was not counted: record %+v, read %v", record, err)
			}
			log.Reset()
			if err := c.retryPendingRetirements(t.Context()); err != nil {
				t.Fatal(err)
			}
			record, err = readJSONFile[pendingIndexDeletion](pending)
			if err != nil || record.ConservativeRollbacks != 2 || !strings.Contains(log.String(), sibling) {
				t.Fatalf("all-hidden follow-up did not recount %q: record %+v, read %v, log %q", sibling, record, err, log.String())
			}
			if after := readRetirementRemovalBytes(t, pending, name); !bytes.Equal(before, after) {
				t.Fatalf("all-hidden follow-up rewrote the recovery: was %s, got %s", before, after)
			}
			if err := os.Rename(held, sibling); err != nil {
				t.Fatal(err)
			}
			c.CodeGraph = normal
			if err := c.retryPendingRetirements(t.Context()); err != nil {
				t.Fatal(err)
			}
			assertLegacyIndex(t, sibling, false)
			lifecycleExists(t, pending, false)
		})
	}
}

func TestRetirementScopedTargetRefusesAHiddenSiblingWithItsToken(t *testing.T) {
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(checkout, ".fixture-index")
	if err := os.Mkdir(index, 0755); err != nil {
		t.Fatal(err)
	}
	open := func(path string) int {
		fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { unix.Close(fd) })
		return fd
	}
	token, err := ensureRetirementDirectoryToken(open(index))
	if err != nil {
		t.Fatal(err)
	}
	checkoutDir := open(checkout)
	scoped := retirementRemoval{DirectoryPath: index, DirectoryToken: token}
	sibling := func(token string) map[string]retirementRemoval {
		return map[string]retirementRemoval{".codegraph": {DirectoryPath: filepath.Join(checkout, ".codegraph"), DirectoryToken: token, Aliases: []string{".codegraph"}}}
	}
	if err := verifyIndependentRetirementTarget(checkout, checkoutDir, ".fixture-index", scoped, sibling(strings.Repeat("0", 32))); err != nil {
		t.Fatalf("a hidden sibling with its own token blocked scoped retirement: %v", err)
	}
	err = verifyIndependentRetirementTarget(checkout, checkoutDir, ".fixture-index", scoped, sibling(token))
	if !errors.Is(err, errRetirementUnknown) || !strings.Contains(err.Error(), ".codegraph") {
		t.Fatalf("a hidden sibling that holds the scoped index's token did not block it: %v", err)
	}
}

func readRetirementRemovalBytes(t *testing.T, pending string, name string) json.RawMessage {
	t.Helper()
	receipt, err := readJSONFile[struct {
		Removals map[string]json.RawMessage `json:"removals"`
	}](pending)
	if err != nil || len(receipt.Removals[name]) == 0 {
		t.Fatalf("no removal record for %q: %v", name, err)
	}
	return receipt.Removals[name]
}

func TestRetirementDoesNotCancelWhenTheBusyIndexWasReplaced(t *testing.T) {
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
	hidden := index + "-hidden"
	if err := os.Rename(index, hidden); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(index, 0700); err != nil {
		t.Fatal(err)
	}
	c.CodeGraph = lifecycleCLI(t, `printf '{"indexPath":"%s","mode":"local","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"`)
	var log bytes.Buffer
	c.Log = &log
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(pending)
	if err != nil || !bytes.Equal(before, after) || !strings.Contains(log.String(), "UNKNOWN") {
		t.Errorf("a different directory canceled the pending record: pending %q, read %v, log %q", after, err, log.String())
	}
	if err := os.Remove(index); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(hidden, index); err != nil {
		t.Fatal(err)
	}
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, true)
	lifecycleExists(t, pending, false)
}

func TestRetirementDoesNotCancelWhenLockedStatusNamesAnotherIndex(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	before, err := os.ReadFile(pending)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(checkout, ".other-index")
	if err := os.Mkdir(other, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("R8_LOCKED_STATUS_INDEX_PATH", other)
	c.CodeGraph = retirementStatusCLI(t, `
if [ "$*" = 'retirement-verifier --native-root-fd 3' ]; then
  : > locked-local-status
  printf '{"indexPath":"%s","mode":"local","state":"ready"}\n' "$R8_LOCKED_STATUS_INDEX_PATH"
else
  printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
fi
`)
	var log bytes.Buffer
	c.Log = &log
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(checkout, "locked-local-status"), true)
	after, err := os.ReadFile(pending)
	if err != nil || !bytes.Equal(before, after) || !strings.Contains(log.String(), "UNKNOWN") {
		t.Errorf("locked local status for %q canceled the receipt for %q: receipt %q, error %v, log %q", other, index, after, err, log.String())
	}
	lifecycleExists(t, pending+".attempt", false)
	assertLegacyIndex(t, index, true)

	t.Setenv("R8_LOCKED_STATUS_INDEX_PATH", index)
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, true)
	lifecycleExists(t, pending, false)
}

func TestRetirementBirthTimeIsDiagnosticOnProcfs(t *testing.T) {
	dir, err := os.Open("/proc/self")
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	db, err := os.Open("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var dirStat, dbStat unix.Stat_t
	var birthStat unix.Statx_t
	if err := errors.Join(unix.Fstat(int(dir.Fd()), &dirStat), unix.Fstat(int(db.Fd()), &dbStat),
		unix.Statx(int(db.Fd()), "", unix.AT_EMPTY_PATH, unix.STATX_BTIME, &birthStat)); err != nil {
		t.Fatal(err)
	}
	if dirStat.Dev != dbStat.Dev || birthStat.Mask&unix.STATX_BTIME != 0 {
		t.Fatalf("UNKNOWN: /proc control returned devices %d and %d, birth mask 0x%x", dirStat.Dev, dbStat.Dev, birthStat.Mask)
	}
	t.Logf("actual procfs STATX_BTIME returned mask 0x%x", birthStat.Mask)
	if _, err := retirementFileBirth(int(db.Fd()), "database"); err == nil || !strings.Contains(err.Error(), "database creation time is unavailable") {
		t.Fatalf("birth-time diagnostic did not report the missing STATX_BTIME bit: %v", err)
	}
	if err := verifyRetirementFilesystem(int(dir.Fd()), retirementIdentity{uint64(dirStat.Dev), dirStat.Ino},
		retirementIdentity{uint64(dbStat.Dev), dbStat.Ino}); err != nil {
		t.Fatalf("filesystem identity check required the birth-time diagnostic: %v", err)
	}
}

func TestRetirementClearsACompletedReceiptAfterAliasUnlink(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	db := filepath.Join(index, legacyDatabase)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := c.RetireIndex(cancelAfterLegacyDatabaseUnlink{Context: ctx, cancel: cancel, database: db, all: true}, checkout); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted unlink returned %v", err)
	}
	assertLegacyIndex(t, index, false)
	pending := retirePendingFile(c, checkout)
	body, err := os.ReadFile(pending)
	if err != nil || !bytes.Contains(body, []byte(`"complete":true`)) {
		t.Fatalf("completion was not durably recorded before alias removal: %q, %v", body, err)
	}
	for _, suffix := range []string{"-shm", "-wal", ""} {
		if err := os.Remove(filepath.Join(index, ".codegraph.db.retiring"+suffix)); err != nil {
			t.Fatal(err)
		}
	}
	var log bytes.Buffer
	c.Log = &log
	wal := db + "-wal"
	lifecycleWrite(t, wal, "another WAL")
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantWAL := fmt.Sprintf("retire-index %q: UNKNOWN legacy index retirement: legacy entries were visible before locking completed retirement in %q\n", checkout, index)
	if log.String() != wantWAL {
		t.Fatalf("terminal retirement did not detect a WAL on its own: %q", log.String())
	}
	lifecycleExists(t, pending, true)
	lifecycleExists(t, wal, true)
	if err := os.Remove(wal); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing-target", wal); err != nil {
		t.Fatal(err)
	}
	log.Reset()
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantUnreadable := fmt.Sprintf("retire-index %q: UNKNOWN legacy index retirement: enumerate legacy entries in %q: unsupported legacy index entry %q\n", checkout, index, "codegraph.db-wal")
	if log.String() != wantUnreadable {
		t.Fatalf("terminal retirement did not report the failed inventory: %q", log.String())
	}
	lifecycleExists(t, pending, true)
	if got, err := os.Readlink(wal); err != nil || got != "missing-target" {
		t.Fatalf("malformed WAL entry was touched: %q, %v", got, err)
	}
	if err := os.Remove(wal); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(index, retirementMarker)
	stage := filepath.Join(index, retirementMarkerStagePrefix+"owned")
	if err := os.Link(marker, stage); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(index, retirementMarkerStagePrefix+"unrelated")
	lifecycleWrite(t, unrelated, "unrelated")
	log.Reset()
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, pending, false)
	assertLegacyIndex(t, index, false)
	lifecycleExists(t, marker, false)
	lifecycleExists(t, stage, false)
	lifecycleExists(t, unrelated, true)
	if strings.Contains(log.String(), "bytes unlinked") || !strings.Contains(log.String(), "clearing completed receipt") {
		t.Fatalf("completed retirement caused another unlink: %q", log.String())
	}
}

func TestRetirementClearsTerminalReceiptWhenDirectDiscoveryFails(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	db := filepath.Join(index, legacyDatabase)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := c.RetireIndex(cancelAfterLegacyDatabaseUnlink{Context: ctx, cancel: cancel, database: db, all: true}, checkout); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted unlink returned %v", err)
	}
	pending := retirePendingFile(c, checkout)
	lifecycleExists(t, pending, true)
	c.CodeGraph = lifecycleCLI(t, "exit 17\n")
	var log bytes.Buffer
	c.Log = &log
	err := c.RetireIndex(t.Context(), checkout)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 17 {
		t.Fatalf("direct discovery did not report the CLI failure: %v", err)
	}
	assertLegacyIndex(t, index, false)
	lifecycleExists(t, filepath.Join(index, retirementMarker), false)
	body, err := os.ReadFile(pending)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("direct discovery left a spurious receipt after terminal proof: %q, %v", body, err)
	}
}

type cancelOnRetirementState struct {
	context.Context
	cancel context.CancelFunc
	when   func() bool
}

func (c cancelOnRetirementState) Err() error {
	if c.when() {
		c.cancel()
	}
	return c.Context.Err()
}

func TestRetirementPublishesMarkerBeforeRollbackIntent(t *testing.T) {
	c, checkout, index, indexed := retireFixture(t)
	pending := retirePendingFile(c, checkout)
	receiptHas := func(phase string) func() bool {
		return func() bool {
			body, err := os.ReadFile(pending)
			return err == nil && bytes.Contains(body, []byte(phase))
		}
	}
	first, stopFirst := context.WithCancel(t.Context())
	defer stopFirst()
	if err := c.RetireIndex(cancelOnRetirementState{first, stopFirst, receiptHas(`"aliased":true`)}, checkout); !errors.Is(err, context.Canceled) {
		t.Fatalf("interruption before the initial retirement marker: %v", err)
	}
	marker := filepath.Join(index, retirementMarker)
	lifecycleExists(t, marker, false)
	assertLegacyIndex(t, index, true)
	if err := os.WriteFile(indexed, []byte("changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	second, stopSecond := context.WithCancel(t.Context())
	defer stopSecond()
	if err := c.RetireIndex(cancelOnRetirementState{second, stopSecond, receiptHas(`"restoring":true`)}, checkout); !errors.Is(err, context.Canceled) {
		t.Fatalf("interruption after recording rollback intent: %v", err)
	}
	lifecycleExists(t, marker, true)
	assertLegacyIndex(t, index, true)
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, true)
	lifecycleExists(t, marker, false)
	lifecycleExists(t, pending, false)
}

func TestRetirementReportsConsecutiveConservativeRollbacks(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	pending := retirePendingFile(c, checkout)
	db := filepath.Join(index, legacyDatabase)
	var log bytes.Buffer
	c.Log = &log
	collector := c
	collector.CodeGraph = lifecycleCLI(t, `printf '{"indexPath":"%s","mode":"unknown","state":"unknown"}\n' "$LIFECYCLE_INDEX_PATH"`)
	for n := 1; n <= 2; n++ {
		func() {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if err := c.RetireIndex(cancelAfterLegacyDatabaseUnlink{Context: ctx, cancel: cancel, database: db}, checkout); !errors.Is(err, context.Canceled) {
				t.Fatalf("interruption %d returned %v", n, err)
			}
		}()
		if err := collector.GC(t.Context(), strings.Repeat("a", 64)); err != nil {
			t.Fatalf("collect interrupted retirement %d: %v", n, err)
		}
		assertLegacyIndex(t, index, true)
		record, err := readJSONFile[pendingIndexDeletion](pending)
		if err != nil || record.ConservativeRollbacks != n {
			t.Fatalf("interruption %d recorded %d conservative rollbacks: %v", n, record.ConservativeRollbacks, err)
		}
	}
	want := fmt.Sprintf("retire-index %q: one-hour retirement deadline at risk after 2 consecutive conservative rollbacks", checkout)
	if !strings.Contains(log.String(), want) || strings.Contains(log.String(), "risk after 1 consecutive") {
		t.Fatalf("missing or premature rollback deadline diagnostic: %s", log.String())
	}
}

func TestRetirementBudgetsFreshVerificationAfterRollback(t *testing.T) {
	for _, allowance := range []time.Duration{100 * time.Millisecond, 600 * time.Millisecond} {
		t.Run(allowance.String(), func(t *testing.T) {
			c, checkout, index, _ := retireFixture(t)
			db := filepath.Join(index, legacyDatabase)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if err := c.RetireIndex(cancelAfterLegacyDatabaseUnlink{Context: ctx, cancel: cancel, database: db}, checkout); !errors.Is(err, context.Canceled) {
				t.Fatalf("interrupt a marked retirement: %v", err)
			}
			realGit, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			git := filepath.Join(bin, "git")
			if err := os.WriteFile(git, []byte(`#!/bin/sh
set -eu
if [ "$5" = rev-parse ] && [ -e "$4/.fixture-index/codegraph.db.retirement" ]; then
  : > "$4/rollback-discovery"
  until [ -e "$4/continue-rollback" ]; do sleep 0.01; done
fi
exec "$REAL_GIT" "$@"
`), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("REAL_GIT", realGit)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			deferred := allowance == 100*time.Millisecond
			t.Setenv("BLOCK_FRESH_VERIFICATION", fmt.Sprint(!deferred))
			c.CodeGraph = retirementStatusCLI(t, `
if [ "$*" = 'retirement-verifier --native-root-fd 3' ]; then
  : > fresh-verification
  if [ "$BLOCK_FRESH_VERIFICATION" = true ]; then
    until [ -e continue-verification ]; do sleep 0.01; done
  fi
fi
printf '{"indexPath":"%s/.fixture-index","mode":"shared","state":"ready","contentCheck":"match"}\n' "$PWD"
`)
			originalTimeout, originalAllowance := retirementCheckoutTimeout, retirementRecoveryAllowance
			retirementCheckoutTimeout, retirementRecoveryAllowance = time.Second, allowance
			t.Cleanup(func() {
				retirementCheckoutTimeout, retirementRecoveryAllowance = originalTimeout, originalAllowance
			})
			var log bytes.Buffer
			c.Log = &log
			queueClock := clocktest.New(time.Now())
			c.retirementClock = queueClock
			boundedRun, stopRun := context.WithTimeout(t.Context(), 10*time.Second)
			defer stopRun()
			done := make(chan error, 1)
			go func() { done <- c.retryPendingRetirements(boundedRun) }()
			poll := time.NewTicker(time.Millisecond)
			defer poll.Stop()
			await := func(marker string) {
				t.Helper()
				for {
					if _, err := os.Stat(filepath.Join(checkout, marker)); err == nil {
						return
					} else if !errors.Is(err, os.ErrNotExist) {
						t.Fatal(err)
					}
					select {
					case err := <-done:
						t.Fatalf("collector finished before %s: %v", marker, err)
					case <-boundedRun.Done():
						t.Fatalf("collector did not reach %s: %v", marker, boundedRun.Err())
					case <-poll.C:
					}
				}
			}
			await("rollback-discovery")
			queueClock.Advance(350 * time.Millisecond)
			lifecycleWrite(t, filepath.Join(checkout, "continue-rollback"), "")
			if !deferred {
				await("fresh-verification")
				queueClock.Advance(800 * time.Millisecond)
				lifecycleWrite(t, filepath.Join(checkout, "continue-verification"), "")
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-boundedRun.Done():
				t.Fatal(boundedRun.Err())
			}
			want := fmt.Sprintf("retire-index %q: one-hour retirement deadline at risk, rollback exceeded the %s recovery allowance; deferring fresh verification", checkout, allowance)
			if strings.Contains(log.String(), want) != deferred {
				t.Fatalf("wrong rollback deadline outcome: %s", log.String())
			}
			assertLegacyIndex(t, index, deferred)
			lifecycleExists(t, retirePendingFile(c, checkout), deferred)
			lifecycleExists(t, filepath.Join(checkout, "fresh-verification"), !deferred)
			lifecycleExists(t, filepath.Join(index, retirementMarker), false)
		})
	}
}

func TestRetirementClearsACanceledReceiptAfterAliasUnlink(t *testing.T) {
	c, checkout, index, indexed := retireFixture(t)
	db := filepath.Join(index, legacyDatabase)
	first, stopFirst := context.WithCancel(t.Context())
	defer stopFirst()
	if err := c.RetireIndex(cancelAfterLegacyDatabaseUnlink{Context: first, cancel: stopFirst, database: db}, checkout); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted retirement returned %v", err)
	}
	if err := os.WriteFile(indexed, []byte("changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	second, stopSecond := context.WithCancel(t.Context())
	defer stopSecond()
	pending := retirePendingFile(c, checkout)
	afterCanceled := func() bool {
		body, err := os.ReadFile(pending)
		return err == nil && bytes.Contains(body, []byte(`"canceled":true`))
	}
	if err := c.RetireIndex(cancelOnRetirementState{second, stopSecond, afterCanceled}, checkout); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted restoration returned %v", err)
	}
	assertLegacyIndex(t, index, true)
	body, err := os.ReadFile(pending)
	if err != nil || !bytes.Contains(body, []byte(`"canceled":true`)) {
		t.Fatalf("cancellation was not durably recorded before alias removal: %q, %v", body, err)
	}
	for _, suffix := range []string{"-shm", "-wal", ""} {
		if err := os.Remove(filepath.Join(index, ".codegraph.db.retiring"+suffix)); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, true)
	lifecycleExists(t, pending, false)
}

func TestRetirementCompletesAReleasedCancellation(t *testing.T) {
	for _, name := range []string{"unchanged", "marker-present", "replaced-main", "missing-proof"} {
		t.Run(name, func(t *testing.T) {
			c, checkout, index, indexed := retireFixture(t)
			db := filepath.Join(index, legacyDatabase)
			marker := filepath.Join(index, retirementMarker)
			pending := retirePendingFile(c, checkout)
			first, stopFirst := context.WithCancel(t.Context())
			defer stopFirst()
			if err := c.RetireIndex(cancelAfterLegacyDatabaseUnlink{Context: first, cancel: stopFirst, database: db}, checkout); !errors.Is(err, context.Canceled) {
				t.Fatalf("interrupt retirement after unlinking the main: %v", err)
			}
			lifecycleWrite(t, indexed, "changed\n")
			second, stopSecond := context.WithCancel(t.Context())
			defer stopSecond()
			afterRelease := func() bool {
				body, err := os.ReadFile(pending)
				_, markerErr := os.Lstat(marker)
				markerAtCut := errors.Is(markerErr, os.ErrNotExist)
				if name == "marker-present" {
					markerAtCut = markerErr == nil
				}
				return err == nil && bytes.Contains(body, []byte(`"released":true`)) && markerAtCut
			}
			if err := c.RetireIndex(cancelOnRetirementState{second, stopSecond, afterRelease}, checkout); !errors.Is(err, context.Canceled) || !afterRelease() {
				t.Fatalf("interrupt after durable release at %s cut: %v", name, err)
			}
			assertLegacyIndex(t, index, true)
			for _, link := range []string{".codegraph.db.retiring", ".codegraph.db.retiring-wal", ".codegraph.db.retiring-shm"} {
				lifecycleExists(t, filepath.Join(index, link), name == "marker-present")
			}
			before, err := os.ReadFile(pending)
			if err != nil {
				t.Fatal(err)
			}
			if name == "replaced-main" {
				if err := os.Rename(db, db+".original"); err != nil {
					t.Fatal(err)
				}
				lifecycleWrite(t, db, "replacement database")
			}
			if name == "missing-proof" {
				var receipt pendingIndexDeletion
				if err := json.Unmarshal(before, &receipt); err != nil {
					t.Fatal(err)
				}
				target := receipt.Removals[filepath.Base(index)]
				target.ReleasedFiles = nil
				receipt.Removals[filepath.Base(index)] = target
				if err := writeJSONFile(pending, receipt); err != nil {
					t.Fatal(err)
				}
				before, err = os.ReadFile(pending)
				if err != nil {
					t.Fatal(err)
				}
			}
			var log bytes.Buffer
			c.Log = &log
			if err := c.retryPendingRetirements(t.Context()); err != nil {
				t.Fatal(err)
			}
			lifecycleExists(t, marker, false)
			lifecycleExists(t, db, true)
			lifecycleExists(t, db+"-shm", true)
			lifecycleExists(t, db+"-wal", true)
			for _, link := range []string{".codegraph.db.retiring", ".codegraph.db.retiring-wal", ".codegraph.db.retiring-shm"} {
				lifecycleExists(t, filepath.Join(index, link), false)
			}
			if name == "missing-proof" {
				after, err := os.ReadFile(pending)
				if err != nil || !bytes.Equal(before, after) || !strings.Contains(log.String(), "released cancellation has no verified restored set") {
					t.Fatalf("missing release proof did not keep the receipt: read %v, log %q", err, log.String())
				}
				return
			}
			if name == "replaced-main" {
				if got, err := os.ReadFile(db); err != nil || string(got) != "replacement database" {
					t.Fatalf("terminal cleanup touched the replacement: %q, %v", got, err)
				}
			}
			if _, err := os.Stat(pending); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("terminal cleanup kept a proved release: stat %v, log %q", err, log.String())
			}
		})
	}
}

func TestRetirementDoesNotReleaseADisplacedRestoredSidecar(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	db := filepath.Join(index, legacyDatabase)
	first, stopFirst := context.WithCancel(t.Context())
	defer stopFirst()
	if err := c.RetireIndex(cancelAfterLegacyDatabaseUnlink{Context: first, cancel: stopFirst, database: db}, checkout); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupt retirement: %v", err)
	}
	pending := retirePendingFile(c, checkout)
	wal := db + "-wal"
	displaced := false
	var displaceErr error
	displaceBeforeRelease := func() bool {
		if !displaced {
			body, err := os.ReadFile(pending)
			if err == nil && bytes.Contains(body, []byte(`"canceled":true`)) {
				displaced = true
				displaceErr = os.Rename(wal, wal+".displaced")
			}
		}
		return false
	}
	var log bytes.Buffer
	c.Log = &log
	c.CodeGraph = lifecycleCLI(t, "exit 17\n")
	if err := c.RetireIndex(cancelOnRetirementState{t.Context(), func() {}, displaceBeforeRelease}, checkout); err != nil {
		t.Fatal(err)
	}
	if !displaced || displaceErr != nil {
		t.Fatalf("control missed the restored WAL before release: displaced %t, error %v", displaced, displaceErr)
	}
	body, err := os.ReadFile(pending)
	if err != nil || !bytes.Contains(body, []byte(`"canceled":true`)) || bytes.Contains(body, []byte(`"released":true`)) ||
		!strings.Contains(log.String(), "original legacy inventory differs from the unlink receipt") {
		t.Fatalf("displaced sidecar authorized release: receipt %q, read %v, log %q", body, err, log.String())
	}
	lifecycleExists(t, filepath.Join(index, retirementMarker), true)
	lifecycleExists(t, filepath.Join(index, ".codegraph.db.retiring-wal"), true)
}

func TestRetirementResumesMarkedRollbackAfterMainRelink(t *testing.T) {
	c, checkout, index, indexed := retireFixture(t)
	db := filepath.Join(index, legacyDatabase)
	original, err := os.Stat(db)
	if err != nil {
		t.Fatal(err)
	}
	first, stopFirst := context.WithCancel(t.Context())
	defer stopFirst()
	if err := c.RetireIndex(cancelAfterLegacyDatabaseUnlink{Context: first, cancel: stopFirst, database: db, wal: true}, checkout); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted retirement returned %v", err)
	}
	if err := os.WriteFile(indexed, []byte("changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	second, stopSecond := context.WithCancel(t.Context())
	defer stopSecond()
	mainPublished := func() bool { _, err := os.Stat(db); return err == nil }
	if err := c.RetireIndex(cancelOnRetirementState{second, stopSecond, mainPublished}, checkout); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted rollback returned %v", err)
	}
	path := filepath.Join(index, retirementMarker)
	lifecycleExists(t, path, true)
	lifecycleExists(t, db, true)
	lifecycleExists(t, db+"-wal", false)
	pending := retirePendingFile(c, checkout)
	body, err := os.ReadFile(pending)
	if err != nil || !bytes.Contains(body, []byte(`"restoring":true`)) {
		t.Fatalf("rollback intent was not recorded before publishing the main: %q, %v", body, err)
	}
	c.CodeGraph = lifecycleCLI(t, "exit 17\n")
	if err := c.RetireIndex(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, true)
	lifecycleExists(t, path, false)
	lifecycleExists(t, pending, true)
	after, err := os.Stat(db)
	if err != nil || !os.SameFile(original, after) {
		t.Fatalf("rollback did not restore the original main inode: %v", err)
	}
}

func TestRetirementPublicationPreservesAnOccupiedMarker(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	marker := filepath.Join(index, retirementMarker)
	lifecycleWrite(t, marker, "unowned marker\n")
	original, err := os.Stat(marker)
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	c.Log = &log
	if err := c.RetireIndex(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("retire-index %q: UNKNOWN legacy index retirement: retirement marker %q does not belong to this pending receipt\n", checkout, retirementMarker)
	if log.String() != want {
		t.Fatalf("retirement did not report the occupied marker: %q", log.String())
	}
	assertLegacyIndex(t, index, true)

	stage := filepath.Join(index, ".marker-stage")
	lifecycleWrite(t, stage, "staged marker\n")
	dir, err := os.Open(index)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := publishRetirementEntry(int(dir.Fd()), filepath.Base(stage), retirementMarker); !errors.Is(err, os.ErrExist) {
		t.Fatalf("publishing an occupied marker did not return EEXIST: %v", err)
	}
	if after, err := os.Stat(marker); err != nil || !os.SameFile(original, after) {
		t.Fatalf("publication changed the occupied inode: %v", err)
	}
	for path, contents := range map[string]string{marker: "unowned marker\n", stage: "staged marker\n"} {
		if got, err := os.ReadFile(path); err != nil || string(got) != contents {
			t.Fatalf("publication changed %q: got %q, %v", path, got, err)
		}
	}
	dest := filepath.Join(index, ".unoccupied-marker")
	staged, err := os.Stat(stage)
	if err != nil {
		t.Fatal(err)
	}
	if err := publishRetirementEntry(int(dir.Fd()), filepath.Base(stage), filepath.Base(dest)); err != nil {
		t.Fatal(err)
	}
	if published, err := os.Stat(dest); err != nil || !os.SameFile(staged, published) {
		t.Fatalf("publication of an unoccupied name did not preserve the staged inode: %v", err)
	}
	lifecycleExists(t, stage, false)
}

func TestRetirementDoesNotPublishSidecarsWhenTheMainNameIsOccupied(t *testing.T) {
	c, checkout, index, indexed := retireFixture(t)
	db := filepath.Join(index, legacyDatabase)
	first, stopFirst := context.WithCancel(t.Context())
	defer stopFirst()
	if err := c.RetireIndex(cancelAfterLegacyDatabaseUnlink{Context: first, cancel: stopFirst, database: db, wal: true}, checkout); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted retirement returned %v", err)
	}
	if err := os.WriteFile(indexed, []byte("changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	second, stopSecond := context.WithCancel(t.Context())
	defer stopSecond()
	beforePublishingMain := func() bool {
		body, err := os.ReadFile(pending)
		return err == nil && bytes.Contains(body, []byte(`"restoring":true`))
	}
	if err := c.RetireIndex(cancelOnRetirementState{second, stopSecond, beforePublishingMain}, checkout); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted rollback returned %v", err)
	}
	lifecycleExists(t, db, false)
	lifecycleWrite(t, db, "replacement database")
	before, err := os.ReadFile(pending)
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	c.Log = &log
	c.CodeGraph = lifecycleCLI(t, "exit 17\n")
	if err := c.RetireIndex(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("retire-index %q: UNKNOWN legacy index retirement: original main name %q is occupied during rollback, preserving the complete recovery set\n", checkout, legacyDatabase)
	if log.String() != want {
		t.Fatalf("rollback did not refuse the occupied main name: got %q, want %q", log.String(), want)
	}
	if got, err := os.ReadFile(db); err != nil || string(got) != "replacement database" {
		t.Fatalf("rollback touched the replacement main: %q, %v", got, err)
	}
	lifecycleExists(t, db+"-wal", false)
	for _, link := range []string{".codegraph.db.retiring", ".codegraph.db.retiring-wal", ".codegraph.db.retiring-shm"} {
		lifecycleExists(t, filepath.Join(index, link), true)
	}
	lifecycleExists(t, filepath.Join(index, retirementMarker), true)
	if after, err := os.ReadFile(pending); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("rollback changed the handoff after a no-replace refusal: %q, %v", after, err)
	}
}

type observeCollectionSnapshot struct {
	context.Context
	entered chan struct{}
	calls   atomic.Int32
}

func (c *observeCollectionSnapshot) Err() error {
	if c.calls.Add(1) == 2 {
		close(c.entered)
	}
	return c.Context.Err()
}

func TestRetirementProcessesTwentyCheckoutsWithinTheFiveWaveBudget(t *testing.T) {
	type target struct{ checkout, index string }
	checkouts := make([]target, 20)
	var c Consumer
	for i := range checkouts {
		fixture, checkout, index, _ := retireFixture(t)
		if i == 0 {
			c = fixture
		}
		checkouts[i] = target{checkout, index}
	}
	slices.SortFunc(checkouts, func(a, b target) int {
		return strings.Compare(checkoutHash(a.checkout), checkoutHash(b.checkout))
	})
	ready := checkouts[len(checkouts)-1]
	t.Setenv("READY_CHECKOUT", ready.checkout)
	c.retirementSlots = 4
	c.CodeGraph = retirementStatusCLI(t, `
if [ "$*" = 'retirement-verifier --native-root-fd 3' ]; then
  printf '%s\n' verified >> verifier-observations
fi
if [ "$*" = 'retirement-verifier --native-root-fd 3' ] && [ "$PWD" != "$READY_CHECKOUT" ]; then
  exec sleep 60
fi
printf '{"indexPath":"%s/.fixture-index","mode":"shared","state":"ready","contentCheck":"match"}\n' "$PWD"
`)
	queued := time.Date(2026, time.December, 31, 3, 0, 0, 0, time.UTC)
	queueClock := clocktest.New(queued)
	c.retirementClock = queueClock
	for _, entry := range checkouts {
		reader := lifecycleFlock(t, filepath.Join(entry.index, legacyLock), unix.LOCK_SH)
		if err := c.RetireIndex(t.Context(), entry.checkout); err != nil {
			t.Fatal(err)
		}
		lifecycleRelease(t, reader)
		if record, err := readJSONFile[pendingIndexDeletion](retirePendingFile(c, entry.checkout)); err != nil || !record.QueuedAt.Equal(queued) || !retirementLatestHolder(record).Equal(queued) {
			t.Fatalf("premise: receipt queued at %s with holder seen at %s (%v), want 2026-12-31T03:00:00Z for both", record.QueuedAt, retirementLatestHolder(record), err)
		}
	}
	previous := retirementCheckoutTimeout
	retirementCheckoutTimeout = 300 * time.Millisecond
	t.Cleanup(func() { retirementCheckoutTimeout = previous })
	var gate []*os.File
	for i := range 4 {
		path := filepath.Join(c.Root, pendingDeletions, fmt.Sprintf("collection-worker-%d.lock", i))
		lifecycleWrite(t, path, "")
		gate = append(gate, lifecycleFlock(t, path, unix.LOCK_EX))
	}
	const passBudget = 2200 * time.Millisecond
	ctx, cancel := queueClock.WithTimeout(t.Context(), passBudget)
	errs := make(chan error, 2)
	remaining := 0
	defer func() {
		cancel()
		for ; remaining > 0; remaining-- {
			<-errs
		}
	}()
	for range 2 {
		view := &observeCollectionSnapshot{Context: ctx, entered: make(chan struct{})}
		go func() { errs <- c.retryPendingRetirements(view) }()
		remaining++
		testwait.Receive(t, "the collector to snapshot the held queue", view.entered)
	}
	for _, lease := range gate {
		lifecycleRelease(t, lease)
	}
	for wave := 1; wave <= 5; wave++ {
		awaitRetirementState(t, fmt.Sprintf("%d verifier waves", wave), func() (string, bool) {
			started := 0
			for _, entry := range checkouts {
				data, err := os.ReadFile(filepath.Join(entry.checkout, "verifier-observations"))
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				switch string(data) {
				case "":
				case "verified\n":
					started++
				default:
					t.Fatalf("overlapping collectors verified %q more than once: %q", entry.checkout, data)
				}
			}
			return fmt.Sprintf("%d verifiers started", started), started >= 4*wave
		})
		if wave == 5 {
			awaitRetirementState(t, "complete retirement of the twentieth checkout", func() (string, bool) {
				_, err := os.Stat(retirePendingFile(c, ready.checkout))
				return fmt.Sprint(err), errors.Is(err, os.ErrNotExist)
			})
		}
		queueClock.Advance(retirementCheckoutTimeout)
	}
	var combined error
	for ; remaining > 0; remaining-- {
		combined = errors.Join(combined, awaitRetirementPass(t, "the collectors to finish after five simulated verifier waves", errs))
	}
	if !errors.Is(combined, context.DeadlineExceeded) {
		t.Fatalf("verifiers did not exercise their time budget: %v", combined)
	}
	if _, err := os.Stat(filepath.Join(ready.index, legacyDatabase)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the twentieth checkout did not retire within five verifier waves plus overhead: %v", err)
	}
	assertLegacyIndex(t, ready.index, false)
	for _, entry := range checkouts {
		if got, err := os.ReadFile(filepath.Join(entry.checkout, "verifier-observations")); err != nil || string(got) != "verified\n" {
			t.Fatalf("overlapping collectors ran the verifier more or less than once for %q: %q, %v", entry.checkout, got, err)
		}
	}
	for _, entry := range checkouts[:len(checkouts)-1] {
		assertLegacyIndex(t, entry.index, true)
		lifecycleExists(t, retirePendingFile(c, entry.checkout), true)
	}
}

func TestRetirementCollectorsShareFourWorkerSlots(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	c.retirementSlots = 4
	reader := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
	if err := c.RetireIndex(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	lifecycleRelease(t, reader)
	calls := recordRetirementCalls(t, &c)
	var leases []*os.File
	var slots []string
	for i := range 4 {
		path := filepath.Join(c.Root, "pending-index-deletions", fmt.Sprintf("collection-worker-%d.lock", i))
		lifecycleWrite(t, path, "")
		leases = append(leases, lifecycleFlock(t, path, unix.LOCK_EX))
		slots = append(slots, path)
	}
	opened := watchRetirementOpens(t, slots...)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	collected := make(chan error, 1)
	go func() { collected <- c.retryPendingRetirements(ctx) }()
	testwait.UntilBeforeAnswer(t, "the collector tried each of the four held slots twice", "the collector", collected, func() (int, bool) {
		rounds := opened(slots[len(slots)-1])
		return rounds, rounds >= 2
	})
	cancel()
	if err := testwait.Receive(t, "the collector waiting on four held slots stops", collected); !errors.Is(err, context.Canceled) {
		t.Fatalf("a collector waiting on four held slots returned %v, want its cancellation", err)
	}
	for _, call := range calls() {
		if strings.HasPrefix(call, "retirement-verifier") {
			t.Fatalf("a fifth collector worker ran the verifier while four slots were held: codegraph calls %q", calls())
		}
	}
	assertLegacyIndex(t, index, true)
	lifecycleRelease(t, leases[0])
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, false)
	lifecycleExists(t, retirePendingFile(c, checkout), false)
	for _, lease := range leases[1:] {
		lifecycleRelease(t, lease)
	}
}

func TestRetirementPersistsAndRepairsTheCompletedAttempt(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	reader := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
	if err := c.RetireIndex(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	initial, err := os.ReadFile(pending + ".lock")
	if err != nil || len(initial) != 0 {
		t.Fatalf("direct retirement did not create an empty receipt lock: %q, %v", initial, err)
	}
	start := time.Now()
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatalf("collector could not record the completed attempt: %v", err)
	}
	attempt := pending + ".attempt"
	stamped, err := readRetirementAttempt(attempt)
	if err != nil || stamped.At.Before(start) || stamped.At.After(time.Now()) {
		t.Fatalf("collector did not persist the completed attempt: %+v, %v", stamped, err)
	}
	if record, err := readJSONFile[pendingIndexDeletion](pending); err != nil || stamped.Revision == 0 || stamped.Revision != record.Revision {
		t.Fatalf("completed attempt recorded receipt revision %d, receipt holds %d (%v)", stamped.Revision, record.Revision, err)
	}
	assertLegacyIndex(t, index, true)
	lifecycleWrite(t, attempt, "\"incomplete")
	if err := c.retryPendingRetirements(t.Context()); !errors.Is(err, errRetirementUnknown) || !strings.Contains(err.Error(), "read completed attempt") {
		t.Fatalf("collector hid the incomplete attempt record: %v", err)
	}
	if repaired, err := readRetirementAttempt(attempt); err != nil || !repaired.At.After(stamped.At) {
		t.Fatalf("collector did not repair the attempt after fresh work: %v, %v", repaired, err)
	}
	lifecycleExists(t, pending, true)
	lifecycleRelease(t, reader)
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, false)
	lifecycleExists(t, pending, false)
	lifecycleExists(t, attempt, false)
}

func TestRetirementRetriesAReceiptRewrittenAfterItsAttempt(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	reader := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
	if err := c.RetireIndex(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	queue, err := unix.Open(filepath.Dir(pending), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(queue)
	admit := func() (int, error) { return lockRetirementWorkerSlot(queue, 0) }
	c.retirementMode = retirementCollector
	snapshot := time.Now()
	if err := c.retryRetirement(t.Context(), queue, checkout, pending, snapshot, admit, nil); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, pending+".attempt", true)
	assertLegacyIndex(t, index, true)
	attempted, err := os.ReadFile(pending)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	rewritten, err := os.ReadFile(pending)
	if err != nil || bytes.Equal(rewritten, attempted) {
		t.Fatalf("premise: the enqueue after the attempt did not rewrite the receipt: %v\n%s", err, rewritten)
	}
	lifecycleRelease(t, reader)
	if err := os.Chtimes(pending, snapshot, snapshot); err != nil {
		t.Fatal(err)
	}
	if err := c.retryRetirement(t.Context(), queue, checkout, pending, snapshot, admit, nil); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, false)
	lifecycleExists(t, pending, false)
}

func TestRetirementReportsOverdueReceiptsAcrossQueueDepths(t *testing.T) {
	c, _, _, _ := retireFixture(t)
	root := t.TempDir()
	now := time.Now()
	var last string
	for i := range 21 {
		checkout := filepath.Join(root, fmt.Sprintf("opaque-checkout-%d", i))
		pending := retirePendingFile(c, checkout)
		record := pendingIndexDeletion{Checkout: checkout, QueuedAt: now.Add(-20 * time.Minute)}
		if i == 20 {
			record.QueuedAt = now.Add(-time.Hour - time.Minute)
		}
		if i == 0 {
			if err := os.MkdirAll(filepath.Dir(pending), 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := writeJSONFile(pending, record); err != nil {
			t.Fatal(err)
		}
		last = checkout
	}
	var log bytes.Buffer
	c.Log = &log
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("retire-index %q: still pending past its retirement deadline %s, queue position 1 of 21", last, now.Add(-time.Minute).UTC().Format(time.RFC3339))
	if strings.Count(log.String(), "past its retirement deadline") != 1 || !strings.Contains(log.String(), want) {
		t.Fatalf("overdue and unproven receipts received the wrong diagnostics: %s", log.String())
	}
	lifecycleExists(t, retirePendingFile(c, last), true)
}

func TestRetirementQueueOrderSurvivesAReceiptRewrite(t *testing.T) {
	at := func(hour, minute, second int) time.Time {
		return time.Date(2026, time.December, 31, hour, minute, second, 0, time.UTC)
	}
	type receipt struct{ queued, holder, written time.Time }
	for _, row := range []struct {
		name string
		a, b receipt
		want []string
	}{
		{"equal deadlines, the older receipt rewritten last", receipt{at(3, 0, 0), at(4, 0, 0), at(3, 0, 2)}, receipt{at(3, 0, 1), at(4, 0, 0), at(3, 0, 1)}, []string{"a", "b"}},
		{"no holders, the older receipt rewritten last", receipt{at(3, 0, 0), time.Time{}, at(3, 0, 2)}, receipt{at(3, 0, 1), time.Time{}, at(3, 0, 1)}, []string{"a", "b"}},
		{"no holder, one hour after its queue time", receipt{at(3, 0, 0), time.Time{}, at(3, 0, 2)}, receipt{at(2, 59, 0), at(3, 0, 1), at(2, 59, 0)}, []string{"a", "b"}},
		{"an earlier deadline before an earlier queue time", receipt{at(3, 0, 0), at(4, 0, 1), at(3, 0, 0)}, receipt{at(3, 0, 1), at(4, 0, 0), at(3, 0, 1)}, []string{"b", "a"}},
		{"equal deadlines and queue times, receipt name order", receipt{at(3, 0, 0), at(4, 0, 0), at(3, 0, 1)}, receipt{at(3, 0, 0), at(4, 0, 0), at(3, 0, 2)}, []string{"b", "a"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := Consumer{Root: t.TempDir()}
			a, b := "/retirement-order/checkout-1", "/retirement-order/checkout-2"
			if checkoutHash(a) < checkoutHash(b) {
				a, b = b, a
			}
			label := map[string]string{a: "a", b: "b"}
			for checkout, saved := range map[string]receipt{a: row.a, b: row.b} {
				record := pendingIndexDeletion{Version: pendingIndexDeletionVersion, Checkout: checkout, QueuedAt: saved.queued,
					Removals: map[string]retirementRemoval{".codegraph": {}}, Holders: map[string]retirementIndexHolder{".codegraph": {ObservedAt: saved.holder}}}
				path := retirePendingFile(c, checkout)
				if err := writeJSONFile(path, record); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(path, saved.written, saved.written); err != nil {
					t.Fatal(err)
				}
				stored, err := readJSONFile[pendingIndexDeletion](path)
				if err != nil {
					t.Fatal(err)
				}
				info, err := os.Lstat(path)
				if err != nil {
					t.Fatal(err)
				}
				if !stored.QueuedAt.Equal(saved.queued) || !retirementLatestHolder(stored).Equal(saved.holder) || !info.ModTime().Equal(saved.written) {
					t.Fatalf("premise: receipt %s holds queued %s, holder %s, written %s; want %s, %s, %s", label[checkout],
						stored.QueuedAt, retirementLatestHolder(stored), info.ModTime().UTC(), saved.queued, saved.holder, saved.written)
				}
			}
			pending, err := c.listPendingRetirements(filepath.Join(c.Root, pendingDeletions))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, entry := range pending {
				got = append(got, label[entry.checkout])
			}
			if !slices.Equal(got, row.want) {
				t.Fatalf("queue order %v, want %v (a has the higher receipt name)", got, row.want)
			}
		})
	}
}

func TestRetirementRetriesOtherCheckoutsAfterVerificationTimeout(t *testing.T) {
	c, first, firstIndex, _ := retireFixture(t)
	_, second, secondIndex, _ := retireFixture(t)
	if checkoutHash(first) > checkoutHash(second) {
		first, second = second, first
		firstIndex, secondIndex = secondIndex, firstIndex
	}
	c.retirementSlots = 1
	fake := clocktest.New(time.Now())
	c.retirementClock = fake
	t.Setenv("SLOW_CHECKOUT", first)
	c.CodeGraph = retirementStatusCLI(t, `
if [ "$PWD" = "$SLOW_CHECKOUT" ] && [ "$*" = 'retirement-verifier --native-root-fd 3' ] && [ -f "$PWD/slow" ]; then
  : < "$PWD/slow"
  exec sleep 600
fi
printf '{"indexPath":"%s/.fixture-index","mode":"shared","state":"ready","contentCheck":"match"}\n' "$PWD"
`)
	for _, entry := range []struct{ checkout, index string }{{first, firstIndex}, {second, secondIndex}} {
		reader := lifecycleFlock(t, filepath.Join(entry.index, legacyLock), unix.LOCK_SH)
		if err := c.RetireIndex(t.Context(), entry.checkout); err != nil {
			t.Fatal(err)
		}
		lifecycleRelease(t, reader)
	}
	slow := filepath.Join(first, "slow")
	lifecycleWrite(t, slow, "")
	opened := watchRetirementOpens(t, slow)
	collected := make(chan error, 1)
	go func() { collected <- c.retryPendingRetirements(t.Context()) }()
	testwait.UntilBeforeAnswer(t, "the first checkout's verification started", "the collector", collected, func() (int, bool) {
		return opened(slow), opened(slow) > 0
	})
	fake.Advance(retirementCheckoutTimeout)
	if err := testwait.Receive(t, "the collector finishes after the first checkout's timeout", collected); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("collector missed the per-checkout timeout: %v", err)
	}
	assertLegacyIndex(t, firstIndex, true)
	lifecycleExists(t, retirePendingFile(c, first), true)
	assertLegacyIndex(t, secondIndex, false)
	lifecycleExists(t, retirePendingFile(c, second), false)
}

func TestRetirementStatusEndsAtCancellationWhileItsChildHoldsTheOutput(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	c.retirementWaitDelay = 100 * time.Millisecond
	started := filepath.Join(t.TempDir(), "status-started")
	lifecycleWrite(t, started, "")
	holder := filepath.Join(t.TempDir(), "output-holder")
	t.Setenv("STATUS_STARTED", started)
	t.Setenv("STATUS_OUTPUT_HOLDER", holder)
	t.Setenv("RETIREMENT_STATUS_ARGV", strings.Join(retirementStatusArgs, " "))
	c.CodeGraph = lifecycleCLI(t, `
[ "$*" = "$RETIREMENT_STATUS_ARGV" ] || exit 11
sleep 3600 &
printf '%s\n' "$!" > "$STATUS_OUTPUT_HOLDER"
: < "$STATUS_STARTED"
wait
`)
	t.Cleanup(func() {
		if body, err := os.ReadFile(holder); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(body))); err == nil {
				unix.Kill(pid, unix.SIGKILL)
			}
		}
	})
	opened := watchRetirementOpens(t, started)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	returned := make(chan error, 1)
	go func() { returned <- c.RetireIndex(ctx, checkout) }()
	testwait.UntilBeforeAnswer(t, "codegraph status started", "retirement", returned, func() (int, bool) {
		return opened(started), opened(started) > 0
	})
	cancel()
	if err := testwait.Receive(t, "retirement returns after its cancellation while a status child holds the output", returned); !errors.Is(err, context.Canceled) {
		t.Fatalf("retirement returned %v, want its cancellation", err)
	}
	assertLegacyIndex(t, index, true)
}

func TestRetirementGitEndsAtCancellationWhileItsChildHoldsTheOutput(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	c.retirementWaitDelay = 100 * time.Millisecond
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	started := filepath.Join(t.TempDir(), "git-started")
	lifecycleWrite(t, started, "")
	holder := filepath.Join(t.TempDir(), "output-holder")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(`#!/bin/sh
if [ ! -e "$GIT_OUTPUT_HOLDER" ]; then
  sleep 3600 &
  printf '%s\n' "$!" > "$GIT_OUTPUT_HOLDER"
  : < "$GIT_STARTED"
  wait
fi
exec "$RECORDED_GIT" "$@"
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECORDED_GIT", git)
	t.Setenv("GIT_STARTED", started)
	t.Setenv("GIT_OUTPUT_HOLDER", holder)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	child := func() int {
		body, err := os.ReadFile(holder)
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		return pid
	}
	opened := watchRetirementOpens(t, started)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	returned := make(chan error, 1)
	go func() { returned <- c.RetireIndex(ctx, checkout) }()
	testwait.UntilBeforeAnswer(t, "git started", "retirement", returned, func() (int, bool) {
		return opened(started), opened(started) > 0
	})
	pid := child()
	t.Cleanup(func() { unix.Kill(pid, unix.SIGKILL) })
	cancel()
	if err := testwait.Receive(t, "retirement returns after its cancellation while a git child holds the output", returned); !errors.Is(err, context.Canceled) {
		t.Fatalf("retirement returned %v, want its cancellation", err)
	}
	if err := unix.Kill(pid, 0); err != nil {
		t.Fatalf("the git child that holds the output exited before retirement returned: %v", err)
	}
	assertLegacyIndex(t, index, true)
}

func TestRetirementCommandsWaitTheReportAllowanceUnlessAWaitIsSet(t *testing.T) {
	c := Consumer{Root: t.TempDir()}
	if got := c.retirementWait(); got != retirementReportAllowance {
		t.Fatalf("a consumer built without a wait waits %v for child output, want the report allowance %v", got, retirementReportAllowance)
	}
	c.retirementWaitDelay = time.Millisecond
	if got := c.retirementWait(); got != time.Millisecond {
		t.Fatalf("a consumer with a wait of %v waits %v for child output", time.Millisecond, got)
	}
}

// SLOW(>=2s): each arm runs two retirement passes that start real status and verifier commands for two checkouts.
func TestRetirementServesTheNextPassInDeadlineOrder(t *testing.T) {
	for _, distinct := range []bool{false, true} {
		name := "equal deadlines"
		if distinct {
			name = "distinct deadlines"
		}
		t.Run(name, func(t *testing.T) {
			c, low, lowIndex, _ := retireFixture(t)
			_, high, highIndex, _ := retireFixture(t)
			if checkoutHash(low) > checkoutHash(high) {
				low, high = high, low
				lowIndex, highIndex = highIndex, lowIndex
			}
			label := map[string]string{low: "low", high: "high"}
			steps := holdRetirementSteps(t)
			steps.hold(t, "verify", low)
			steps.hold(t, "verify", high)
			c.CodeGraph = retirementStatusCLI(t, retirementStepShell+`
if [ "$*" = 'retirement-verifier --native-root-fd 3' ]; then
  retirement_step verify
  exit 0
fi
printf '{"indexPath":"%s/.fixture-index","mode":"shared","state":"ready"}\n' "$PWD"
`)
			at := func(hour, minute, second int) time.Time {
				return time.Date(2026, time.December, 31, hour, minute, second, 0, time.UTC)
			}
			fake := clocktest.New(at(3, 0, 0))
			c.retirementClock = fake
			highReader := lifecycleFlock(t, filepath.Join(highIndex, legacyLock), unix.LOCK_SH)
			if err := c.RetireIndex(t.Context(), high); err != nil {
				t.Fatal(err)
			}
			highHolder := fake.Now()
			if distinct {
				lifecycleRelease(t, highReader)
			}
			fake.Advance(time.Second)
			lowReader := lifecycleFlock(t, filepath.Join(lowIndex, legacyLock), unix.LOCK_SH)
			if err := c.RetireIndex(t.Context(), low); err != nil {
				t.Fatal(err)
			}
			lifecycleRelease(t, lowReader)
			if !distinct {
				if err := c.RetireIndex(t.Context(), high); err != nil {
					t.Fatal(err)
				}
				highHolder = fake.Now()
				lifecycleRelease(t, highReader)
			}
			fake.Advance(time.Second)
			premise := func(when string, highAttempt bool) {
				t.Helper()
				for _, want := range []struct {
					checkout       string
					queued, holder time.Time
					attempt        bool
				}{{high, at(3, 0, 0), highHolder, highAttempt}, {low, at(3, 0, 1), at(3, 0, 1), false}} {
					pending := retirePendingFile(c, want.checkout)
					record, err := readJSONFile[pendingIndexDeletion](pending)
					if err != nil {
						t.Fatal(err)
					}
					if !record.QueuedAt.Equal(want.queued) || !retirementLatestHolder(record).Equal(want.holder) {
						t.Fatalf("premise %s: %s receipt queued at %s with holder seen at %s, want %s and %s",
							when, label[want.checkout], record.QueuedAt, retirementLatestHolder(record), want.queued, want.holder)
					}
					lifecycleExists(t, pending+".attempt", want.attempt)
				}
			}
			premise("before pass 1", false)
			checkoutBudget, passBudget := 5*time.Minute, time.Minute
			if distinct {
				checkoutBudget, passBudget = time.Minute, 90*time.Second
			}
			previous := retirementCheckoutTimeout
			retirementCheckoutTimeout = checkoutBudget
			t.Cleanup(func() { retirementCheckoutTimeout = previous })
			c.retirementMode = retirementCollector
			pass := func() <-chan error {
				return startRetirementPass(t, fake, passBudget, func(ctx context.Context) error { return c.collectPendingRetirements(ctx, 1) })
			}
			reply := func(checkout, check, extra string) string {
				return fmt.Sprintf(`{"indexPath":"%s/.fixture-index","mode":"shared","state":"ready","contentCheck":"%s"%s}`, checkout, check, extra)
			}
			unresolved := func(checkout string) string { return reply(checkout, "mismatch", `,"unreadable":["indexed.go"]`) }
			done := pass()
			steps.expect(t, "pass 1, first step: the receipt queued first", "verify", high)
			remaining := passBudget
			if distinct {
				fake.Advance(checkoutBudget)
				remaining -= checkoutBudget
			} else {
				steps.release(t, "verify", high, unresolved(high))
			}
			steps.expect(t, "pass 1, second step", "verify", low)
			endRetirementPass(t, fake, remaining, done, "pass 1")
			premise("after pass 1", distinct)
			assertLegacyIndex(t, highIndex, true)
			assertLegacyIndex(t, lowIndex, true)
			done = pass()
			steps.expect(t, "pass 2, first step: the earlier deadline, or on equal deadlines the earlier queue time", "verify", high)
			steps.release(t, "verify", high, unresolved(high))
			steps.expect(t, "pass 2, second step", "verify", low)
			steps.release(t, "verify", low, reply(low, "match", ""))
			if err := awaitRetirementPass(t, "pass 2 to finish its queue", done); err != nil {
				t.Fatalf("pass 2: %v", err)
			}
			assertLegacyIndex(t, highIndex, true)
			lifecycleExists(t, retirePendingFile(c, high), true)
			assertLegacyIndex(t, lowIndex, false)
			lifecycleExists(t, retirePendingFile(c, low), false)
		})
	}
}

type cancelBeforeRetirementMarker struct {
	context.Context
	cancel         context.CancelFunc
	receipt, index string
}

func (interruption cancelBeforeRetirementMarker) Err() error {
	record, err := readJSONFile[pendingIndexDeletion](interruption.receipt)
	if err == nil {
		stage := record.Removals[filepath.Base(interruption.index)]
		if stage.Staging && stage.Aliased && stage.Marker == "" {
			interruption.cancel()
		}
	}
	return interruption.Context.Err()
}

func TestRetirementOwnerResumesStagedLinksBeforeTheMarker(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		name := "normally queued"
		if interrupted {
			name = "after staged links"
		}
		t.Run(name, func(t *testing.T) {
			c, checkout, index, _ := retireFixture(t)
			receipt := retirePendingFile(c, checkout)
			if interrupted {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				err := c.RetireIndex(cancelBeforeRetirementMarker{ctx, cancel, receipt, index}, checkout)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("did not stop in the unmarked staging phase: %v", err)
				}
				record, err := readJSONFile[pendingIndexDeletion](receipt)
				stage := record.Removals[filepath.Base(index)]
				if err != nil || !stage.Staging || !stage.Aliased || stage.Marker != "" {
					t.Fatalf("wrong durable restart phase: %+v, %v", stage, err)
				}
				lifecycleExists(t, filepath.Join(index, retirementAlias), true)
				lifecycleExists(t, filepath.Join(index, retirementMarker), false)
			} else if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			assertLegacyIndex(t, index, true)
			c.CodeGraph = lifecycleCLI(t, `
if [ "$1" = retirement-verifier ]; then
	[ "$*" = 'retirement-verifier --native-root-fd 3' ] && [ "/proc/$$/fd/3" -ef "$LIFECYCLE_CHECKOUT" ] || exit 12
	while IFS= read -r request; do
		result=0
		flock -s -n -E 77 "$LIFECYCLE_INDEX_PATH/codegraph.db.flock" true || result=$?
		[ "$result" -eq 77 ] || exit 13
		printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"
	done
else
	[ "$PWD" = "$LIFECYCLE_CHECKOUT" ] && [ "$*" = 'status --json' ] || exit 11
	printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
fi
`)
			bounded, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			done := make(chan error, 1)
			go func() { done <- c.RunRetirementOwner(bounded, "fixture", nil) }()
			ticker := time.NewTicker(25 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case err := <-done:
					t.Fatalf("owner did not resume and complete %s: %v", name, err)
				case <-ticker.C:
					if _, err := os.Stat(receipt); errors.Is(err, os.ErrNotExist) {
						stop()
						if err := <-done; err != nil {
							t.Fatal(err)
						}
						assertLegacyIndex(t, index, false)
						lifecycleExists(t, filepath.Join(index, retirementAlias), false)
						return
					} else if err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

func TestRetirementOwnerAdmitsAReceiptQueuedUnderAReaderInOneAttempt(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	reader := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	lifecycleRelease(t, reader)
	receipt := retirePendingFile(c, checkout)
	if record, err := readJSONFile[pendingIndexDeletion](receipt); err != nil || retirementLatestHolder(record).IsZero() || record.QueuedAt.IsZero() {
		t.Fatalf("premise: the receipt queued under a reader has no holder time or no queue time: %+v, %v", record, err)
	}
	c.CodeGraph = lifecycleCLI(t, `
if [ "$1" = retirement-verifier ]; then
	[ "$*" = 'retirement-verifier --native-root-fd 3' ] && [ "/proc/$$/fd/3" -ef "$LIFECYCLE_CHECKOUT" ] || exit 12
	while IFS= read -r request; do
		printf '%s\n' request >> "$LIFECYCLE_CHECKOUT/verifier-requests"
		printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"
	done
else
	[ "$PWD" = "$LIFECYCLE_CHECKOUT" ] && [ "$*" = 'status --json' ] || exit 11
	printf '%s\n' status >> "$LIFECYCLE_CHECKOUT/status-calls"
	printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
fi
`)
	c.retirementClock = clocktest.New(time.Now())
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	go func() { done <- c.RunRetirementOwner(ctx, "fixture", nil) }()
	awaitRetirementState(t, "the owner retires the queued index", func() (string, bool) {
		_, err := os.Stat(receipt)
		return fmt.Sprint(err), errors.Is(err, os.ErrNotExist)
	})
	stop()
	if err := awaitRetirementPass(t, "the owner to stop", done); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, false)
	statuses, err := os.ReadFile(filepath.Join(checkout, "status-calls"))
	if err != nil {
		t.Fatal(err)
	}
	requests, err := os.ReadFile(filepath.Join(checkout, "verifier-requests"))
	if err != nil {
		t.Fatal(err)
	}
	if string(statuses) != "status\n" || string(requests) != "request\n" {
		t.Fatalf("owner used %d status calls and %d verifier requests, want 1 and 1", strings.Count(string(statuses), "\n"), strings.Count(string(requests), "\n"))
	}
}

func TestRetirementOwnerCanPassAnEarlierInvisibleMarkedReceipt(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("hidden=%t", hidden), func(t *testing.T) {
			old, olderCheckout, olderIndex, _ := retireFixture(t)
			var parked, olderReceipt string
			if hidden {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				db := filepath.Join(olderIndex, legacyDatabase)
				if err := old.RetireIndex(cancelAfterLegacyDatabaseUnlink{Context: ctx, cancel: cancel, database: db}, olderCheckout); !errors.Is(err, context.Canceled) {
					t.Fatalf("did not interrupt marked removal: %v", err)
				}
				parked = filepath.Join(t.TempDir(), "invisible-index")
				if err := os.Rename(olderIndex, parked); err != nil {
					t.Fatal(err)
				}
				olderReceipt = retirePendingFile(old, olderCheckout)
				record, err := readJSONFile[pendingIndexDeletion](olderReceipt)
				if err != nil {
					t.Fatal(err)
				}
				record.QueuedAt, record.Holders = time.Now().Add(-30*time.Minute), nil
				if err := writeJSONFile(olderReceipt, record); err != nil {
					t.Fatal(err)
				}
				lifecycleExists(t, filepath.Join(parked, retirementMarker), true)
			}
			c, checkout, index, _ := retireFixture(t)
			c.Root = old.Root
			if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			receipt := retirePendingFile(c, checkout)
			steps := holdRetirementSteps(t)
			steps.hold(t, "status", checkout)
			c.CodeGraph = lifecycleCLI(t, retirementStepShell+`
if [ "$1" = retirement-verifier ]; then
	[ "$*" = 'retirement-verifier --native-root-fd 3' ] && [ "/proc/$$/fd/3" -ef "$LIFECYCLE_CHECKOUT" ] || exit 12
	while IFS= read -r request; do
		printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"
	done
else
	[ "$PWD" = "$LIFECYCLE_CHECKOUT" ] && [ "$*" = 'status --json' ] || exit 11
	retirement_step status
fi
`)
			fake := clocktest.New(time.Now())
			c.retirementClock = fake
			start := fake.Now()
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			var log bytes.Buffer
			c.Log = &log
			done := make(chan error, 1)
			go func() { done <- c.RunRetirementOwner(ctx, "fixture", nil) }()
			steps.expect(t, "the visible checkout's preflight", "status", checkout)
			fake.AwaitArmedCountAt(t, "the owner's poll and its wait for the held preflight", start.Add(retirementPoll), 2)
			var counted []byte
			if hidden {
				var err error
				if counted, err = os.ReadFile(olderReceipt); err != nil {
					t.Fatal(err)
				}
			}
			fake.Advance(retirementPoll + time.Millisecond)
			fake.AwaitArmedAt(t, "the owner's poll after a sweep during the held preflight", start.Add(2*retirementPoll))
			if hidden {
				if again, err := os.ReadFile(olderReceipt); err != nil || !bytes.Equal(again, counted) {
					t.Fatalf("a sweep during the visible checkout's preflight rewrote the invisible receipt:\nbefore: %s\nafter: %s (%v)", counted, again, err)
				}
			}
			steps.release(t, "status", checkout, fmt.Sprintf(`{"indexPath":"%s","mode":"shared","state":"ready"}`, index))
			awaitRetirementState(t, "the visible checkout retires", func() (string, bool) {
				_, err := os.Stat(receipt)
				return fmt.Sprint(err), errors.Is(err, os.ErrNotExist)
			})
			stop()
			if err := awaitRetirementPass(t, "the owner to stop", done); err != nil {
				t.Fatal(err)
			}
			assertLegacyIndex(t, index, false)
			if hidden {
				record, err := readJSONFile[pendingIndexDeletion](olderReceipt)
				if err != nil || record.ConservativeRollbacks == 0 {
					t.Fatalf("the older receipt was not observed and retained: %+v, %v", record, err)
				}
				lifecycleExists(t, filepath.Join(parked, retirementMarker), true)
			}
		})
	}
}

func TestRetirementOwnerCanPassAnEarlierDiscoveryTimeout(t *testing.T) {
	oldTimeout := retirementDiscoveryTimeout
	retirementDiscoveryTimeout = 2 * time.Second
	t.Cleanup(func() { retirementDiscoveryTimeout = oldTimeout })
	for _, timeout := range []bool{false, true} {
		t.Run(fmt.Sprintf("timeout=%t", timeout), func(t *testing.T) {
			old, oldCheckout, oldIndex, _ := retireFixture(t)
			if err := old.QueueRetirement(t.Context(), oldCheckout); err != nil {
				t.Fatal(err)
			}
			oldReceipt := retirePendingFile(old, oldCheckout)
			older, err := readJSONFile[pendingIndexDeletion](oldReceipt)
			if err != nil {
				t.Fatal(err)
			}
			older.QueuedAt, older.Holders = time.Now().Add(-40*time.Minute), nil
			if err := writeJSONFile(oldReceipt, older); err != nil {
				t.Fatal(err)
			}
			c, checkout, index, _ := retireFixture(t)
			c.Root = old.Root
			if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			t.Setenv("R8_OLDER_CHECKOUT", oldCheckout)
			t.Setenv("R8_DISCOVERY_TIMEOUT", fmt.Sprint(timeout))
			c.CodeGraph = lifecycleCLI(t, `
if [ "$1" = retirement-verifier ]; then
	[ "$*" = 'retirement-verifier --native-root-fd 3' ] && [ "/proc/$$/fd/3" -ef "$LIFECYCLE_CHECKOUT" ] || exit 12
	while IFS= read -r request; do
		case "$request" in
			*"\"checkout\":\"$LIFECYCLE_CHECKOUT\""*) ;;
			*) exit 12 ;;
		esac
		: > "$LIFECYCLE_CHECKOUT/proof"
		printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"
	done
elif [ "$PWD" = "$R8_OLDER_CHECKOUT" ]; then
	: > preflight
	[ "$R8_DISCOVERY_TIMEOUT" = false ] || exec sleep 30
	printf '{"indexPath":"%s/.fixture-index","mode":"unknown","state":"unknown"}\n' "$PWD"
else
	[ "$PWD" = "$LIFECYCLE_CHECKOUT" ] && [ "$*" = 'status --json' ] || exit 11
	printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
fi
`)
			receipt := retirePendingFile(c, checkout)
			logFile, err := os.Create(filepath.Join(t.TempDir(), "owner.log"))
			if err != nil {
				t.Fatal(err)
			}
			defer logFile.Close()
			c.Log = logFile
			bounded, stop := context.WithTimeout(t.Context(), 8*time.Second)
			defer stop()
			done := make(chan error, 1)
			go func() { done <- c.RunRetirementOwner(bounded, "fixture", nil) }()
			ticker := time.NewTicker(25 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case err := <-done:
					log, _ := os.ReadFile(logFile.Name())
					t.Fatalf("younger checkout did not retire while timeout=%t: %v\n%s", timeout, err, log)
				case <-ticker.C:
					log, err := os.ReadFile(logFile.Name())
					if err != nil {
						t.Fatal(err)
					}
					observed := bytes.Contains(log, []byte("unrecognized index mode"))
					if timeout {
						observed = bytes.Contains(log, []byte("context deadline exceeded"))
					}
					if !observed {
						continue
					}
					if _, err := os.Stat(receipt); errors.Is(err, os.ErrNotExist) {
						stop()
						if err := <-done; err != nil {
							t.Fatal(err)
						}
						lifecycleExists(t, filepath.Join(oldCheckout, "preflight"), true)
						lifecycleExists(t, filepath.Join(checkout, "proof"), true)
						lifecycleExists(t, oldReceipt, true)
						assertLegacyIndex(t, oldIndex, true)
						assertLegacyIndex(t, index, false)
						return
					} else if err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

func TestRetirementPreAdmissionTimeoutDoesNotSuppressAnotherView(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		t.Run(fmt.Sprintf("timeout=%t", timeout), func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			visible, checkout, index, _ := retireFixture(t)
			if err := visible.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			receipt := retirePendingFile(visible, checkout)
			t.Setenv("R160_VIEW_TIMEOUT", fmt.Sprint(timeout))
			other := visible
			fake := clocktest.New(time.Now())
			other.retirementClock = fake
			other.CodeGraph = lifecycleCLI(t, `
[ "$PWD" = "$LIFECYCLE_CHECKOUT" ] && [ "$*" = 'status --json' ] || exit 11
: > tried-discovery
[ "$R160_VIEW_TIMEOUT" = false ] || exec sleep 30
printf '{"indexPath":"%s","mode":"unknown","state":"unknown"}\n' "$LIFECYCLE_INDEX_PATH"
`)
			collected := make(chan error, 1)
			go func() { collected <- other.GC(t.Context(), strings.Repeat("a", 64)) }()
			if timeout {
				awaitRetirementState(t, "the first view starts its discovery", func() (string, bool) {
					_, err := os.Stat(filepath.Join(checkout, "tried-discovery"))
					return fmt.Sprint(err), err == nil
				})
				fake.Advance(retirementDiscoveryTimeout)
			}
			if err := awaitRetirementPass(t, "the first view's collection", collected); timeout && !errors.Is(err, context.DeadlineExceeded) || !timeout && err != nil {
				t.Fatalf("first view discovery timeout=%t: %v", timeout, err)
			}
			lifecycleExists(t, filepath.Join(checkout, "tried-discovery"), true)
			lifecycleExists(t, receipt, true)
			lifecycleExists(t, receipt+".attempt", false)
			assertLegacyIndex(t, index, true)
			if err := visible.GC(t.Context(), strings.Repeat("a", 64)); err != nil {
				t.Fatal(err)
			}
			lifecycleExists(t, receipt, false)
			assertLegacyIndex(t, index, false)
		})
	}
}

func TestRetirementOwnerCanPassAnEarlierUnavailableCheckoutAtProbeCapacity(t *testing.T) {
	for _, width := range []int{1, retirementCheckoutWorkers + 1} {
		t.Run(fmt.Sprintf("older=%d", width), func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			store := t.TempDir()
			deadline := time.Now().Add(20 * time.Minute)
			var older []string
			for i := range width {
				old, checkout, _, _ := retireFixture(t)
				old.Root = store
				if err := old.QueueRetirement(t.Context(), checkout); err != nil {
					t.Fatal(err)
				}
				receipt := retirePendingFile(old, checkout)
				record, err := readJSONFile[pendingIndexDeletion](receipt)
				if err != nil {
					t.Fatal(err)
				}
				record.QueuedAt, record.Holders = deadline.Add(time.Duration(i)*time.Second-time.Hour), nil
				if err := writeJSONFile(receipt, record); err != nil {
					t.Fatal(err)
				}
				older = append(older, checkout)
			}
			c, checkout, index, _ := retireFixture(t)
			c.Root = store
			if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			t.Setenv("R160_OLDER_UNKNOWN", filepath.Join(older[0], "preflight-unknown"))
			c.CodeGraph = lifecycleCLI(t, `
if [ "$1" = retirement-verifier ]; then
	[ "$*" = 'retirement-verifier --native-root-fd 3' ] && [ "/proc/$$/fd/3" -ef "$LIFECYCLE_CHECKOUT" ] || exit 12
	while IFS= read -r request; do
		case "$request" in
			*"\"checkout\":\"$LIFECYCLE_CHECKOUT\""*) ;;
			*) exit 12 ;;
		esac
		: > "$LIFECYCLE_CHECKOUT/proof"
		printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"
	done
elif [ "$*" != 'status --json' ]; then
	exit 11
elif [ "$PWD" = "$LIFECYCLE_CHECKOUT" ]; then
	while [ ! -e "$R160_OLDER_UNKNOWN" ]; do sleep 0.025; done
	printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
else
	if ! mkdir preflight; then
		: > preflight-repeated
		exec sleep 30
	fi
	while [ ! -e release-preflight ]; do sleep 0.025; done
	: > preflight-unknown
	printf '{"indexPath":"%s/.fixture-index","mode":"unknown","state":"unknown"}\n' "$PWD"
fi
`)
			receipt := retirePendingFile(c, checkout)
			var log bytes.Buffer
			c.Log = &log
			bounded, stop := context.WithTimeout(t.Context(), 16*time.Second)
			done := make(chan struct{})
			var ownerErr error
			go func() {
				ownerErr = c.RunRetirementOwner(bounded, "fixture", nil)
				close(done)
			}()
			defer func() {
				stop()
				<-done
			}()
			ticker := time.NewTicker(25 * time.Millisecond)
			defer ticker.Stop()
			released := false
			for {
				select {
				case <-done:
					_, repeatedErr := os.Stat(filepath.Join(older[0], "preflight-repeated"))
					t.Fatalf("younger checkout did not retire after the first of %d older preflights returned UNKNOWN: released=%t repeat stat=%v, owner=%v\n%s", width, released, repeatedErr, ownerErr, &log)
				case <-ticker.C:
					if !released {
						started := 0
						for _, old := range older {
							if _, err := os.Stat(filepath.Join(old, "preflight")); err == nil {
								started++
							} else if !errors.Is(err, os.ErrNotExist) {
								t.Fatal(err)
							}
						}
						if started != width {
							continue
						}
						lifecycleWrite(t, filepath.Join(older[0], "release-preflight"), "")
						released = true
					}
					if _, err := os.Stat(receipt); err == nil {
						continue
					} else if !errors.Is(err, os.ErrNotExist) {
						t.Fatal(err)
					}
					stop()
					<-done
					if ownerErr != nil || !strings.Contains(log.String(), "unrecognized index mode") {
						t.Fatalf("did not observe the first older preflight returning UNKNOWN: %v\n%s", ownerErr, &log)
					}
					lifecycleExists(t, filepath.Join(checkout, "proof"), true)
					assertLegacyIndex(t, index, false)
					for _, old := range older {
						lifecycleExists(t, retirePendingFile(c, old), true)
						assertLegacyIndex(t, filepath.Join(old, ".fixture-index"), true)
					}
					return
				}
			}
		})
	}
}

func TestPrepareForSupervisedWarmupCanReturnWithRetirementSlotsHeld(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("held=%t", held), func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			checkout, revision := prepareContractCheckout(t)
			prepareContractGit(t, checkout, "remote", "add", "origin", "https://github.com/example/widget.git")
			engine := prepareContractIdentity(1000)
			fixture := seedPrepareContractBase(t, fake, engine, 1, revision, []byte("ready graph"))
			fake.putJSON(prepareContractIndexName(engine.index.Hash), Index{Engine: engine.index, Entries: []Entry{fixture.entry}})
			putConsumerAuditSources(fake, 1, objectTestRepositoryID)
			t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
			c := prepareContractConsumer(t, objects)
			c.CodeGraph = retirementStatusCLI(t, fmt.Sprintf(`
case "$*" in
	"base engine-id") printf '%%s\n' '{"engine":%s,"hash":%q}' ;;
	"base gc --repo github.com/example/widget") ;;
	"status --json")
		[ "$PWD" = "$LIFECYCLE_CHECKOUT" ]
		: > "$LIFECYCLE_CHECKOUT/discovery"
		printf '{"indexPath":"%%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
		;;
	"retirement-verifier --native-root-fd 3")
		[ "$PWD" = "$LIFECYCLE_CHECKOUT" ]
		printf '{"indexPath":"%%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"
		;;
	*) exit 14 ;;
esac
`, engine.manifest, engine.index.Hash))
			initial, err := c.Prepare(t.Context(), checkout)
			if err != nil || initial.Generation != fixture.entry.Generation {
				t.Fatalf("could not make the shared base available: %+v, %v", initial, err)
			}
			old, legacy, legacyIndex, _ := retireFixture(t)
			old.Root = c.Root
			if err := old.QueueRetirement(t.Context(), legacy); err != nil {
				t.Fatal(err)
			}
			receipt := retirePendingFile(old, legacy)
			discovery := filepath.Join(legacy, "discovery")
			lifecycleExists(t, receipt, true)
			lifecycleExists(t, discovery, false)
			if held {
				for i := range retirementCheckoutWorkers {
					slot := filepath.Join(c.Root, pendingDeletions, fmt.Sprintf("collection-worker-%d.lock", i))
					lifecycleWrite(t, slot, "")
					lock := lifecycleFlock(t, slot, unix.LOCK_EX)
					defer lifecycleRelease(t, lock)
				}
			}
			bounded, stop := context.WithTimeout(t.Context(), 4*time.Second)
			defer stop()
			var log bytes.Buffer
			c.Log = &log
			prepare := c.Prepare
			if held {
				prepare = c.PrepareForSupervisedWarmup
			}
			result, err := prepare(bounded, checkout)
			if err != nil || result.Generation != initial.Generation || result.DownloadedBytes != 0 {
				t.Fatalf("prepare did not select the available base: %+v, %v", result, err)
			}
			if result.Seconds <= 0 {
				t.Fatalf("prepare did not report its duration: %+v", result)
			}
			if bounded.Err() != nil {
				lifecycleExists(t, discovery, true)
				t.Fatalf("selected base %s before waiting for unrelated retirement slots: %v; %s", result.Generation, bounded.Err(), &log)
			}
			assertPrepareContractRegistration(t, prepareContractRepo(c, engine.index.Hash), checkout, fixture)
			if held {
				lifecycleExists(t, discovery, false)
			}
			assertLegacyIndex(t, legacyIndex, held)
			lifecycleExists(t, receipt, held)
		})
	}
}

func TestRetirementVerifierBindsNativeWorkerToTheAuthorizedDirectory(t *testing.T) {
	parent := t.TempDir()
	checkout := filepath.Join(parent, "native")
	sandbox := filepath.Join(parent, "sandbox")
	for _, dir := range []string{checkout, sandbox} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.Open(checkout)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	t.Setenv("NATIVE_CHECKOUT", checkout)
	t.Setenv("SANDBOX_CHECKOUT", sandbox)
	codegraph := lifecycleCLI(t, `
test "$*" = 'retirement-verifier --native-root-fd 3' || exit 11
checkout=$(readlink /proc/$$/fd/3)
case "$checkout" in
	"$NATIVE_CHECKOUT"|"$SANDBOX_CHECKOUT") ;;
	*) exit 12 ;;
esac
while IFS= read -r request; do
	test "/proc/$$/fd/3" -ef "$checkout" || exit 13
	case "$request" in
		*"\"checkout\":\"$checkout\""*) ;;
		*) exit 14 ;;
	esac
	printf '{"indexPath":"%s/.fixture-index","mode":"shared","state":"ready","contentCheck":"match"}\n' "$checkout"
done
`)
	pool := verifierPool{
		ctx:      t.Context(),
		consumer: Consumer{Root: parent, CodeGraph: codegraph},
		native:   &NativeRetirementCheckout{Path: checkout, Root: root},
	}
	defer pool.close()
	verify := func(path string) error {
		t.Helper()
		live, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer live.Close()
		binding, err := bindRetirementCheckout(path, int(live.Fd()))
		if err != nil {
			t.Fatal(err)
		}
		defer binding.root.Close()
		got, err := pool.verify(t.Context(), retirementRequest{Checkout: path, Directory: ".fixture-index", BudgetMS: 1000, Route: retirementRouteMicroVM}, binding)
		if err != nil {
			return err
		}
		if got.ContentCheck != "match" {
			t.Fatalf("retirement check of %q returned %+v", path, got)
		}
		return nil
	}
	for _, path := range []string{checkout, sandbox, sandbox} {
		if err := verify(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(checkout, filepath.Join(parent, "original")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(checkout, 0700); err != nil {
		t.Fatal(err)
	}
	if err := verify(checkout); !errors.Is(err, errRetirementUnknown) {
		t.Fatalf("native worker accepted a replacement checkout: %v", err)
	}
	if err := os.Rename(sandbox, filepath.Join(parent, "original-sandbox")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sandbox, 0700); err != nil {
		t.Fatal(err)
	}
	if err := verify(sandbox); err != nil {
		t.Fatalf("replacement ordinary checkout reused a verifier with the old descriptor: %v", err)
	}
}

func TestRetirementKeepsPendingWhenLockedEnumerationLosesTheIndex(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	parked := t.TempDir()
	t.Setenv("PARKED", parked)
	c.CodeGraph = retirementStatusCLI(t, `
if [ "$*" = 'retirement-verifier --native-root-fd 3' ] && [ "$DRAIN" = 1 ]; then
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
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	before, err := os.ReadFile(pending)
	if err != nil {
		t.Fatal(err)
	}
	regular := c.CodeGraph
	c.CodeGraph = retirementStatusCLI(t, `
if [ "$*" = 'retirement-verifier --native-root-fd 3' ]; then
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

type cancelAfterLegacyDatabaseUnlink struct {
	context.Context
	cancel   context.CancelFunc
	database string
	wal      bool
	all      bool
}

func (c cancelAfterLegacyDatabaseUnlink) Err() error {
	files := []string{c.database}
	if c.wal || c.all {
		files = append(files, c.database+"-wal")
	}
	if c.all {
		files = append(files, c.database+"-shm")
	}
	for _, path := range files {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return c.Context.Err()
		}
	}
	c.cancel()
	return c.Context.Err()
}

func TestRetirementResumeWaitsForReaderOfTheUnlinkedDatabaseInode(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	db := filepath.Join(index, legacyDatabase)
	alias := filepath.Join(t.TempDir(), legacyDatabase)
	if err := os.Link(db, alias); err != nil {
		t.Fatal(err)
	}
	hold := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
	if err := c.RetireIndex(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	lifecycleRelease(t, hold)
	pending := retirePendingFile(c, checkout)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := c.RetireIndex(cancelAfterLegacyDatabaseUnlink{Context: ctx, cancel: cancel, database: db}, checkout)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted partial unlink returned %v", err)
	}
	lifecycleExists(t, db, false)
	lifecycleExists(t, db+"-wal", true)
	lifecycleExists(t, db+"-shm", true)
	lifecycleExists(t, pending, true)
	t.Log("interruption control removed only the original database pathname")

	lifecycleWrite(t, alias+".flock", "")
	sidecar := lifecycleFlock(t, alias+".flock", unix.LOCK_SH)
	probe := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_EX|unix.LOCK_NB)
	lifecycleRelease(t, probe)
	inode := lifecycleFlock(t, alias, unix.LOCK_SH)
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(db + "-wal"); err != nil {
		t.Errorf("resumed unlink touched the WAL while the original database inode had a reader: %v", err)
	}
	lifecycleExists(t, db+"-shm", true)
	lifecycleExists(t, pending, true)
	lifecycleRelease(t, inode)
	lifecycleRelease(t, sidecar)
	calls := filepath.Join(checkout, "fresh-verification")
	c.CodeGraph = retirementStatusCLI(t, `
test -f "$PWD/.fixture-index/codegraph.db"
test -f "$PWD/.fixture-index/codegraph.db-wal"
test ! -e "$PWD/.fixture-index/codegraph.db.retirement"
printf '%s\n' "$*" >> fresh-verification
printf '{"indexPath":"%s/.fixture-index","mode":"shared","state":"ready","contentCheck":"match"}\n' "$PWD"
`)
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(calls); err != nil || string(got) != "status --json\nretirement-verifier --native-root-fd 3\n" {
		t.Fatalf("one collection did not verify the restored checkout from a fresh transaction: %q, %v", got, err)
	}
	assertLegacyIndex(t, index, false)
	lifecycleExists(t, pending, false)
}

// TestRetirementResumeRejectsMissingAliasWithReusedDatabaseNumber gives the unlink receipt's
// database the device and inode number of an unrelated file, the state the kernel leaves when it
// reuses the freed number. The kernel can give a freed number to any process that creates a file
// on that filesystem, so the test does not wait for the kernel to give it back to this test.
func TestRetirementResumeRejectsMissingAliasWithReusedDatabaseNumber(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	db := filepath.Join(index, legacyDatabase)
	var before unix.Stat_t
	if err := unix.Lstat(db, &before); err != nil {
		t.Fatal(err)
	}
	var original unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, db, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME, &original); err != nil || original.Mask&unix.STATX_BTIME == 0 {
		t.Fatalf("UNKNOWN: database birth evidence unavailable, mask 0x%x, error %v", original.Mask, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := c.RetireIndex(cancelAfterLegacyDatabaseUnlink{Context: ctx, cancel: cancel, database: db}, checkout); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted partial unlink returned %v", err)
	}
	lifecycleExists(t, db, false)
	lifecycleExists(t, db+"-wal", true)
	lifecycleExists(t, db+"-shm", true)
	pending := retirePendingFile(c, checkout)
	lifecycleExists(t, pending, true)
	hold := filepath.Join(index, ".codegraph.db.retiring")
	if err := os.Remove(hold); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	unrelated := filepath.Join(index, "unrelated")
	if err := os.WriteFile(unrelated, []byte("unrelated payload"), 0600); err != nil {
		t.Fatal(err)
	}
	var reused unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, unrelated, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME, &reused); err != nil || reused.Mask&unix.STATX_BTIME == 0 {
		t.Fatalf("UNKNOWN: unrelated file birth evidence unavailable, mask 0x%x, error %v", reused.Mask, err)
	}
	if reused.Btime == original.Btime {
		t.Fatalf("premise: the unrelated file has the database's birth time %d.%09d", original.Btime.Sec, original.Btime.Nsec)
	}
	record, err := readJSONFile[pendingIndexDeletion](pending)
	if err != nil {
		t.Fatal(err)
	}
	removal := record.Removals[filepath.Base(index)]
	if len(removal.Files) == 0 || removal.Files[0].Name != legacyDatabase || removal.Files[0].Identity != (retirementIdentity{uint64(before.Dev), before.Ino}) {
		t.Fatalf("premise: the unlink receipt does not record the original database first: %+v", removal.Files)
	}
	removal.Files[0].Identity = retirementIdentity{unix.Mkdev(reused.Dev_major, reused.Dev_minor), reused.Ino}
	record.Removals[filepath.Base(index)] = removal
	if err := writeJSONFile(pending, record); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	c.Log = &log
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(unrelated); err != nil || string(got) != "unrelated payload" {
		t.Fatalf("unrelated inode was touched: %q, %v", got, err)
	}
	if got := log.String(); !strings.Contains(got, "UNKNOWN") || strings.Contains(got, "bytes unlinked") {
		t.Errorf("a stale receipt authorized unlink: %q", got)
	}
	lifecycleExists(t, db+"-wal", true)
	lifecycleExists(t, db+"-shm", true)
	lifecycleExists(t, pending, true)
	if err := os.Link(unrelated, hold); err != nil {
		t.Fatal(err)
	}
	log.Reset()
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := log.String(); !strings.Contains(got, "differs from the unlink receipt") {
		t.Errorf("the recovery alias reached an inode that reused the receipt's device and number: %q", got)
	}
	lifecycleExists(t, hold, true)
	lifecycleExists(t, db+"-wal", true)
	lifecycleExists(t, db+"-shm", true)
	lifecycleExists(t, pending, true)
}

func TestRetirementCollectorCleansItsRecoveryAliasAfterInterruption(t *testing.T) {
	for _, complete := range []bool{false, true} {
		t.Run(map[bool]string{false: "content mismatch", true: "after completing unlink"}[complete], func(t *testing.T) {
			c, checkout, index, indexed := retireFixture(t)
			db := filepath.Join(index, legacyDatabase)
			before, err := os.Stat(db)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if err := c.RetireIndex(cancelAfterLegacyDatabaseUnlink{Context: ctx, cancel: cancel, database: db, all: complete}, checkout); !errors.Is(err, context.Canceled) {
				t.Fatalf("interrupted unlink returned %v", err)
			}
			lifecycleExists(t, db, false)
			lifecycleExists(t, db+"-wal", !complete)
			lifecycleExists(t, db+"-shm", !complete)
			hold := filepath.Join(index, ".codegraph.db.retiring")
			lifecycleExists(t, hold, true)
			pending := retirePendingFile(c, checkout)
			lifecycleExists(t, pending, true)
			if !complete {
				if err := os.WriteFile(indexed, []byte("changed\n"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			if err := c.retryPendingRetirements(t.Context()); err != nil {
				t.Fatal(err)
			}
			lifecycleExists(t, hold, false)
			assertLegacyIndex(t, index, !complete)
			if !complete {
				after, err := os.Stat(db)
				if err != nil || !os.SameFile(before, after) {
					t.Fatalf("cancellation did not restore the original database inode: %v", err)
				}
			}
			lifecycleExists(t, pending, false)
		})
	}
}

func TestR175AliasCannotRetireAReplacementAfterRetryPreflight(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	c, checkout, fixture, _ := retireFixture(t)
	canonical := filepath.Join(checkout, ".codegraph-worktree-"+checkoutHash(checkout)[:24])
	if err := os.Rename(fixture, canonical); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Base(canonical), filepath.Join(checkout, ".codegraph")); err != nil {
		t.Fatal(err)
	}
	lifecycleWrite(t, filepath.Join(fixture, "ready"), "")
	writer := lifecycleFlock(t, canonical, unix.LOCK_EX)
	defer writer.Close()
	original, err := writer.Stat()
	if err != nil {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	receipt, err := readJSONFile[pendingIndexDeletion](pending)
	if err != nil || len(receipt.Removals) != 0 || len(receipt.RetryTargets) != 1 || receipt.QueuedAt.IsZero() || retirementLatestHolder(receipt).Before(receipt.QueuedAt) {
		t.Fatalf("first enqueue did not save exactly one unwitnessed retry: %+v, %v", receipt, err)
	}
	lifecycleExists(t, filepath.Join(canonical, retirementDirectoryToken), false)

	parked := filepath.Join(t.TempDir(), "parked")
	replacement := filepath.Join(t.TempDir(), "replacement")
	const replacementBody = "unrelated replacement database"
	lifecycleWrite(t, filepath.Join(replacement, legacyDatabase), replacementBody)
	lifecycleWrite(t, filepath.Join(replacement, legacyLock), "")
	t.Setenv("R175_CANONICAL", canonical)
	t.Setenv("R175_PARKED", parked)
	t.Setenv("R175_REPLACEMENT", replacement)
	c.CodeGraph = retirementStatusCLI(t, `
set -eu
[ "$PWD" = "$LIFECYCLE_CHECKOUT" ] && [ -f "$LIFECYCLE_INDEX_PATH/ready" ]
case "$*" in
    'status --json')
        if [ -d "$R175_REPLACEMENT" ]; then
            mv "$R175_CANONICAL" "$R175_PARKED"
            mv "$R175_REPLACEMENT" "$R175_CANONICAL"
        fi
        printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
        ;;
    'retirement-verifier --native-root-fd 3')
        if flock -s -n "$R175_CANONICAL/codegraph.db.flock" -c true; then exit 13; fi
        printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"
        ;;
    *) exit 11 ;;
esac
`)
	var diagnostic bytes.Buffer
	c.Log = &diagnostic
	if err := c.QueueRetirement(t.Context(), checkout); !errors.Is(err, errRetirementUnknown) {
		t.Errorf("second enqueue should report UNKNOWN: %v", err)
	}
	afterSwap, err := os.Stat(parked)
	if err != nil || !os.SameFile(original, afterSwap) {
		t.Fatalf("swap did not move the writer-held directory: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(canonical, legacyDatabase))
	if err != nil || string(body) != replacementBody {
		t.Fatalf("swap did not install the replacement: %q, %v", body, err)
	}
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	body, err = os.ReadFile(filepath.Join(canonical, legacyDatabase))
	if err != nil || string(body) != replacementBody {
		t.Fatalf("retry deleted the replacement via the alias after reporting UNKNOWN: %q, %v\n%s", body, err, &diagnostic)
	}
	if !strings.Contains(diagnostic.String(), "UNKNOWN") || !strings.Contains(diagnostic.String(), canonical) {
		t.Fatalf("replacement lacked its UNKNOWN diagnostic: %s", &diagnostic)
	}
	lifecycleExists(t, filepath.Join(canonical, retirementDirectoryToken), false)
	assertLegacyIndex(t, parked, true)
}

func TestR175RenamedRetryCannotBeDiscoveredAsNewTarget(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("CODEGRAPH_DIR", "")
	c, checkout, index, _ := retireFixture(t)
	writer := lifecycleFlock(t, index, unix.LOCK_EX)
	var before unix.Stat_t
	if err := unix.Fstat(int(writer.Fd()), &before); err != nil {
		t.Fatal(err)
	}
	identity := retirementIdentity{Device: uint64(before.Dev), Inode: before.Ino}
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	first, err := readJSONFile[pendingIndexDeletion](pending)
	retry := first.RetryTargets[filepath.Base(index)]
	if err != nil || len(first.RetryTargets) != 1 || len(first.Removals) != 0 ||
		retry.Path != index || retry.Alias != filepath.Base(index) || retry.Identity != identity {
		t.Fatalf("first enqueue did not save only the writer-held retry: %+v, %v", first, err)
	}
	lifecycleExists(t, filepath.Join(index, retirementDirectoryToken), false)
	lifecycleRelease(t, writer)

	sibling := filepath.Join(checkout, ".codegraph")
	for _, name := range legacyIndexNames {
		lifecycleWrite(t, filepath.Join(sibling, name), "independent legacy index")
	}
	var siblingStat unix.Stat_t
	if err := unix.Stat(sibling, &siblingStat); err != nil {
		t.Fatal(err)
	}
	siblingIdentity := retirementIdentity{Device: uint64(siblingStat.Dev), Inode: siblingStat.Ino}
	if siblingIdentity == identity {
		t.Fatal("discovery control must have a distinct directory identity")
	}
	renamed := filepath.Join(checkout, ".codegraph-worktree-"+checkoutHash(checkout)[:24])
	t.Setenv("R175_RENAMED_INDEX", renamed)
	c.CodeGraph = retirementStatusCLI(t, `
[ "$PWD" = "$LIFECYCLE_CHECKOUT" ]
case "$*" in
    'status --json')
        if [ -d "$LIFECYCLE_INDEX_PATH" ]; then
            mv "$LIFECYCLE_INDEX_PATH" "$R175_RENAMED_INDEX"
        fi
        [ -d "$R175_RENAMED_INDEX" ]
        printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$R175_RENAMED_INDEX"
        ;;
    'retirement-verifier --native-root-fd 3')
        printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$R175_RENAMED_INDEX"
        ;;
    *) exit 11 ;;
esac
`)
	enqueueErr := c.QueueRetirement(t.Context(), checkout)
	var after unix.Stat_t
	if err := unix.Stat(renamed, &after); err != nil || before.Dev != after.Dev || before.Ino != after.Ino {
		t.Fatalf("status did not rename the same directory: before %d:%d, after %d:%d, error %v",
			before.Dev, before.Ino, after.Dev, after.Ino, err)
	}
	if !errors.Is(enqueueErr, errRetirementRetryTargetChanged) || !errors.Is(enqueueErr, errRetirementUnknown) {
		t.Errorf("second enqueue should report UNKNOWN for the changed retry: %v", enqueueErr)
	}
	second, err := readJSONFile[pendingIndexDeletion](pending)
	if err != nil {
		t.Fatal(err)
	}
	for name, removal := range second.Removals {
		if removal.Directory == identity {
			t.Errorf("second enqueue reported UNKNOWN but saved removal %q for the renamed retry inode", name)
		}
	}
	control := second.Removals[filepath.Base(sibling)]
	if control.Directory != siblingIdentity || control.DirectoryPath != sibling || !completeRetirementDirectoryIdentity(control) {
		t.Fatalf("second enqueue did not witness the distinct ready directory: %+v", control)
	}
	owner := Consumer{Root: c.Root, CodeGraph: c.CodeGraph}
	if err := owner.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, sibling, false)
	assertLegacyIndex(t, renamed, true)
	lifecycleExists(t, pending, false)
}

func TestR175ReplayPreservesAFormerAliasTarget(t *testing.T) {
	for _, scenario := range []string{"unchanged", "retargeted"} {
		t.Run(scenario, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			t.Setenv("CODEGRAPH_DIR", "")
			c, checkout, ready, _ := retireFixture(t)
			original := filepath.Join(checkout, ".codegraph-worktree-"+checkoutHash(checkout)[:24])
			if err := os.Rename(ready, original); err != nil {
				t.Fatal(err)
			}
			lifecycleWrite(t, filepath.Join(ready, "ready"), "")
			alias := filepath.Join(checkout, ".codegraph")
			if err := os.Symlink(filepath.Base(original), alias); err != nil {
				t.Fatal(err)
			}
			c.CodeGraph = retirementStatusCLI(t, `
set -eu
[ "$PWD" = "$LIFECYCLE_CHECKOUT" ] && [ -f "$LIFECYCLE_INDEX_PATH/ready" ]
case "$*" in
  'status --json')
    printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
    ;;
  'retirement-verifier --native-root-fd 3')
    printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"
    ;;
  *) exit 11 ;;
esac
`)
			writer := lifecycleFlock(t, original, unix.LOCK_EX)
			defer writer.Close()
			if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			pending := retirePendingFile(c, checkout)
			record, err := readJSONFile[pendingIndexDeletion](pending)
			if err != nil || len(record.RetryTargets) != 1 || len(record.Removals) != 0 {
				t.Fatalf("first enqueue did not store one retry with no removal: %+v, %v", record, err)
			}
			lifecycleExists(t, filepath.Join(original, retirementDirectoryToken), false)
			second := filepath.Join(checkout, ".different-index")
			if scenario == "retargeted" {
				lifecycleWrite(t, filepath.Join(second, legacyDatabase), "separate database")
				link := filepath.Join(checkout, ".new-alias")
				if err := os.Symlink(filepath.Base(second), link); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(link, alias); err != nil {
					t.Fatal(err)
				}
			}
			lifecycleRelease(t, writer)
			var log bytes.Buffer
			owner := Consumer{Root: c.Root, CodeGraph: c.CodeGraph, Log: &log}
			if err := owner.retryPendingRetirements(t.Context()); err != nil {
				t.Fatal(err)
			}
			if scenario == "retargeted" {
				body, err := os.ReadFile(filepath.Join(original, legacyDatabase))
				if err != nil || string(body) != "legacy" {
					t.Fatalf("retry retired the original after its alias was retargeted: %q, %v\n%s", body, err, &log)
				}
				assertLegacyIndex(t, original, true)
				lifecycleExists(t, filepath.Join(second, legacyDatabase), true)
				lifecycleExists(t, filepath.Join(original, retirementDirectoryToken), false)
				lifecycleExists(t, filepath.Join(second, retirementDirectoryToken), false)
				if !strings.Contains(log.String(), "UNKNOWN") || !strings.Contains(log.String(), alias) {
					t.Fatalf("retargeted alias lacked UNKNOWN diagnostic: %s", &log)
				}
			} else {
				assertLegacyIndex(t, original, false)
			}
			lifecycleExists(t, pending, false)
		})
	}
}

func TestR175DefaultCommandPersistsTokenlessExclusiveRetry(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	c, checkout, index, _ := retireFixture(t)
	writer := lifecycleFlock(t, index, unix.LOCK_EX)
	defer writer.Close()
	if err := c.RetireIndex(t.Context(), checkout); err != nil && !errors.Is(err, errRetirementUnknown) {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	record, receiptErr := readJSONFile[pendingIndexDeletion](pending)
	assertLegacyIndex(t, index, true)
	lifecycleExists(t, filepath.Join(index, retirementDirectoryToken), false)
	lifecycleRelease(t, writer)
	var log bytes.Buffer
	owner := Consumer{Root: c.Root, CodeGraph: c.CodeGraph, Log: &log}
	if err := owner.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(index, legacyDatabase)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("default command left no retry that retired the database: legacy stat %v, first receipt %+v, read %v\n%s", err, record, receiptErr, &log)
	}
	if receiptErr != nil || len(record.RetryTargets) != 1 || len(record.Removals) != 0 ||
		record.QueuedAt.IsZero() || retirementLatestHolder(record).Before(record.QueuedAt) {
		t.Fatalf("default command did not durably save its first retry queue time and holder: %+v, %v", record, receiptErr)
	}
	assertLegacyIndex(t, index, false)
	lifecycleExists(t, pending, false)
}

func TestR175HiddenMarkedSiblingDoesNotStarveVisibleRetry(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("CODEGRAPH_DIR", "")
	c, checkout, index, _ := retireFixture(t)
	sibling := filepath.Join(checkout, ".codegraph")
	for _, name := range legacyIndexNames {
		lifecycleWrite(t, filepath.Join(sibling, name), "marked sibling content")
	}
	lifecycleWrite(t, filepath.Join(sibling, legacyLock), "")
	writer := lifecycleFlock(t, index, unix.LOCK_EX)
	defer writer.Close()
	c.CodeGraph = retirementStatusCLI(t, `printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"`)
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	first, err := readJSONFile[pendingIndexDeletion](pending)
	if err != nil || len(first.RetryTargets) != 1 || len(first.Removals) != 1 {
		t.Fatalf("expected a visible retry and independent sibling: %+v, %v", first, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	db := filepath.Join(sibling, legacyDatabase)
	if err := c.RetireIndex(cancelAfterLegacyDatabaseUnlink{Context: ctx, cancel: cancel, database: db}, checkout); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupt sibling after main unlink: %v", err)
	}
	hidden := filepath.Join(t.TempDir(), "hidden-marked-index")
	if err := os.Rename(sibling, hidden); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(hidden, retirementMarker)
	lifecycleExists(t, marker, true)
	lifecycleExists(t, filepath.Join(hidden, retirementAlias), true)
	lifecycleExists(t, filepath.Join(index, retirementDirectoryToken), false)
	before := readRetirementRemovalBytes(t, pending, filepath.Base(sibling))
	lifecycleRelease(t, writer)
	scoped := retirementStatusCLI(t, `
case "$retirement_request" in
  *'"directory":".fixture-index"'*) ;;
  *) exit 11 ;;
esac
[ "$*" = 'retirement-verifier --native-root-fd 3' ] || exit 12
if flock -s -n "$LIFECYCLE_INDEX_PATH/codegraph.db.flock" -c true; then exit 13; fi
printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"
`)
	var log bytes.Buffer
	owner := Consumer{Root: c.Root, CodeGraph: scoped, Log: &log}
	if err := owner.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(index, legacyDatabase)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("hidden marked sibling starved the independent released retry: legacy stat %v\n%s", err, &log)
	}
	assertLegacyIndex(t, index, false)
	lifecycleExists(t, marker, true)
	lifecycleExists(t, filepath.Join(hidden, retirementAlias), true)
	if after := readRetirementRemovalBytes(t, pending, filepath.Base(sibling)); !bytes.Equal(before, after) {
		t.Fatalf("retiring the visible retry rewrote the hidden recovery: was %s, got %s", before, after)
	}
	last, err := readJSONFile[pendingIndexDeletion](pending)
	siblingName := filepath.Base(sibling)
	if err != nil || len(last.RetryTargets) != 0 || len(last.Removals) != 1 || !last.QueuedAt.Equal(first.QueuedAt) || last.Holders[siblingName].ObservedAt.Before(first.Holders[siblingName].ObservedAt) {
		t.Fatalf("hidden sibling, queue time or its holder time lost after scoped retry: %+v, %v", last, err)
	}
}

func TestR175RecordedRetryCannotWitnessRetargetedAlias(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("CODEGRAPH_DIR", "")
	c, checkout, original, _ := retireFixture(t)
	alias := filepath.Join(checkout, ".codegraph")
	if err := os.Symlink(filepath.Base(original), alias); err != nil {
		t.Fatal(err)
	}
	writer := lifecycleFlock(t, original, unix.LOCK_EX)
	defer writer.Close()
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	lifecycleRelease(t, writer)
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	witnessed, err := readJSONFile[pendingIndexDeletion](pending)
	if err != nil || len(witnessed.RetryTargets) != 0 || len(witnessed.Removals) != 1 ||
		!completeRetirementDirectoryIdentity(witnessed.Removals[filepath.Base(original)]) {
		t.Fatalf("exclusive replay did not witness the original directory: %+v, %v", witnessed, err)
	}
	replacement := filepath.Join(checkout, ".independent-unselected-index")
	const replacementContents = "unselected replacement"
	legacy := filepath.Join(replacement, legacyDatabase)
	lifecycleWrite(t, legacy, replacementContents)
	lifecycleWrite(t, filepath.Join(replacement, legacyLock), "")
	replacementLink := filepath.Join(checkout, ".replacement-link")
	if err := os.Symlink(filepath.Base(replacement), replacementLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacementLink, alias); err != nil {
		t.Fatal(err)
	}
	t.Setenv("R175_REPLACEMENT_DB", legacy)
	t.Setenv("RETIREMENT_STATUS_ARGV", strings.Join(retirementStatusArgs, " "))
	t.Setenv("RETIREMENT_VERIFIER_ARGV", strings.Join(retirementVerifierArgs, " "))
	c.CodeGraph = lifecycleCLI(t, `
set -eu
if [ "$*" = "$RETIREMENT_VERIFIER_ARGV" ]; then
  cd -P "/proc/$$/fd/3"
  [ "$PWD" = "$LIFECYCLE_CHECKOUT" ]
  while IFS= read -r request; do
    if flock -s -n "$R175_REPLACEMENT_DB.flock" -c true; then exit 13; fi
    directory=$(printf '%s\n' "$request" | sed -n 's/.*"directory":"\([^"]*\)".*/\1/p')
    index=$LIFECYCLE_INDEX_PATH
    [ -z "$directory" ] || index=$PWD/$directory
    printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$index"
  done
  exit 0
fi
[ "$PWD" = "$LIFECYCLE_CHECKOUT" ]
[ "$*" = "$RETIREMENT_STATUS_ARGV" ] || exit 11
printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
`)
	if err := c.QueueRetirement(t.Context(), checkout); err != nil && !errors.Is(err, errRetirementUnknown) {
		t.Fatal(err)
	}
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(legacy); err != nil || string(body) != replacementContents {
		t.Fatalf("second enqueue retired the replacement via a retargeted witnessed alias: %q, %v", body, err)
	}
	assertLegacyIndex(t, original, true)
	lifecycleExists(t, filepath.Join(replacement, retirementDirectoryToken), false)
	last, err := readJSONFile[pendingIndexDeletion](pending)
	if err != nil || len(last.Removals) != 1 || last.Removals[filepath.Base(original)].DirectoryToken != witnessed.Removals[filepath.Base(original)].DirectoryToken {
		t.Fatalf("retargeting disturbed the original witness: %+v, %v", last, err)
	}
}

func TestR175InterruptedRetryRollsBackDespiteRetargetedAlias(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("CODEGRAPH_DIR", "")
	c, checkout, original, _ := retireFixture(t)
	alias := filepath.Join(checkout, ".codegraph")
	if err := os.Symlink(filepath.Base(original), alias); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(original, legacyDatabase)
	before, err := os.Stat(db)
	if err != nil {
		t.Fatal(err)
	}
	writer := lifecycleFlock(t, original, unix.LOCK_EX)
	defer writer.Close()
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	lifecycleRelease(t, writer)
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := c.RetireIndex(cancelAfterLegacyDatabaseUnlink{Context: ctx, cancel: cancel, database: db}, checkout); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupt converted retirement after first unlink: %v", err)
	}
	lifecycleExists(t, db, false)
	lifecycleExists(t, filepath.Join(original, retirementMarker), true)
	lifecycleExists(t, filepath.Join(original, retirementAlias), true)
	interrupted, err := readJSONFile[pendingIndexDeletion](pending)
	witness := interrupted.Removals[filepath.Base(original)]
	if err != nil || witness.RequiredAlias != filepath.Base(alias) || witness.Complete || witness.Marker == "" {
		t.Fatalf("the interrupted receipt does not retain the nonterminal alias witness: %+v, %v", witness, err)
	}
	replacement := filepath.Join(checkout, ".replacement")
	replacementDB := filepath.Join(replacement, legacyDatabase)
	lifecycleWrite(t, replacementDB, "other database")
	link := filepath.Join(checkout, ".replacement-link")
	if err := os.Symlink(filepath.Base(replacement), link); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(link, alias); err != nil {
		t.Fatal(err)
	}
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(db)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("retargeted alias prevented rollback of the original database: %v", err)
	}
	assertLegacyIndex(t, original, true)
	lifecycleExists(t, filepath.Join(original, retirementMarker), false)
	lifecycleExists(t, filepath.Join(original, retirementAlias), false)
	if body, err := os.ReadFile(replacementDB); err != nil || string(body) != "other database" {
		t.Fatalf("rollback touched the replacement database: %q, %v", body, err)
	}
	restored, err := readJSONFile[pendingIndexDeletion](pending)
	next := restored.Removals[filepath.Base(original)]
	if err != nil || next.DirectoryToken != witness.DirectoryToken || next.RequiredAlias != witness.RequiredAlias ||
		!restored.QueuedAt.Equal(interrupted.QueuedAt) || retirementLatestHolder(restored).Before(retirementLatestHolder(interrupted)) {
		t.Fatalf("rollback lost the original alias witness, queue time or holder time: %+v, %v", restored, err)
	}
}

func TestR175ReenqueueCannotCreateAnUnboundDuplicateWitness(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("CODEGRAPH_DIR", "")
	c, checkout, original, _ := retireFixture(t)
	alias := filepath.Join(checkout, ".codegraph")
	if err := os.Symlink(filepath.Base(original), alias); err != nil {
		t.Fatal(err)
	}
	writer := lifecycleFlock(t, original, unix.LOCK_EX)
	defer writer.Close()
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	lifecycleRelease(t, writer)
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	reader := lifecycleFlock(t, original, unix.LOCK_SH)
	defer reader.Close()
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	lifecycleRelease(t, reader)
	replacement := filepath.Join(checkout, ".replacement")
	if err := os.Mkdir(replacement, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(checkout, ".replacement-link")
	if err := os.Symlink(filepath.Base(replacement), link); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(link, alias); err != nil {
		t.Fatal(err)
	}
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(filepath.Join(original, legacyDatabase)); err != nil || string(body) != "legacy" {
		t.Fatalf("a duplicate witness let the owner retire the original after alias retarget: %q, %v", body, err)
	}
	last, err := readJSONFile[pendingIndexDeletion](retirePendingFile(c, checkout))
	if err != nil || len(last.Removals) != 1 || last.Removals[filepath.Base(original)].RequiredAlias != filepath.Base(alias) {
		t.Fatalf("repeat enqueue changed the authorized removal set: %+v, %v", last, err)
	}
}

func TestR175BusyReceiptWithoutRecordCannotAcknowledgeRetirement(t *testing.T) {
	for _, enqueue := range []bool{false, true} {
		t.Run(map[bool]string{false: "default", true: "enqueue"}[enqueue], func(t *testing.T) {
			c, checkout, original, _ := retireFixture(t)
			writer := lifecycleFlock(t, original, unix.LOCK_EX)
			defer writer.Close()
			pending := retirePendingFile(c, checkout)
			lifecycleWrite(t, pending+".lock", "")
			stale := lifecycleFlock(t, pending+".lock", unix.LOCK_EX)
			defer stale.Close()
			lifecycleExists(t, pending, false)
			calls := recordRetirementCalls(t, &c)
			run := c.RetireIndex
			if enqueue {
				run = c.QueueRetirement
			}
			opened := watchRetirementOpens(t, pending+".lock")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			returned := make(chan error, 1)
			go func() { returned <- run(ctx, checkout) }()
			testwait.UntilBeforeAnswer(t, "retirement tried the held receipt lock twice", "retirement", returned, func() (int, bool) {
				return opened(pending + ".lock"), opened(pending+".lock") >= 2
			})
			cancel()
			if err := testwait.Receive(t, "the blocked retirement returns", returned); !errors.Is(err, context.Canceled) {
				t.Fatalf("blocked retirement did not end at its cancellation: %v", err)
			}
			lifecycleExists(t, pending, false)
			if got := calls(); len(got) != 0 {
				t.Fatalf("retirement ran codegraph %q while another process held the receipt lock", got)
			}
			lifecycleRelease(t, stale)
			if err := run(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			saved, err := readJSONFile[pendingIndexDeletion](pending)
			if err != nil || len(saved.RetryTargets) != 1 || len(saved.Removals) != 0 ||
				saved.QueuedAt.IsZero() || retirementLatestHolder(saved).Before(saved.QueuedAt) {
				t.Fatalf("released receipt lock did not allow the original durable retry: %+v, %v", saved, err)
			}
			assertLegacyIndex(t, original, true)
		})
	}
}

func TestR175VisibleRequiredSpellingPreventsScopedRetirement(t *testing.T) {
	_, checkout, original, _ := retireFixture(t)
	fd, err := unix.Open(checkout, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	hidden := ".hidden-index"
	required := ".required-index-link"
	record := retirementRemoval{
		DirectoryPath: filepath.Join(checkout, hidden), DirectoryToken: "abcdefabcdefabcdefabcdefabcdefab",
		RequiredAlias: required, Aliases: []string{hidden}, Marker: "old-interrupted-retirement",
	}
	current := retirementRemoval{DirectoryPath: original, DirectoryToken: "abcdefabcdefabcdefabcdefabcdefaa"}
	scoped := func() error {
		return verifyIndependentRetirementTarget(checkout, fd, filepath.Base(original), current, map[string]retirementRemoval{hidden: record})
	}
	if err := scoped(); err != nil {
		t.Fatalf("invisible marked sibling blocked independent scope: %v", err)
	}
	if err := os.Symlink(filepath.Base(original), filepath.Join(checkout, required)); err != nil {
		t.Fatal(err)
	}
	if err := scoped(); !errors.Is(err, errRetirementUnknown) {
		t.Fatalf("scope accepted a visible required spelling omitted from the old alias enumeration: %v", err)
	}
}

func TestR175MovedSavedAliasCannotPoisonAnExistingReceipt(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("CODEGRAPH_DIR", "")
	c, checkout, original, _ := retireFixture(t)
	alias := filepath.Join(checkout, ".selected-index")
	if err := os.Symlink(filepath.Base(original), alias); err != nil {
		t.Fatal(err)
	}
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	before, err := readJSONFile[pendingIndexDeletion](pending)
	if err != nil || len(before.Removals) != 1 {
		t.Fatalf("queue did not witness the original directory: %+v, %v", before, err)
	}
	replacement := filepath.Join(checkout, ".replacement")
	lifecycleWrite(t, filepath.Join(replacement, legacyDatabase), "replacement")
	link := filepath.Join(checkout, ".replacement-link")
	if err := os.Symlink(filepath.Base(replacement), link); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(link, alias); err != nil {
		t.Fatal(err)
	}
	writer := lifecycleFlock(t, replacement, unix.LOCK_EX)
	defer writer.Close()
	t.Setenv("LIFECYCLE_INDEX_PATH", alias)
	cause := c.QueueRetirement(t.Context(), checkout)
	after, err := readJSONFile[pendingIndexDeletion](pending)
	if err != nil || len(after.RetryTargets) != 0 {
		t.Fatalf("discovery persisted a retry overlapping an earlier receipt: %+v, %v", after, err)
	}
	if !errors.Is(cause, errRetirementUnknown) {
		t.Fatalf("overlapping discovery did not report UNKNOWN: %v", cause)
	}
	t.Setenv("LIFECYCLE_INDEX_PATH", original)
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, original, false)
	lifecycleExists(t, filepath.Join(replacement, legacyDatabase), true)
}

func TestR175ConvertedRetryAfterItsMarkerCannotRetireReplacementWithCopiedToken(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("CODEGRAPH_DIR", "")
	c, checkout, original, _ := retireFixture(t)
	alias := filepath.Join(checkout, ".codegraph")
	if err := os.Symlink(filepath.Base(original), alias); err != nil {
		t.Fatal(err)
	}
	writer := lifecycleFlock(t, original, unix.LOCK_EX)
	defer writer.Close()
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	lifecycleRelease(t, writer)
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	matrixInterrupt(t, c, checkout, func() bool { return matrixExists(t, filepath.Join(original, retirementMarker)) })
	record, err := readJSONFile[pendingIndexDeletion](pending)
	witness := record.Removals[filepath.Base(original)]
	if err != nil || len(record.RetryTargets) != 0 || witness.RequiredAlias != filepath.Base(alias) || witness.Marker == "" {
		t.Fatalf("exclusive retry did not reach its marker as the expected alias-bound receipt: %+v, %v", record, err)
	}
	parked := filepath.Join(t.TempDir(), "parked-original")
	if err := os.Rename(original, parked); err != nil {
		t.Fatal(err)
	}
	lifecycleWrite(t, filepath.Join(original, legacyDatabase), "replacement")
	lifecycleWrite(t, filepath.Join(original, legacyLock), "")
	lifecycleWrite(t, filepath.Join(original, retirementDirectoryToken), witness.DirectoryToken)
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(filepath.Join(original, legacyDatabase)); err != nil || string(body) != "replacement" {
		t.Fatalf("a copied directory token let a converted retry retire the replacement: %q, %v", body, err)
	}
	assertLegacyIndex(t, parked, true)
	lifecycleExists(t, filepath.Join(parked, retirementMarker), true)
	after, err := readJSONFile[pendingIndexDeletion](pending)
	kept := after.Removals[filepath.Base(original)]
	sameWitnesses := slices.EqualFunc(kept.Files, witness.Files, func(first, second legacyFile) bool {
		return first.Name == second.Name && first.Link == second.Link && first.Size == second.Size && first.Digest == second.Digest
	})
	if err != nil || kept.DirectoryToken != witness.DirectoryToken || !sameWitnesses {
		t.Fatalf("replacement changed the converted retry token or file witnesses: %+v, %v", after, err)
	}
}

func TestR175DiscardedRetryPreservesItsSiblingRecovery(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("CODEGRAPH_DIR", "")
	c, checkout, index, _ := retireFixture(t)
	sibling := filepath.Join(checkout, ".codegraph")
	for _, name := range legacyIndexNames {
		lifecycleWrite(t, filepath.Join(sibling, name), "marked sibling content")
	}
	lifecycleWrite(t, filepath.Join(sibling, legacyLock), "")
	writer := lifecycleFlock(t, index, unix.LOCK_EX)
	defer writer.Close()
	c.CodeGraph = lifecycleCLI(t, `printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"`)
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	db := filepath.Join(sibling, legacyDatabase)
	if err := c.RetireIndex(cancelAfterLegacyDatabaseUnlink{Context: ctx, cancel: cancel, database: db}, checkout); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupt sibling after main unlink: %v", err)
	}
	before, err := readJSONFile[pendingIndexDeletion](pending)
	if err != nil || len(before.RetryTargets) != 1 || before.Removals[filepath.Base(sibling)].Marker == "" {
		t.Fatalf("expected a retry and marked sibling in the same receipt: %+v, %v", before, err)
	}
	originalRecovery := readRetirementRemovalBytes(t, pending, filepath.Base(sibling))
	parked := filepath.Join(t.TempDir(), "parked-original")
	if err := os.Rename(index, parked); err != nil {
		t.Fatal(err)
	}
	lifecycleWrite(t, filepath.Join(index, legacyDatabase), "replacement")
	if err := c.QueueRetirement(t.Context(), checkout); !errors.Is(err, errRetirementUnknown) {
		t.Fatalf("replacement did not report UNKNOWN: %v", err)
	}
	after, err := readJSONFile[pendingIndexDeletion](pending)
	siblingName := filepath.Base(sibling)
	if err != nil || len(after.RetryTargets) != 0 || len(after.Removals) != 1 || !after.QueuedAt.Equal(before.QueuedAt) || after.Holders[siblingName].ObservedAt.Before(before.Holders[siblingName].ObservedAt) {
		t.Fatalf("discarding a replaced retry removed its sibling recovery, queue time or sibling holder time: %+v, %v", after, err)
	}
	if got := readRetirementRemovalBytes(t, pending, filepath.Base(sibling)); string(got) != string(originalRecovery) {
		t.Fatalf("discarding a replaced retry rewrote the original recovery: %s", got)
	}
	c.CodeGraph = lifecycleCLI(t, `printf '{"indexPath":"%s","mode":"unknown","state":"unknown"}\n' "$LIFECYCLE_INDEX_PATH"`)
	if err := c.GC(t.Context(), strings.Repeat("a", 64)); err != nil {
		t.Fatalf("collect marked sibling recovery: %v", err)
	}
	if body, err := os.ReadFile(db); err != nil || string(body) != "marked sibling content" {
		t.Fatalf("sibling recovery did not restore the original database: %q, %v", body, err)
	}
	lifecycleExists(t, filepath.Join(sibling, retirementMarker), false)
	assertLegacyIndex(t, parked, true)
	if body, err := os.ReadFile(filepath.Join(index, legacyDatabase)); err != nil || string(body) != "replacement" {
		t.Fatalf("sibling recovery touched the replacement: %q, %v", body, err)
	}
}

type retargetAfterRetryUnlink struct {
	context.Context
	legacy string
	alias  string
	next   string
	once   sync.Once
	err    error
}

func (c *retargetAfterRetryUnlink) Err() error {
	if _, err := os.Stat(c.legacy); errors.Is(err, os.ErrNotExist) {
		c.once.Do(func() { c.err = os.Rename(c.next, c.alias) })
	}
	return c.Context.Err()
}

func TestR175RetargetDuringFirstUnlinkKeepsRecovery(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("CODEGRAPH_DIR", "")
	c, checkout, original, _ := retireFixture(t)
	alias := filepath.Join(checkout, ".codegraph")
	if err := os.Symlink(filepath.Base(original), alias); err != nil {
		t.Fatal(err)
	}
	writer := lifecycleFlock(t, original, unix.LOCK_EX)
	defer writer.Close()
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	lifecycleRelease(t, writer)
	pending := retirePendingFile(c, checkout)
	before, err := readJSONFile[pendingIndexDeletion](pending)
	if err != nil || len(before.RetryTargets) != 1 || len(before.Removals) != 0 {
		t.Fatalf("first enqueue did not leave exactly one exclusive retry: %+v, %v", before, err)
	}
	replacement := filepath.Join(checkout, ".replacement")
	lifecycleWrite(t, filepath.Join(replacement, legacyDatabase), "replacement")
	next := filepath.Join(checkout, ".replacement-link")
	if err := os.Symlink(filepath.Base(replacement), next); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(original, legacyDatabase)
	interrupt := &retargetAfterRetryUnlink{Context: t.Context(), legacy: db, alias: alias, next: next}
	if err := c.RetireIndex(interrupt, checkout); !errors.Is(err, errRetirementUnknown) {
		t.Fatalf("alias retarget during first unlink did not report UNKNOWN: %v", err)
	}
	if interrupt.err != nil {
		t.Fatal(interrupt.err)
	}
	lifecycleExists(t, db, false)
	lifecycleExists(t, db+"-wal", true)
	lifecycleExists(t, filepath.Join(original, retirementMarker), true)
	after, err := readJSONFile[pendingIndexDeletion](pending)
	if err != nil || len(after.RetryTargets) != 0 || after.Removals[filepath.Base(original)].Marker == "" ||
		!after.QueuedAt.Equal(before.QueuedAt) || retirementLatestHolder(after).Before(retirementLatestHolder(before)) {
		t.Fatalf("retarget during the first unlink discarded the marked conversion receipt: %+v, %v", after, err)
	}
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, original, true)
	lifecycleExists(t, filepath.Join(original, retirementMarker), false)
	lifecycleExists(t, filepath.Join(replacement, legacyDatabase), true)
}
