package leakguard

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The install's parent is under the scratch every role writes, so a role can swap it for a fifo
// while the install runs. The install removes its staging directory, and the old install it moved
// aside, without a plain open of that parent (rolefile.RemoveTree), so it returns without waiting and
// leaves the fifo as it was. os.RemoveAll opens the parent plainly when it cannot unlink the path
// outright, and that open waits for a writer for as long as none comes. Each case
// makes the swap from inside the install, which is only how the test times it: a role makes it
// from its own process.
func TestInstallServedAnswersAParentSwappedForAFifo(t *testing.T) {
	t.Parallel()
	swap := func(scratch, out string) error {
		if err := os.Rename(scratch, out); err != nil {
			return err
		}
		return syscall.Mkfifo(scratch, 0o644)
	}
	t.Run("during the verification", func(t *testing.T) {
		scratch := filepath.Join(t.TempDir(), "scratch")
		swapping := "#!/bin/sh\nmv " + shellprefix.Literal(scratch) + " " + shellprefix.Literal(scratch+".moved") + " && mkfifo " + shellprefix.Literal(scratch) + "\n" +
			"echo '# Usage: check-public-text FILE..., --commits REV..., --tree DIR, gh-guard ARGS, or REMOTE URL.'\nexit 1\n"
		body := served(t, wholeCheck(t, swapping))
		if err := os.MkdirAll(scratch, 0o755); err != nil {
			t.Fatal(err)
		}
		err := returnsWithoutAWriter(t, func() string { return scratch }, "the install", func() error {
			_, err := install(t, filepath.Join(scratch, "leak-check"), theTag, body)
			return err
		})
		if !errors.Is(err, syscall.ENOTDIR) {
			t.Errorf("the install answered %v, want its staged copy refused once the scratch is no directory (ENOTDIR)", err)
		}
		stillFifo(t, scratch)
	})
	t.Run("after the old install is moved aside", func(t *testing.T) {
		root := t.TempDir()
		scratch, out := filepath.Join(root, "scratch"), filepath.Join(root, "out")
		dir := filepath.Join(scratch, "leak-check")
		body := served(t, wholeCheck(t, answersItsHelp))
		if _, err := install(t, dir, theTag, body); err != nil {
			t.Fatal(err)
		}
		var swapped error
		build := t.TempDir()
		err := returnsWithoutAWriter(t, func() string { return scratch }, "the install", func() error {
			_, err := InstallServed(bound(t), ServedInstall{Dir: dir, BuildDir: build, Tag: theTag, Body: body, Start: procgroup.NoReaper, Log: func(format string, _ ...any) {
				if strings.Contains(format, "replaced") {
					swapped = swap(scratch, out)
				}
			}})
			return err
		})
		if swapped != nil || err != nil {
			t.Fatalf("the swap answered %v and the install %v, want both nil", swapped, err)
		}
		var left []string
		for _, name := range entriesOf(t, out) {
			if matched, _ := filepath.Match(".leak-check-install-*.replaced", name); matched {
				left = append(left, name)
			}
		}
		if len(left) != 1 {
			t.Fatalf("the moved-out scratch holds %v, want the one aside the install could not remove", left)
		}
		stillFifo(t, scratch)
	})
}

// The old install the install moves aside is the scratch's too, so a role can leave in it a link
// to a directory of another role's, under a directory the removal cannot unlink it from (mode
// 0555). The aside's removal (rolefile.RemoveTree) leaves the link and what it names as they are:
// it opens no link. os.RemoveAll opens such an entry with O_DIRECTORY|O_NOFOLLOW, which a gVisor
// release can follow a link through (rolefile.OpenDirectory), so in such a pod it deletes what the
// link names; Linux, and newer gVisor, refuse that open, so only such a gVisor shows that control
// fail.
func TestInstallServedRemovesNothingALinkInTheOldInstallNames(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("as root a 0555 directory does not stop the unlink, so the removal never opens the link")
	}
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.Mkdir(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	precious := filepath.Join(victim, "precious")
	if err := os.WriteFile(precious, []byte("kept\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Join(t.TempDir(), "scratch")
	dir := filepath.Join(scratch, "leak-check")
	body := served(t, wholeCheck(t, answersItsHelp))
	if _, err := install(t, dir, theTag, body); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(dir, "locked")
	if err := os.Mkdir(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(locked, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		entries, err := os.ReadDir(scratch)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
		for _, entry := range entries {
			if matched, _ := filepath.Match(".leak-check-install-*.replaced", entry.Name()); !matched {
				continue
			}
			if err := os.Chmod(filepath.Join(scratch, entry.Name(), "locked"), 0o755); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Error(err)
			}
		}
	})
	if _, err := install(t, dir, theTag, body); err != nil {
		t.Fatalf("the second install: %v", err)
	}
	if got, err := os.ReadFile(precious); err != nil || string(got) != "kept\n" {
		t.Fatalf("%s was touched by the old install's removal: %q, %v", precious, got, err)
	}
}

func returnsWithoutAWriter(t *testing.T, fifo func() string, what string, run func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- run() }()
	limit := testwait.Bounded(t, 2*time.Minute, time.Minute)
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
	}
	select {
	case err := <-done:
		return err
	default:
	}
	path := fifo()
	defer bothEnds(t, path)()
	err := testwait.Receive(t, what+" once the fifo "+path+" had both ends", done)
	t.Fatalf("%s did not return within %s while the fifo %s had no other end; given both, it returned %v", what, limit, path, err)
	return nil
}

func bothEnds(t *testing.T, path string) func() {
	t.Helper()
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		t.Errorf("give %s both ends: it is no fifo (%v, %v)", path, info, err)
		return func() {}
	}
	fifo, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Errorf("give the fifo %s both ends: %v", path, err)
		return func() {}
	}
	go func() { _, _ = io.Copy(io.Discard, fifo) }()
	return func() { _ = fifo.Close() }
}

func beforeTheFirstWrite(t *testing.T, parent, pattern string, plant func(dir string) (string, error), what string, write func() error) error {
	t.Helper()
	type planting struct {
		path string
		err  error
	}
	planted := make(chan planting, 1)
	syscall.ForkLock.Lock()
	go func() {
		defer syscall.ForkLock.Unlock()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			entries, err := os.ReadDir(parent)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				planted <- planting{err: err}
				return
			}
			var made []string
			for _, entry := range entries {
				if matched, _ := filepath.Match(pattern, entry.Name()); matched {
					made = append(made, filepath.Join(parent, entry.Name()))
				}
			}
			if len(made) == 1 {
				path, err := plant(made[0])
				planted <- planting{path, err}
				return
			}
		}
		planted <- planting{err: errors.New("nothing matched " + pattern + " under " + parent + " within 10s")}
	}()
	plantingOnce := sync.OnceValue(func() planting { return <-planted })
	err := returnsWithoutAWriter(t, func() string { return plantingOnce().path }, what, write)
	if p := plantingOnce(); p.err != nil {
		t.Fatalf("the plant: %v", p.err)
	}
	return err
}

func stillFifo(t *testing.T, path string) {
	t.Helper()
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("the fifo %s is no longer there as it was (%v, %v)", path, info, err)
	}
}
