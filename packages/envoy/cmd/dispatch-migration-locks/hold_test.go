package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// syntheticBase is the instant every synthetic timeline below counts from. These times are
// SYNTHETIC: no server read them. Each row places a grant, a release and each observation exactly,
// so a boundary no real run can place (a grant 8 ms before the first observation that sees it) is
// judged by the same reducer the real observations are. The real observations are the captured
// files of testdata/observations (provenance.md).
var syntheticBase = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func at(ms float64) time.Time {
	return syntheticBase.Add(time.Duration(ms * float64(time.Millisecond)))
}

func atPointer(ms float64) *time.Time {
	t := at(ms)
	return &t
}

// syntheticPoll is an observation read between start and end (milliseconds after syntheticBase).
func syntheticPoll(start, end float64, rows ...lockRow) observation {
	return observation{Start: at(start), End: at(end), Locks: rows}
}

// open is the row that marks transaction tx of pid open: its own virtualxid, granted.
func open(pid int32, tx string) lockRow {
	return lockRow{PID: pid, Transaction: tx, LockType: "virtualxid", Mode: "ExclusiveLock", Granted: true}
}

func relationRow(pid int32, tx string, oid uint32, mode string, granted bool) lockRow {
	return lockRow{PID: pid, Transaction: tx, LockType: "relation", Relation: oid, Mode: mode, Granted: granted}
}

func waitingRow(pid int32, tx string, oid uint32, mode string, since float64) lockRow {
	row := relationRow(pid, tx, oid, mode, false)
	row.WaitStart = atPointer(since)
	return row
}

// everyTenMilliseconds are observations from first to last, 10 ms apart, each read in 1 ms, with
// rows(start) as what each saw.
func everyTenMilliseconds(first, last float64, rows func(start float64) []lockRow) []observation {
	var polls []observation
	for start := first; start <= last; start += 10 {
		polls = append(polls, syntheticPoll(start, start+1, rows(start)...))
	}
	return polls
}

const thingsOID = 16968

func lockOf(t *testing.T, txs []reducedTransaction, tx string, oid uint32, mode string) reducedLock {
	t.Helper()
	for _, r := range txs {
		if r.Transaction != tx {
			continue
		}
		for _, l := range r.Locks {
			if l.Relation == oid && l.Mode == mode {
				return l
			}
		}
	}
	t.Fatalf("the reducer read no %s on %d in transaction %s: %+v", mode, oid, tx, txs)
	return reducedLock{}
}

func transactionOf(t *testing.T, txs []reducedTransaction, tx string) reducedTransaction {
	t.Helper()
	for _, r := range txs {
		if r.Transaction == tx {
			return r
		}
	}
	t.Fatalf("the reducer read no transaction %s: %+v", tx, txs)
	return reducedTransaction{}
}

// readCaptured reads one captured observation: the line psql -X -At printed for the observer
// statement, its five columns separated by |, decoded as the observer decodes its own.
func readCaptured(t *testing.T, name string) observation {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "observations", name))
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(data))
	first, last := strings.Index(line, "|"), strings.LastIndex(line, "|")
	if first < 0 || last <= first {
		t.Fatalf("%s is no observation: %q", name, line)
	}
	const psqlTime = "2006-01-02 15:04:05.999999999-07"
	start, err := time.Parse(psqlTime, line[:first])
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	end, err := time.Parse(psqlTime, line[last+1:])
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var columns [3]json.RawMessage
	rest := line[first+1 : last]
	for i := range columns {
		decoder := json.NewDecoder(strings.NewReader(rest))
		if err := decoder.Decode(&columns[i]); err != nil {
			t.Fatalf("%s: column %d: %v", name, i+2, err)
		}
		rest = rest[decoder.InputOffset():]
		if i < len(columns)-1 {
			next, ok := strings.CutPrefix(rest, "|")
			if !ok {
				t.Fatalf("%s: no | after column %d", name, i+2)
			}
			rest = next
		}
	}
	o, err := decodeObservation(start, end, columns[0], columns[1], columns[2])
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return o
}

