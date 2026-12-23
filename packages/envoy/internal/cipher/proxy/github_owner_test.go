// packages/envoy/internal/cipher/proxy/github_owner_test.go
//
// The rows about the pod's cache of GitHub's owner answers (githubOwnerCache): an answer is used
// again only for a token GitHub showed it to, and only for an hour from when that token read it,
// the life of the installation token it most often is.
package proxy

import (
	"testing"
	"time"
)

// TestAnOwnerAnswerIsDroppedOnceItsTokensDigestIsAnHourOld: acme/a's owner, read under one token
// at noon and under a second at 12:30, is used again for the first token until 12:59 and not at
// 13:01, and for the second at 13:01; at 13:31 neither token's digest is held, and the answer
// itself is gone from the cache, so a pod of many tokens holds no digest past its hour. The
// named revert: proxy-owner-cache-forever.
// If this test fails because it is brittle, delete it.
func TestAnOwnerAnswerIsDroppedOnceItsTokensDigestIsAnHourOld(t *testing.T) {
	t.Parallel()
	noon := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	under := func(token string) []githubInstallation {
		return []githubInstallation{{token: token, slot: "github:acme", account: "acme", installation: 7001}}
	}
	var cache githubOwnerCache
	cache.keep(101, "acme/a", "first-token", noon)
	cache.keep(101, "acme/a", "second-token", noon.Add(30*time.Minute))
	for _, row := range []struct {
		what  string
		token string
		at    time.Time
		held  bool
	}{
		{"the first token at 12:59", "first-token", noon.Add(59 * time.Minute), true},
		{"the first token at 13:01", "first-token", noon.Add(61 * time.Minute), false},
		{"the second token at 13:01", "second-token", noon.Add(61 * time.Minute), true},
		{"the second token at 13:31", "second-token", noon.Add(91 * time.Minute), false},
	} {
		if got, held := cache.known(101, under(row.token), row.at); held != row.held || (held && got != "acme/a") {
			t.Errorf("known(101) for %s = %q, %v; want held %v", row.what, got, held, row.held)
		}
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if owner, held := cache.owners[101]; held {
		t.Errorf("the cache holds %+v for repository 101 at 13:31; want it gone once no reader of it is within its hour", owner)
	}
}
