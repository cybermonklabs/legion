package census

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/session"
)

const live = uint64(5 * time.Minute)

// knownSession is one known session as the census reads it: its registration and when its
// known-session record was written.
type knownSession struct {
	token, machine     string
	updated, writtenAt int64
	knownWritten       time.Time
}

type sessions map[string]knownSession

func (s sessions) visit(yield func(string, session.Registration, time.Time)) {
	for id, row := range s {
		yield(id, session.Registration{AdmissionToken: row.token, MachineID: row.machine, UpdatedAt: row.updated, WrittenAt: row.writtenAt}, row.knownWritten)
	}
}

func token(c string) string { return strings.Repeat(c, 32) }

// advanceCensusTo steps p each 30 seconds of the bubble's clock until that clock is the span at
// past start, and answers the capture p exports there. synctest.Sleep moves the bubble's clock and
// then waits until every other goroutine of the bubble is blocked; that wait panics outside a
// bubble, so a call outside synctest.Test fails.
func advanceCensusTo(t *testing.T, p *Producer, store *memoryStore, start time.Time, at time.Duration) report {
	t.Helper()
	for time.Since(start) < at {
		synctest.Sleep(min(30*time.Second, at-time.Since(start)))
		p.step(t.Context())
	}
	if observed, _, _ := store.clock.totals(); observed != uint64(at) {
		t.Fatalf("at %s the continuous clock credited %s", at, time.Duration(observed))
	}
	current, present := p.current()
	if !present {
		t.Fatal("the continuous owner exported no capture")
	}
	return current
}

func TestAbsenceCountsKnownSessionsAtTheStrictWindowBoundary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, store, source, _ := newMemoryProducer(t)
		source.known = sessions{"legacy": {}, "quiet": {token: token("a")}}
		start := time.Now()
		p.step(t.Context())
		for _, row := range []struct {
			at   time.Duration
			want int
		}{
			{0, 1},
			{5 * time.Minute, 1},
			{5*time.Minute + time.Nanosecond, 2},
			{72*time.Hour - time.Nanosecond, 2},
			{72 * time.Hour, 0},
		} {
			current := advanceCensusTo(t, p, store, start, row.at)
			if current.absent != row.want || current.known != 2 {
				t.Fatalf("at %s: absent %d of %d, want %d of 2", row.at, current.absent, current.known, row.want)
			}
		}
	})
}

// A session gets a record when first active, and again only at each change between active and
// absent; a new admission while active writes nothing, and a returning one ends the absence.
func TestRecordsChangeOnlyBetweenActiveAndAbsent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, store, source, _ := newMemoryProducer(t)
		source.known = sessions{"s": {token: token("a")}}
		start := time.Now()
		p.step(t.Context())
		key := sessionKey("s")
		activeRecord := store.marks[key].Record
		if activeRecord.Absent || activeRecord.Window != start.UnixNano() {
			t.Fatalf("a session first seen active holds %+v", activeRecord)
		}
		advanceCensusTo(t, p, store, start, time.Minute)
		source.known["s"] = knownSession{token: token("b"), machine: "gke"}
		p.step(t.Context())
		if store.marks[key].Record != activeRecord {
			t.Fatal("a heartbeat while active changed the session's record")
		}
		current := advanceCensusTo(t, p, store, start, time.Hour)
		if record := store.marks[key].Record; current.absent != 1 || !record.Absent || record.Since != uint64(time.Minute) {
			t.Fatalf("silence wrote %+v, absent %d, want an absence since the last admission", record, current.absent)
		}
		advanceCensusTo(t, p, store, start, 2*time.Hour)
		source.known["s"] = knownSession{token: token("c"), machine: "envoy-hub"}
		p.step(t.Context())
		current, _ = p.current()
		if current.absent != 0 || store.marks[key].Record.Absent {
			t.Fatal("a returning admission did not end the absence")
		}
		current = advanceCensusTo(t, p, store, start, 2*time.Hour+time.Duration(live)+time.Nanosecond)
		if record := store.marks[key].Record; current.absent != 1 || !record.Absent || record.Since != uint64(2*time.Hour) {
			t.Fatalf("the returning session's new absence is %+v, absent %d", record, current.absent)
		}
		current = advanceCensusTo(t, p, store, start, 74*time.Hour)
		if current.absent != 0 {
			t.Fatal("the new absence stayed in the population after 72 observed hours")
		}
	})
}

// A takeover keeps each absence from its record, counts a session with no record absent since
// before the window unless its known-session record was written in the window, and counts a
// session whose record says active as active at the takeover clock.
func TestATakeoverDecidesFromRecordsAndKnownWrites(t *testing.T) {
	t.Parallel()
	window := time.Unix(1000, 0)
	restored := map[string]absenceRecord{
		sessionKey("absent"):     {Window: window.UnixNano(), Activity: token("a"), Since: uint64(time.Hour), Absent: true},
		sessionKey("active"):     {Window: window.UnixNano(), Activity: token("b")},
		sessionKey("old window"): {Window: 1, Activity: token("c"), Absent: true},
	}
	p := newPopulation(window.UnixNano(), restored, true)
	known := sessions{
		"absent":        {token: token("a"), knownWritten: window.Add(-time.Hour)},
		"active":        {token: token("b"), knownWritten: window.Add(-time.Hour)},
		"old window":    {knownWritten: window.Add(-time.Hour)},
		"joined later":  {knownWritten: window.Add(time.Hour)},
		"never written": {token: token("d"), knownWritten: window.Add(-time.Hour)},
	}
	at := uint64(10 * time.Hour)
	desired, absent, _ := p.reconcile(at, live, known.visit)
	if absent != 3 {
		t.Fatalf("absent %d at the takeover, want the recorded absence and the two sessions known only before the window", absent)
	}
	if desired[sessionKey("absent")].Since != uint64(time.Hour) {
		t.Fatal("the takeover moved a recorded absence's start")
	}
	if record, found := desired[sessionKey("joined later")]; !found || record.Absent {
		t.Fatal("a session written in the window with no record is not active at the takeover clock")
	}
	_, absent, _ = p.reconcile(at+live+1, live, known.visit)
	if absent != 5 {
		t.Fatalf("absent %d once the live window passed with no admission, want every session", absent)
	}
}

// A record written in the window whose written_at is not its updated_at is an older build's
// write; one written before the window, and one this build stamped, are not.
func TestAnOlderBuildsWriteInTheWindowIsFound(t *testing.T) {
	t.Parallel()
	window := time.Unix(1000, 0)
	inWindow := window.Add(time.Minute).UnixMilli()
	for _, row := range []struct {
		name    string
		session knownSession
		want    bool
	}{
		{"stamped in the window", knownSession{token: token("a"), updated: inWindow, writtenAt: inWindow}, false},
		{"unstamped before the window", knownSession{updated: window.Add(-time.Minute).UnixMilli()}, false},
		{"unstamped in the window", knownSession{token: token("a"), updated: inWindow, writtenAt: inWindow - 90_000}, true},
		{"written_at absent in the window", knownSession{token: token("a"), updated: inWindow}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			source := &listenerSource{machines: machines, writes: make([]int64, len(machines))}
			registration := row.session
			source.recordLocked(session.Registration{AdmissionToken: registration.token, MachineID: registration.machine, UpdatedAt: registration.updated, WrittenAt: registration.writtenAt})
			found := source.writesSince(window.UnixNano(), func(string) {})
			if found != row.want {
				t.Fatalf("older build found %v, want %v", found, row.want)
			}
		})
	}
}
