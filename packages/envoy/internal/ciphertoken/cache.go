package ciphertoken

import (
	"crypto/sha256"
	"strconv"
	"sync"
	"time"
)

// affirmativeCacheTTLBuild is a test build's AffirmativeCacheTTL, as time.ParseDuration reads it,
// which a test that runs a binary verifying broker tokens sets with -ldflags "-X
// github.com/sjawhar/envoy/internal/ciphertoken.affirmativeCacheTTLBuild=500ms", so the binary asks
// the broker about a token again sooner than five seconds after its last live answer
// (cmd/listener's relay_socket_live_test.go). It is empty in every other build, whose verifiers
// reuse an answer for AffirmativeCacheTTL.
var affirmativeCacheTTLBuild string

// affirmativeCacheTTL is affirmativeCacheTTLBuild when a build set it, and AffirmativeCacheTTL
// otherwise. A build that set it to anything but a positive duration is a broken build, and stops.
func affirmativeCacheTTL() time.Duration {
	if affirmativeCacheTTLBuild == "" {
		return AffirmativeCacheTTL
	}
	ttl, err := time.ParseDuration(affirmativeCacheTTLBuild)
	if err != nil || ttl <= 0 {
		panic("ciphertoken.affirmativeCacheTTLBuild is " + strconv.Quote(affirmativeCacheTTLBuild) + ", which is no positive duration")
	}
	return ttl
}

// answerCache remembers the broker's affirmative answers for its ttl, AffirmativeCacheTTL in every
// build but a test's (affirmativeCacheTTL), so a caller sending many requests costs one
// introspection rather than one a request.
//
// It is keyed on the SHA-256 of the presented token and never holds the token itself: this map
// outlives any one request, and a credential kept in memory for its own lookup key is a
// credential a heap dump carries. It holds no refusal, nothing past the token's own expiry and no
// not-held answer past its deadline (remember), and it is bounded at AffirmativeCacheSize.
type answerCache struct {
	mu      sync.Mutex
	entries map[[sha256.Size]byte]cachedAnswer
	// ttl is how long an answer is reused: affirmativeCacheTTL, read once as the cache is made.
	ttl time.Duration
}

// cachedAnswer is one remembered answer and the instant it stops being good.
type cachedAnswer struct {
	answer Introspection
	until  time.Time
}

func newAnswerCache() *answerCache {
	return &answerCache{entries: map[[sha256.Size]byte]cachedAnswer{}, ttl: affirmativeCacheTTL()}
}

// lookup is the answer remembered for key, if one is and it is still good at now.
func (c *answerCache) lookup(key [sha256.Size]byte, now time.Time) (Introspection, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return Introspection{}, false
	}
	if !entry.until.After(now) {
		delete(c.entries, key)
		return Introspection{}, false
	}
	return entry.answer, true
}

// remember keeps answer for key until the cache's ttl from now, or until the token's own expiry
// where that comes first: a token the broker says dies in two seconds is a token Dispatch refuses
// in two seconds, never one its cache keeps alive for five. A not-held answer is kept no later than
// its deadline (not_held_until) either, since past it the answer that its person is not held no
// longer serves; a held one is kept as every live answer is. An answer that is already past its
// expiry or its deadline is not remembered at all.
//
// A full cache drops what has expired and, if that frees nothing, keeps what it has rather than
// evicting a live entry: the arrival that does not fit pays one introspection, where picking a
// victim at every insert would let a flood of distinct tokens evict the answers of the callers
// actually being served.
func (c *answerCache) remember(key [sha256.Size]byte, answer Introspection, now time.Time) {
	until := now.Add(c.ttl)
	if expiry := expiryOf(answer); !expiry.IsZero() && expiry.Before(until) {
		until = expiry
	}
	if deadline := notHeldUntilOf(answer); !deadline.IsZero() && deadline.Before(until) {
		until = deadline
	}
	if !until.After(now) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= AffirmativeCacheSize {
		for stored, entry := range c.entries {
			if !entry.until.After(now) {
				delete(c.entries, stored)
			}
		}
		if len(c.entries) >= AffirmativeCacheSize {
			return
		}
	}
	c.entries[key] = cachedAnswer{answer: answer, until: until}
}
