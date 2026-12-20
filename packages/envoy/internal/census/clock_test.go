package census

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

func TestClockCreditsOnlyContinuousStoredTime(t *testing.T) {
	t.Parallel()
	start := time.Unix(1_000_000, 0)
	previous := clockRecord{Version: 1, Owner: token("a"), Start: start.UnixNano()}
	first := clockEntry{Record: previous, Stored: start, Revision: 1}
	for _, row := range []struct {
		name       string
		gap        time.Duration
		stored     time.Duration
		continuous bool
		want       time.Duration
	}{
		{"stored time", 20 * time.Second, 17 * time.Second, true, 17 * time.Second},
		{"monotonic cap", 20 * time.Second, 25 * time.Second, true, 20 * time.Second},
		{"following gap", 20 * time.Second, 20 * time.Second, false, 0},
		{"long gap", 61 * time.Second, 61 * time.Second, true, 0},
		{"long stored gap", 20 * time.Second, 61 * time.Second, true, 0},
		{"stored time moved backwards", 20 * time.Second, -time.Second, true, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			entry := clockEntry{Record: first.next(previous.Owner, row.gap, row.continuous, 0, false), Stored: start.Add(row.stored), Revision: 2}
			observed, paused, windowStart := entry.totals()
			if observed != uint64(row.want) {
				t.Fatalf("observed %s, want %s", time.Duration(observed), row.want)
			}
			if want := max(row.stored-row.want, 0); paused != uint64(want) {
				t.Fatalf("paused %s, want %s", time.Duration(paused), want)
			}
			if windowStart != start.UnixNano() {
				t.Fatal("a clock step moved the stored window start")
			}
		})
	}
}

func TestATakeoverCreditsNoClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first := clockEntry{Record: clockRecord{Version: 1, Owner: token("a")}, Stored: time.Now(), Revision: 1}
		time.Sleep(20 * time.Second)
		next := clockEntry{Record: first.next(token("b"), 20*time.Second, true, 0, false), Stored: time.Now(), Revision: 2}
		if observed, paused, _ := next.totals(); observed != 0 || paused != uint64(20*time.Second) {
			t.Fatalf("observed %s, paused %s; want zero and 20s", time.Duration(observed), time.Duration(paused))
		}
	})
}

// largestState and largestClock are the census records at the maximum of every field.
func largestState() absenceRecord {
	return absenceRecord{Window: math.MaxInt64, Activity: token("f"), Since: math.MaxUint64, Absent: true}
}

func largestClock() clockRecord {
	return clockRecord{Version: 1, Owner: token("f"), Observed: math.MaxUint64, Previous: math.MaxInt64, Start: math.MaxInt64, Paused: math.MaxUint64, Gap: math.MaxUint64, Credit: false, Seen: math.MaxUint8, Unexpected: false, Cause: math.MaxUint8}
}

// largestRecords are the encoded census values at the maximum of every field.
func largestRecords(t *testing.T) map[string][]byte {
	t.Helper()
	state, err := largestState().encode()
	if err != nil {
		t.Fatal(err)
	}
	clock, err := json.Marshal(largestClock())
	if err != nil {
		t.Fatal(err)
	}
	return map[string][]byte{"state": state, "clock": clock}
}

func TestCensusEncodedBounds(t *testing.T) {
	t.Parallel()
	bounds := map[string]int{"state": 100, "clock": 213}
	for name, encoded := range largestRecords(t) {
		if len(encoded) > bounds[name] {
			t.Fatalf("largest %s record is %d bytes, over its %d-byte bound: %s", name, len(encoded), bounds[name], encoded)
		}
		t.Logf("largest %s record: %d bytes", name, len(encoded))
	}
	if key := sessionKey(strings.Repeat("a", 10000)); len(key) != len(sessionKey("a")) || len(key) != 73 {
		t.Fatalf("state key %q does not have the fixed 73-byte length", key)
	}
	record := absenceRecord{Window: 9, Activity: token("e"), Since: 3, Absent: true}
	encoded, err := record.encode()
	if err != nil {
		t.Fatal(err)
	}
	if decoded, valid := decodeState(encoded); !valid || decoded != record {
		t.Fatalf("a state record read back as %+v, %v", decoded, valid)
	}
}

// A census value names no field of a known-session record, so even a reader that took one for
// such a record would read no session.
func TestCensusValuesNameNoKnownSessionField(t *testing.T) {
	t.Parallel()
	known := store.JSONKeys(reflect.TypeFor[session.KnownSession]())
	for name, encoded := range largestRecords(t) {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		for _, field := range known {
			if _, named := fields[field]; named {
				t.Fatalf("the %s record names the known-session field %q", name, field)
			}
		}
	}
}
