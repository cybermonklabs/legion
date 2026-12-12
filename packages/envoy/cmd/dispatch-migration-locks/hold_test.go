package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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
const capturedOID = 16389
const capturedOtherOID = 16394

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

// The hold timer's bracket is read from observations every 10 ms and the commit audit. The lower
// end is the last observation that did not see the lock granted, or the file's send, never the
// request's start or the first observation that saw it granted; the upper end is the transaction's
// observed end, commit or rollback; a lock granted and released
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
			{Run: "holder things", Relation: "things", Kind: holdRead, Trigger: "queued", LockTimeout: 2 * time.Second, Took: 590 * time.Millisecond, ObservedWaiting: true},
			{Run: "holder things", Relation: "things", Kind: holdWrite, Trigger: "queued", LockTimeout: writeBound, Took: writeBound, TimedOut: true, ObservedWaiting: true},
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
		lock := lockOf(t, reduced, tx.Transaction, capturedOID, "AccessExclusiveLock")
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
		held, waited := lockOf(t, reduced, tx.Transaction, capturedOtherOID, "ShareLock"), lockOf(t, reduced, tx.Transaction, capturedOID, "AccessExclusiveLock")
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
		cat := catalog{byOID: map[uint32]relationInfo{capturedOID: {OID: capturedOID, Name: "captured", Kind: "r"}}, byName: map[string]relationInfo{}}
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
	return judgement{
		Migration:     "synthetic.up.sql",
		Statements:    []pgmigrate.StatementLock{statementOf("alter table things add column c text", "things", "AccessExclusiveLock", 500*time.Millisecond)},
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

					DropHoldConfirmed: true,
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
					t.Errorf("granted=%t: every-page pass=%t, hold pass=%t, write pass=%t; only the confirmed hold of the target's final ACCESS EXCLUSIVE may avoid table verdicts",
						granted, report.EveryPageList.passed(), report.HoldTimer.passed(), report.WriteBound.passed())
				}
			}
		})
	}
}

