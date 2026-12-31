package workspace

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestCodegraphRetirementOwnerUsesSandboxViewOn9p(t *testing.T) {
	dir, store := t.TempDir(), t.TempDir()
	tool := filepath.Join(store, "codegraph-bases")
	if err := execfile.Write(tool, []byte(`#!/bin/sh
set -eu
[ "$1" = retirement-owner ] && [ "$#" = 5 ] && [ ! -e "/proc/$$/fd/3" ] || exit 11
printf 'ordinary\n' > "$3/owner"
`), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fake := clocktest.New(time.Unix(0, 0))
	runCodegraphRetirementOwnerOn(ctx, fake, ownerStarterCancelsOnExit(cancel), tool, store, dir, true, func(fd int, stat *unix.Statfs_t) error {
		if err := unix.Fstatfs(fd, stat); err != nil {
			return err
		}
		stat.Type = 0x01021997
		return nil
	})
	if body, err := os.ReadFile(filepath.Join(store, "owner")); err != nil || string(body) != "ordinary\n" {
		t.Fatalf("9p did not start the ordinary owner without the native binding: %q, %v", body, err)
	}
}

func TestCodegraphNativeRetirementOwnerRetriesFailedOpen(t *testing.T) {
	checkout := filepath.Join(t.TempDir(), "checkout")
	store := t.TempDir()
	if err := os.Symlink(t.TempDir(), checkout); err != nil {
		t.Fatal(err)
	}
	tool := filepath.Join(store, "codegraph-bases")
	if err := execfile.Write(tool, []byte(`#!/bin/sh
set -eu
[ "$1" = retirement-owner ] && [ "$8" = --native-root-fd ] && [ "$9" = 3 ] &&
  [ "/proc/$$/fd/3" -ef "$PWD" ] || exit 11
printf 'bound\n' > "$3/owner"
`), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	fake := clocktest.New(time.Unix(0, 0))
	done := make(chan struct{})
	started := make(chan struct{}, 1)
	go func() {
		defer close(done)
		runCodegraphRetirementOwnerOn(ctx, fake, func(cmd *exec.Cmd) (func(), error) {
			started <- struct{}{}
			return ownerStarterCancelsOnExit(cancel)(cmd)
		}, tool, store, checkout, true, unix.Fstatfs)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the retirement supervisor stops", done)
	}()
	testwait.Eventually(t, "the failed open arms a retry or the supervisor exits", func() bool {
		select {
		case <-started:
			t.Fatal("owner launched with a symlink as its checkout")
		case <-done:
			t.Fatal("supervisor exited without retrying the failed open")
		default:
			return len(fake.Armed()) != 0
		}
		return false
	})
	if err := os.Remove(checkout); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(checkout, 0700); err != nil {
		t.Fatal(err)
	}
	fake.Advance(time.Second)
	testwait.Receive(t, "the retirement supervisor binds the repaired checkout", done)
	if body, err := os.ReadFile(filepath.Join(store, "owner")); err != nil || string(body) != "bound\n" {
		t.Fatalf("retry did not pass the repaired checkout on descriptor 3: %q, %v", body, err)
	}
}

func ownerStarterCancelsOnExit(cancel context.CancelFunc) procgroup.Starter {
	return func(cmd *exec.Cmd) (func(), error) {
		done, err := procgroup.NoReaper(cmd)
		if err != nil {
			cancel()
			return nil, err
		}
		return func() {
			done()
			cancel()
		}, nil
	}
}

func TestCodegraphCollectorRetiresLastWaveWithinOneHourOfReaderClose(t *testing.T) {
	store := configureRetirementCLI(t)
	early := makeLegacyRetirementCheckout(t)
	last := makeLegacyRetirementCheckout(t)
	reader := lockLegacyRetirementReader(t, last)
	queue := filepath.Join(store, "pending-index-deletions")

	enqueue := exec.CommandContext(t.Context(), "codegraph-bases", "retire-index", "--checkout", early, "--store", store, "--enqueue-only")
	if out, err := enqueue.CombinedOutput(); err != nil {
		t.Fatalf("queue the earlier checkout: %v\n%s", err, out)
	}
	fake := clocktest.New(time.Unix(0, 0))
	owners := make(chan *os.Process, 2)
	start := func(cmd *exec.Cmd) (func(), error) {
		done, err := procgroup.NoReaper(cmd)
		if err == nil && cmd.Args[1] == "retirement-owner" {
			owners <- cmd.Process
		}
		return done, err
	}
	stop := startRetirementRole(t, fake, last, start)
	defer stop()
	owner := testwait.Receive(t, "the role launches its retirement owner", owners)
	awaitRetiredLegacyIndex(t, early)
	awaitPendingLegacyIndex(t, queue, last)
	testwait.Eventually(t, "the warm-up has finished enqueueing", func() bool {
		_, err := os.Stat(filepath.Join(last, ".codegraph", "legion-warm.lock"))
		return errors.Is(err, os.ErrNotExist)
	})

	if err := owner.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	awaitCodegraphCollection(t, store, fake.Now())
	collection := fake.Now().Add(30 * time.Minute)
	timers := fake.AwaitArmedWhere(t, "the retirement owner arms its restart and store collection is idle", func(armed []time.Time) bool {
		return len(armed) == 2 && slices.Contains(armed, collection)
	})
	retry := timers[1-slices.Index(timers, collection)]
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	closedAt := fake.Now()
	if retry.After(closedAt.Add(time.Hour)) {
		t.Fatalf("retirement owner restarts %v after the final reader closed, limit 1h", retry.Sub(closedAt))
	}
	fake.Set(retry)
	testwait.Receive(t, "the supervisor relaunches the retirement owner", owners)
	awaitRetiredLegacyIndex(t, last)
	if elapsed := fake.Now().Sub(closedAt); elapsed < 0 || elapsed > time.Hour {
		t.Fatalf("final legacy index retired %v after the reader closed, limit 1h", elapsed)
	}
	t.Logf("the real owner retired both legacy indexes, the final one after %v on the supervisor clock", fake.Now().Sub(closedAt))
}

func TestCodegraphRetirementResumesPendingRecordAfterRoleCancellation(t *testing.T) {
	store := configureRetirementCLI(t)
	dir := makeLegacyRetirementCheckout(t)
	reader := lockLegacyRetirementReader(t, dir)
	queue := filepath.Join(store, "pending-index-deletions")
	fake := clocktest.New(time.Unix(0, 0))
	stop := startRetirementRole(t, fake, dir, procgroup.NoReaper)
	defer stop()
	awaitPendingLegacyIndex(t, queue, dir)
	stop()
	awaitPendingLegacyIndex(t, queue, dir)
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	replacement := makeLegacyRetirementCheckout(t)
	stopReplacement := startRetirementRole(t, fake, replacement, procgroup.NoReaper)
	defer stopReplacement()
	awaitRetiredLegacyIndex(t, dir)
}

func codegraphBasesTestCLI(t *testing.T) string {
	t.Helper()
	binary := os.Getenv("LEGION_TEST_CODEGRAPH_BASES")
	if binary == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("Bazel must supply the codegraph-bases runfile in LEGION_TEST_CODEGRAPH_BASES")
		}
		t.Skip("set LEGION_TEST_CODEGRAPH_BASES to a built codegraph-bases CLI")
	}
	if !filepath.IsAbs(binary) {
		binary = filepath.Join(os.Getenv("TEST_SRCDIR"), binary)
	}
	return binary
}

