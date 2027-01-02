package sandbox

import (
	"cmp"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const keyCopyPattern = "/dev/shm/legion-live-keydir-*"

func withCopiedKeyDir(read func(name string) (string, error), use func(dir string) error) (err error) {
	dir, err := os.MkdirTemp(filepath.Split(keyCopyPattern))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	for _, name := range []string{"key.pem", "enrollment"} {
		raw, err := read(name)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(raw+"\n"), 0o600); err != nil {
			return err
		}
	}
	return use(dir)
}

func TestACopiedKeyLiesInMemoryAndIsGoneOnEveryReturn(t *testing.T) {
	t.Parallel()
	failed := errors.New("failed on purpose")
	for _, tc := range []struct {
		name              string
		readErr, checkErr error
	}{
		{name: "the checks pass"},
		{name: "a check fails", checkErr: failed},
		{name: "the second read fails", readErr: failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			key := "made-up key " + rand.Text()
			var copied string
			used := false
			err := withCopiedKeyDir(func(name string) (string, error) {
				if name == "key.pem" {
					return key, nil
				}
				copied = keyCopyOf(t, key)
				return "made-up enrollment", tc.readErr
			}, func(dir string) error {
				used = true
				if dir != copied {
					t.Errorf("the checks got the folder %s, and the key lies in %s", dir, copied)
				}
				for path, want := range map[string]os.FileMode{dir: 0o700 | os.ModeDir, filepath.Join(dir, "key.pem"): 0o600, filepath.Join(dir, "enrollment"): 0o600} {
					if info, err := os.Stat(path); err != nil || info.Mode() != want {
						t.Errorf("%s: %v (%v), want mode %v", path, info, err, want)
					}
				}
				return tc.checkErr
			})
			if want := cmp.Or(tc.readErr, tc.checkErr); !errors.Is(err, want) {
				t.Errorf("the copy returned %v, want %v", err, want)
			}
			if used != (tc.readErr == nil) {
				t.Errorf("the checks ran: %t, with the read error %v", used, tc.readErr)
			}
			if _, err := os.Stat(copied); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the folder %s is still there after the return (%v)", copied, err)
			}
		})
	}
}

func keyCopyOf(t *testing.T, key string) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(keyCopyPattern, "key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if raw, err := os.ReadFile(file); err == nil && strings.TrimSpace(string(raw)) == key {
			return filepath.Dir(file)
		}
	}
	t.Fatalf("no folder %s holds the copied key", keyCopyPattern)
	return ""
}
