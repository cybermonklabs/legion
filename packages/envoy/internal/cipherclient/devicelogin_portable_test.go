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
	const want = "device-login files are unsupported on this platform"
	path := filepath.Join(t.TempDir(), "device-login.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{path, filepath.Join(t.TempDir(), "absent", "device-login.json")} {
		login, err := NewDeviceLoginIdentity(name, cipheraddr.New("https://broker.example"), nil)
		if err != nil {
			t.Fatal("creating a device login should defer reading its file")
		}
		if key, err := login.Key(); key != nil || err == nil || err.Error() != want || errors.Unwrap(err) != nil {
			t.Error("reading the login did not return the plain unsupported error")
		}
		if err := withDeviceLoginLock(t.Context(), name, deviceLoginAttempt/2, func(func() (bool, error)) error {
			t.Error("the unsupported platform acquired a device-login lock")
			return nil
		}); err == nil || err.Error() != want || errors.Unwrap(err) != nil {
			t.Error("acquiring the lock did not return the plain unsupported error")
		}
		if _, err := os.Lstat(name + ".lock"); !errors.Is(err, fs.ErrNotExist) {
			t.Error("the unsupported platform left a lock file")
		}
	}
}