func TestCodegraphBasesParsesTheDaemonArguments(t *testing.T) {
	binary := codegraphBasesTestCLI(t)
	checkout, store := t.TempDir(), t.TempDir()
	for _, args := range [][]string{
		codegraphRetirementOwnerArgs(store, "view", ""),
		codegraphRetirementOwnerArgs(store, "view", checkout),
		codegraphRetireIndexArgs(checkout, store, false),
		codegraphRetireIndexArgs(checkout, store, true),
		codegraphMarksArgs(store),
		codegraphGCArgs(store, false),
		codegraphGCArgs(store, true),
		codegraphPrepareArgs(checkout, store, false),
		codegraphPrepareArgs(checkout, store, true),
	} {
		out, err := exec.CommandContext(t.Context(), binary, append(slices.Clone(args), "-help")...).CombinedOutput()
		if err != nil {
			t.Errorf("codegraph-bases did not parse the daemon's arguments %q: %v\n%s", args, err, out)
		}
	}
}

func configureRetirementCLI(t *testing.T) string {
	t.Helper()
	binary := codegraphBasesTestCLI(t)
	store, bin := t.TempDir(), t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CODEGRAPH_TEST_RETIREMENT_CLI", binary)
	t.Setenv("CODEGRAPH_SHARED_CONFIG", filepath.Join(store, "shared.json"))
	t.Setenv("CODEGRAPH_BASES_BUCKETS", "us-west1=west-example,us-central1=central-example")
	for name, body := range map[string]string{
		"codegraph-bases": `#!/bin/sh
set -eu
case "$1" in
  retirement-owner|retire-index) exec "$CODEGRAPH_TEST_RETIREMENT_CLI" "$@" ;;
  prepare) exit 3 ;;
  marks|gc) exit 0 ;;
  *) exit 12 ;;
esac
`,
		"codegraph": `#!/bin/sh
set -eu
case "$1" in
  status)
    printf '{"indexPath":"%s/.fixture-index","mode":"shared","state":"ready"}\n' "$PWD" ;;
  retirement-verifier)
    [ "$*" = 'retirement-verifier --native-root-fd 3' ]
    cd -P "/proc/$$/fd/3"
    while IFS= read -r request; do
      printf '{"indexPath":"%s/.fixture-index","mode":"shared","state":"ready","contentCheck":"match"}\n' "$PWD"
    done ;;
  *) exit 13 ;;
esac
`,
	} {
		if err := execfile.Write(filepath.Join(bin, name), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

func makeLegacyRetirementCheckout(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-q", "--allow-empty", "-m", "fixture"},
	} {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("initialize fixture: %v\n%s", err, out)
		}
	}
	index := filepath.Join(dir, ".fixture-index")
	if err := os.Mkdir(index, 0700); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm", ".flock"} {
		if err := os.WriteFile(filepath.Join(index, "codegraph.db"+suffix), []byte("legacy"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func lockLegacyRetirementReader(t *testing.T, checkout string) *os.File {
	t.Helper()
	reader, err := os.Open(filepath.Join(checkout, ".fixture-index"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	if err := unix.Flock(int(reader.Fd()), unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	return reader
}

func startRetirementRole(t *testing.T, c *clocktest.Fake, checkout string, start procgroup.Starter) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		warmCodegraphIndexForRole(ctx, c, start, checkout, c.Now(), false)
	}()
	return func() {
		cancel()
		testwait.Receive(t, "the retirement role stops", done)
	}
}

func awaitPendingLegacyIndex(t *testing.T, queue, checkout string) {
	t.Helper()
	pending := filepath.Join(queue, fmt.Sprintf("%x.json", sha256.Sum256([]byte(checkout))))
	testwait.Eventually(t, "the held index has a durable pending record", func() bool {
		info, err := os.Stat(pending)
		return err == nil && info.Size() > 0
	})
	if _, err := os.Stat(filepath.Join(checkout, ".fixture-index", "codegraph.db")); err != nil {
		t.Fatalf("the held legacy index was removed: %v", err)
	}
}

func awaitRetiredLegacyIndex(t *testing.T, checkout string) {
	t.Helper()
	testwait.Eventually(t, "the owner removes the database and its sidecars", func() bool {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if _, err := os.Stat(filepath.Join(checkout, ".fixture-index", "codegraph.db"+suffix)); !errors.Is(err, os.ErrNotExist) {
				return false
			}
		}
		return true
	})
}
