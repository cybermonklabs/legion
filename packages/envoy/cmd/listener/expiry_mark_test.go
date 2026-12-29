package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// markedStream stores a message every ten minutes from its first moment on.
type markedStream struct {
	begun time.Time
	id    string
}

const (
	markedMaxAge = 72 * time.Hour
	markedEvery  = 10 * time.Minute
)

func (s markedStream) last(at time.Time) uint64 { return uint64(at.Sub(s.begun)/markedEvery) + 1 }

func (s markedStream) storedAt(sequence uint64) time.Time {
	return s.begun.Add(time.Duration(sequence-1) * markedEvery)
}

func (s markedStream) state(at time.Time) bus.ExpiryStreamState {
	return bus.ExpiryStreamState{StreamID: s.id, First: 1, Last: s.last(at), MaxAge: markedMaxAge}
}

// A set of access facts closes on a mark, so a mark that calls an old message young loses that message untold.
func TestNoMessageAfterTheListenersMarkIsOld(t *testing.T) {
	t.Parallel()
	const note = 30 * time.Minute
	for _, row := range []struct {
		name  string
		still time.Duration
	}{
		{"a listener that notes the stream all the time", 0},
		{"one that stood still for less time than mail takes to grow old", 30 * time.Hour},
		{"one that stood still for longer", 50 * time.Hour},
		{"one that stood still for longer than mail lives", 100 * time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stream := markedStream{begun: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), id: "stream"}
			relays := &sessionRelays{}
			if young := relays.expiryYoung(stream.id, stream.begun); young != 0 {
				t.Fatalf("before the first note the mark is %d, want none", young)
			}
			require := func(now time.Time, marked bool) {
				t.Helper()
				old := expiryOld(now, markedMaxAge)
				young := relays.expiryYoung(stream.id, old)
				if young == 0 {
					if marked {
						t.Fatalf("%s after the stream began, right after a note, no mark stands, so no set closes", now.Sub(stream.begun))
					}
					return
				}
				if next := young + 1; next <= stream.last(now) && !stream.storedAt(next).After(old) {
					t.Fatalf("%s after the stream began the mark stands at %d, and the message at %d is %s old, want each later one younger than %s",
						now.Sub(stream.begun), young, next, now.Sub(stream.storedAt(next)), now.Sub(old))
				}
			}
			stop := stream.begun.Add(60 * time.Hour)
			for now := stream.begun; now.Before(stream.begun.Add(300 * time.Hour)); now = now.Add(note) {
				if now.After(stop) && now.Before(stop.Add(row.still)) {
					require(now, false)
					continue
				}
				relays.noteExpiryLast(stream.state(now), now)
				require(now, true)
			}
		})
	}
}

func TestAMarkOfOneStreamSaysNothingOfAnother(t *testing.T) {
	t.Parallel()
	begun := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	before, after := markedStream{begun: begun, id: "before"}, markedStream{begun: begun.Add(40 * time.Hour), id: "after"}
	relays := &sessionRelays{}
	relays.noteExpiryLast(before.state(after.begun), after.begun)
	now := after.begun.Add(time.Hour)
	if young := relays.expiryYoung(after.id, expiryOld(now, markedMaxAge)); young != 0 {
		t.Fatalf("with the earlier stream's note alone the mark of the new stream is %d, want none", young)
	}
	relays.noteExpiryLast(after.state(now), now)
	if young := relays.expiryYoung(after.id, expiryOld(now, markedMaxAge)); young != after.last(now) {
		t.Fatalf("after its first note the mark of the new stream is %d, want its last message, %d", young, after.last(now))
	}
}
