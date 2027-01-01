package main

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func requireBoundedLookupWarningStorage(t *testing.T, warnings *lookupLaneWarnings) {
	t.Helper()
	digests := make(map[string]struct{})
	var inspect func(reflect.Value, string)
	inspect = func(value reflect.Value, path string) {
		if value.Type() == reflect.TypeFor[sync.Mutex]() || value.Type() == reflect.TypeFor[sync.RWMutex]() {
			return
		}
		digest := func(value reflect.Value) {
			if value.Kind() != reflect.Array || value.Type().Elem().Kind() != reflect.Uint8 || value.Len() == 0 {
				t.Fatalf("%s retains %s, want a fixed-size byte digest", path, value.Type())
			}
			bytes := make([]byte, value.Len())
			for i := range bytes {
				bytes[i] = byte(value.Index(i).Uint())
			}
			digests[string(bytes)] = struct{}{}
		}
		switch value.Kind() {
		case reflect.Struct:
			for i := range value.NumField() {
				inspect(value.Field(i), path+"."+value.Type().Field(i).Name)
			}
		case reflect.Map:
			if value.Len() > 4096 {
				t.Fatalf("%s retains %d entries, want at most 4096", path, value.Len())
			}
			for entries := value.MapRange(); entries.Next(); {
				digest(entries.Key())
				inspect(entries.Value(), path+" value")
			}
		case reflect.Slice:
			if value.Cap() > 4096 {
				t.Fatalf("%s retains capacity for %d entries, want at most 4096", path, value.Cap())
			}
			for i := range value.Len() {
				digest(value.Index(i))
			}
		case reflect.Array:
			if value.Type().Elem().Kind() == reflect.Uint8 {
				digest(value)
				return
			}
			if value.Len() > 4096 {
				t.Fatalf("%s retains %d slots, want at most 4096", path, value.Len())
			}
			for i := range value.Len() {
				inspect(value.Index(i), path+" slot")
			}
		case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		default:
			t.Fatalf("%s retains %s, which can hold caller-sized state instead of fixed-size digests", path, value.Type())
		}
	}
	inspect(reflect.ValueOf(warnings).Elem(), "lookup warning cache")
	if len(digests) > 4096 {
		t.Fatalf("the cache retains %d distinct digests across its storage, want at most 4096", len(digests))
	}
}

func TestLookupLaneWarningsRetainAtMost4096FixedSizeDigests(t *testing.T) {
	t.Parallel()
	warnings := &lookupLaneWarnings{}
	prefix := "notifications.exceptions.notifications.agent." + strings.Repeat("a", 8192)
	for i := range 4097 {
		if !warnings.first(fmt.Sprintf("%s_%d", prefix, i)) {
			t.Fatalf("distinct lane %d was suppressed before its first warning", i)
		}
	}
	requireBoundedLookupWarningStorage(t, warnings)
}

func TestLookupLaneWarningsSuppressRetainedLanesAndWarnAfterEviction(t *testing.T) {
	t.Parallel()
	var absent *lookupLaneWarnings
	for range 2 {
		if !absent.first("a lane without a cache") {
			t.Fatal("a nil warning cache suppressed a warning")
		}
	}
	warnings := &lookupLaneWarnings{}
	lane := func(i int) string { return fmt.Sprintf("notifications.exceptions.notifications.agent.ses_fifo_%d", i) }
	for i := range 4096 {
		if !warnings.first(lane(i)) {
			t.Fatalf("distinct lane %d was suppressed before its first warning", i)
		}
	}
	for _, i := range []int{0, 2048, 4095, 0} {
		if warnings.first(lane(i)) {
			t.Errorf("retained lane %d warned again without eviction", i)
		}
	}
	if !warnings.first(lane(4096)) {
		t.Fatal("a lane first seen at capacity was suppressed")
	}
	if warnings.first(lane(4095)) {
		t.Error("the newest retained lane warned again after a different lane was evicted")
	}
	if !warnings.first(lane(0)) {
		t.Error("the oldest lane was still suppressed after FIFO eviction")
	}
	if warnings.first(lane(0)) {
		t.Error("the reinserted lane warned again while retained")
	}
}

func TestLookupLaneWarningsAtomicallyAdmitConcurrentFirstAndEvictedLanes(t *testing.T) {
	t.Parallel()
	warnings := &lookupLaneWarnings{}
	concurrent := func(lanes []string) map[string]int {
		start := make(chan struct{})
		results := make(chan string, len(lanes)*4)
		var ready, done sync.WaitGroup
		for _, lane := range lanes {
			for range 4 {
				ready.Add(1)
				done.Add(1)
				go func() {
					defer done.Done()
					ready.Done()
					<-start
					if warnings.first(lane) {
						results <- lane
					}
				}()
			}
		}
		ready.Wait()
		close(start)
		done.Wait()
		close(results)
		counts := make(map[string]int)
		for lane := range results {
			counts[lane]++
		}
		return counts
	}
	const oldest = "notifications.exceptions.notifications.agent.ses_concurrent_oldest"
	if firsts := concurrent([]string{oldest})[oldest]; firsts != 1 {
		t.Fatalf("concurrent first use warned %d times, want one", firsts)
	}
	for i := range 4095 {
		if !warnings.first(fmt.Sprintf("notifications.exceptions.notifications.agent.ses_concurrent_fill_%d", i)) {
			t.Fatalf("distinct fill lane %d was suppressed", i)
		}
	}
	lanes := make([]string, 64)
	for i := range lanes {
		lanes[i] = fmt.Sprintf("notifications.exceptions.notifications.agent.ses_concurrent_new_%d", i)
	}
	counts := concurrent(lanes)
	for _, lane := range lanes {
		if counts[lane] != 1 {
			t.Errorf("concurrent insertion with eviction warned %d times for %s, want one", counts[lane], lane)
		}
		if warnings.first(lane) {
			t.Errorf("newly retained lane %s warned again after concurrent eviction", lane)
		}
	}
	if firsts := concurrent([]string{oldest})[oldest]; firsts != 1 {
		t.Errorf("concurrent use of the evicted oldest lane warned %d times, want one", firsts)
	}
	requireBoundedLookupWarningStorage(t, warnings)
}