// One sample of a hold, its pid and virtual transaction's ACCESS EXCLUSIVE on the drop's target,
// granted with the index dead or absent in the statement that read it, confirms that whole hold:
// a live or unknown reading of it before or after read a snapshot older than the dead state's
// commit. Without a qualifying sample or drop witness the hold is not confirmed; a version commit
// audit row neither confirms a hold nor vetoes a sample that does. A later transaction's confirmed
// hold never reaches an earlier transaction's.
func TestConcurrentDropStateCannotExcuseEarlierLockObservations(t *testing.T) {
	t.Parallel()
	const droppedOID = uint32(17001)
	cat := catalog{byOID: map[uint32]relationInfo{
		thingsOID:  {OID: thingsOID, Name: "things", Kind: "r"},
		droppedOID: {OID: droppedOID, Name: "dropped_idx", Kind: "i", Parent: thingsOID},
	}}
	for _, row := range []struct {
		name      string
		states    []dropTargetState
		audit     bool
		confirmed bool
	}{
		{"dead_only", []dropTargetState{dropTargetDead}, false, true},
		{"absent_only", []dropTargetState{dropTargetAbsent}, false, true},
		{"dead_then_absent", []dropTargetState{dropTargetDead, dropTargetAbsent}, false, true},
		{"live_only", []dropTargetState{dropTargetLive}, false, false},
		{"unknown_only", []dropTargetState{""}, false, false},
		{"live_then_dead", []dropTargetState{dropTargetLive, dropTargetDead}, false, true},
		{"unknown_then_dead", []dropTargetState{"", dropTargetDead}, false, true},
		{"dead_then_live", []dropTargetState{dropTargetDead, dropTargetLive}, false, true},
		{"dead_then_unknown", []dropTargetState{dropTargetDead, ""}, false, true},
		{"granted_dead_sample_with_version_audit", []dropTargetState{dropTargetDead}, true, true},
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
			if lock.DropHoldConfirmed != row.confirmed {
				t.Errorf("reduced confirmed=%t for states %v, audit=%t; want %t", lock.DropHoldConfirmed, row.states, row.audit, row.confirmed)
			}
			named := nameTransactions("correlated drop state", reduced, cat, nil, nil, droppedOID)
			if len(named) != 1 || len(named[0].Locks) != 1 {
				t.Fatalf("correlated lock evidence = %+v, want one retained lock", named)
			}
			wantRelation, wantObject := "things", "dropped_idx"
			if row.confirmed {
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
			if report.EveryPageList.passed() != row.confirmed || report.WriteBound.passed() != row.confirmed {
				t.Errorf("every-page pass=%t, write pass=%t for states %v, audit=%t; want both %t",
					report.EveryPageList.passed(), report.WriteBound.passed(), row.states, row.audit, row.confirmed)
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

// The drop audit confirms exactly the hold it names, its pid's one virtual transaction's granted
// ACCESS EXCLUSIVE on the drop's exact target, and an observation confirms only the hold it read
// granted with the index dead or absent. want names each transaction's lock on the target as the
// rules read it, on the index (dropped_idx) or on its table (things), its other fields unchanged.
//
//   - audited_hold_never_read_dead, audited_hold_read_unknown: a hold the audit names is the
//     index's, though every observation of it read the index live or of unknown state.
//   - earlier_live_hold_of_another_transaction: a live hold of the same backend's earlier virtual
//     transaction, beside the audited one, stays on the table.
//   - audit_of_another_index, audit_of_another_mode, audit_of_another_pid, audit_not_granted and
//     version_commit_audit_alone: an audit row of another OID, mode or pid, one that was not
//     granted, or a version commit audit row of that very lock confirms nothing.
//   - cleared_transaction_sample, cleared_transaction_audit: an observation whose virtual
//     transaction is empty names no audited hold, and an audit row with an empty one names none;
//     cleared_transaction_sample_read_absent: such an observation is confirmed by itself alone,
//     where it read the lock granted with the index absent.
//   - granted_dead_sample, granted_absent_sample: with no audit row, an observation of the hold
//     granted with the index dead or absent confirms it; waiting_dead_sample and
//     waiting_only_dead: an observation of the request still waiting confirms nothing.
func TestTheDropAuditConfirmsOnlyTheHoldItNames(t *testing.T) {
	t.Parallel()
	const droppedOID, otherOID = uint32(17001), uint32(17002)
	const accessExclusive = "AccessExclusiveLock"
	cat := catalog{byOID: map[uint32]relationInfo{
		thingsOID:  {OID: thingsOID, Name: "things", Kind: "r"},
		droppedOID: {OID: droppedOID, Name: "dropped_idx", Kind: "i", Parent: thingsOID},
		otherOID:   {OID: otherOID, Name: "other_idx", Kind: "i", Parent: thingsOID},
	}}
	// read is what one observation read of pid 7's transaction tx: its ACCESS EXCLUSIVE on the
	// target, granted or waiting, with the target's state as that statement read it.
	read := func(tx string, state dropTargetState, granted bool) []lockRow {
		lock := relationRow(7, tx, droppedOID, accessExclusive, granted)
		if !granted {
			lock.WaitStart = atPointer(0)
		}
		lock.DropTargetState = state
		return []lockRow{open(7, tx), lock}
	}
	// timeline is one observation of each of reads, 10 ms apart, then one that sees none of them.
	timeline := func(reads ...[]lockRow) []observation {
		var polls []observation
		for i, rows := range reads {
			polls = append(polls, syntheticPoll(float64(10*i), float64(10*i+1), rows...))
		}
		return append(polls, syntheticPoll(float64(10*len(reads)), float64(10*len(reads)+1)))
	}
	recorded := func(pid int32, tx string, oid uint32, mode string) []auditRow {
		return []auditRow{{At: at(5), PID: pid, Transaction: tx, Relation: oid, Mode: mode, Granted: true, LockType: dropHoldAudit, Object: "public.dropped_idx"}}
	}
	notGranted := recorded(7, "3/19", droppedOID, accessExclusive)
	notGranted[0].Granted = false
	live := read("3/19", dropTargetLive, true)
	for _, row := range []struct {
		name  string
		polls []observation
		audit []auditRow
		want  map[string]string
	}{
		{"audited_hold_never_read_dead", timeline(live, live), recorded(7, "3/19", droppedOID, accessExclusive),
			map[string]string{"3/19": "dropped_idx"}},
		{"audited_hold_read_unknown", timeline(read("3/19", "", true)), recorded(7, "3/19", droppedOID, accessExclusive),
			map[string]string{"3/19": "dropped_idx"}},
		{"earlier_live_hold_of_another_transaction", timeline(read("3/18", dropTargetLive, true), nil, live), recorded(7, "3/19", droppedOID, accessExclusive),
			map[string]string{"3/18": "things", "3/19": "dropped_idx"}},
		{"audit_of_another_index", timeline(live), recorded(7, "3/19", otherOID, accessExclusive),
			map[string]string{"3/19": "things"}},
		{"audit_of_another_mode", timeline(live), recorded(7, "3/19", droppedOID, "ShareUpdateExclusiveLock"),
			map[string]string{"3/19": "things"}},
		{"audit_of_another_pid", timeline(live), recorded(8, "3/19", droppedOID, accessExclusive),
			map[string]string{"3/19": "things"}},
		{"audit_of_another_transaction", timeline(live), recorded(7, "3/20", droppedOID, accessExclusive),
			map[string]string{"3/19": "things"}},
		{"audit_not_granted", timeline(live), notGranted,
			map[string]string{"3/19": "things"}},
		{"version_commit_audit_alone", timeline(live),
			[]auditRow{{At: at(5), PID: 7, Transaction: "3/19", Version: 1, Relation: droppedOID, Mode: accessExclusive, Granted: true, LockType: "relation"}},
			map[string]string{"3/19": "things"}},
		{"drop_witness_with_version_audit", timeline(live),
			append(recorded(7, "3/19", droppedOID, accessExclusive),
				auditRow{At: at(5), PID: 7, Transaction: "3/19", Version: 1, Relation: droppedOID, Mode: accessExclusive, Granted: true, LockType: "relation"}),
			map[string]string{"3/19": "dropped_idx"}},
		{"build_audit_alone", timeline(live),
			[]auditRow{{At: at(5), PID: 7, Transaction: "3/19", Relation: droppedOID, Mode: accessExclusive, Granted: true, LockType: "index target"}},
			map[string]string{"3/19": "things"}},
		{"cleared_transaction_sample", timeline(live, read("", dropTargetLive, true)), recorded(7, "3/19", droppedOID, accessExclusive),
			map[string]string{"3/19": "dropped_idx", "": "things"}},
		{"cleared_transaction_audit", timeline(read("", dropTargetLive, true)), recorded(7, "", droppedOID, accessExclusive),
			map[string]string{"": "things"}},
		{"cleared_virtualtransaction_sample", timeline(live, read("3/0", dropTargetLive, true)), recorded(7, "3/19", droppedOID, accessExclusive),
			map[string]string{"3/19": "dropped_idx", "3/0": "things"}},
		{"cleared_transaction_sample_read_absent", timeline(live, read("", dropTargetAbsent, true)), recorded(7, "3/19", droppedOID, accessExclusive),
			map[string]string{"3/19": "dropped_idx", "": "dropped_idx"}},
		{"cleared_virtualtransaction_audit", timeline(read("3/0", dropTargetLive, true)), recorded(7, "3/0", droppedOID, accessExclusive),
			map[string]string{"3/0": "things"}},
		{"cleared_samples_cannot_confirm_each_other", timeline(read("", dropTargetLive, true), read("", dropTargetDead, true)), nil,
			map[string]string{"": "things"}},
		{"granted_dead_sample", timeline(live, read("3/19", dropTargetDead, true)), nil,
			map[string]string{"3/19": "dropped_idx"}},
		{"granted_absent_sample", timeline(read("3/19", dropTargetAbsent, true)), nil,
			map[string]string{"3/19": "dropped_idx"}},
		{"waiting_dead_sample", timeline(read("3/19", dropTargetDead, false), live), nil,
			map[string]string{"3/19": "things"}},
		{"waiting_only_dead", timeline(read("3/19", dropTargetDead, false), read("3/19", dropTargetAbsent, false)), nil,
			map[string]string{"3/19": "things"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reduced := reduceTimeline(row.polls, row.audit, "")
			if len(reduced) != len(row.want) {
				t.Fatalf("reduced %d transactions, want %d observed transactions; witness and build rows must add none: %+v", len(reduced), len(row.want), reduced)
			}
			withoutAudit := reduceTimeline(row.polls, nil, "")
			named := nameTransactions("drop audit", reduced, cat, nil, nil, droppedOID)
			local := true
			for tx, relation := range row.want {
				physical := lockOf(t, reduced, tx, droppedOID, accessExclusive)
				baseline := lockOf(t, withoutAudit, tx, droppedOID, accessExclusive)
				if physical.Granted != baseline.Granted || physical.GrantAfter != baseline.GrantAfter ||
					physical.GrantBy != baseline.GrantBy || physical.Hold != baseline.Hold || physical.Source != baseline.Source {
					t.Errorf("audit changed the grant or hold: %+v; without audit %+v", physical, baseline)
				}
				if physical.DropHoldConfirmed != (relation == "dropped_idx") {
					t.Errorf("transaction %q's hold confirmed=%t, want %t", tx, physical.DropHoldConfirmed, relation == "dropped_idx")
				}
				wantCommitted := false
				for _, a := range row.audit {
					if a.LockType == "relation" && a.PID == 7 && a.Transaction == tx {
						wantCommitted = true
					}
				}
				if committed := transactionOf(t, reduced, tx).Committed; committed != wantCommitted {
					t.Errorf("transaction %q committed=%t, want %t from the version commit audit alone", tx, committed, wantCommitted)
				}
				object := "dropped_idx"
				if relation == "dropped_idx" {
					object = ""
				} else {
					local = false
				}
				want := observedLock{Relation: relation, Object: object, Mode: physical.Mode, Granted: physical.Granted,
					WaitStart: physical.WaitStart, WaitSeenEnd: physical.WaitSeenEnd,
					GrantAfter: physical.GrantAfter, GrantBy: physical.GrantBy, Hold: physical.Hold, Source: physical.Source}
				var got []observedLock
				for _, n := range named {
					if n.PID == 7 && n.Transaction == tx {
						got = append(got, n.Locks...)
					}
				}
				if len(got) != 1 || got[0] != want {
					t.Errorf("transaction %q's named locks are %+v; want its target's ACCESS EXCLUSIVE alone, %+v, with all physical evidence intact", tx, got, want)
				}
			}
			j := judgementOf(nil, nil)
			j.Statements = []pgmigrate.StatementLock{statementOf("drop index concurrently if exists dropped_idx", "things", "ShareUpdateExclusiveLock", pgmigrate.IndexBuildLockTimeout)}
			j.List = everyPageList{"things": {Relation: "things", Source: "test"}}
			j.Transactions = named
			report := judge(j)
			if report.EveryPageList.passed() != local || report.WriteBound.passed() != local {
				t.Errorf("every-page pass=%t, write pass=%t; want both %t: a hold left on its table fails them, a confirmed hold on the index alone does not",
					report.EveryPageList.passed(), report.WriteBound.passed(), local)
			}
		})
	}
}

// An observation that reads the drop's exact target's ACCESS EXCLUSIVE with the index live or of
// unknown state, granted or waiting, asks for one more observation at once. A reading of it dead or
// absent, a lock on another index or in another mode, and any reading with no drop target do not.
func TestOnlyAnUnconfirmedDropHoldReadingAsksForAnotherObservation(t *testing.T) {
	t.Parallel()
	const droppedOID, otherOID = uint32(17001), uint32(17002)
	lock := func(oid uint32, mode string, granted bool, state dropTargetState) lockRow {
		row := relationRow(7, "3/19", oid, mode, granted)
		row.DropTargetState = state
		return row
	}
	for _, row := range []struct {
		name    string
		dropped uint32
		lock    lockRow
		want    bool
	}{
		{"granted_live", droppedOID, lock(droppedOID, "AccessExclusiveLock", true, dropTargetLive), true},
		{"granted_unknown", droppedOID, lock(droppedOID, "AccessExclusiveLock", true, ""), true},
		{"waiting_live", droppedOID, lock(droppedOID, "AccessExclusiveLock", false, dropTargetLive), true},
		{"granted_dead", droppedOID, lock(droppedOID, "AccessExclusiveLock", true, dropTargetDead), false},
		{"granted_absent", droppedOID, lock(droppedOID, "AccessExclusiveLock", true, dropTargetAbsent), false},
		{"other_index", droppedOID, lock(otherOID, "AccessExclusiveLock", true, dropTargetLive), false},
		{"other_mode", droppedOID, lock(droppedOID, "ShareUpdateExclusiveLock", true, ""), false},
		{"no_drop_target", 0, lock(droppedOID, "AccessExclusiveLock", true, dropTargetLive), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := unconfirmedDropHold(syntheticPoll(0, 1, open(7, "3/19"), row.lock), row.dropped); got != row.want {
				t.Errorf("unconfirmedDropHold = %t for %+v with drop target %d; want %t", got, row.lock, row.dropped, row.want)
			}
		})
	}
}

// Cleanup can clear a transaction's local xid before its last granted locks disappear.
// The watch and reducer continue only locks that transaction already held, keeping unmatched
// cleanup evidence separate without shortening holds, losing waits or combining real transactions.
func TestClearedTransactionCleanupKeepsItsAttempt(t *testing.T) {
	t.Parallel()
	const pid = 7
	const file = "lock table things in share mode"
	first := syntheticPoll(0, 1, open(pid, "3/19"), relationRow(pid, "3/19", thingsOID, "ShareLock", true),
		waitingRow(pid, "3/19", thingsOID, "AccessExclusiveLock", -5))
	first.Backends = []backendState{{PID: pid, XactStart: atPointer(-20), QueryStart: atPointer(-10), Query: file}}
	cleanup := syntheticPoll(600, 601, relationRow(pid, "3/0", thingsOID, "ShareLock", true),
		relationRow(pid, "3/0", 17002, "ShareRowExclusiveLock", true))
	cleanup.Backends = first.Backends
	lastCleanup := syntheticPoll(610, 611, open(pid, "3/0"), relationRow(pid, "3/0", thingsOID, "ShareLock", true))
	lastCleanup.Backends = first.Backends
	next := syntheticPoll(700, 701, open(pid, "3/20"), relationRow(pid, "3/20", thingsOID, "ShareLock", true))
	next.Backends = []backendState{{PID: pid, XactStart: atPointer(695)}}
	polls := []observation{first, cleanup, lastCleanup, syntheticPoll(620, 621), next, syntheticPoll(710, 711)}

	// The watch uses these same row-level aliases online; the reducer replays them below.
	identities := transactionIdentities{}
	identities.read(first)
	for _, sample := range []observation{cleanup, lastCleanup} {
		aliases := identities.read(sample)
		for i, row := range sample.Locks {
			got, aliased := aliases[i]
			if row.Relation == 17002 {
				if aliased {
					t.Fatalf("a lock the transaction never held was aliased to %+v", got)
				}
			} else if !aliased || got != (transactionKey{pid, "3/19"}) {
				t.Fatalf("cleanup row %d's identity = %+v, want the preceding transaction 3/19", i, got)
			}
		}
	}
	// Deliberately unordered, as in the captured-observation tests.
	reduced := reduceTimeline([]observation{polls[5], polls[2], polls[0], polls[4], polls[1], polls[3]}, nil, file)
	if len(reduced) != 3 {
		t.Fatalf("want two real attempts and one unmatched cleanup track: %+v", reduced)
	}
	tx := transactionOf(t, reduced, "3/19")
	held := lockOf(t, reduced, "3/19", thingsOID, "ShareLock")
	waited := lockOf(t, reduced, "3/19", thingsOID, "AccessExclusiveLock")
	extra := lockOf(t, reduced, "3/0", 17002, "ShareRowExclusiveLock")
	if tx.Committed || !tx.EndObserved || !tx.End.Equal(at(621)) ||
		!held.GrantAfter.Equal(at(-10)) || !held.GrantBy.Equal(at(1)) || held.Hold != 631*time.Millisecond {
		t.Errorf("cleanup shortened or restarted the hold: transaction %+v, lock %+v", tx, held)
	}
	if waited.Granted || waited.WaitStart == nil || !waited.WaitStart.Equal(at(-5)) ||
		waited.WaitSeenEnd == nil || !waited.WaitSeenEnd.Equal(at(601)) {
		t.Errorf("cleanup lost the failed acquisition wait: %+v", waited)
	}
	if raw := transactionOf(t, reduced, "3/0"); !raw.EndObserved || !raw.End.Equal(at(611)) ||
		!extra.Granted || !extra.GrantAfter.Equal(at(-10)) || !extra.GrantBy.Equal(at(601)) || extra.Hold != 621*time.Millisecond {
		t.Errorf("a lock first seen during cleanup lost its raw identity or conservative bracket: transaction %+v, lock %+v", raw, extra)
	}
	later := transactionOf(t, reduced, "3/20")
	laterLock := lockOf(t, reduced, "3/20", thingsOID, "ShareLock")
	if !later.End.Equal(at(711)) || !laterLock.GrantAfter.Equal(at(695)) || laterLock.Hold != 16*time.Millisecond {
		t.Errorf("the later real attempt borrowed an earlier bound: transaction %+v, lock %+v", later, laterLock)
	}
	if report := judge(judgementOf(reduced, nil)); report.HoldTimer.passed() {
		t.Error("the identified attempt's 631 ms SHARE hold passed the unchanged hold bound")
	}
	if cleanup.Locks[0].Transaction != "3/0" || lastCleanup.Locks[1].Transaction != "3/0" {
		t.Error("identity correlation rewrote the raw observations")
	}

	for _, row := range []struct {
		name             string
		continuedCleanup bool
	}{
		{name: "mixed_sample"},
		{name: "mixed_sample_then_cleanup", continuedCleanup: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			first := syntheticPoll(0, 1, open(pid, "3/19"), relationRow(pid, "3/19", thingsOID, "ShareLock", true))
			first.Backends = []backendState{{PID: pid, XactStart: atPointer(-10)}}
			mixed := syntheticPoll(10, 11, open(pid, "3/19"),
				relationRow(pid, "3/0", thingsOID, "ShareLock", true),
				relationRow(pid, "3/0", 17002, "ShareRowExclusiveLock", true),
				relationRow(pid, "3/19", 17002, "ShareRowExclusiveLock", true))
			mixed.Backends = first.Backends
			identities := transactionIdentities{}
			identities.read(first)
			aliases := identities.read(mixed)
			if len(aliases) != 2 || aliases[1] != (transactionKey{pid, "3/19"}) || aliases[2] != (transactionKey{pid, "3/19"}) {
				t.Fatalf("mixed sample aliases = %+v, want only its two cleanup rows on 3/19", aliases)
			}
			polls := []observation{first, mixed}
			end := 21.0
			if row.continuedCleanup {
				tail := syntheticPoll(20, 21, relationRow(pid, "3/0", thingsOID, "ShareLock", true),
					relationRow(pid, "3/0", 17002, "ShareRowExclusiveLock", true))
				tail.Backends = first.Backends
				aliases := identities.read(tail)
				if len(aliases) != 2 || aliases[0] != (transactionKey{pid, "3/19"}) || aliases[1] != (transactionKey{pid, "3/19"}) {
					t.Fatalf("cleanup after a mixed sample lost its valid granted locks: %+v", aliases)
				}
				polls = append(polls, tail)
				end = 31
			}
			polls = append(polls, syntheticPoll(end-1, end))
			reduced := reduceTimeline(polls, nil, "")
			if len(reduced) != 1 {
				t.Fatalf("mixed cleanup produced more than one transaction: %+v", reduced)
			}
			tx := transactionOf(t, reduced, "3/19")
			held := lockOf(t, reduced, "3/19", thingsOID, "ShareLock")
			added := lockOf(t, reduced, "3/19", 17002, "ShareRowExclusiveLock")
			if !tx.EndObserved || !tx.End.Equal(at(end)) || !held.GrantAfter.Equal(at(-10)) ||
				!held.GrantBy.Equal(at(1)) || held.Hold != at(end).Sub(at(-10)) ||
				!added.GrantAfter.Equal(at(0)) || !added.GrantBy.Equal(at(11)) || added.Hold != at(end).Sub(at(0)) {
				t.Errorf("mixed cleanup lost the transaction end or its grant brackets: transaction %+v, held %+v, added %+v", tx, held, added)
			}
			if mixed.Locks[1].Transaction != "3/0" || mixed.Locks[2].Transaction != "3/0" {
				t.Error("mixed identity correlation rewrote the raw observations")
			}
		})
	}
}

func TestClearedTransactionIdentityNeedsContinuousEvidence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		edit    func(*observation, *observation)
		between []observation
		tracks  int
	}{
		{"same_transaction", nil, nil, 1},
		{"same_transaction_mixed", func(_, tail *observation) {
			tail.Locks = append(tail.Locks, open(7, "3/19"))
		}, nil, 1},
		{"missing_previous_start", func(first, _ *observation) {
			first.Backends = nil
		}, nil, 2},
		{"missing_previous_start_mixed", func(first, tail *observation) {
			first.Backends = nil
			tail.Locks = append(tail.Locks, open(7, "3/19"))
		}, nil, 2},
		{"missing_cleanup_start", func(_, tail *observation) {
			tail.Backends = nil
		}, nil, 2},
		{"changed_start", func(_, tail *observation) {
			tail.Backends[0].XactStart = atPointer(5)
		}, nil, 2},
		{"changed_start_mixed", func(_, tail *observation) {
			tail.Backends[0].XactStart = atPointer(5)
			tail.Locks = append(tail.Locks, open(7, "3/19"))
		}, nil, 2},
		{"different_pid", func(_, tail *observation) {
			tail.Locks[0].PID = 8
		}, nil, 2},
		{"different_slot", func(_, tail *observation) {
			tail.Locks[0].Transaction = "4/0"
		}, nil, 2},
		{"empty_identity", func(_, tail *observation) {
			tail.Locks[0].Transaction = ""
		}, nil, 2},
		{"observation_gap", nil, []observation{syntheticPoll(5, 6)}, 2},
		{"current_real_transaction", func(_, tail *observation) {
			tail.Locks = append(tail.Locks, open(7, "3/20"))
		}, nil, 3},
		{"conflicting_previous_identities", func(first, _ *observation) {
			first.Locks = append(first.Locks, open(7, "3/20"))
		}, nil, 3},
		{"conflicting_current_identities", func(_, tail *observation) {
			tail.Locks = append(tail.Locks, open(7, "3/19"), open(7, "3/20"))
		}, nil, 3},
		{"unheld_relation", func(_, tail *observation) {
			tail.Locks[0].Relation = 17002
		}, nil, 2},
		{"unheld_mode", func(_, tail *observation) {
			tail.Locks[0].Mode = "ShareRowExclusiveLock"
		}, nil, 2},
		{"unheld_locktype", func(_, tail *observation) {
			tail.Locks[0].LockType = "extend"
		}, nil, 2},
		{"waiting_cleanup", func(_, tail *observation) {
			tail.Locks[0].Granted = false
			tail.Locks[0].WaitStart = atPointer(8)
		}, nil, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			first := syntheticPoll(0, 1, open(7, "3/19"), relationRow(7, "3/19", thingsOID, "ShareLock", true))
			first.Backends = []backendState{{PID: 7, XactStart: atPointer(-10)}}
			tail := syntheticPoll(10, 11, relationRow(7, "3/0", thingsOID, "ShareLock", true))
			tail.Backends = []backendState{{PID: 7, XactStart: atPointer(-10)}}
			if row.edit != nil {
				row.edit(&first, &tail)
			}
			polls := append([]observation{first}, row.between...)
			polls = append(polls, tail, syntheticPoll(20, 21))
			identities := transactionIdentities{}
			for _, sample := range polls[:len(polls)-2] {
				identities.read(sample)
			}
			aliases := identities.read(tail)
			if got, aliased := aliases[0]; aliased != (row.tracks == 1) || aliased && got != (transactionKey{7, "3/19"}) {
				t.Errorf("cleanup alias = %+v, present %t; want alias %t to 3/19", got, aliased, row.tracks == 1)
			}
			reduced := reduceTimeline(polls, nil, "")
			if len(reduced) != row.tracks {
				t.Fatalf("reduced %d tracks, want %d: %+v", len(reduced), row.tracks, reduced)
			}
			if row.tracks > 1 {
				raw := tail.Locks[0]
				held := lockOf(t, reduced, raw.Transaction, raw.Relation, raw.Mode)
				if held.Granted != raw.Granted || held.LockType != raw.LockType || held.WaitStart != raw.WaitStart ||
					raw.Granted && held.Hold == 0 || !raw.Granted && (held.Hold != 0 || held.WaitSeenEnd == nil || !held.WaitSeenEnd.Equal(at(21))) {
					t.Errorf("unmatched cleanup evidence was discarded or changed: %+v", reduced)
				}
			}
		})
	}
	t.Run("real_transactions_with_the_same_statement_start_stay_separate", func(t *testing.T) {
		t.Parallel()
		first := syntheticPoll(0, 1, open(7, "3/19"), relationRow(7, "3/19", thingsOID, "ShareLock", true))
		second := syntheticPoll(10, 11, open(7, "3/20"), relationRow(7, "3/20", thingsOID, "ShareLock", true))
		tail := syntheticPoll(20, 21, relationRow(7, "3/0", thingsOID, "ShareLock", true))
		for _, poll := range []*observation{&first, &second, &tail} {
			poll.Backends = []backendState{{PID: 7, XactStart: atPointer(-10)}}
		}
		reduced := reduceTimeline([]observation{first, second, tail, syntheticPoll(30, 31)}, nil, "")
		if len(reduced) != 2 || !transactionOf(t, reduced, "3/19").End.Equal(at(11)) ||
			!transactionOf(t, reduced, "3/20").End.Equal(at(31)) {
			t.Errorf("cleanup combined two real virtual transactions: %+v", reduced)
		}
	})
}

