package ciphertoken

import (
	"container/heap"
	"crypto/sha256"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

// answerCache keeps the broker's live answers until their deadlines, so a caller sending many
// requests costs one introspection for each answer's validity rather than one a request, and it
// counts the distinct tokens whose answers are live.
//
// It is keyed on the SHA-256 of the presented token and never holds the token itself: this map
// outlives any one request, and a credential kept in memory for its own lookup key is a
// credential a heap dump carries. It holds no refusal and nothing past its deadline: an entry's
// deadline is the send of the introspection that answered it plus the answer's validity
// (timedAnswer), measured on the verifier's elapsed clock (Verifier.elapsed), so no entry
// outlives its answer's validity whatever the wall clock does.
//
// Every live token is an entry, whether its answer is retained or not, so the cache counts every
// distinct live token (livePeak) and not only those it has room to retain. Past capacity an entry
// keeps its deadline and no answer, which costs that token an introspection at its next request
// and nothing else: a flood of distinct tokens never evicts the answers of the callers being
// served. Entries leave at their deadlines through an index ordered by deadline (expiries), read
// from its earliest end at each lookup and each remember, so a full cache drops what has ended
// without reading what has not. Each entry is a digest and a deadline of at most
// oauthwire.MaxValidFor, so the entries are bounded by the distinct tokens introspected within one
// answer's validity.
type answerCache struct {
	mu       sync.Mutex
	capacity int
	entries  map[[sha256.Size]byte]*cacheEntry
	expiries expiryIndex
	// retained is how many entries hold their answer, at most capacity.
	retained int
	// peak is the most entries, distinct live tokens, held at once since the cache was made.
	peak int
}

// cacheEntry is one live token: its digest, its answer's deadline, its place in the expiry index,
// and its answer where the cache retains it.
type cacheEntry struct {
	key      [sha256.Size]byte
	deadline time.Duration
	index    int
	retained bool
	answer   Introspection
}

func newAnswerCache(capacity int) *answerCache {
	return &answerCache{capacity: capacity, entries: map[[sha256.Size]byte]*cacheEntry{}}
}

// lookup is the answer retained for key, if one is and its deadline is after now.
func (c *answerCache) lookup(key [sha256.Size]byte, now time.Duration) (timedAnswer, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropEndedLocked(now)
	entry, ok := c.entries[key]
	if !ok || !entry.retained {
		return timedAnswer{}, false
	}
	return timedAnswer{answer: entry.answer, deadline: entry.deadline}, true
}

// remember keeps kept, a live answer, for key until its deadline, which replaces the deadline of
// an earlier answer for the same token: the later introspection is the one that holds. An answer
// whose deadline is not after now is not remembered at all and is no live token. The answer is
// retained while the cache holds fewer than capacity answers; past that the entry keeps no
// answer, and the token still counts among the live ones.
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
		entry.answer = kept.answer
	}
}

// dropEndedLocked drops every entry whose deadline is not after now, earliest first, and stops at
// the first that is. Callers hold c.mu.
func (c *answerCache) dropEndedLocked(now time.Duration) {
	for len(c.expiries) > 0 && c.expiries[0].deadline <= now {
		entry := heap.Pop(&c.expiries).(*cacheEntry)
		delete(c.entries, entry.key)
		if entry.retained {
			c.retained--
		}
	}
}

// livePeak is the most distinct live tokens the cache has counted at once.
func (c *answerCache) livePeak() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peak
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

// expiryIndex is a min-heap of the cache's entries by deadline, earliest first (container/heap).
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
