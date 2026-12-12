package store

import (
	"bytes"
	"crypto/sha256"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/logtest"
)

// fillClock is a fake clock for a projection's fills (AuditProjection.now). Each reading is the
// one before plus the next of readings, then plus step once they run out. A fill reads it just
// before its BEGIN, once open has read the header, and at each fragment boundary it reaches with
// room left in its buffer.
type fillClock struct {
	at       time.Time
	readings []time.Duration
	step     time.Duration
}

func (c *fillClock) now() time.Time {
	step := c.step
	if len(c.readings) > 0 {
		step, c.readings = c.readings[0], c.readings[1:]
	}
	c.at = c.at.Add(step)
	return c.at
}

// fillEnds is each "audit projection fill" line's ended and fragments fields, in order.
func fillEnds(records *logtest.Recorder) (ended []string, fragments []int64) {
	for _, record := range records.Records() {
		if record.Message != "audit projection fill" {
			continue
		}
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "ended":
				ended = append(ended, attr.Value.String())
			case "fragments":
				fragments = append(fragments, attr.Value.Int64())
			}
			return true
		})
	}
	return ended, fragments
}

// TestProjectionFillStopsAtAFragmentBoundaryInTime reads a row of three 4-MiB fragments and a
// quarter of one more through the store, each read's fills timed by a fake clock. A fill whose
// buffer has room for several fragments fills all of them while the clock is fast. While it is
// slow, the fill returns at the fragment boundary where twice its slowest fragment so far, a
// fragment it started inside scaled to a whole one, would carry it past eight seconds after its
// BEGIN, and logs ended=time; a fill that starts a few hundred bytes before a boundary decides
// nothing there and stops at the next. With the clock already past the stop, every fill still
// completes the fragment it starts in. Each fill is one source transaction, its line's fragments
// counts the fragments its bytes fall in, and every read equals the row built independently, byte
// for byte.
func TestProjectionFillStopsAtAFragmentBoundaryInTime(t *testing.T) {
	h := newProjectionHarness(t)
	const fragment = audit.ProjectionFragmentBytes
	scalar := strings.Repeat("A ", 13*fragment/8)
	identity := h.insert(sourceRow{kind: "legacy.kind", actor: "broker:test", detail: `"` + scalar + `"`})
	want := expectedRow(t, identity, h.storedColumns(identity.AuditID), []byte(`"`+scalar+`"`), nil)
	if len(want) <= 3*fragment || len(want) >= 4*fragment-fragment/2 {
		t.Fatalf("the row is %d bytes; want three fragments and part of a fourth", len(want))
	}
	rest := len(want) - 3*fragment

	for _, test := range []struct {
		name  string
		clock fillClock
		// sizes are the caller fills' buffers, the last again until the row ends.
		sizes []int
		// fills, ended and fragments are each fill's length, why it ended and the fragments its
		// bytes fall in.
		fills     []int
		ended     []string
		fragments []int64
	}{
		{
			name:  "a fast clock fills every fragment of room",
			clock: fillClock{step: time.Millisecond},
			sizes: []int{3 * fragment},
			fills: []int{3 * fragment, rest}, ended: []string{"buffer", "row"}, fragments: []int64{3, 1},
		},
		{
			// The first fill reads its first fragment in 2 s and its next two in 0.5 s and 0.6 s:
			// at the third boundary, 4.1 s after its BEGIN, twice the slowest fragment is past the
			// stop, though twice the last is not.
			name:  "a slow clock stops at the boundary its slowest fragment rules",
			clock: fillClock{readings: []time.Duration{0, time.Second, 2 * time.Second, 500 * time.Millisecond, 600 * time.Millisecond}, step: time.Millisecond},
			sizes: []int{4 * fragment},
			fills: []int{3 * fragment, rest}, ended: []string{"time", "row"}, fragments: []int64{3, 1},
		},
		{
			// The second fill starts 1 MiB into its fragment and reads the other 3 MiB in 1.5 s, 4.5 s
			// after its BEGIN: scaled to a whole fragment, 2 s, twice that is past the stop, though
			// twice the 1.5 s is not.
			name:  "a slow clock scales a fragment the fill started inside",
			clock: fillClock{readings: []time.Duration{0, time.Millisecond, 0, 3 * time.Second, 1500 * time.Millisecond}, step: time.Millisecond},
			sizes: []int{1 << 20, 4 * fragment},
			fills: []int{1 << 20, fragment - 1<<20, 2*fragment + rest}, ended: []string{"buffer", "time", "row"}, fragments: []int64{1, 1, 3},
		},
		{
			// The second fill starts 300 bytes before a boundary and reaches it 2 s after its BEGIN:
			// those bytes scaled to a whole fragment would stop it there, but a step of less than
			// half a fragment decides nothing. It reads the next fragment in 2.5 s: 4.5 s after its
			// BEGIN, twice that is past the stop.
			name:  "a slow clock times no step of less than half a fragment",
			clock: fillClock{readings: []time.Duration{0, time.Millisecond, 0, time.Second, time.Second, 2500 * time.Millisecond}, step: time.Millisecond},
			sizes: []int{fragment - 300, 4 * fragment},
			fills: []int{fragment - 300, fragment + 300, fragment + rest}, ended: []string{"buffer", "time", "row"}, fragments: []int64{1, 2, 2},
		},
		{
			name:  "a clock past the stop still completes the fragment a fill starts in",
			clock: fillClock{step: 9 * time.Second},
			sizes: []int{1 << 20, 4 * fragment},
			fills: []int{1 << 20, fragment - 1<<20, fragment, fragment, rest}, ended: []string{"buffer", "time", "time", "time", "row"}, fragments: []int64{1, 1, 1, 1, 1},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := h.in(t)
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			h.trace.reset()
			p, err := NewAuditProjection(h.st, audit.ProjectionVersion1, identity)
			if err != nil {
				t.Fatal(err)
			}
			clock := test.clock
			clock.at = time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
			p.now = clock.now
			got, fills := h.readFills(p, test.sizes...)
			if !bytes.Equal(got, want) {
				t.Fatalf("the projection is %d bytes, sha256 %x; want %d bytes, sha256 %x", len(got), sha256.Sum256(got), len(want), sha256.Sum256(want))
			}
			ended, fragments := fillEnds(records)
			t.Logf("fills %v, ended %v, fragments %v", fills, ended, fragments)
			if !slices.Equal(fills, test.fills) || !slices.Equal(ended, test.ended) || !slices.Equal(fragments, test.fragments) {
				t.Fatalf("fills of %v bytes ended by %v over %v fragments; want %v bytes ended by %v over %v fragments",
					fills, ended, fragments, test.fills, test.ended, test.fragments)
			}
			if transactions := h.trace.fills(); len(transactions) != len(fills) {
				t.Fatalf("%d fills, but the trace holds %d source transactions", len(fills), len(transactions))
			}
			if len(clock.readings) != 0 {
				t.Fatalf("the fills left %v of the clock's script unread", clock.readings)
			}
		})
	}
}
