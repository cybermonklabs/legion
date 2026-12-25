package catchup

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

// M is the sum of R9's five terms, the pause, the stall, the flush, the wall-clock step and the
// truncation with the clock error, below 480 seconds, and a record carries the L and M its writer
// waited: the program's 600 and 480 seconds, or a test's.
func TestTheMarginIsItsFiveTerms(t *testing.T) {
	t.Parallel()
	terms := 240*time.Second + 155*time.Second + 20*time.Second + 60*time.Second + 2*time.Second + 2160*time.Millisecond
	if terms != 479160*time.Millisecond || terms > confirmMargin {
		t.Fatalf("the margin's terms sum to %s, want 479.16s, at most M %s", terms, confirmMargin)
	}
	at := time.Unix(1_700_000_000, 0)
	read := confirmationRead{seq: 7, stored: at.Add(-time.Second), arrived: at, wall: at}
	for _, row := range []struct {
		name         string
		h            hooks
		life, margin uint64
	}{
		{"program", hooks{}, 600_000, 480_000},
		{"test", hooks{sendingLife: 3 * time.Second, confirmMargin: 2 * time.Second}, 3_000, 2_000},
	} {
		life, margin := (&Service{hooks: row.h}).confirmationBounds()
		record := read.record("control", at.Add(life+margin), life, margin)
		if record.SendingLifeMs != row.life || record.MarginMs != row.margin || record.WaitEnded.Sub(record.WaitBegan) != life+margin ||
			record.StreamID != "control" || record.Confirmed != 7 || !record.ConfirmedAt.Equal(at.Add(-time.Second)) {
			t.Errorf("%s: the record is %+v, want L %d ms, M %d ms, its wait of L + M, and copy 7 of control at its stored time", row.name, record, row.life, row.margin)
		}
	}
}

// A try stores e only where the newest record names a copy below e, names another identity, or
// none stands. The writer starts a try at once at its start and at each rise of e, at each second
// while e is above the last record it read or stored, and every 10 seconds otherwise, earlier where
// a kept read turns L + M old first.
func TestTheWriterStoresOnlyWhereTheNewestRecordIsBelowE(t *testing.T) {
	t.Parallel()
	const wait = 5 * time.Second
	at := time.Unix(1_700_000_000, 0)
	for _, row := range []struct {
		name   string
		newest listenerwire.CatchupVisibilityConfirmation
		store  bool
		next   time.Duration
	}{
		{"a newest record below e stores e", listenerwire.CatchupVisibilityConfirmation{StreamID: "control", Confirmed: 6}, true, time.Second},
		{"no record stores e", listenerwire.CatchupVisibilityConfirmation{}, true, time.Second},
		{"a record of another identity stores e", listenerwire.CatchupVisibilityConfirmation{StreamID: "old", Confirmed: 99}, true, time.Second},
		{"a record at e stores nothing", listenerwire.CatchupVisibilityConfirmation{StreamID: "control", Confirmed: 7}, false, 10 * time.Second},
		{"a record above e stores nothing", listenerwire.CatchupVisibilityConfirmation{StreamID: "control", Confirmed: 8}, false, 10 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			state := confirmationState{identity: "control", eligible: confirmationRead{seq: 7}, newest: row.newest, lastTry: at}
			if got := state.needsStore(); got != row.store {
				t.Errorf("the try stores: %t, want %t", got, row.store)
			}
			if got := state.next(at, wait); !got.Equal(at.Add(row.next)) {
				t.Errorf("the next try starts %s after the last, want %s", got.Sub(at), row.next)
			}
		})
	}

	state := confirmationState{identity: "control"}
	if got := state.next(at, wait); !got.Equal(at) {
		t.Fatalf("the first try starts %s after the writer's start, want at once", got.Sub(at))
	}
	state.lastTry = at
	state.observe(confirmationRead{seq: 3, arrived: at.Add(2 * time.Second)})
	if got := state.next(at, wait); !got.Equal(at.Add(7 * time.Second)) {
		t.Fatalf("with a read at 2s kept, the next try starts at %s, want 7s, when it turns L + M old", got.Sub(at))
	}
	state.advance(at.Add(7*time.Second), wait)
	if state.eligible.seq != 3 || !state.next(at.Add(7*time.Second), wait).Equal(at.Add(7*time.Second)) {
		t.Fatalf("at the rise of e to %d the next try starts at %s, want 7s, at once", state.eligible.seq, state.next(at.Add(7*time.Second), wait).Sub(at))
	}
}

