package testnats

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// lockPoll is how often a test waiting for the external server's lock tries it again.
const lockPoll = 25 * time.Millisecond

// lockKey names the external server at url's lock (externalLockName). Test binaries in one network
// namespace (every role of an issue pod shares the pod's) that name the server by the same URL take
// one lock; on darwin, those that share /tmp.
func lockKey(url string) string {
	sum := sha256.Sum256([]byte(url))
	return "legion-testnats-" + hex.EncodeToString(sum[:8])
}

// lockExternal holds the external server at url for t under its lock, waiting while a test of
// another binary holds it, and returns its release. The wait is a queue behind other binaries'
// tests, any one of which can hold the server for its whole NATS run, so it is testwait.Context's
// with its span raised to 24 h: it gives up testwait.Margin before the test binary's deadline, or
// after 24 h under -timeout 0, and then fails t.
func lockExternal(t testing.TB, url string) (release func()) {
	t.Helper()
	name := externalLockName(url)
	// The wait is a queue behind other binaries' tests, not a fact of this test. Run by go test
	// outside Bazel, every binary shares one server under this lock, and another binary can hold it
	// for its whole NATS run, about 908 s under -race. So the span is raised to 24 h: the wait ends
	// testwait.Margin before the test binary's deadline, or after 24 h under -timeout 0.
	end := testwait.Context(t, testwait.Span(24*time.Hour))
	began := time.Now()
	waiting := false
	for {
		release, held, err := tryLockExternal(name)
		if err != nil {
			t.Fatalf("testnats: take %s, the lock on the external NATS server %s: %v", name, url, err)
		}
		if !held {
			return release
		}
		if !waiting {
			t.Logf("testnats: waiting for %s: a test of another binary holds the external NATS server %s", name, url)
			waiting = true
		}
		select {
		case <-end.Done():
			t.Fatalf("testnats: gave up after %s waiting for %s, the lock on the external NATS server %s, which a test of another binary still holds: the wait ended as testwait.Context ended, its span raised to 24 h", time.Since(began).Round(time.Millisecond), name, url)
		case <-time.After(lockPoll):
		}
	}
}