// The hold timer's bracket, read from observations every 10 ms and the commit audit, row by row of
// the plan's state table: the lower end is the last observation that did not see the lock granted,
// or the file's send, never the request's start or the first observation that saw it granted; the
// upper end is the transaction's observed end, commit or rollback; a lock granted and released
// between two observations is read from the commit audit, and so is the grant of a request the
// observations saw only waiting; a timed-out wait is reported as a wait, with no hold; a new
// attempt on a reused connection is its own transaction. The captured rows decode real answers of
// the job's observer statement (testdata/observations/provenance.md names the statement and the
// command that captured them).
func TestTheHoldBracket(t *testing.T) {
	t.Parallel()
	const pid = 7
	const file = "set local lock_timeout = '500ms';\nalter table things add column c text;\n"
	sent := func(query, xact float64) []backendState {
		return []backendState{{PID: pid, XactStart: atPointer(xact), QueryStart: atPointer(query), Query: file[:20], State: "active"}}
	}

	t.Run("absent_then_first_granted", func(t *testing.T) {
		t.Parallel()
		polls := []observation{
			syntheticPoll(0, 1, open(pid, "3/1")),
			syntheticPoll(10, 11, open(pid, "3/1"), relationRow(pid, "3/1", thingsOID, "AccessExclusiveLock", true)),
			syntheticPoll(20, 21),
		}
		polls[0].Backends = sent(-5, -6)
		lock := lockOf(t, reduceTimeline(polls, nil, file), "3/1", thingsOID, "AccessExclusiveLock")
		if !lock.GrantAfter.Equal(at(0)) || !lock.GrantBy.Equal(at(11)) || lock.Hold != 21*time.Millisecond {
			t.Errorf("bracket [%v, %v] hold %v; want the latest earlier observation that saw it absent (0 ms) to the first that saw it granted (11 ms), held 21 ms to the end", lock.GrantAfter.Sub(syntheticBase), lock.GrantBy.Sub(syntheticBase), lock.Hold)
		}
		// With no earlier observation, the file's send is the lower end.
		first := []observation{syntheticPoll(10, 11, open(pid, "3/2"), relationRow(pid, "3/2", thingsOID, "AccessExclusiveLock", true)), syntheticPoll(20, 21)}
		first[0].Backends = sent(3, 1)
		lock = lockOf(t, reduceTimeline(first, nil, file), "3/2", thingsOID, "AccessExclusiveLock")
		if !lock.GrantAfter.Equal(at(3)) || lock.Hold != 18*time.Millisecond {
			t.Errorf("with no earlier observation the bracket starts %v, hold %v; want the file's send at 3 ms, held 18 ms", lock.GrantAfter.Sub(syntheticBase), lock.Hold)
		}
	})

	t.Run("waiting_then_granted", func(t *testing.T) {
		t.Parallel()
		polls := []observation{
			syntheticPoll(0, 1, open(pid, "3/1"), waitingRow(pid, "3/1", thingsOID, "AccessExclusiveLock", -100)),
			syntheticPoll(10, 11, open(pid, "3/1"), waitingRow(pid, "3/1", thingsOID, "AccessExclusiveLock", -100)),
			syntheticPoll(20, 21, open(pid, "3/1"), relationRow(pid, "3/1", thingsOID, "AccessExclusiveLock", true)),
			syntheticPoll(30, 31),
		}
		lock := lockOf(t, reduceTimeline(polls, nil, file), "3/1", thingsOID, "AccessExclusiveLock")
		if !lock.GrantAfter.Equal(at(10)) || lock.Hold != 21*time.Millisecond {
			t.Errorf("bracket starts %v, hold %v; want the last observation that saw it waiting (10 ms), not the request's start, held 21 ms", lock.GrantAfter.Sub(syntheticBase), lock.Hold)
		}
		if lock.WaitStart == nil || !lock.WaitStart.Equal(at(-100)) || lock.WaitSeenEnd == nil || !lock.WaitSeenEnd.Equal(at(21)) {
			t.Errorf("wait %v seen ending %v; want waitstart -100 ms, seen ending by 21 ms", lock.WaitStart, lock.WaitSeenEnd)
		}
	})

	t.Run("granted_commit", func(t *testing.T) {
		t.Parallel()
		polls := []observation{
			syntheticPoll(0, 1, open(pid, "3/1")),
			syntheticPoll(10, 11, open(pid, "3/1"), relationRow(pid, "3/1", thingsOID, "ShareRowExclusiveLock", true)),
			syntheticPoll(20, 21),
		}
		audit := []auditRow{{At: at(15), PID: pid, Transaction: "3/1", Relation: thingsOID, Mode: "ShareRowExclusiveLock", Granted: true, LockType: "relation", Version: 1}}
		tx := transactionOf(t, reduceTimeline(polls, audit, file), "3/1")
		lock := lockOf(t, []reducedTransaction{tx}, "3/1", thingsOID, "ShareRowExclusiveLock")
		if !tx.Committed || !tx.EndObserved || !tx.End.Equal(at(21)) || !lock.GrantAfter.Equal(at(0)) || !lock.GrantBy.Equal(at(11)) {
			t.Errorf("committed %t, end %v (observed %t), bracket [%v, %v]; want a commit ending by 21 ms with both ends of the bracket, 0 and 11 ms",
				tx.Committed, tx.End.Sub(syntheticBase), tx.EndObserved, lock.GrantAfter.Sub(syntheticBase), lock.GrantBy.Sub(syntheticBase))
		}
	})

	t.Run("granted_rollback", func(t *testing.T) {
		t.Parallel()
		polls := everyTenMilliseconds(0, 700, func(start float64) []lockRow {
			switch {
			case start < 10:
				return []lockRow{open(pid, "3/1")}
			case start < 700:
				return []lockRow{open(pid, "3/1"), relationRow(pid, "3/1", thingsOID, "AccessExclusiveLock", true)}
			}
			return nil
		})
		reduced := reduceTimeline(polls, nil, file)
		tx := transactionOf(t, reduced, "3/1")
		lock := lockOf(t, reduced, "3/1", thingsOID, "AccessExclusiveLock")
		if tx.Committed || lock.Hold != 701*time.Millisecond {
			t.Errorf("committed %t, hold %v; want a rollback whose hold, 0 to 701 ms, is counted though no version row survives", tx.Committed, lock.Hold)
		}
		report := judge(judgementOf(reduced, nil))
		if report.HoldTimer.passed() {
			t.Errorf("a 701 ms hold that ended in a rollback passed the hold timer")
		}
	})

	t.Run("waiting_timeout_without_grant", func(t *testing.T) {
		t.Parallel()
		polls := []observation{
			syntheticPoll(0, 1, open(pid, "3/1"), relationRow(pid, "3/1", 16973, "ShareLock", true), waitingRow(pid, "3/1", thingsOID, "AccessExclusiveLock", -2)),
			syntheticPoll(10, 11, open(pid, "3/1"), relationRow(pid, "3/1", 16973, "ShareLock", true), waitingRow(pid, "3/1", thingsOID, "AccessExclusiveLock", -2)),
			syntheticPoll(20, 21),
		}
		lock := lockOf(t, reduceTimeline(polls, nil, file), "3/1", thingsOID, "AccessExclusiveLock")
		if lock.Granted || lock.Hold != 0 || lock.WaitStart == nil || lock.WaitSeenEnd == nil || !lock.WaitSeenEnd.Equal(at(21)) {
			t.Errorf("granted %t, hold %v, wait %v seen ending %v; want the acquisition wait alone, seen ending by 21 ms, and no hold", lock.Granted, lock.Hold, lock.WaitStart, lock.WaitSeenEnd)
		}
	})

	t.Run("grant_and_release_between_polls", func(t *testing.T) {
		t.Parallel()
		polls := []observation{syntheticPoll(0, 1, open(pid, "3/1")), syntheticPoll(10, 11)}
		audit := []auditRow{{At: at(5), PID: pid, Transaction: "3/1", XactStart: atPointer(-1), Relation: thingsOID, Mode: "AccessExclusiveLock", Granted: true, LockType: "relation", Version: 1}}
		lock := lockOf(t, reduceTimeline(polls, audit, file), "3/1", thingsOID, "AccessExclusiveLock")
		if lock.Source != "commit audit" || !lock.GrantAfter.Equal(at(0)) || !lock.GrantBy.Equal(at(5)) || lock.Hold != 11*time.Millisecond {
			t.Errorf("%s: bracket [%v, %v] hold %v; want the commit audit's lock, after the observation at 0 ms, by its read at 5 ms, held 11 ms to the end", lock.Source, lock.GrantAfter.Sub(syntheticBase), lock.GrantBy.Sub(syntheticBase), lock.Hold)
		}
		// A whole transaction between two observations is read from its audit row, from its start.
		unseen := []observation{syntheticPoll(0, 1), syntheticPoll(10, 11)}
		audit[0].Transaction, audit[0].XactStart = "3/2", atPointer(2)
		lock = lockOf(t, reduceTimeline(unseen, audit, file), "3/2", thingsOID, "AccessExclusiveLock")
		if !lock.GrantAfter.Equal(at(2)) || lock.Hold != 9*time.Millisecond {
			t.Errorf("an unobserved transaction's bracket starts %v, hold %v; want its start at 2 ms, held 9 ms", lock.GrantAfter.Sub(syntheticBase), lock.Hold)
		}
	})

	t.Run("waiting_then_granted_and_committed_between_sparse_polls", func(t *testing.T) {
		t.Parallel()
		// Two observations saw the request waiting; it was granted, and its transaction committed,
		// before the next, which came late, at 600 ms. Only the commit audit, at 15 ms, saw it granted.
		polls := []observation{
			syntheticPoll(0, 1, open(pid, "3/1"), waitingRow(pid, "3/1", thingsOID, "AccessExclusiveLock", -5)),
			syntheticPoll(10, 11, open(pid, "3/1"), waitingRow(pid, "3/1", thingsOID, "AccessExclusiveLock", -5)),
			syntheticPoll(600, 601),
		}
		audit := []auditRow{{At: at(15), PID: pid, Transaction: "3/1", XactStart: atPointer(-6), Relation: thingsOID, Mode: "AccessExclusiveLock", Granted: true, LockType: "relation", Version: 1}}
		reduced := reduceTimeline(polls, audit, file)
		tx := transactionOf(t, reduced, "3/1")
		lock := lockOf(t, reduced, "3/1", thingsOID, "AccessExclusiveLock")
		if !lock.Granted || !lock.GrantAfter.Equal(at(10)) || !lock.GrantBy.Equal(at(15)) || lock.Hold != 591*time.Millisecond || !tx.Committed || !tx.End.Equal(at(601)) {
			t.Errorf("granted %t, bracket [%v, %v], hold %v, committed %t by %v; want the audit's grant after the last waiting observation (10 ms) by its read (15 ms), held 591 ms to the commit seen by 601 ms",
				lock.Granted, lock.GrantAfter.Sub(syntheticBase), lock.GrantBy.Sub(syntheticBase), lock.Hold, tx.Committed, tx.End.Sub(syntheticBase))
		}
		if lock.WaitStart == nil || !lock.WaitStart.Equal(at(-5)) || lock.WaitSeenEnd == nil || !lock.WaitSeenEnd.Equal(at(601)) {
			t.Errorf("wait %v seen ending %v; want the observed wait kept, waitstart -5 ms, seen ending by 601 ms", lock.WaitStart, lock.WaitSeenEnd)
		}
		if report := judge(judgementOf(reduced, nil)); report.HoldTimer.passed() {
			t.Errorf("a 591 ms hold granted between two sparse observations passed the hold timer")
		}
		if len(reduced) != 1 || len(reduced[0].Locks) != 1 {
			t.Errorf("%d transactions; want one, holding the one request with its wait and its grant merged: %+v", len(reduced), reduced)
		}
	})

	t.Run("505ms_first_granted_8ms_late", func(t *testing.T) {
		t.Parallel()
		// Granted at 0 ms and held 505 ms; the observation before the grant read at -2 ms, the
		// first to see it granted at 8 ms, and the first after the commit at 506 ms.
		polls := []observation{syntheticPoll(-2, -1, open(pid, "3/1"))}
		polls = append(polls, everyTenMilliseconds(8, 498, func(float64) []lockRow {
			return []lockRow{open(pid, "3/1"), relationRow(pid, "3/1", thingsOID, "AccessExclusiveLock", true)}
		})...)
		polls = append(polls, syntheticPoll(506, 507))
		reduced := reduceTimeline(polls, nil, file)
		lock := lockOf(t, reduced, "3/1", thingsOID, "AccessExclusiveLock")
		if lock.Hold <= holdBound || lock.Hold != 509*time.Millisecond {
			t.Errorf("hold %v; want the upper bound from -2 ms to 507 ms, 509 ms, past %v", lock.Hold, holdBound)
		}
		if fromFirstGranted := at(507).Sub(at(8)); fromFirstGranted > holdBound {
			t.Errorf("the control, timed from the first observation that saw the lock granted, reads %v, which must stay inside %v for this row to tell it apart", fromFirstGranted, holdBound)
		}
		if report := judge(judgementOf(reduced, nil)); report.HoldTimer.passed() {
			t.Errorf("a 505 ms hold whose first granted observation came 8 ms late passed the hold timer")
		}
	})

	t.Run("400ms_wait_200ms_hold", func(t *testing.T) {
		t.Parallel()
		// Waiting from -1 ms behind a reader holder released at 400.5 ms; granted then and held to
		// the commit at 600.5 ms.
		polls := everyTenMilliseconds(0, 610, func(start float64) []lockRow {
			switch {
			case start <= 400:
				return []lockRow{open(pid, "3/1"), waitingRow(pid, "3/1", thingsOID, "AccessExclusiveLock", -1)}
			case start <= 600:
				return []lockRow{open(pid, "3/1"), relationRow(pid, "3/1", thingsOID, "AccessExclusiveLock", true)}
			}
			return nil
		})
		reduced := reduceTimeline(polls, nil, file)
		lock := lockOf(t, reduced, "3/1", thingsOID, "AccessExclusiveLock")
		if !lock.GrantAfter.Equal(at(400)) || lock.Hold != 211*time.Millisecond {
			t.Errorf("bracket starts %v, hold %v; want 400 ms and an upper bound of 211 ms", lock.GrantAfter.Sub(syntheticBase), lock.Hold)
		}
		probes := []probeResult{
			{Run: "holder things", Relation: "things", Kind: "reader", Trigger: "queued", LockTimeout: 2 * time.Second, Took: 590 * time.Millisecond, ObservedWaiting: true},
			{Run: "holder things", Relation: "things", Kind: "writer", Trigger: "queued", LockTimeout: writeBound, Took: writeBound, TimedOut: true, ObservedWaiting: true},
		}
		report := judge(judgementOf(reduced, probes))
		if !report.HoldTimer.passed() || !report.ReadProbe.passed() || report.WriteBound.passed() {
			t.Errorf("hold timer passed %t, reader probe %t, write bound %t; want the two read verdicts to pass and the queued writer's wait past 500 ms to fail the write bound",
				report.HoldTimer.passed(), report.ReadProbe.passed(), report.WriteBound.passed())
		}
	})

	t.Run("new_attempt_reused_pid", func(t *testing.T) {
		t.Parallel()
		polls := []observation{
			syntheticPoll(0, 1, open(pid, "3/1"), waitingRow(pid, "3/1", thingsOID, "AccessExclusiveLock", -1)),
			syntheticPoll(10, 11, open(pid, "3/1"), waitingRow(pid, "3/1", thingsOID, "AccessExclusiveLock", -1)),
			syntheticPoll(20, 21),
			syntheticPoll(30, 31, open(pid, "3/2"), relationRow(pid, "3/2", thingsOID, "AccessExclusiveLock", true)),
			syntheticPoll(40, 41),
		}
		polls[3].Backends = []backendState{{PID: pid, XactStart: atPointer(25), State: "active"}}
		reduced := reduceTimeline(polls, nil, file)
		first, second := lockOf(t, reduced, "3/1", thingsOID, "AccessExclusiveLock"), lockOf(t, reduced, "3/2", thingsOID, "AccessExclusiveLock")
		if len(reduced) != 2 || first.Granted || first.Hold != 0 || !second.GrantAfter.Equal(at(25)) || second.Hold != 16*time.Millisecond {
			t.Errorf("%d transactions; first granted %t hold %v; second from %v hold %v; want two, the first a wait alone and the second timed from its own start, 25 ms, to 41 ms",
				len(reduced), first.Granted, first.Hold, second.GrantAfter.Sub(syntheticBase), second.Hold)
		}
	})

	t.Run("captured_waiting_granted_released", func(t *testing.T) {
		t.Parallel()
		waiting, granted, released := readCaptured(t, "waiting.txt"), readCaptured(t, "granted.txt"), readCaptured(t, "released.txt")
		reduced := reduceTimeline([]observation{released, granted, waiting}, nil, "")
		if len(reduced) != 1 {
			t.Fatalf("the captured run holds %d transactions, want one: %+v", len(reduced), reduced)
		}
		tx := reduced[0]
		lock := lockOf(t, reduced, tx.Transaction, thingsOID, "AccessExclusiveLock")
		wantWait := waiting.Locks[0].WaitStart
		if !lock.Granted || lock.WaitStart == nil || wantWait == nil || !lock.WaitStart.Equal(*wantWait) {
			t.Errorf("granted %t, waitstart %v; want the captured request granted after its captured waitstart %v", lock.Granted, lock.WaitStart, wantWait)
		}
		if !lock.GrantAfter.Equal(waiting.Start) || !lock.GrantBy.Equal(granted.End) || !tx.End.Equal(released.End) || lock.Hold != released.End.Sub(waiting.Start) {
			t.Errorf("bracket [%v, %v], end %v, hold %v; want the waiting observation's start, the granted one's end and the released one's end", lock.GrantAfter, lock.GrantBy, tx.End, lock.Hold)
		}
		if len(released.Backends) != 1 || released.Backends[0].XactStart != nil || len(released.Locks) != 0 {
			t.Errorf("the released observation reads %+v and %+v; want the backend holding the key in no transaction", released.Backends, released.Locks)
		}
	})

	t.Run("captured_aborting_aborted", func(t *testing.T) {
		t.Parallel()
		aborting, aborted := readCaptured(t, "aborting.txt"), readCaptured(t, "aborted.txt")
		reduced := reduceTimeline([]observation{aborting, aborted}, nil, "")
		if len(reduced) != 1 {
			t.Fatalf("the captured attempt holds %d transactions, want one: %+v", len(reduced), reduced)
		}
		tx := reduced[0]
		held, waited := lockOf(t, reduced, tx.Transaction, 16973, "ShareLock"), lockOf(t, reduced, tx.Transaction, thingsOID, "AccessExclusiveLock")
		if tx.Committed || !tx.End.Equal(aborted.End) || !held.Granted || waited.Granted || waited.WaitStart == nil {
			t.Errorf("committed %t, end %v, held %+v, waited %+v; want the attempt ended by the aborted observation, its SHARE held and its ACCESS EXCLUSIVE a wait alone", tx.Committed, tx.End, held, waited)
		}
		if state := aborted.Backends[0].State; state != "idle in transaction (aborted)" || len(aborted.Locks) != 0 {
			t.Errorf("the aborted observation reads state %q and %d locks; PostgreSQL released them at the error, before the rollback", state, len(aborted.Locks))
		}
		if !held.GrantAfter.Equal(*aborting.Backends[0].XactStart) {
			t.Errorf("with no earlier observation, the held lock's bracket starts %v, want its transaction's start %v", held.GrantAfter, *aborting.Backends[0].XactStart)
		}
	})

	t.Run("captured_concurrent_index", func(t *testing.T) {
		t.Parallel()
		observed := readCaptured(t, "concurrent_index.txt")
		reduced := reduceTimeline([]observation{observed}, nil, "")
		cat := catalog{byOID: map[uint32]relationInfo{thingsOID: {OID: thingsOID, Name: "captured", Kind: "r"}}, byName: map[string]relationInfo{}}
		named := nameTransactions("holder captured", reduced, cat, nil, nil, 0)
		if len(named) != 1 {
			t.Fatalf("the captured build holds %d transactions, want one: %+v", len(named), named)
		}
		var build, wait bool
		for _, lock := range named[0].Locks {
			build = build || lock.Relation == "captured" && lock.Mode == "ShareUpdateExclusiveLock" && lock.Granted
			wait = wait || lock.Relation == "" && lock.Object == "virtualxid wait" && !lock.Granted && lock.WaitStart != nil
		}
		if !build || !wait {
			t.Errorf("the captured build reads %+v; want its SHARE UPDATE EXCLUSIVE on captured and its wait for a holder's virtualxid", named)
		}
	})
}

