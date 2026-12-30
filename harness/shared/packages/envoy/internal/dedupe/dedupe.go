package dedupe

import (
	"sync"
	"time"
)

type Key[K comparable] struct {
	Message   K
	SessionID string
}

type Cache[K comparable] struct {
	mu       sync.RWMutex
	entries  map[Key[K]]entry
	forwards map[string]stored
	turns    uint64
	ttl      time.Duration
	clock    func() time.Time
	stop     chan struct{}
}

type entry struct {
	at       time.Time
	sequence uint64
	turn     uint64
}

type stored struct {
	sessionID string
	at        time.Time
	sequence  uint64
}

func New[K comparable](ttl time.Duration) *Cache[K] {
	return NewWithClock[K](ttl, time.Now)
}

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

func (c *Cache[K]) Seen(message K, sessionID string) bool {
	_, ok := c.Stored(message, sessionID)
	return ok
}

func (c *Cache[K]) Stored(message K, sessionID string) (uint64, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	e, ok := c.entries[Key[K]{Message: message, SessionID: sessionID}]
	if !ok || c.clock().Sub(e.at) > c.ttl {
		return 0, false
	}
	return e.sequence, true
}

func (c *Cache[K]) Record(message K, sessionID string) (turn uint64) {
	return c.RecordStored(message, sessionID, 0)
}

func (c *Cache[K]) RecordStored(message K, sessionID string, sequence uint64) (turn uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.turns++
	c.entries[Key[K]{Message: message, SessionID: sessionID}] = entry{at: c.clock(), sequence: sequence, turn: c.turns}
	return c.turns
}

func (c *Cache[K]) RecordForward(request, sessionID string, sequence uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.forwards[request] = stored{sessionID: sessionID, at: c.clock(), sequence: sequence}
}

func (c *Cache[K]) Forward(request string) (sessionID string, sequence uint64, ok bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s, ok := c.forwards[request]
	if !ok || c.clock().Sub(s.at) > c.ttl {
		return "", 0, false
	}
	return s.sessionID, s.sequence, true
}

func (c *Cache[K]) Clear(message K, sessionID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, Key[K]{Message: message, SessionID: sessionID})
}

// ClearTurn clears the entry that the record of that turn made, and leaves a later one.
func (c *Cache[K]) ClearTurn(message K, sessionID string, turn uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := Key[K]{Message: message, SessionID: sessionID}
	if c.entries[key].turn == turn {
		delete(c.entries, key)
	}
}

func (c *Cache[K]) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.entries)
}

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
