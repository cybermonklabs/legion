package testnats

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const lockPoll = 25 * time.Millisecond

func lockKey(url string) string {
	sum := sha256.Sum256([]byte(url))
	return "legion-testnats-" + hex.EncodeToString(sum[:8])
}

func lockExternal(t testing.TB, url string) (release func()) {
	t.Helper()
	name := externalLockName(url)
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
			t.Fatalf("testnats: gave up after %s waiting for %s, the lock on the external NATS server %s, which a test of another binary still holds", time.Since(began).Round(time.Millisecond), name, url)
		case <-time.After(lockPoll):
		}
	}
}
