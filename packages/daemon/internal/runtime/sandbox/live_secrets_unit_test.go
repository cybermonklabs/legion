package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const (
	keyDirBase   = "/dev/shm"
	keyDirPrefix = "legion-live-keydir-"
)

func withKeyDir(base string, use func(dir string) error) (err error) {
	dir, err := os.MkdirTemp(base, keyDirPrefix)
	if err != nil {
		return err
	}
	folder, err := openKeyDir(dir)
	if err != nil {
		return err
	}
	if err := lockKeyDir(folder); err != nil {
		return errors.Join(err, folder.Close())
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir), folder.Close()) }()
	return use(dir)
}

func openKeyDir(dir string) (*os.File, error) {
	return os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
}

func lockKeyDir(folder *os.File) error {
	if err := syscall.Flock(int(folder.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return &fs.PathError{Op: "flock", Path: folder.Name(), Err: err}
	}
	locked, err := folder.Stat()
	if err != nil {
		return err
	}
	named, err := os.Lstat(folder.Name())
	if err != nil {
		return err
	}
	if !os.SameFile(locked, named) {
		return fmt.Errorf("%s names another folder than the locked one: %w", folder.Name(), fs.ErrNotExist)
	}
	return nil
}

func deleteKeyDirsOfKilledRuns(base string) error {
	entries, err := os.ReadDir(base)
	if err != nil {
		return err
	}
	var failed []error
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), keyDirPrefix) {
			continue
		}
		err := deleteUnlockedKeyDir(filepath.Join(base, entry.Name()))
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, fs.ErrNotExist) {
			failed = append(failed, err)
		}
	}
	return errors.Join(failed...)
}

func deleteUnlockedKeyDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if owner, ok := info.Sys().(*syscall.Stat_t); !ok || int(owner.Uid) != os.Geteuid() {
		return nil
	}
	folder, err := openKeyDir(dir)
	if err != nil {
		return err
	}
	defer folder.Close()
	if err := lockKeyDir(folder); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

func TestACopiedKeyIsGoneOnEveryReturn(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]error{"the checks pass": nil, "a check fails": errors.New("failed on purpose")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var copied string
			err := withKeyDir(t.TempDir(), func(dir string) error {
				copied = dir
				if info, err := os.Stat(dir); err != nil || info.Mode() != os.ModeDir|0o700 {
					t.Errorf("%s: %v (%v), want a folder that only its owner opens", dir, info, err)
				}
				writeMadeUpKey(t, dir)
				return want
			})
			if !errors.Is(err, want) {
				t.Errorf("withKeyDir returned %v, want %v", err, want)
			}
			if copied == "" {
				t.Fatal("withKeyDir never ran the checks")
			}
			if _, err := os.Stat(copied); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s is still there after the return (%v)", copied, err)
			}
		})
	}
}

// TestTheNextRunDeletesTheCopiedKeyOfAKilledRunOnly matters because the pod of a killed run can live
// on and renew its enrollment, and with it the copied key. The kernel frees the lock of a dead run.
func TestTheNextRunDeletesTheCopiedKeyOfAKilledRunOnly(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	pipe, killed := filepath.Join(base, keyDirPrefix+"0"), filepath.Join(base, keyDirPrefix+"1")
	if err := errors.Join(syscall.Mkfifo(pipe, 0o600), os.Mkdir(killed, 0o700)); err != nil {
		t.Fatal(err)
	}
	writeMadeUpKey(t, killed)
	ran := false
	err := withKeyDir(base, func(running string) error {
		ran = true
		writeMadeUpKey(t, running)
		if err := deleteKeyDirsOfKilledRuns(base); err != nil {
			return err
		}
		if _, err := os.Stat(killed); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s, which no run holds, is still there (%v)", killed, err)
		}
		_, err := os.Stat(filepath.Join(running, "key.pem"))
		return err
	})
	if err != nil || !ran {
		t.Errorf("the run beside it ran: %t, and lost its copied key: %v", ran, err)
	}
}

func TestALockOnAFolderThatLostItsNameIsRefused(t *testing.T) {
	t.Parallel()
	for name, another := range map[string]bool{"no folder has the name": false, "another folder has the name": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			dir := filepath.Join(base, keyDirPrefix+"0")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			folder, err := openKeyDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer folder.Close()
			if err := deleteKeyDirsOfKilledRuns(base); err != nil {
				t.Fatal(err)
			}
			if another {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := lockKeyDir(folder); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the lock on the deleted folder returned %v, want %v", err, fs.ErrNotExist)
			}
		})
	}
}

func TestABaseThatCannotBeListedIsAnError(t *testing.T) {
	t.Parallel()
	if err := deleteKeyDirsOfKilledRuns(filepath.Join(t.TempDir(), "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the search for old folders returned %v, want %v", err, fs.ErrNotExist)
	}
}

func writeMadeUpKey(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "key.pem"), []byte("made-up key\n"), 0o600); err != nil {
		t.Error(err)
	}
}
