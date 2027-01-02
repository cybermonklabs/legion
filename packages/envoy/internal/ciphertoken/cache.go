package ciphertoken

import (
	"container/heap"
	"crypto/sha256"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

type answerCache struct {
	mu       sync.Mutex
	capacity int
	entries  map[[sha256.Size]byte]*cacheEntry
	expiries expiryIndex
	retained int
	peak     int
}

type cacheEntry struct {
	key      [sha256.Size]byte
	deadline time.Duration
	index    int
	retained bool
	served   bool
	answer   Introspection
}

func newAnswerCache(capacity int) *answerCache {
	return &answerCache{capacity: capacity, entries: map[[sha256.Size]byte]*cacheEntry{}}
}

func (c *answerCache) lookup(key [sha256.Size]byte, now time.Duration) (timedAnswer, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropEndedLocked(now)
	entry, ok := c.entries[key]
	if !ok || !entry.retained {
		return timedAnswer{}, false
	}
	return timedAnswer{answer: entry.answer, deadline: entry.deadline, served: entry.served}, true
}

func (c *answerCache) remember(key [sha256.Size]byte, kept timedAnswer, now time.Duration) {
	if kept.deadline <= now {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropEndedLocked(now)
	entry, ok := c.entries[key]
	if ok {
		entry.deadline = kept.deadline
		heap.Fix(&c.expiries, entry.index)
	} else {
		entry = &cacheEntry{key: key, deadline: kept.deadline}
		heap.Push(&c.expiries, entry)
		c.entries[key] = entry
		c.peak = max(c.peak, len(c.entries))
	}
	if !entry.retained && c.retained < c.capacity {
		entry.retained = true
		c.retained++
	}
	if entry.retained {
		entry.answer, entry.served = kept.answer, kept.served
	}
}

func (c *answerCache) dropEndedLocked(now time.Duration) {
	for len(c.expiries) > 0 && c.expiries[0].deadline <= now {
		entry := heap.Pop(&c.expiries).(*cacheEntry)
		delete(c.entries, entry.key)
		if entry.retained {
			c.retained--
		}
	}
}

func (c *answerCache) livePeak() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peak
}

type tokenKeys struct {
	capacity     int
	mu           sync.Mutex
	newer, older map[[sha256.Size]byte]string
}

func (k *tokenKeys) of(token [sha256.Size]byte) (string, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if key, ok := k.newer[token]; ok {
		return key, true
	}
	key, ok := k.older[token]
	if ok {
		k.put(token, key)
	}
	return key, ok
}

func (k *tokenKeys) remember(token [sha256.Size]byte, key string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.put(token, key)
}

func (k *tokenKeys) put(token [sha256.Size]byte, key string) {
	if k.newer == nil || len(k.newer) >= k.capacity {
		k.older, k.newer = k.newer, map[[sha256.Size]byte]string{}
	}
	k.newer[token] = key
}

func (k *tokenKeys) forget(token [sha256.Size]byte) {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.newer, token)
	delete(k.older, token)
}

// RegisterGauges registers a broker-token verifier's two gauges on met, named for the binary that
// holds it by prefix: <prefix>_broker_token_live_peak, the most distinct tokens whose broker
// answers were live at once (Verifier.LivePeak), which no capacity caps, and
// <prefix>_broker_token_cache_capacity, the answers a verifier retains at most (CacheCapacity),
// so a reader holds the one to at most half the other. holder names the peak's span in its help,
// "this process" or "this listener". verifier answers the verifier the gauges read, nil while
// there is none, and neither gauge writes a sample then.
func RegisterGauges(met *metrics.Registry, prefix, holder string, verifier func() *Verifier) {
	met.NewOptionalGaugeFunc(prefix+"_broker_token_live_peak",
		"Most distinct broker tokens with a live introspection answer at one time since "+holder+" started, counted whether or not the answer cache had room for them",
		func() (int64, bool) {
			v := verifier()
			if v == nil {
				return 0, false
			}
			return int64(v.LivePeak()), true
		})
	met.NewOptionalGaugeFunc(prefix+"_broker_token_cache_capacity",
		"Introspection answers the broker-token verifier retains at most",
		func() (int64, bool) { return CacheCapacity, verifier() != nil })
}

type expiryIndex []*cacheEntry

func (h expiryIndex) Len() int           { return len(h) }
func (h expiryIndex) Less(i, j int) bool { return h[i].deadline < h[j].deadline }

func (h expiryIndex) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index = i
	h[j].index = j
}

func (h *expiryIndex) Push(x any) {
	entry := x.(*cacheEntry)
	entry.index = len(*h)
	*h = append(*h, entry)
}

func (h *expiryIndex) Pop() any {
	old := *h
	n := len(old)
	entry := old[n-1]
	old[n-1] = nil
	*h = old[:n-1]
	return entry
}
