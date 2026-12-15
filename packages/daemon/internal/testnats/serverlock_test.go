package testnats

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// While one holder has the external server's lock, a second open of the lock file, as another test
// binary makes, cannot take it; once the first releases it, the second can.
func TestALockOnTheExternalServerHoldsOutAnotherHolder(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "server.lock")
	release := lockFile(t, path, "nats://127.0.0.1:4222")
	other, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("a second holder's try while the first holds the lock = %v, want EWOULDBLOCK", err)
	}
	release()
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("a second holder's try once the first released the lock = %v, want the lock", err)
	}
}

// The lock is keyed on the server's URL: two binaries on one server share a lock file, and binaries
// on two servers do not.
func TestTheExternalServersLockIsKeyedOnItsURL(t *testing.T) {
	t.Parallel()
	one, two := "nats://127.0.0.1:4222", "nats://127.0.0.1:4223"
	if externalLockPath(one) != externalLockPath(one) {
		t.Fatalf("one URL gives two lock paths")
	}
	if externalLockPath(one) == externalLockPath(two) {
		t.Fatalf("%s and %s share the lock path %s", one, two, externalLockPath(one))
	}
}
