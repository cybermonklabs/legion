package tokenfile

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func inode(t *testing.T, path string) uint64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Sys().(*syscall.Stat_t).Ino
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, entry := range entries {
		listed = append(listed, entry.Name())
	}
	return listed
}

func read(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestWriteReplacesTheTokenByARenameInItsDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token")
	if err := Write(path, []byte("first\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, dirBefore := inode(t, path), inode(t, dir)
	if err := Write(path, []byte("second\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := read(t, path); got != "second\n" {
		t.Fatalf("the token reads %q, want the second write", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("the token has mode %04o, want the 0644 its write named", info.Mode().Perm())
	}
	if inode(t, path) == before {
		t.Fatal("the token kept its inode: it was written in place, where a reader can read it half done")
	}
	if inode(t, dir) != dirBefore {
		t.Fatal("the token's directory was made again")
	}
	if listed := names(t, dir); len(listed) != 1 {
		t.Fatalf("the directory holds %v, want the token alone", listed)
	}
}

func TestAFailedWriteKeepsTheOldTokenAndMakesNoDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token")
	if err := Write(path, []byte("kept\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err := Write(path, []byte("lost\n"), 0o600); err == nil {
		t.Fatal("a write into a directory it cannot write answered no error")
	}
	if got := read(t, path); got != "kept\n" {
		t.Fatalf("a failed write left %q, want the old token", got)
	}

	missing := filepath.Join(t.TempDir(), "absent")
	if err := Write(filepath.Join(missing, "token"), []byte("x"), 0o600); err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("a write into a missing directory answered %v, want an error naming it", err)
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the write made the missing directory (%v); a writer never makes one", err)
	}
}

func TestRemoveStaleRemovesOnlyTheTemporaryFilesOfItsOwnToken(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token")
	if err := Write(path, []byte("token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stale, err := os.CreateTemp(dir, temporaryPrefix+"token-*")
	if err != nil {
		t.Fatal(err)
	}
	_ = stale.Close()
	others := []string{".hidden", "notes", temporaryPrefix + "broker-123", temporaryPrefix + "token-x-123"}
	for _, other := range others {
		if err := os.WriteFile(filepath.Join(dir, other), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := RemoveStale(path); err != nil {
		t.Fatal(err)
	}
	want := ".hidden .tokenfile-broker-123 .tokenfile-token-x-123 notes token"
	if got := strings.Join(names(t, dir), " "); got != want {
		t.Fatalf("after RemoveStale the directory holds %q, want %q: the token, files no writer made, and the temporary files of other tokens, whose writers may be writing them now", got, want)
	}
}

type recorder struct {
	mu    sync.Mutex
	lines []string
}

func (r *recorder) logf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, fmt.Sprintf(format, args...))
}

func (r *recorder) count(term string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, line := range r.lines {
		if strings.Contains(line, term) {
			n++
		}
	}
	return n
}

type minter struct {
	mu       sync.Mutex
	calls    int
	fail     map[int]bool
	lifetime time.Duration
}

func (m *minter) mint(context.Context) ([]byte, time.Duration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	if m.fail[m.calls] {
		return nil, 0, errors.New("the source is down")
	}
	return []byte(fmt.Sprintf("token-%d\n", m.calls)), m.lifetime, nil
}

func startKeep(t *testing.T, c *clocktest.Fake, path string, m *minter, r *recorder) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- keep(ctx, c, path, 0o600, m.mint, r.logf) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Errorf("Keep ended with %v when its context ended, want nil", err)
		}
	})
}

func TestKeepRenewsAtASixthOfTheTokensLifetime(t *testing.T) {
	c := clocktest.New(time.Now())
	dir := t.TempDir()
	path := filepath.Join(dir, "token")
	stale, err := os.CreateTemp(dir, temporaryPrefix+"token-*")
	if err != nil {
		t.Fatal(err)
	}
	_ = stale.Close()
	r := &recorder{}
	startKeep(t, c, path, &minter{lifetime: time.Hour}, r)

	start := c.Now()
	due := c.AwaitArmed(t, "the renewal", 1)[0]
	if got := read(t, path); got != "token-1\n" {
		t.Fatalf("the first write left %q", got)
	}
	if listed := names(t, dir); len(listed) != 1 {
		t.Fatalf("the directory holds %v after the first write, want the token alone: Keep removes a writer's stale files", listed)
	}
	if due.Sub(start) != 10*time.Minute {
		t.Fatalf("a token of an hour is renewed %v after its write, want 10m", due.Sub(start))
	}
	c.Set(due)
	testwait.UntilPolling(t, 5*time.Millisecond, "the renewed token", func() (string, bool) {
		got := read(t, path)
		return got, got == "token-2\n"
	})
	if n := r.count("token written"); n < 1 {
		t.Fatalf("Keep logged %v, want a line saying each token was written", r.lines)
	}

	short := filepath.Join(t.TempDir(), "token")
	c2 := clocktest.New(time.Now())
	startKeep(t, c2, short, &minter{lifetime: 6 * time.Minute}, &recorder{})
	if due := c2.AwaitArmed(t, "the short token's renewal", 1)[0]; due.Sub(c2.Now()) != time.Minute {
		t.Fatalf("a token of 6 minutes is renewed %v after its write, want a sixth of its life, 1m", due.Sub(c2.Now()))
	}
}

func TestKeepTriesAgainThirtySecondsAfterAFailureAndKeepsTheOldToken(t *testing.T) {
	c := clocktest.New(time.Now())
	path := filepath.Join(t.TempDir(), "token")
	r := &recorder{}
	m := &minter{lifetime: time.Hour, fail: map[int]bool{2: true}}
	startKeep(t, c, path, m, r)

	c.Set(c.AwaitArmed(t, "the renewal", 1)[0])
	retry := c.AwaitArmedWhere(t, "the retry after the failed mint", func(armed []time.Time) bool { return len(armed) == 1 && r.count("not written") == 1 })[0]
	if got := retry.Sub(c.Now()); got != 30*time.Second {
		t.Fatalf("a failed renewal is tried again after %v, want 30s", got)
	}
	if got := read(t, path); got != "token-1\n" {
		t.Fatalf("a failed renewal left %q, want the old token", got)
	}
	c.Set(retry)
	testwait.UntilPolling(t, 5*time.Millisecond, "the token of the retry", func() (string, bool) {
		got := read(t, path)
		return got, got == "token-3\n"
	})
}

func TestKeepEndsWithAnErrorForADirectoryItCannotRead(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent", "token")
	err := keep(context.Background(), clocktest.New(time.Now()), missing, 0o600, (&minter{lifetime: time.Hour}).mint, func(string, ...any) {})
	if err == nil || !strings.Contains(err.Error(), filepath.Dir(missing)) {
		t.Fatalf("Keep of a token in a missing directory answered %v, want an error naming it", err)
	}
}
