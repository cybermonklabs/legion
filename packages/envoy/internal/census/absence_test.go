package census

import (
	"strings"
	"testing"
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

func TestAbsenceCountsKnownSessionsAtTheStrictWindowBoundary(t *testing.T) {
	t.Parallel()
	p := newPopulation(1, nil, false)
	known := sessions{"legacy": {}, "quiet": {token: token("a")}}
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
		_, absent, count := p.reconcile(uint64(row.at), live, known.visit)
		if absent != row.want || count != 2 {
			t.Fatalf("at %s: absent %d of %d, want %d of 2", row.at, absent, count, row.want)
		}
	}
}

// A session gets a record when first active, and again only at each change between active and
// absent; a new admission while active writes nothing, and a returning one ends the absence.
func TestRecordsChangeOnlyBetweenActiveAndAbsent(t *testing.T) {
	t.Parallel()
	p := newPopulation(7, nil, false)
	known := sessions{"s": {token: token("a")}}
	key := sessionKey("s")
	desired, _, _ := p.reconcile(0, live, known.visit)
	activeRecord := desired[key]
	if activeRecord.Absent || activeRecord.Window != 7 {
		t.Fatalf("a session first seen active holds %+v", activeRecord)
	}
	known["s"] = knownSession{token: token("b"), machine: "gke"}
	desired, _, _ = p.reconcile(uint64(time.Minute), live, known.visit)
	if desired[key] != activeRecord {
		t.Fatal("a heartbeat while active changed the session's record")
	}
	desired, absent, _ := p.reconcile(uint64(time.Hour), live, known.visit)
	if absent != 1 || !desired[key].Absent || desired[key].Since != uint64(time.Minute) {
		t.Fatalf("silence wrote %+v, want an absence since the last admission", desired[key])
	}
	known["s"] = knownSession{token: token("c"), machine: "envoy-hub"}
	desired, absent, _ = p.reconcile(uint64(2*time.Hour), live, known.visit)
	if absent != 0 || desired[key].Absent {
		t.Fatal("a returning admission did not end the absence")
	}
	if _, seen := p.machines["envoy-hub"]; !seen {
		t.Fatal("the returning admission's registering machine was not recorded")
	}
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
			p := newPopulation(window.UnixNano(), nil, false)
			p.reconcile(uint64(time.Hour), live, sessions{"s": row.session}.visit)
			if p.olderBuild != row.want {
				t.Fatalf("older build found %v, want %v", p.olderBuild, row.want)
			}
		})
	}
}
