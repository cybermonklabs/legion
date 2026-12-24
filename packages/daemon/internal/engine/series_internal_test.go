package engine

import "testing"

// A task started, through the scheduler's own start, on a key a running task holds is counted
// once in KeysOnTwoWorkers: the count can see the fault it exists to catch.
func TestTheCountOfKeysOnTwoWorkersCountsAKeyStartedTwice(t *testing.T) {
	t.Parallel()
	e, err := New(Config{Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	key := Tree("A")
	first := e.enqueue([]Key{key}, NoTree())
	second := e.enqueue([]Key{key, Tree("B")}, NoTree())
	e.mu.Lock()
	defer e.mu.Unlock()
	if !first.started || second.started {
		t.Fatalf("started: first %t, second %t; want only the first, which heads the key's queue", first.started, second.started)
	}
	if e.series.KeysOnTwoWorkers != 0 {
		t.Fatalf("KeysOnTwoWorkers = %d before the fault, want 0", e.series.KeysOnTwoWorkers)
	}
	e.startLocked(second)
	if e.series.KeysOnTwoWorkers != 1 {
		t.Fatalf("KeysOnTwoWorkers = %d after a second task started on a held key, want 1", e.series.KeysOnTwoWorkers)
	}
}
