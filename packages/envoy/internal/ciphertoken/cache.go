package ciphertoken

import (
	"crypto/sha256"
	"sync"
	"time"
)

// answerCache remembers the broker's affirmative answers for AffirmativeCacheTTL, so a caller
// sending many requests costs one introspection rather than one a request.
//
// It is keyed on the SHA-256 of the presented token and never holds the token itself: this map
// outlives any one request, and a credential kept in memory for its own lookup key is a
// credential a heap dump carries. It holds no refusal, nothing past the token's own expiry and no
// not-held answer past its deadline (remember), and it is bounded at AffirmativeCacheSize.
type answerCache struct {
	mu      sync.Mutex
	entries map[[sha256.Size]byte]cachedAnswer
}

// cachedAnswer carries the instant this answer stops being good even if the cache is full.
type cachedAnswer struct {
	answer Introspection
	until  time.Time
	kept   bool
}

func newAnswerCache() *answerCache {
	return &answerCache{entries: map[[sha256.Size]byte]cachedAnswer{}}
}

// lookup is the answer remembered for key and when it stops being good, if one is remembered and
// still good at now.
func (c *answerCache) lookup(key [sha256.Size]byte, now time.Time) (cachedAnswer, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return cachedAnswer{}, false
	}
	if !entry.until.After(now) {
		delete(c.entries, key)
		return cachedAnswer{}, false
	}
	return entry, true
}

// keptUntil is when the answer remembered for key stops being good, or the zero time when none is
// remembered or it is no longer good at now.
func (c *answerCache) keptUntil(key [sha256.Size]byte, now time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || !entry.until.After(now) {
		return time.Time{}
	}
	return entry.until
}

// remember keeps answer for key until AffirmativeCacheTTL from now, or until the token's own
// expiry where that comes first: a token the broker says dies in two seconds is a token Dispatch
// refuses in two seconds, never one its cache keeps alive for five. A not-held answer is kept no
// later than its deadline (not_held_until) either, since past it the answer that its person is not
// held no longer serves; a held one is kept as every live answer is. An answer that is already
// past its expiry or its deadline is not remembered at all.
//
// A full cache drops what has expired and, if that frees nothing, keeps what it has rather than
// evicting a live entry: the arrival that does not fit pays one introspection, where picking a
// victim at every insert would let a flood of distinct tokens evict the answers of the callers
// actually being served.
//
// The returned answer carries its deadline even if there was no room to keep it.
func (c *answerCache) remember(key [sha256.Size]byte, answer Introspection, now time.Time) cachedAnswer {
	until := now.Add(AffirmativeCacheTTL)
	if expiry := expiryOf(answer); !expiry.IsZero() && expiry.Before(until) {
		until = expiry
	}
	if deadline := notHeldUntilOf(answer); !deadline.IsZero() && deadline.Before(until) {
		until = deadline
	}
	entry := cachedAnswer{answer: answer, until: until}
	if !until.After(now) {
		return entry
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
			return entry
		}
	}
	entry.kept = true
	c.entries[key] = entry
	return entry
}
