package testnats

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// lockPoll is how often a test waiting for the external server's lock tries it again.
const lockPoll = 25 * time.Millisecond

// lockExternal holds, for t, the lock every test binary on the host takes on the external server at
// url (externalLockPath), waiting while another binary's test holds it, and returns its release.
func lockExternal(t testing.TB, url string) (release func()) {
	t.Helper()
	return lockFile(t, externalLockPath(url), url)
}

// externalLockPath is the lock file of the external server at url, in the temporary directory every
// test binary of one go test run shares.
func externalLockPath(url string) string {
	sum := sha256.Sum256([]byte(url))
	return filepath.Join(os.TempDir(), "legion-testnats-"+hex.EncodeToString(sum[:8])+".lock")
}

// lockFile takes an exclusive flock on path for t, waiting while another process or another open of
// path holds it, and returns its release. It fails t on an error other than the lock being held.
func lockFile(t testing.TB, path, url string) (release func()) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("testnats: open %s, the lock on the external NATS server %s: %v", path, url, err)
	}
	waiting := false
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			_ = f.Close()
			t.Fatalf("testnats: lock %s, the lock on the external NATS server %s: %v", path, url, err)
		}
		if !waiting {
			t.Logf("testnats: waiting for %s: a test of another binary holds the external NATS server %s", path, url)
			waiting = true
		}
		time.Sleep(lockPoll)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
}
