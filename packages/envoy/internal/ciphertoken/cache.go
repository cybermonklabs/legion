package ciphertoken

import (
	"crypto/sha256"
	"sync"
	"time"
)

type answerCache struct {
	mu      sync.Mutex
	entries map[[sha256.Size]byte]cachedAnswer
}

type cachedAnswer struct {
	answer Introspection
	until  time.Time
}

func newAnswerCache() *answerCache {
	return &answerCache{entries: map[[sha256.Size]byte]cachedAnswer{}}
}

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

func (c *answerCache) keptUntil(key [sha256.Size]byte, now time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || !entry.until.After(now) {
		return time.Time{}
	}
	return entry.until
}

func (c *answerCache) remember(key [sha256.Size]byte, answer Introspection, now time.Time) time.Time {
	until := now.Add(AffirmativeCacheTTL)
	if expiry := expiryOf(answer); !expiry.IsZero() && expiry.Before(until) {
		until = expiry
	}
	if deadline := notHeldUntilOf(answer); !deadline.IsZero() && deadline.Before(until) {
		until = deadline
	}
	if !until.After(now) {
		return time.Time{}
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
			return time.Time{}
		}
	}
	c.entries[key] = cachedAnswer{answer: answer, until: until}
	return until
}
