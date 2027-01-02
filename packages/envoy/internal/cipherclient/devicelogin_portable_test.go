//go:build !unix

package cipherclient

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/cipheraddr"
)

func TestDeviceLoginFilesAreUnsupportedOnThisPlatform(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "device-login.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{path, filepath.Join(t.TempDir(), "absent", "device-login.json")} {
		login, err := NewDeviceLoginIdentity(name, cipheraddr.New("https://broker.example"), nil)
		if err != nil {
			t.Fatal("creating a device login should defer reading its file")
		}
		if key, err := login.Key(); key != nil || !errors.Is(err, errDeviceLoginUnsupported) {
			t.Error("reading the login did not return the unsupported error")
		}
		if err := withDeviceLoginLock(t.Context(), name, deviceLoginLockStale, func(func() (bool, error)) error {
			t.Error("the unsupported platform acquired a device-login lock")
			return nil
		}); !errors.Is(err, errDeviceLoginUnsupported) {
			t.Error("acquiring the lock did not return the unsupported error")
		}
		if _, err := os.Lstat(name + ".lock"); !errors.Is(err, fs.ErrNotExist) {
			t.Error("the unsupported platform left a lock file")
		}
	}
}