// judgementOf judges reduced transactions on things (OID 16968), a kept table outside the
// every-page list, under one ACCESS EXCLUSIVE request bounded at 500 ms.
func judgementOf(reduced []reducedTransaction, probes []probeResult) judgement {
	cat := catalog{byOID: map[uint32]relationInfo{thingsOID: {OID: thingsOID, Name: "things", Kind: "r"}}, byName: map[string]relationInfo{}}
	timeout := pgmigrate.EffectiveLockTimeout{Known: true, Duration: 500 * time.Millisecond}
	return judgement{
		Migration: "synthetic.up.sql",
		Statements: []pgmigrate.StatementLock{{Text: "alter table things add column c text", Timeout: timeout,
			Requests: []pgmigrate.RelationLockRequest{{Relation: "things", Mode: "AccessExclusiveLock", Timeout: timeout}}}},
		RunnerTimeout: pgmigrate.LockTimeout,
		Kept:          map[string]bool{"things": true},
		List:          everyPageList{"messages": {Relation: "messages", Source: "test"}},
		Transactions:  nameTransactions("synthetic", reduced, cat, nil, nil, 0),
		Probes:        probes,
	}
}

func TestOnlyTheConcurrentDropsFinalIndexLockKeepsItsOwnName(t *testing.T) {
	t.Parallel()
	const droppedOID, liveOID = uint32(17001), uint32(17002)
	cat := catalog{byOID: map[uint32]relationInfo{
		thingsOID:  {OID: thingsOID, Name: "things", Kind: "r"},
		droppedOID: {OID: droppedOID, Name: "dropped_idx", Kind: "i", Parent: thingsOID},
		liveOID:    {OID: liveOID, Name: "live_idx", Kind: "i", Parent: thingsOID},
	}}
	for _, row := range []struct {
		name             string
		dropped, locked  uint32
		mode             string
		relation, object string
	}{
		{"ordinary_index_access_exclusive", 0, droppedOID, "AccessExclusiveLock", "things", "dropped_idx"},
		{"dead_target_final_access_exclusive", droppedOID, droppedOID, "AccessExclusiveLock", "dropped_idx", ""},
		{"other_live_index_access_exclusive", droppedOID, liveOID, "AccessExclusiveLock", "things", "live_idx"},
		{"target_other_mode", droppedOID, droppedOID, "ShareLock", "things", "dropped_idx"},
		{"table_access_exclusive", droppedOID, thingsOID, "AccessExclusiveLock", "things", ""},
		{"table_oid_cannot_be_exempted", thingsOID, thingsOID, "AccessExclusiveLock", "things", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, granted := range []bool{false, true} {
				lock := reducedLock{
					Relation: row.locked, LockType: "relation", Mode: row.mode, Granted: granted,
					WaitStart: atPointer(0), WaitSeenEnd: atPointer(10),
					GrantAfter: at(10), GrantBy: at(20), Hold: 800 * time.Millisecond, Source: "polls",

					DropTargetNonblocking: true,
				}
				reduced := []reducedTransaction{{PID: 7, Transaction: "3/19", End: at(810), Committed: true, Locks: []reducedLock{lock}}}
				named := nameTransactions("index lock", reduced, cat, nil, nil, row.dropped)
				if len(named) != 1 || len(named[0].Locks) != 1 {
					t.Fatalf("index lock evidence = %+v, want one transaction retaining its physical lock", named)
				}
				want := observedLock{
					Relation: row.relation, Object: row.object, Mode: lock.Mode, Granted: lock.Granted,
					WaitStart: lock.WaitStart, WaitSeenEnd: lock.WaitSeenEnd,
					GrantAfter: lock.GrantAfter, GrantBy: lock.GrantBy, Hold: lock.Hold, Source: lock.Source,
				}
				if got := named[0].Locks[0]; got != want {
					t.Errorf("granted=%t: named lock = %+v, want %+v with all physical evidence intact", granted, got, want)
				}
				j := judgementOf(nil, nil)
				j.Statements = []pgmigrate.StatementLock{statementOf("drop index concurrently if exists dropped_idx", "things", "ShareUpdateExclusiveLock", pgmigrate.IndexBuildLockTimeout)}
				j.List = everyPageList{"things": {Relation: "things", Source: "test"}}
				j.Transactions = named
				report := judge(j)
				attributed := row.relation == "things"
				if report.EveryPageList.passed() != (!attributed || row.mode != "AccessExclusiveLock") ||
					report.HoldTimer.passed() != (!attributed || !granted) || report.WriteBound.passed() != !attributed {
					t.Errorf("granted=%t: every-page pass=%t, hold pass=%t, write pass=%t; only the dead target's final ACCESS EXCLUSIVE may avoid table verdicts",
						granted, report.EveryPageList.passed(), report.HoldTimer.passed(), report.WriteBound.passed())
				}
			}
		})
	}
}

