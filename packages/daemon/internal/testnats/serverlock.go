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

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// lockDir holds the external server's lock files. It is not os.TempDir: a test binary run with a
// TMPDIR of its own must find the lock the other binaries on the machine take.
const lockDir = "/tmp"

// lockPoll is how often a test waiting for the external server's lock tries it again.
const lockPoll = 25 * time.Millisecond

// externalLockPath is the lock file of the external server at url.
func externalLockPath(url string) string {
	sum := sha256.Sum256([]byte(url))
	return filepath.Join(lockDir, "legion-testnats-"+hex.EncodeToString(sum[:8])+".lock")
}

// lockExternal holds the external server at url for t under an exclusive flock on its lock file,
// waiting while a test of another binary holds it, and returns its release. The wait ends at
// testwait.Context's end, and then fails t.
func lockExternal(t testing.TB, url string) (release func()) {
	t.Helper()
	path := externalLockPath(url)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("testnats: open %s, the lock on the external NATS server %s: %v", path, url, err)
	}
	end := testwait.Context(t)
	waiting := false
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			_ = f.Close()
			t.Fatalf("testnats: lock %s, the lock on the external NATS server %s: %v", path, url, err)
		}
		if !waiting {
			t.Logf("testnats: waiting for %s: a test of another binary holds the external NATS server %s", path, url)
			waiting = true
		}
		select {
		case <-end.Done():
			_ = f.Close()
			t.Fatalf("testnats: a test of another binary still holds %s, the lock on the external NATS server %s, at this binary's deadline", path, url)
		case <-time.After(lockPoll):
		}
	}
}