// Drop-target cleanup rows stay on their raw track even when an ordinary held lock continues
// the identified transaction. Each cleared drop sample must confirm itself; it cannot borrow or
// veto the identified transaction's audit or dead sample, and cannot confirm that earlier hold.
func TestCorrelatedCleanupKeepsTheDropConfirmationBoundary(t *testing.T) {
	t.Parallel()
	const droppedOID = uint32(17001)
	cat := catalog{byOID: map[uint32]relationInfo{
		thingsOID:  {OID: thingsOID, Name: "things", Kind: "r"},
		droppedOID: {OID: droppedOID, Name: "dropped_idx", Kind: "i", Parent: thingsOID},
	}}
	for _, row := range []struct {
		name    string
		first   dropTargetState
		cleanup dropTargetState
		audit   bool
	}{
		{"audit_cannot_excuse_live_cleanup", dropTargetLive, dropTargetLive, true},
		{"audit_cannot_excuse_unknown_cleanup", dropTargetLive, "", true},
		{"dead_sample_cannot_excuse_live_cleanup", dropTargetDead, dropTargetLive, false},
		{"dead_sample_cannot_excuse_unknown_cleanup", dropTargetDead, "", false},
		{"cleanup_cannot_confirm_earlier_live_sample", dropTargetLive, dropTargetDead, false},
		{"absent_cleanup_cannot_confirm_earlier_live_sample", dropTargetLive, dropTargetAbsent, false},
		{"audit_and_self_confirmed_dead_cleanup", dropTargetLive, dropTargetDead, true},
		{"audit_and_self_confirmed_absent_cleanup", dropTargetLive, dropTargetAbsent, true},
		{"both_samples_confirm_themselves", dropTargetDead, dropTargetAbsent, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			held := relationRow(7, "3/19", droppedOID, "AccessExclusiveLock", true)
			held.DropTargetState = row.first
			cleared := relationRow(7, "3/0", droppedOID, "AccessExclusiveLock", true)
			cleared.DropTargetState = row.cleanup
			first := syntheticPoll(0, 1, open(7, "3/19"), held, relationRow(7, "3/19", thingsOID, "AccessShareLock", true))
			tail := syntheticPoll(600, 601, cleared, relationRow(7, "3/0", thingsOID, "AccessShareLock", true))
			first.Backends = []backendState{{PID: 7, XactStart: atPointer(-10)}}
			tail.Backends = first.Backends
			identities := transactionIdentities{}
			identities.read(first)
			aliases := identities.read(tail)
			if len(aliases) != 1 || aliases[1] != (transactionKey{7, "3/19"}) {
				t.Fatalf("drop-target cleanup was aliased or ordinary cleanup lost its identity: %+v", aliases)
			}
			var audit []auditRow
			if row.audit {
				audit = []auditRow{{At: at(5), PID: 7, Transaction: "3/19", Relation: droppedOID,
					Mode: "AccessExclusiveLock", Granted: true, LockType: dropHoldAudit}}
			}
			reduced := reduceTimeline([]observation{first, tail, syntheticPoll(610, 611)}, audit, "")
			if len(reduced) != 2 {
				t.Fatalf("want the identified transaction and a raw drop-target cleanup track: %+v", reduced)
			}
			named := nameTransactions("cleanup drop", reduced, cat, nil, nil, droppedOID)
			if len(named) != 2 {
				t.Fatalf("named drop evidence lost a track: %+v", named)
			}
			confirmed := row.audit || row.first == dropTargetDead || row.first == dropTargetAbsent
			cleanupConfirmed := row.cleanup == dropTargetDead || row.cleanup == dropTargetAbsent
			for _, want := range []struct {
				tx        string
				grantBy   float64
				confirmed bool
				locks     int
			}{
				{"3/19", 1, confirmed, 2},
				{"3/0", 601, cleanupConfirmed, 1},
			} {
				tx := transactionOf(t, reduced, want.tx)
				lock := lockOf(t, reduced, want.tx, droppedOID, "AccessExclusiveLock")
				if tx.Committed || !tx.EndObserved || !tx.End.Equal(at(611)) || !lock.Granted ||
					lock.DropHoldConfirmed != want.confirmed || !lock.GrantAfter.Equal(at(-10)) ||
					!lock.GrantBy.Equal(at(want.grantBy)) || lock.Hold != 621*time.Millisecond {
					t.Errorf("cleanup changed transaction %s's drop confirmation or physical hold: transaction %+v, lock %+v", want.tx, tx, lock)
				}
				relation, object := "things", "dropped_idx"
				if want.confirmed {
					relation, object = "dropped_idx", ""
				}
				var locks []observedLock
				for _, n := range named {
					if n.Transaction == want.tx {
						locks = n.Locks
					}
				}
				if len(locks) != want.locks {
					t.Fatalf("transaction %s has %+v, want %d named locks", want.tx, locks, want.locks)
				}
				var got observedLock
				for _, namedLock := range locks {
					if namedLock.Mode == "AccessExclusiveLock" {
						got = namedLock
					}
				}
				expected := observedLock{Relation: relation, Object: object, Mode: lock.Mode, Granted: lock.Granted,
					WaitStart: lock.WaitStart, WaitSeenEnd: lock.WaitSeenEnd,
					GrantAfter: lock.GrantAfter, GrantBy: lock.GrantBy, Hold: lock.Hold, Source: lock.Source}
				if got != expected {
					t.Errorf("transaction %s's named drop lock = %+v, want %+v", want.tx, got, expected)
				}
			}
			j := judgementOf(nil, nil)
			j.Statements = []pgmigrate.StatementLock{statementOf("drop index concurrently if exists dropped_idx", "things", "ShareUpdateExclusiveLock", pgmigrate.IndexBuildLockTimeout)}
			j.List = everyPageList{"things": {Relation: "things", Source: "test"}}
			j.Transactions = named
			report := judge(j)
			local := confirmed && cleanupConfirmed
			if report.EveryPageList.passed() != local || report.HoldTimer.passed() != local ||
				report.WriteBound.passed() != local {
				t.Errorf("cleared evidence bypassed a table verdict: %+v", report)
			}
			if tail.Locks[0].Transaction != "3/0" || tail.Locks[1].Transaction != "3/0" {
				t.Error("drop identity correlation rewrote the raw observations")
			}
		})
	}
}

