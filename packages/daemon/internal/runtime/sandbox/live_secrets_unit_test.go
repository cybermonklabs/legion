package sandbox

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

const (
	keyDirBase    = "/dev/shm"
	keyDirPattern = "legion-live-keydir-*"
)

func withKeyDir(base string, use func(dir string) error) (err error) {
	dir, err := os.MkdirTemp(base, keyDirPattern)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	lock, err := lockKeyDir(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	return use(dir)
}

func lockKeyDir(dir string) (*os.File, error) {
	lock, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, errors.Join(&fs.PathError{Op: "flock", Path: dir, Err: err}, lock.Close())
	}
	return lock, nil
}

func deleteKeyDirsOfKilledRuns(base string) error {
	dirs, err := filepath.Glob(filepath.Join(base, keyDirPattern))
	if err != nil {
		return err
	}
	var failed []error
	for _, dir := range dirs {
		lock, err := lockKeyDir(dir)
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
			continue
		}
		if err != nil {
			failed = append(failed, err)
			continue
		}
		failed = append(failed, os.RemoveAll(dir), lock.Close())
	}
	return errors.Join(failed...)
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
	killed, err := os.MkdirTemp(base, keyDirPattern)
	if err != nil {
		t.Fatal(err)
	}
	writeMadeUpKey(t, killed)
	err = withKeyDir(base, func(running string) error {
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
	if err != nil {
		t.Errorf("the run beside it lost its copied key: %v", err)
	}
}

func writeMadeUpKey(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "key.pem"), []byte("made-up key\n"), 0o600); err != nil {
		t.Error(err)
	}
}
