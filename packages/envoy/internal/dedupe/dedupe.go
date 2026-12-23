// Package dedupe provides a time-windowed cache for suppressing duplicate
// envelope delivery. The cache is keyed by (message key, SessionID) so the same
// envelope can be delivered to different sessions independently. The message key's
// type is the user's: the listener keys its caches' delivery entries by bus.MsgKey,
// whose only builder of a key with a value is bus.MsgIDKey, so a caller cannot hand
// one of those entries an envelope's raw dedupe key. A cache's forward record
// (RecordForward, Forward) is keyed by a plain string its caller composes.
package dedupe

import (
	"sync"
	"time"
)

// Key identifies a unique delivery: same message to same session.
type Key[K comparable] struct {
	Message   K
	SessionID string
}

// Cache tracks recently delivered (message key, session_id) pairs to prevent
// duplicate delivery during NATS retry storms. Thread-safe via sync.RWMutex.
type Cache[K comparable] struct {
	mu      sync.RWMutex
	entries map[Key[K]]entry
	// forwards is, for each request key its recorder names (RecordForward), the newest stored
	// copy that request's delivery made: the session it went to and the copy's sequence.
	forwards map[string]stored
	ttl      time.Duration
	clock    func() time.Time
	stop     chan struct{}
}

// entry is one recorded delivery: when it was recorded, and the stream sequence of the copy it
// stored where the recorder named one (RecordStored), 0 where it named none.
type entry struct {
	at       time.Time
	sequence uint64
}

// stored is the newest stored copy one request's delivery made: the session it went to, when it
// was recorded, and the copy's stream sequence.
type stored struct {
	sessionID string
	at        time.Time
	sequence  uint64
}

// New creates a dedupe cache with the given TTL and starts a background
// cleanup goroutine that periodically removes expired entries.
func New[K comparable](ttl time.Duration) *Cache[K] {
	return NewWithClock[K](ttl, time.Now)
}

// NewWithClock creates a dedupe cache with an injectable clock for testing.
func NewWithClock[K comparable](ttl time.Duration, clock func() time.Time) *Cache[K] {
	c := &Cache[K]{
		entries:  make(map[Key[K]]entry),
		forwards: make(map[string]stored),
		ttl:      ttl,
		clock:    clock,
		stop:     make(chan struct{}),
	}
	go c.cleanup()
	return c
}

// Seen returns true if the (message, sessionID) pair was delivered within
// the TTL window. Does not modify state — call Record after successful delivery.
func (c *Cache[K]) Seen(message K, sessionID string) bool {
	_, ok := c.Stored(message, sessionID)
	return ok
}

// Stored reports whether the (message, sessionID) pair was delivered within the TTL window, and
// the stream sequence of the copy that delivery stored where RecordStored named one, else 0.
func (c *Cache[K]) Stored(message K, sessionID string) (uint64, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	e, ok := c.entries[Key[K]{Message: message, SessionID: sessionID}]
	if !ok || c.clock().Sub(e.at) > c.ttl {
		return 0, false
	}
	return e.sequence, true
}

// Record marks a (message, sessionID) pair as delivered.
// Call only after successful delivery to preserve at-least-once semantics.
func (c *Cache[K]) Record(message K, sessionID string) {
	c.RecordStored(message, sessionID, 0)
}

// RecordStored marks a (message, sessionID) pair as delivered by the copy the stream holds at
// sequence, which Stored hands back to a later reader of the pair.
func (c *Cache[K]) RecordStored(message K, sessionID string, sequence uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[Key[K]{Message: message, SessionID: sessionID}] = entry{at: c.clock(), sequence: sequence}
}

// RecordForward records that the request request names, a key of its recorder's own that holds
// everything that makes two requests the same request, was delivered to sessionID by the copy the
// stream holds at sequence, which Forward hands back to a later reader of the request whichever
// session it went to.
func (c *Cache[K]) RecordForward(request, sessionID string, sequence uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.forwards[request] = stored{sessionID: sessionID, at: c.clock(), sequence: sequence}
}

// Forward reports the session the newest delivery of request recorded by RecordForward went to
// within the TTL window, and the stream sequence of the copy it stored.
func (c *Cache[K]) Forward(request string) (sessionID string, sequence uint64, ok bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s, ok := c.forwards[request]
	if !ok || c.clock().Sub(s.at) > c.ttl {
		return "", 0, false
	}
	return s.sessionID, s.sequence, true
}

// Clear removes a recorded delivery so a retry can run after a failed attempt.
func (c *Cache[K]) Clear(message K, sessionID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, Key[K]{Message: message, SessionID: sessionID})
}

// Len returns the number of entries currently in the cache.
func (c *Cache[K]) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.entries)
}

// Stop halts the background cleanup goroutine.
func (c *Cache[K]) Stop() {
	close(c.stop)
}

func (c *Cache[K]) cleanup() {
	ticker := time.NewTicker(c.ttl)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			c.mu.Lock()
			now := c.clock()
			for k, e := range c.entries {
				if now.Sub(e.at) > c.ttl {
					delete(c.entries, k)
				}
			}
			for k, s := range c.forwards {
				if now.Sub(s.at) > c.ttl {
					delete(c.forwards, k)
				}
			}
			c.mu.Unlock()
		case <-c.stop:
			return
		}
	}
}