func TestConcurrentDropStateCannotExcuseEarlierLockObservations(t *testing.T) {
	t.Parallel()
	const droppedOID = uint32(17001)
	cat := catalog{byOID: map[uint32]relationInfo{
		thingsOID:  {OID: thingsOID, Name: "things", Kind: "r"},
		droppedOID: {OID: droppedOID, Name: "dropped_idx", Kind: "i", Parent: thingsOID},
	}}
	for _, row := range []struct {
		name        string
		states      []dropTargetState
		audit       bool
		nonblocking bool
	}{
		{"dead_only", []dropTargetState{dropTargetDead}, false, true},
		{"absent_only", []dropTargetState{dropTargetAbsent}, false, true},
		{"dead_then_absent", []dropTargetState{dropTargetDead, dropTargetAbsent}, false, true},
		{"live_then_dead", []dropTargetState{dropTargetLive, dropTargetDead}, false, false},
		{"unknown_then_dead", []dropTargetState{"", dropTargetDead}, false, false},
		{"dead_then_live", []dropTargetState{dropTargetDead, dropTargetLive}, false, false},
		{"dead_then_unknown", []dropTargetState{dropTargetDead, ""}, false, false},
		{"uncorrelated_commit_audit", []dropTargetState{dropTargetDead}, true, false},
		{"audit_alone_is_unknown", nil, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			// Deliberately unordered: the reducer must keep the association between each
			// sample's lock and state while ordering the observations.
			polls := []observation{syntheticPoll(100, 101)}
			for i, state := range row.states {
				lock := relationRow(7, "3/19", droppedOID, "AccessExclusiveLock", true)
				lock.DropTargetState = state
				start := float64(i * 10)
				polls = append(polls, syntheticPoll(start, start+1, open(7, "3/19"), lock))
			}
			var audit []auditRow
			if row.audit {
				audit = []auditRow{{At: at(50), PID: 7, Transaction: "3/19",
					Relation: droppedOID, LockType: "relation", Mode: "AccessExclusiveLock", Granted: true}}
			}
			reduced := reduceTimeline(polls, audit, "")
			lock := lockOf(t, reduced, "3/19", droppedOID, "AccessExclusiveLock")
			if lock.DropTargetNonblocking != row.nonblocking {
				t.Errorf("reduced nonblocking=%t for states %v, audit=%t; want %t", lock.DropTargetNonblocking, row.states, row.audit, row.nonblocking)
			}
			named := nameTransactions("correlated drop state", reduced, cat, nil, nil, droppedOID)
			if len(named) != 1 || len(named[0].Locks) != 1 {
				t.Fatalf("correlated lock evidence = %+v, want one retained lock", named)
			}
			wantRelation, wantObject := "things", "dropped_idx"
			if row.nonblocking {
				wantRelation, wantObject = "dropped_idx", ""
			}
			got := named[0].Locks[0]
			if got.Relation != wantRelation || got.Object != wantObject || !got.Granted ||
				got.Mode != lock.Mode || got.GrantAfter != lock.GrantAfter || got.GrantBy != lock.GrantBy || got.Hold != lock.Hold {
				t.Errorf("named correlated lock = %+v; want relation %s, object %s with its physical evidence unchanged", got, wantRelation, wantObject)
			}
			j := judgementOf(nil, nil)
			j.Statements = []pgmigrate.StatementLock{statementOf("drop index concurrently if exists dropped_idx", "things", "ShareUpdateExclusiveLock", pgmigrate.IndexBuildLockTimeout)}
			j.List = everyPageList{"things": {Relation: "things", Source: "test"}}
			j.Transactions = named
			report := judge(j)
			if report.EveryPageList.passed() != row.nonblocking || report.WriteBound.passed() != row.nonblocking {
				t.Errorf("every-page pass=%t, write pass=%t for states %v, audit=%t; want both %t",
					report.EveryPageList.passed(), report.WriteBound.passed(), row.states, row.audit, row.nonblocking)
			}
		})
	}
	t.Run("later_transaction_does_not_reclassify_earlier_one", func(t *testing.T) {
		t.Parallel()
		earlier := relationRow(7, "3/19", droppedOID, "AccessExclusiveLock", true)
		earlier.DropTargetState = dropTargetLive
		later := relationRow(7, "3/20", droppedOID, "AccessExclusiveLock", true)
		later.DropTargetState = dropTargetDead
		polls := []observation{
			syntheticPoll(0, 1, open(7, "3/19"), earlier),
			syntheticPoll(10, 11),
			syntheticPoll(20, 21, open(7, "3/20"), later),
			syntheticPoll(30, 31),
		}
		named := nameTransactions("two drop transactions", reduceTimeline(polls, nil, ""), cat, nil, nil, droppedOID)
		if len(named) != 2 || len(named[0].Locks) != 1 || len(named[1].Locks) != 1 {
			t.Fatalf("two-transaction evidence = %+v, want a lock in each transaction", named)
		}
		if named[0].Locks[0].Relation != "things" || named[1].Locks[0].Relation != "dropped_idx" {
			t.Errorf("the later dead sample changed an earlier live lock's attribution: %+v", named)
		}
	})
}
