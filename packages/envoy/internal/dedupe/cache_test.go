package dedupe

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// entryCount is how many pairs c holds, read under its lock, as its writes and its sweep change
// them.
func entryCount(c *Cache[string]) int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.entries)
}

// mustBeStored fails t unless c answers the pair as recorded with the copy at sequence.
func mustBeStored(t *testing.T, c *Cache[string], dedupeKey, sessionID string, sequence uint64) {
	t.Helper()
	if got, ok := c.Stored(dedupeKey, sessionID); !ok || got != sequence {
		t.Fatalf("Stored(%q, %q) = %d, %t; want %d, true", dedupeKey, sessionID, got, ok, sequence)
	}
}

func TestCache_ClearRemovesRecordedDelivery(t *testing.T) {
	clock := newTestClock()
	c := NewWithClock[string](10*time.Minute, clock.Now)
	defer c.Stop()

	c.RecordStored("key-1", "ses-A", 5)
	mustBeStored(t, c, "key-1", "ses-A", 5)
	c.Clear("key-1", "ses-A")

	if c.Seen("key-1", "ses-A") {
		t.Fatal("cleared delivery should not be seen")
	}
}

// Forward names the newest stored copy recorded for a request, whichever session it went to: not a
// copy recorded for another request, not a delivery recorded with RecordStored alone, and not
// after the TTL.
func TestCache_ForwardNamesTheNewestStoredCopyOfARequest(t *testing.T) {
	clock := newTestClock()
	c := NewWithClock[string](10*time.Minute, clock.Now)
	defer c.Stop()

	c.RecordStored("key-1", "ses-A", 5)
	if session, _, ok := c.Forward("key-1"); ok {
		t.Fatalf("a delivery recorded by RecordStored alone is a request's forward to %q", session)
	}
	c.RecordForward("alice role-a key-1", "ses-B", 7)
	c.RecordForward("alice role-b key-1", "ses-C", 8)
	clock.Advance(time.Minute)
	if session, seq, ok := c.Forward("alice role-a key-1"); !ok || session != "ses-B" || seq != 7 {
		t.Fatalf("Forward(role a) = %q, %d, %t; want ses-B at 7, not role b's forward", session, seq, ok)
	}
	c.RecordForward("alice role-a key-1", "ses-D", 9)
	if session, seq, ok := c.Forward("alice role-a key-1"); !ok || session != "ses-D" || seq != 9 {
		t.Fatalf("Forward(role a) after a newer forward = %q, %d, %t; want ses-D at 9", session, seq, ok)
	}
	clock.Advance(11 * time.Minute)
	if session, _, ok := c.Forward("alice role-b key-1"); ok {
		t.Fatalf("Forward names %q past the TTL", session)
	}
}

// The TTL bound is inclusive: a pair exactly one TTL old is still seen, and one a nanosecond older
// is not.
func TestCache_NotSeenAtExactTTLBoundary(t *testing.T) {
	clock := newTestClock()
	ttl := 10 * time.Minute
	c := NewWithClock[string](ttl, clock.Now)
	defer c.Stop()

	c.RecordStored("key-1", "ses-A", 5)

	// At exactly TTL: Sub(t) == ttl, which satisfies <= ttl
	clock.Advance(ttl)
	if !c.Seen("key-1", "ses-A") {
		t.Fatal("at exact TTL boundary, entry should still be seen (<=)")
	}
	mustBeStored(t, c, "key-1", "ses-A", 5)

	// One nanosecond past: now expired
	clock.Advance(1)
	if c.Seen("key-1", "ses-A") {
		t.Fatal("past TTL boundary, entry should not be seen")
	}
}

// A read records nothing: only RecordStored writes a pair, once the delivery is confirmed.
func TestCache_RecordOnlyAfterSuccess(t *testing.T) {
	clock := newTestClock()
	c := NewWithClock[string](10*time.Minute, clock.Now)
	defer c.Stop()

	// Multiple reads without RecordStored
	c.Seen("key-1", "ses-A")
	c.Seen("key-1", "ses-A")
	c.Stored("key-1", "ses-A")

	if n := entryCount(c); n != 0 {
		t.Fatalf("Seen and Stored should not record entries, got %d", n)
	}
}

// Writes and reads of one pair from many goroutines at once race on nothing (the race detector
// reads it).
func TestCache_ConcurrentAccess(t *testing.T) {
	c := New[string](10 * time.Minute)
	defer c.Stop()

	var wg sync.WaitGroup
	for i := range 100 {
		wg.Add(3)
		key := "key"
		session := "ses"
		go func() {
			defer wg.Done()
			c.RecordStored(key, session, uint64(i))
		}()
		go func() {
			defer wg.Done()
			c.Seen(key, session)
		}()
		go func() {
			defer wg.Done()
			entryCount(c)
		}()
	}
	wg.Wait()
}

// The background sweep drops a pair past its TTL.
func TestCache_BackgroundCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const ttl = time.Minute
		c := New[string](ttl)
		defer c.Stop()
		c.RecordStored("old", "ses-A", 5)
		mustBeStored(t, c, "old", "ses-A", 5)

		time.Sleep(ttl)
		synctest.Wait()
		if got := entryCount(c); got != 1 {
			t.Fatalf("at the TTL boundary, cache length = %d, want 1", got)
		}

		c.RecordStored("fresh", "ses-A", 6)
		time.Sleep(ttl)
		synctest.Wait()
		if got := entryCount(c); got != 1 {
			t.Fatalf("after the second tick, cache length = %d, want 1", got)
		}
		if c.Seen("old", "ses-A") {
			t.Fatal("cleanup retained the expired delivery")
		}
		mustBeStored(t, c, "fresh", "ses-A", 6)
	})
}