// At commit PostgreSQL clears a backend's local transaction id (ProcArrayEndTransaction) before
// LockReleaseAll releases its locks and calls VirtualXactLockTableCleanup, so one pg_locks read
// can show a concurrent drop's last transaction with every row's virtualtransaction at <slot>/0
// while its own granted virtualxid ExclusiveLock's target still names it. The fixed input is such
// a read of a drop of messages_body, an index of the every-page table messages: that target alone
// names the transaction the drop audit recorded, so the hold it confirms stays on the index. The
// negative controls keep the read's rows on their raw cleared track, where the hold stays on
// messages: a target missing, in another slot, of another mode, waiting or cleared; two targets,
// or a non-cleared row of another transaction, on the backend; and a drop audit of another
// transaction.
func TestClearedDropTransactionResolvesFromVirtualXIDLockTag(t *testing.T) {
	t.Parallel()
	const (
		pid                 = int32(766)
		messagesOID         = uint32(16410)
		messagesBodyOID     = uint32(22835)
		schemaMigrationsOID = uint32(16389)
	)
	cat := catalog{byOID: map[uint32]relationInfo{
		messagesOID:         {OID: messagesOID, Name: "messages", Kind: "r"},
		messagesBodyOID:     {OID: messagesBodyOID, Name: "messages_body", Kind: "i", Parent: messagesOID},
		schemaMigrationsOID: {OID: schemaMigrationsOID, Name: versionTable, Kind: "r"},
	}}
	clock := func(nanosecond int) time.Time { return time.Date(2026, 12, 11, 16, 51, 37, nanosecond, time.UTC) }
	xactStart := clock(660457000)
	commitStart := clock(670000000)
	// fixture is the drop's last transaction read once in commit cleanup, the read after it, which
	// no longer sees the backend, and the audit rows: the drop audit's record of that transaction's
	// hold and the version commit of the runner's next transaction.
	fixture := func() ([]observation, []auditRow) {
		dropped := relationRow(pid, "766/0", messagesBodyOID, "AccessExclusiveLock", true)
		dropped.DropTargetState = dropTargetLive
		poll0 := observation{Start: clock(660000000), End: clock(666680000),
			Backends: []backendState{{PID: pid, XactStart: &xactStart}},
			Locks: []lockRow{
				{PID: pid, Transaction: "766/0", VirtualXID: "766/23", LockType: "virtualxid", Mode: "ExclusiveLock", Granted: true},
				relationRow(pid, "766/0", messagesOID, "ShareUpdateExclusiveLock", true),
				dropped,
			}}
		poll1 := observation{Start: clock(676000000), End: clock(676985000)}
		audit := []auditRow{
			{At: clock(663000000), PID: pid, Transaction: "766/23", Relation: messagesBodyOID,
				Mode: "AccessExclusiveLock", Granted: true, LockType: dropHoldAudit, Object: "public.messages_body"},
			{At: clock(672000000), PID: pid, Transaction: "766/28", XactStart: &commitStart, Version: 20261211165137,
				Relation: schemaMigrationsOID, Mode: "RowExclusiveLock", Granted: true, LockType: "relation"},
		}
		return []observation{poll0, poll1}, audit
	}
	judged := func(polls []observation, audit []auditRow) ([]reducedTransaction, []observedTransaction, report) {
		reduced := reduceTimeline(polls, audit, "")
		named := nameTransactions("concurrent_index_drop", reduced, cat, nil, nil, messagesBodyOID)
		return reduced, named, judge(judgement{
			Migration: "concurrent_index_drop.up.sql",
			Statements: []pgmigrate.StatementLock{statementOf("drop index concurrently if exists messages_body",
				"messages", "ShareUpdateExclusiveLock", pgmigrate.IndexBuildLockTimeout)},
			RunnerTimeout: pgmigrate.LockTimeout,
			Kept:          map[string]bool{"messages": true},
			List:          everyPageList{"messages": {Relation: "messages", Source: "test"}},
			Transactions:  named,
		})
	}
	everyVerdictPassed := func(t *testing.T, r report) {
		t.Helper()
		for _, v := range r.verdicts() {
			if !v.Verdict.passed() {
				t.Errorf("%s failed: %+v", v.Rule, *v.Verdict)
			}
		}
	}
	confirmedOnTheIndex := func(t *testing.T, reduced []reducedTransaction, named []observedTransaction, end time.Time) {
		t.Helper()
		tx := transactionOf(t, reduced, "766/23")
		hold := lockOf(t, reduced, "766/23", messagesBodyOID, "AccessExclusiveLock")
		if tx.Committed || !tx.EndObserved || !tx.End.Equal(end) || !hold.Granted || !hold.DropHoldConfirmed ||
			!hold.GrantAfter.Equal(xactStart) || hold.Hold != end.Sub(xactStart) {
			t.Errorf("the drop's last transaction %+v holds %+v; want its audited hold confirmed, from its start to the read that no longer saw it", tx, hold)
		}
		if slices.ContainsFunc(reduced, func(r reducedTransaction) bool { return clearedTransaction(r.Transaction) }) {
			t.Errorf("a cleared track survived the virtualxid lock target: %+v", reduced)
		}
		var got []observedLock
		for _, n := range named {
			if n.Transaction == "766/23" {
				got = append(got, n.Locks...)
			}
		}
		if !slices.ContainsFunc(got, func(l observedLock) bool {
			return l.Relation == "messages_body" && l.Object == "" && l.Mode == "AccessExclusiveLock" && l.Granted
		}) || slices.ContainsFunc(got, func(l observedLock) bool {
			return l.Relation == "messages" && l.Mode == "AccessExclusiveLock"
		}) {
			t.Errorf("the drop's named locks %+v; want its confirmed ACCESS EXCLUSIVE on messages_body, none on messages", got)
		}
	}

	t.Run("virtualxid_target_confirms_cleared_drop", func(t *testing.T) {
		t.Parallel()
		polls, audit := fixture()
		if got, want := polls[0].transactionIDs(), []string{"766/23", "766/23", "766/23"}; !slices.Equal(got, want) {
			t.Errorf("transactionIDs() = %q, want %q", got, want)
		}
		if aliases := (transactionIdentities{}).read(polls[0]); len(aliases) != 0 {
			t.Errorf("rows the same read identifies were aliased: %+v", aliases)
		}
		reduced, named, r := judged(polls, audit)
		confirmedOnTheIndex(t, reduced, named, polls[1].End)
		everyVerdictPassed(t, r)
		for i, row := range polls[0].Locks {
			if row.Transaction != "766/0" {
				t.Errorf("row %d's raw transaction was rewritten to %q", i, row.Transaction)
			}
		}
	})

	t.Run("mixed_fastpath_and_main_table_rows", func(t *testing.T) {
		t.Parallel()
		polls, audit := fixture()
		polls[0].Locks[0].Transaction = "766/23"
		reduced, named, r := judged(polls, audit)
		confirmedOnTheIndex(t, reduced, named, polls[1].End)
		everyVerdictPassed(t, r)
		if polls[0].Locks[1].Transaction != "766/0" || polls[0].Locks[2].Transaction != "766/0" {
			t.Errorf("the mixed read's cleared rows were rewritten: %+v", polls[0].Locks)
		}
	})

	for _, row := range []struct {
		name string
		edit func(polls []observation, audit []auditRow)
	}{
		{"missing_virtualxid", func(polls []observation, _ []auditRow) { polls[0].Locks[0].VirtualXID = "" }},
		{"slot_mismatch", func(polls []observation, _ []auditRow) { polls[0].Locks[0].VirtualXID = "767/23" }},
		{"share_lock_virtualxid", func(polls []observation, _ []auditRow) { polls[0].Locks[0].Mode = "ShareLock" }},
		{"waiting_virtualxid", func(polls []observation, _ []auditRow) { polls[0].Locks[0].Granted = false }},
		{"cleared_virtualxid", func(polls []observation, _ []auditRow) { polls[0].Locks[0].VirtualXID = "766/0" }},
		{"conflicting_virtualxids", func(polls []observation, _ []auditRow) {
			polls[0].Locks = append(polls[0].Locks, lockRow{PID: pid, Transaction: "766/0", VirtualXID: "766/24",
				LockType: "virtualxid", Mode: "ExclusiveLock", Granted: true})
		}},
		{"conflicting_non_cleared_transaction", func(polls []observation, _ []auditRow) {
			polls[0].Locks = append(polls[0].Locks, relationRow(pid, "766/24", messagesOID, "AccessShareLock", true))
		}},
		{"audit_names_other_transaction", func(_ []observation, audit []auditRow) { audit[0].Transaction = "766/24" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			polls, audit := fixture()
			row.edit(polls, audit)
			reduced, _, r := judged(polls, audit)
			for _, v := range []ruleVerdict{{ruleEveryPageList, &r.EveryPageList}, {ruleWriteBound, &r.WriteBound}} {
				if v.Verdict.passed() || !slices.ContainsFunc(v.Verdict.Failures, func(d diagnostic) bool {
					return d.Relation == "messages" && d.Mode == "ACCESS EXCLUSIVE"
				}) {
					t.Errorf("%s = %+v; want it failed for ACCESS EXCLUSIVE on messages: %+v", v.Rule, *v.Verdict, reduced)
				}
			}
			if row.name != "audit_names_other_transaction" {
				if hold := lockOf(t, reduced, "766/0", messagesBodyOID, "AccessExclusiveLock"); hold.DropHoldConfirmed {
					t.Errorf("the raw cleared track's live reading confirmed its own hold: %+v", hold)
				}
			}
		})
	}

	t.Run("reduce_timeline_follows_virtualxid_target_to_end", func(t *testing.T) {
		t.Parallel()
		// The commit audit alone records this transaction's lock; the read after it still sees the
		// transaction through its virtualxid lock target, so the transaction ends with the next read.
		audit := []auditRow{{At: at(5), PID: pid, Transaction: "766/23", XactStart: atPointer(2), Version: 1,
			Relation: messagesOID, Mode: "ShareUpdateExclusiveLock", Granted: true, LockType: "relation"}}
		polls := []observation{
			syntheticPoll(0, 1),
			syntheticPoll(10, 11, lockRow{PID: pid, Transaction: "766/0", VirtualXID: "766/23",
				LockType: "virtualxid", Mode: "ExclusiveLock", Granted: true}),
			syntheticPoll(20, 21),
		}
		reduced := reduceTimeline(polls, audit, "")
		tx := transactionOf(t, reduced, "766/23")
		lock := lockOf(t, reduced, "766/23", messagesOID, "ShareUpdateExclusiveLock")
		if len(reduced) != 1 || !tx.Committed || !tx.EndObserved || !tx.End.Equal(at(21)) ||
			lock.Source != "commit audit" || !lock.GrantAfter.Equal(at(2)) || lock.Hold != 19*time.Millisecond {
			t.Errorf("transaction %+v, lock %+v; want one committed transaction that ends with the read at 21 ms, after the read that still saw it, its audited lock held 19 ms: %+v", tx, lock, reduced)
		}
	})

	t.Run("decode_observation_reads_virtualxid_and_null", func(t *testing.T) {
		t.Parallel()
		locks := `[{"pid":766,"transaction":"766/0","virtualxid":"766/23","locktype":"virtualxid","relation":null,"mode":"ExclusiveLock","granted":true,"waitstart":null},
			{"pid":766,"transaction":"766/0","virtualxid":null,"locktype":"relation","relation":22835,"mode":"AccessExclusiveLock","granted":true,"waitstart":null,"drop_target_state":"live"}]`
		o, err := decodeObservation(at(0), at(1), []byte(`[]`), []byte(locks), []byte(`[]`))
		if err != nil {
			t.Fatal(err)
		}
		if len(o.Locks) != 2 || o.Locks[0].VirtualXID != "766/23" || o.Locks[1].VirtualXID != "" {
			t.Errorf("decoded %+v; want the virtualxid row's target 766/23 and none on the relation row", o.Locks)
		}
		sql := observerSQL("app", []int32{99}, messagesBodyOID)
		if !strings.Contains(sql, "with locks as materialized") || !strings.Contains(sql, "'virtualxid', l.virtualxid") ||
			strings.Count(sql, "pg_locks") != 1 {
			t.Errorf("the observer statement does not read pg_locks once, materialized, with each virtualxid lock's target:\n%s", sql)
		}
	})
}