// e is the newest copy read at least L + M before, on the reads' arrival times alone, never their
// stored or wall times; a copy read again keeps its first read; each read at or below e is
// dropped.
func TestEIsTheNewestCopyReadLPlusMBefore(t *testing.T) {
	t.Parallel()
	const wait = 5 * time.Second
	at := time.Unix(1_700_000_000, 0)
	state := confirmationState{identity: "control"}
	state.observe(confirmationRead{seq: 1, stored: at.Add(-time.Hour), arrived: at, wall: at.Add(24 * time.Hour)})
	state.observe(confirmationRead{seq: 2, stored: at.Add(-time.Hour), arrived: at.Add(time.Second), wall: at.Add(-24 * time.Hour)})
	state.observe(confirmationRead{seq: 1, arrived: at.Add(3 * time.Second)})
	for _, step := range []struct {
		after time.Duration
		e     uint64
		kept  int
	}{
		{5*time.Second - time.Nanosecond, 0, 2},
		{5 * time.Second, 1, 1},
		{6 * time.Second, 2, 0},
	} {
		state.advance(at.Add(step.after), wait)
		if state.eligible.seq != step.e || len(state.reads) != step.kept {
			t.Fatalf("%s after the first read, e is %d with %d reads kept, want %d with %d", step.after, state.eligible.seq, len(state.reads), step.e, step.kept)
		}
	}
	state.observe(confirmationRead{seq: 2, arrived: at.Add(7 * time.Second)})
	if len(state.reads) != 0 {
		t.Fatalf("a read of e itself was kept: %+v", state.reads)
	}
}

// The writer keeps its reads across the replica's planned replacement of its pinned connection, and
// starts again, dropping every read, e and the record it prepared, at an end it did not make, at a
// refused connect of the replacement and at a storage connection's event before the replacement is
// installed; no read that reached it before such an end is kept, and a read under another identity
// of ENVOY_CONTROL starts it again under that identity.
func TestTheWriterStartsAgainAtEachEndItDidNotMake(t *testing.T) {
	t.Parallel()
	at := time.Now()
	copyAt := func(seq uint64) chainLink[listenerwire.CatchupPassRecord] {
		return chainLink[listenerwire.CatchupPassRecord]{Seq: seq, Time: at}
	}
	for _, row := range []struct {
		cause string
		keeps bool
	}{
		{pinnedEndPlanned, true},
		{pinnedEndConnection, false},
		{pinnedEndUnreadableToken, false},
		{pinnedEndAuthRefused, false},
		{pinnedEndStorageChanged, false},
	} {
		t.Run(row.cause, func(t *testing.T) {
			var told []string
			s := &Service{now: time.Now, hooks: hooks{pinnedEnded: func(cause string) { told = append(told, cause) }}}
			s.confirmation = &confirmationWriter{wake: make(chan struct{}, 1)}
			s.confirmCopyRead("control", copyAt(4), "control", at)
			generation := s.confirmation.generation
			s.confirmationPinnedEnded(row.cause)
			w := s.confirmation
			if kept := len(w.state.reads) == 1 && w.state.identity == "control" && w.generation == generation; kept != row.keeps {
				t.Fatalf("after a %s end the writer holds %+v at generation %d, want its read kept: %t", row.cause, w.state, w.generation, row.keeps)
			}
			if len(told) != 1 || told[0] != row.cause {
				t.Errorf("the PinnedEnded hook was told %v, want %s", told, row.cause)
			}
			s.confirmCopyRead("control", copyAt(5), "control", at)
			if !row.keeps && len(w.state.reads) != 0 {
				t.Errorf("a read that reached the writer before the %s end was kept: %+v", row.cause, w.state.reads)
			}
		})
	}
	s := &Service{now: time.Now}
	s.confirmation = &confirmationWriter{wake: make(chan struct{}, 1)}
	s.confirmCopyRead("control", copyAt(9), "control", at)
	s.confirmCopyRead("before", copyAt(10), "after", at)
	s.confirmCopyRead("restored", copyAt(2), "restored", at)
	if w := s.confirmation; w.state.identity != "restored" || len(w.state.reads) != 1 || w.state.reads[0].seq != 2 {
		t.Fatalf("after a read under a new identity the writer holds %+v, want only copy 2 of restored", w.state)
	}
}

// A read's wall time is the replica's clock when the answer carrying its copy arrived, from which
// its wait runs, so the record's WaitBegan does not move later by the time the walk took to hand
// the copy on, and the record shows a wait of at least L + M.
func TestTheRecordsWaitBeganIsWhenTheCopysAnswerArrived(t *testing.T) {
	t.Parallel()
	const walk = 5 * time.Second
	life, margin := 3*time.Second, 2*time.Second
	wall := time.Unix(1_700_000_000, 0)
	s := &Service{now: func() time.Time { return wall }}
	s.confirmation = &confirmationWriter{wake: make(chan struct{}, 1)}
	arrived := time.Now().Add(-walk)
	s.confirmCopyRead("control", chainLink[listenerwire.CatchupPassRecord]{Seq: 4, Time: wall.Add(-walk)}, "control", arrived)
	reads := s.confirmation.state.reads
	if len(reads) != 1 {
		t.Fatalf("the writer kept %+v, want the one read", reads)
	}
	if began := reads[0].wall; began.After(wall.Add(-walk)) || began.Before(wall.Add(-walk-time.Second)) {
		t.Fatalf("the read of an answer that arrived %s before its hand-off carries the wall time %s, want %s, when it arrived", walk, began.Format(time.RFC3339Nano), wall.Add(-walk).Format(time.RFC3339Nano))
	}
	record := reads[0].record("control", wall.Add(life+margin-walk), life, margin)
	if waited := record.WaitEnded.Sub(record.WaitBegan); waited < life+margin {
		t.Errorf("a record stored L + M after the answer arrived shows a wait of %s, want at least L + M %s", waited, life+margin)
	}
}
