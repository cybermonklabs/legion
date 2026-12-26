package main

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const boundedOtherOID = uint32(thingsOID + 1)

func boundedCollector(t *testing.T, child string) (*ownershipCollector, identityCensus) {
	t.Helper()
	file, _ := evidenceLedger(t)
	record := evidenceRecord(1, 1, evidenceIdentity(7, at(-1).UnixMicro()))
	record.Child = child
	appendEvidenceRecord(t, file, record)
	return newOwnershipCollector(newOwnershipReader(file, "run", child), "run", child), evidenceCensus(record.Identity)
}

func startedInside(start float64, rows ...lockRow) observation {
	raw := evidenceObservation(start, 7, "3/19", append([]lockRow{open(7, "3/19")}, rows...)...)
	raw.Backends[0].XactStart = atPointer(start + 0.5)
	return raw
}

func stillRunning(start float64, rows ...lockRow) observation {
	raw := evidenceObservation(start, 7, "3/19", append([]lockRow{open(7, "3/19")}, rows...)...)
	raw.Backends[0].XactStart = atPointer(10.5)
	return raw
}

func virtualXIDWait(waitStart *time.Time) lockRow {
	return lockRow{PID: 7, Transaction: "3/19", VirtualXID: "5/2", LockType: "virtualxid", Mode: "ShareLock", WaitStart: waitStart}
}

func boundedReads(t *testing.T, collector *ownershipCollector, census identityCensus, raws ...observation) []qualifiedRead {
	t.Helper()
	reads := make([]qualifiedRead, len(raws))
	for i, raw := range raws {
		reads[i] = evidenceRead(t, collector, census, census, raw)
	}
	return reads
}

func boundedAudit(relation uint32, mode string) auditRow {
	row := transactionAdmissionAudit(10.5, relation, mode)
	row.BackendStartMicros = at(-1).UnixMicro()
	return row
}

func TestBoundedObligationSettlesAShortStrongLockAndWait(t *testing.T) {
	for _, granted := range []bool{true, false} {
		t.Run(map[bool]string{true: "lock", false: "wait"}[granted], func(t *testing.T) {
			collector, census := boundedCollector(t, "child")
			row := relationRow(7, "3/19", thingsOID, "ShareLock", granted)
			if !granted {
				row.WaitStart = atPointer(10.7)
			}
			w := watched{reads: boundedReads(t, collector, census, evidenceObservation(0, 7, ""), startedInside(10, row), evidenceObservation(20, 7, ""))}
			w.settleObligations(collector, releaseAtExit)
			if unresolved := collector.unresolvedObligations(); len(unresolved) != 0 || len(w.obligations) != 1 || w.obligations[0].Settlement == nil {
				t.Fatalf("obligations %+v left %v; want the one obligation settled", w.obligations, unresolved)
			}
			bounds := w.obligations[0].Settlement
			if !bounds.Lower.Equal(at(0)) || bounds.LowerReadID != 1 || !bounds.FirstEnd.Equal(at(11)) || !bounds.Upper.Equal(at(21)) || bounds.UpperReadID != 3 {
				t.Errorf("bounds %+v; want from the read at 0 ms, first seen by 11 ms, to the read ending at 21 ms", bounds)
			}
			withheld := w.reads[1]
			if len(collector.obligations) != 1 || len(withheld.applyingRows()) != 0 || len(collector.starts) != 0 || !w.waitAt.IsZero() ||
				stateForTransaction(withheld, w.obligations[0].Key.transaction).reason != reasonTransactionAfterReadStart {
				t.Error("settlement admitted the withheld read or erased its obligation")
			}
			if len(w.notes) != 1 || !strings.Contains(w.notes[0], "transaction 3/19") || !strings.Contains(w.notes[0], "reads [2]") || !strings.Contains(w.notes[0], "[12:00:00.000000, 12:00:00.021000]") {
				t.Errorf("notes %q; want the withheld action's transaction, read and bounds", w.notes)
			}

			reduced := reduceTimeline(w.reads, nil, "", w.obligations...)
			if len(reduced) != 1 || reduced[0].XactStart != nil || reduced[0].Committed || !reduced[0].EndObserved || !slices.Equal(reduced[0].UnresolvedReads, []int{2}) {
				t.Fatalf("reduced %+v; want one uncommitted transaction that keeps its unresolved read and takes no withheld start", reduced)
			}
			j := judgementOf(reduced, nil)
			lock := j.Transactions[0].Locks[0]
			if granted && (!lock.Granted || lock.Unresolved || !lock.GrantAfter.Equal(at(0)) || !lock.GrantBy.Equal(at(11)) || lock.Hold != 21*time.Millisecond) {
				t.Errorf("judged lock %+v; want it granted within [0, 11] ms and held for at most 21 ms", lock)
			}
			if !granted && (lock.Granted || lock.Hold != 0 || lock.WaitStart == nil || !lock.WaitStart.Equal(at(10.7)) || lock.WaitSeenEnd == nil || !lock.WaitSeenEnd.Equal(at(21))) {
				t.Errorf("judged wait %+v; want the server's waitstart, seen ending by 21 ms", lock)
			}
			if r := judge(j); !r.HoldTimer.passed() || !r.OneTable.passed() {
				t.Errorf("a short settled lock failed a rule: %+v", r)
			}
		})
	}
}

func TestBoundedObligationSettlesAWeakWaitWhileItsTransactionRuns(t *testing.T) {
	for _, ending := range []string{"gone", "granted"} {
		t.Run(ending, func(t *testing.T) {
			collector, census := boundedCollector(t, "child")
			after := stillRunning(20)
			if ending == "granted" {
				row := virtualXIDWait(nil)
				row.Granted = true
				after = stillRunning(20, row)
			}
			w := watched{reads: boundedReads(t, collector, census, evidenceObservation(0, 7, ""), startedInside(10, virtualXIDWait(atPointer(10.7))), after, stillRunning(700), evidenceObservation(800, 7, ""))}
			w.settleObligations(collector, releaseAtExit)
			if len(collector.unresolvedObligations()) != 0 || w.obligations[0].Settlement == nil || w.obligations[0].Settlement.TransactionEnded {
				t.Fatalf("a short virtualxid wait needed its transaction's end: %+v", w.obligations)
			}
			reduced := reduceTimeline(w.reads, nil, "", w.obligations...)
			lock := lockOf(t, reduced, "3/19", 0, "ShareLock")
			if len(reduced) != 1 || !reduced[0].End.Equal(at(801)) || lock.Granted || lock.WaitStart == nil || !lock.WaitStart.Equal(at(10.7)) || lock.WaitSeenEnd == nil || !lock.WaitSeenEnd.Equal(at(21)) {
				t.Errorf("reduced %+v; want the wait ending by 21 ms in the one transaction that ends by 801 ms", reduced)
			}
		})
	}
}

func TestBoundedObligationStrongWaitLastsThroughItsTransaction(t *testing.T) {
	for _, row := range []struct {
		name    string
		last    float64
		settled bool
	}{{"500ms", 499, true}, {"501ms", 500, false}} {
		t.Run(row.name, func(t *testing.T) {
			collector, census := boundedCollector(t, "child")
			w := watched{reads: boundedReads(t, collector, census, evidenceObservation(0, 7, ""), startedInside(10, waitingRow(7, "3/19", thingsOID, "ShareLock", 10.7)),
				stillRunning(20, relationRow(7, "3/19", thingsOID, "ShareLock", true)), evidenceObservation(row.last, 7, ""))}
			w.settleObligations(collector, releaseAtExit)
			if settled := w.obligations[0].Settlement != nil; settled != row.settled || (len(collector.unresolvedObligations()) == 0) != row.settled {
				t.Errorf("settled=%t with failures %v; want %t for a transaction seen ended %s after the lower bound", settled, collector.unresolvedObligations(), row.settled, row.name)
			}
		})
	}
}

func TestBoundedObligationWithoutBothBoundsStaysAFailure(t *testing.T) {
	strong, weak := relationRow(7, "3/19", thingsOID, "ShareLock", true), virtualXIDWait(atPointer(10.7))
	for _, row := range []struct {
		name  string
		lock  lockRow
		reads func(*testing.T, *ownershipCollector, identityCensus, observation) []qualifiedRead
	}{
		{"strong_lock_never_seen_ended", strong, func(t *testing.T, collector *ownershipCollector, census identityCensus, raw observation) []qualifiedRead {
			return boundedReads(t, collector, census, evidenceObservation(0, 7, ""), raw)
		}},
		{"weak_wait_never_seen_ended", weak, func(t *testing.T, collector *ownershipCollector, census identityCensus, raw observation) []qualifiedRead {
			return boundedReads(t, collector, census, evidenceObservation(0, 7, ""), raw)
		}},
		{"end_only_in_an_unresolved_read", strong, func(t *testing.T, collector *ownershipCollector, census identityCensus, raw observation) []qualifiedRead {
			return append(boundedReads(t, collector, census, evidenceObservation(0, 7, ""), raw), evidenceRead(t, collector, census, evidenceCensus(), evidenceObservation(20, 7, "")))
		}},
		{"end_before_the_lower_bound", strong, func(t *testing.T, collector *ownershipCollector, census identityCensus, raw observation) []qualifiedRead {
			return boundedReads(t, collector, census, evidenceObservation(0, 7, ""), raw, evidenceObservation(-20, 7, ""))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			collector, census := boundedCollector(t, "child")
			w := watched{reads: row.reads(t, collector, census, startedInside(10, row.lock))}
			w.settleObligations(collector, releaseAtExit)
			if len(collector.unresolvedObligations()) != 1 || w.obligations[0].Settlement != nil || len(w.notes) != 0 {
				t.Errorf("an obligation without both bounds settled: %+v", w)
			}
		})
	}
	t.Run("backend_started_long_before", func(t *testing.T) {
		collector, incarnation := transactionAdmissionCollector(t)
		w := watched{reads: boundedReads(t, collector, evidenceCensus(incarnation.backendIdentity), startedInside(10, strong), evidenceObservation(20, 7, ""))}
		w.settleObligations(collector, releaseAtExit)
		if len(collector.unresolvedObligations()) != 1 || w.obligations[0].Settlement != nil {
			t.Errorf("an old backend's start bounded a short lock: %+v", w.obligations)
		}
	})
}

func TestBoundedObligationChecksEveryRecordedRead(t *testing.T) {
	strong := relationRow(7, "3/19", thingsOID, "ShareLock", true)
	for _, row := range []struct {
		name    string
		before  []observation
		faulty  observation
		oneEdge bool
		late    bool
		settled bool
	}{
		{name: "withheld_by_the_start_rule_alone", faulty: startedInside(10, strong), settled: true},
		{name: "missing_registration", faulty: startedInside(10, strong), late: true},
		{name: "one_edge_identity", faulty: startedInside(10, strong), oneEdge: true},
		{name: "ambiguous_transaction_id", faulty: startedInside(10, strong, relationRow(7, "3/20", boundedOtherOID, "AccessShareLock", true))},
		{name: "cleared_transaction_id", faulty: startedInside(10, strong, relationRow(7, "3/0", boundedOtherOID, "AccessShareLock", true))},
		{name: "contradictory_row", faulty: startedInside(10, strong, waitingRow(7, "3/19", thingsOID, "ShareLock", 10.7))},
		{name: "admitted_start_conflict", before: []observation{evidenceObservation(0, 7, "3/19", open(7, "3/19"))}, faulty: startedInside(10, strong)},
	} {
		t.Run(row.name, func(t *testing.T) {
			file, reader := evidenceLedger(t)
			identity := evidenceIdentity(7, at(-1).UnixMicro())
			publish := func() { appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity)) }
			if !row.late {
				publish()
			}
			collector, census := newOwnershipCollector(reader, "run", "child"), evidenceCensus(identity)
			reads := boundedReads(t, collector, census, row.before...)
			after := census
			if row.oneEdge {
				after = evidenceCensus()
			}
			censuses := []identityCensus{census, after}
			collector.censusForTest = func(context.Context, *pgx.Conn) (identityCensus, error) {
				next := censuses[0]
				censuses = censuses[1:]
				return next, nil
			}
			faulty, err := collector.read(t.Context(), nil, observerScope{}, nil, 0, func(context.Context, *pgx.Conn, observerScope, []int32, uint32) (observation, error) {
				if row.late {
					publish()
				}
				return row.faulty, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			w := watched{reads: append(append(reads, faulty), boundedReads(t, collector, census, startedInside(14, strong), evidenceObservation(20, 7, ""))...)}
			w.settleObligations(collector, releaseAtExit)
			i := slices.IndexFunc(w.obligations, func(record obligationRecord) bool { return record.Key.lock.relation == thingsOID && record.Key.granted })
			if i < 0 || len(w.obligations[i].Obligation.Reads) != 2 || w.obligations[i].Obligation.Reason != reasonTransactionAfterReadStart {
				t.Fatalf("obligations %+v; want the lock recorded in both withheld reads, the later one for the start rule", w.obligations)
			}
			if settled := w.obligations[i].Settlement != nil; settled != row.settled || (len(collector.unresolvedObligations()) == 0) != row.settled {
				t.Errorf("settled=%t with failures %v; want %t", settled, collector.unresolvedObligations(), row.settled)
			}
		})
	}
}

func TestBoundedObligationNeverSettlesContention(t *testing.T) {
	collector, census := boundedCollector(t, "child")
	reads := boundedReads(t, collector, census, evidenceObservation(0, 7, ""))
	censuses := []identityCensus{census, evidenceCensus()}
	collector.censusForTest = func(context.Context, *pgx.Conn) (identityCensus, error) {
		next := censuses[0]
		censuses = censuses[1:]
		return next, nil
	}
	collector.contentionForTest = func(context.Context, *pgx.Conn, observerScope, []int32, []uint32) ([]retryContention, error) {
		return []retryContention{{At: at(10), End: at(11), PID: 7, Transaction: "3/19", Holder: 11, Relation: thingsOID, LockType: "relation", Mode: "ShareLock"}}, nil
	}
	if _, err := collector.contention(t.Context(), nil, observerScope{}, nil, []uint32{11}); err != nil {
		t.Fatal(err)
	}
	w := watched{reads: append(reads, boundedReads(t, collector, census, evidenceObservation(20, 7, ""))...)}
	w.settleObligations(collector, releaseAtExit)
	if len(w.obligations) != 1 || !w.obligations[0].Key.contention || w.obligations[0].Settlement != nil || len(collector.unresolvedObligations()) != 1 {
		t.Errorf("bounds settled holder-induced contention: %+v", w.obligations)
	}
}

func TestBoundedObligationNeverProvesAHolderRelease(t *testing.T) {
	strong, weak := waitingRow(7, "3/19", thingsOID, "ShareLock", 10.7), virtualXIDWait(atPointer(10.7))
	for _, row := range []struct {
		name    string
		lock    lockRow
		waitAt  time.Time
		settled bool
	}{
		{"strong_wait_started_no_clock", strong, time.Time{}, false},
		{"weak_wait_started_no_clock", weak, time.Time{}, false},
		{"another_qualified_wait_started_the_clock", strong, at(5), true},
		{"granted_lock_has_no_wait", relationRow(7, "3/19", thingsOID, "ShareLock", true), time.Time{}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			collector, census := boundedCollector(t, "child")
			w := watched{waitAt: row.waitAt, reads: boundedReads(t, collector, census, evidenceObservation(0, 7, ""), startedInside(10, row.lock), evidenceObservation(20, 7, ""))}
			w.settleObligations(collector, releaseAfterWait)
			if settled := w.obligations[0].Settlement != nil; settled != row.settled || (len(collector.unresolvedObligations()) == 0) != row.settled || !w.waitAt.Equal(row.waitAt) {
				t.Errorf("settled=%t with failures %v and wait clock %s; want %t with the clock unchanged", settled, collector.unresolvedObligations(), clockText(w.waitAt), row.settled)
			}
		})
	}
}

func TestBoundedObligationIsStillJudged(t *testing.T) {
	cat := catalog{byOID: map[uint32]relationInfo{
		thingsOID:       {OID: thingsOID, Name: "things", Kind: "r"},
		boundedOtherOID: {OID: boundedOtherOID, Name: "others", Kind: "r"},
	}}
	cat.byName = map[string]relationInfo{"things": cat.byOID[thingsOID], "others": cat.byOID[boundedOtherOID]}
	judgeReduced := func(reduced []reducedTransaction) report {
		return judge(judgement{Catalog: cat, Kept: map[string]bool{"things": true, "others": true}, List: everyPageList{"things": {Relation: "things", Source: "test"}},
			Transactions: nameTransactions("synthetic", reduced, cat, nil, nil, 0)})
	}
	type lastRead func(*testing.T, *ownershipCollector, identityCensus) qualifiedRead
	settle := func(t *testing.T, mode string, end lastRead) watched {
		t.Helper()
		collector, census := boundedCollector(t, "child")
		reads := boundedReads(t, collector, census, startedInside(10, relationRow(7, "3/19", thingsOID, mode, true)))
		w := watched{reads: append(reads, end(t, collector, census))}
		w.settleObligations(collector, releaseAtExit)
		if len(collector.unresolvedObligations()) != 0 {
			t.Fatalf("the short lock did not settle: %+v", w.obligations)
		}
		return w
	}
	idle := func(t *testing.T, collector *ownershipCollector, census identityCensus) qualifiedRead {
		return evidenceRead(t, collector, census, census, evidenceObservation(20, 7, ""))
	}
	gone := func(t *testing.T, collector *ownershipCollector, _ identityCensus) qualifiedRead {
		return evidenceRead(t, collector, evidenceCensus(), evidenceCensus(), syntheticPoll(20, 21))
	}

	t.Run("access_exclusive_on_a_table_every_page_reads", func(t *testing.T) {
		w := settle(t, "AccessExclusiveLock", idle)
		if r := judgeReduced(reduceTimeline(w.reads, nil, "")); !r.EveryPageList.passed() {
			t.Fatalf("the unsettled read already failed the rule: %+v", r.EveryPageList)
		}
		if r := judgeReduced(reduceTimeline(w.reads, nil, "", w.obligations...)); r.EveryPageList.passed() {
			t.Error("a settled ACCESS EXCLUSIVE on a table every page reads passed")
		}
	})
	for _, row := range []struct {
		name string
		end  lastRead
	}{{"backend_idle", idle}, {"backend_gone", gone}} {
		t.Run("audited_lock_on_a_second_table_"+row.name, func(t *testing.T) {
			w := settle(t, "ShareLock", row.end)
			audit := []auditRow{boundedAudit(boundedOtherOID, "ShareLock")}
			if r := judgeReduced(reduceTimeline(w.reads, audit, "")); !r.OneTable.passed() {
				t.Fatalf("the audited lock alone failed the rule: %+v", r.OneTable)
			}
			reduced := reduceTimeline(w.reads, audit, "", w.obligations...)
			if len(reduced) != 1 || !reduced[0].Committed || reduced[0].Incarnation.Child != "child" || len(reduced[0].Locks) != 2 {
				t.Fatalf("reduced %+v; want both locks in the one committed transaction", reduced)
			}
			if r := judgeReduced(reduced); r.OneTable.passed() {
				t.Error("one transaction's settled and audited locks on two tables passed")
			}
		})
	}
	t.Run("static_writer_bound_and_failed_probe", func(t *testing.T) {
		w := settle(t, "ShareLock", idle)
		j := judgementOf(reduceTimeline(w.reads, nil, "", w.obligations...), []probeResult{{Run: "synthetic", Relation: "things", Kind: holdRead, Trigger: "queued", Err: "the probe failed"}})
		j.Statements[0] = statementOf("lock table things in share mode", "things", "ShareLock", 2*time.Second)
		if r := judge(j); r.WriteBound.passed() || r.ReadProbe.passed() || !r.HoldTimer.passed() {
			t.Errorf("a settled lock waived its statement's own bound or a real probe's failure: %+v", r)
		}
	})
}

func TestBoundedObligationMergeKeepsEstablishedBounds(t *testing.T) {
	granted, waiting := relationRow(7, "3/19", thingsOID, "ShareLock", true), waitingRow(7, "3/19", thingsOID, "ShareLock", 10.7)
	overlapping := evidenceObservation(14, 7, "")
	overlapping.End = at(16)
	for _, row := range []struct {
		name                 string
		withheld             lockRow
		later                []observation
		audit                []auditRow
		relation             uint32
		after, by, hold, end float64
		waited               bool
	}{
		{name: "audited_lock_on_another_relation", withheld: granted, later: []observation{overlapping, evidenceObservation(20, 7, "")},
			audit: []auditRow{boundedAudit(boundedOtherOID, "ShareLock")}, relation: boundedOtherOID, after: 10.5, by: 15, hold: 10.5, end: 21},
		{name: "audited_grant_seen_earlier", withheld: granted, later: []observation{evidenceObservation(20, 7, "")},
			audit: []auditRow{boundedAudit(thingsOID, "ShareLock")}, relation: thingsOID, after: 0, by: 11, hold: 21, end: 21},
		{name: "wait_then_audited_grant", withheld: waiting, later: []observation{evidenceObservation(20, 7, "")},
			audit: []auditRow{boundedAudit(thingsOID, "ShareLock")}, relation: thingsOID, after: 10.5, by: 15, hold: 10.5, end: 21, waited: true},
		{name: "wait_then_sampled_grant", withheld: waiting, later: []observation{stillRunning(20, granted), evidenceObservation(30, 7, "")},
			relation: thingsOID, after: 10.5, by: 21, hold: 20.5, end: 31, waited: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			collector, census := boundedCollector(t, "child")
			w := watched{reads: boundedReads(t, collector, census, append([]observation{evidenceObservation(0, 7, ""), startedInside(10, row.withheld)}, row.later...)...)}
			w.settleObligations(collector, releaseAtExit)
			if len(collector.unresolvedObligations()) != 0 {
				t.Fatalf("the short obligation did not settle: %+v", w.obligations)
			}
			before := lockOf(t, reduceTimeline(w.reads, row.audit, ""), "3/19", row.relation, "ShareLock")
			reduced := reduceTimeline(w.reads, row.audit, "", w.obligations...)
			lock := lockOf(t, reduced, "3/19", row.relation, "ShareLock")
			if len(reduced) != 1 || !reduced[0].End.Equal(at(row.end)) || !lock.Granted || lock.Unresolved || !lock.GrantAfter.Equal(at(row.after)) || !lock.GrantBy.Equal(at(row.by)) ||
				lock.Hold != at(row.hold).Sub(at(0)) || (lock.WaitStart != nil && lock.WaitStart.Equal(at(10.7))) != row.waited {
				t.Errorf("reduced %+v; want one grant within [%v, %v] ms held %v ms to %v ms", reduced, row.after, row.by, row.hold, row.end)
			}
			if lock.GrantAfter.After(before.GrantAfter) || lock.Hold < before.Hold {
				t.Errorf("settlement shortened the established lock %+v to %+v", before, lock)
			}
		})
	}
}

func TestBoundedObligationSettlesARestartChildsLastDrop(t *testing.T) {
	var result runResult
	for _, child := range []string{"first", "restart"} {
		collector, census := boundedCollector(t, child)
		w := watched{reads: boundedReads(t, collector, census, startedInside(10, relationRow(7, "3/19", boundedOtherOID, "AccessExclusiveLock", true)), evidenceObservation(20, 7, ""))}
		w.settleObligations(collector, runOptions{}.Policy)
		if len(collector.unresolvedObligations()) != 0 || w.obligations[0].Settlement.LowerReadID != 0 || !w.obligations[0].Settlement.Lower.Equal(at(-1)) {
			t.Fatalf("the %s child's drop did not settle from its backend's start: %+v", child, w.obligations)
		}
		result.Reads = append(result.Reads, w.reads...)
		result.Obligations = append(result.Obligations, w.obligations...)
		result.Notes = append(result.Notes, w.notes...)
	}
	reduced := reduceTimeline(result.Reads, nil, "", result.Obligations...)
	if len(reduced) != 2 || reduced[0].Incarnation.Child != "first" || reduced[1].Incarnation.Child != "restart" ||
		reduced[0].Locks[0].Hold != 22*time.Millisecond || reduced[1].Locks[0].Hold != 22*time.Millisecond {
		t.Fatalf("reduced %+v; want each child's own drop held for at most 22 ms", reduced)
	}
	result.Options = runOptions{Kind: "retry proof", ExpectRetries: true}
	result.Transactions = nameTransactions("retry proof", reduced, catalog{}, nil, nil, 0)
	g := &judging{}
	g.record(result)
	if len(g.facts.Transactions) != 0 || !slices.Contains(g.facts.Evidence, result.Notes[0]) || !slices.Contains(g.facts.Evidence, result.Notes[1]) {
		t.Errorf("a retry proof judged its settled locks or lost their notes: %+v", g.facts)
	}
}

func TestBoundedObligationNeedsADropAuditForIndexLocality(t *testing.T) {
	collector, census := boundedCollector(t, "child")
	marked := relationRow(7, "3/19", boundedOtherOID, "AccessExclusiveLock", true)
	marked.DropTargetState = dropTargetDead
	w := watched{reads: boundedReads(t, collector, census, startedInside(10, marked), evidenceObservation(20, 7, ""))}
	w.settleObligations(collector, releaseAtExit)
	if len(collector.unresolvedObligations()) != 0 {
		t.Fatalf("the short drop did not settle: %+v", w.obligations)
	}
	matching := boundedAudit(boundedOtherOID, "AccessExclusiveLock")
	matching.LockType, matching.XactStart, matching.Version = dropHoldAudit, nil, 0
	for _, row := range []struct {
		name  string
		edit  func(*auditRow)
		local bool
	}{
		{"matching", func(*auditRow) {}, true},
		{"another_backend", func(audit *auditRow) { audit.BackendStartMicros++ }, false},
		{"another_transaction", func(audit *auditRow) { audit.Transaction = "3/20" }, false},
		{"another_relation", func(audit *auditRow) { audit.Relation = thingsOID }, false},
		{"not_granted", func(audit *auditRow) { audit.Granted = false }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			audit := matching
			row.edit(&audit)
			if lock := lockOf(t, reduceTimeline(w.reads, []auditRow{audit}, "", w.obligations...), "3/19", boundedOtherOID, "AccessExclusiveLock"); lock.DropHoldConfirmed != row.local {
				t.Errorf("index locality=%t; want %t", lock.DropHoldConfirmed, row.local)
			}
		})
	}
	t.Run("withheld_marker_alone", func(t *testing.T) {
		if lock := lockOf(t, reduceTimeline(w.reads, nil, "", w.obligations...), "3/19", boundedOtherOID, "AccessExclusiveLock"); lock.DropHoldConfirmed {
			t.Error("a withheld read's dead marker made the lock local to its index")
		}
	})
}

func TestBoundedObligationCaptureKeepsTheObligationAndItsSettlement(t *testing.T) {
	collector, census := boundedCollector(t, "child")
	w := watched{reads: boundedReads(t, collector, census, evidenceObservation(0, 7, ""), startedInside(10, relationRow(7, "3/19", thingsOID, "ShareLock", true)), evidenceObservation(20, 7, ""),
		startedInside(30, relationRow(7, "3/19", boundedOtherOID, "ShareLock", true), waitingRow(7, "3/19", boundedOtherOID, "ShareLock", 30.7)))}
	w.settleObligations(collector, releaseAtExit)
	ledger, _ := evidenceLedger(t)
	directory := t.TempDir()
	t.Setenv("TEST_UNDECLARED_OUTPUTS_DIR", directory)
	c := &checker{scratch: directory, server: &server{prefix: "bounded"}}
	path, err := c.captureOwnership("database", &child{ledger: ledger, run: childRun{Label: "run", Application: "child"}}, w)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var captured struct {
		Reads []struct {
			Rows []struct {
				State evidenceState `json:"state"`
			} `json:"rows"`
		} `json:"reads"`
		Obligations []struct {
			Incarnation incarnationKey `json:"incarnation"`
			Transaction string         `json:"transaction"`
			Relation    uint32         `json:"relation"`
			Granted     bool           `json:"granted"`
			Reads       []struct {
				ReadID          int    `json:"read_id"`
				Condition       string `json:"condition"`
				HiddenCondition string `json:"hidden_condition"`
			} `json:"reads"`
			Settlement *obligationBounds `json:"settlement"`
		} `json:"obligations"`
	}
	if err := json.Unmarshal(data, &captured); err != nil {
		t.Fatal(err)
	}
	if len(captured.Reads) != 4 || captured.Reads[1].Rows[1].State != unresolved || len(captured.Obligations) != 3 {
		t.Fatalf("captured %s; want the withheld row unresolved and all three obligations", data)
	}
	settled, refused := captured.Obligations[0], captured.Obligations[1:]
	if settled.Incarnation.Child != "child" || settled.Transaction != "3/19" || settled.Relation != thingsOID || !settled.Granted || len(settled.Reads) != 1 || settled.Reads[0].ReadID != 2 ||
		settled.Reads[0].Condition != "activity transaction starts after observation start" || settled.Reads[0].HiddenCondition != "" ||
		settled.Settlement == nil || !settled.Settlement.Lower.Equal(at(0)) || !settled.Settlement.Upper.Equal(at(21)) {
		t.Errorf("captured settled obligation %+v; want its original read and its bounds from 0 to 21 ms", settled)
	}
	for _, obligation := range refused {
		if obligation.Relation != boundedOtherOID || obligation.Settlement != nil || obligation.Reads[0].HiddenCondition != "ambiguous transaction identity" {
			t.Errorf("captured refused obligation %+v; want its hidden condition and no settlement", obligation)
		}
	}
}

func TestBoundedObligationReplaysTheRetainedConcurrentDrop(t *testing.T) {
	const run, child = "discovery", "dispatch_migration_locks_lfiauplzge4v_a4"
	const connected = `{"version":1,"sequence":1,"run":"discovery","child":"dispatch_migration_locks_lfiauplzge4v_a4","connection":1,"identity":{"server_start_microseconds":1798312628186655,"database_oid":17541,"pid":42407,"backend_start_microseconds":1798312637518727},"kind":"connected","purpose":1,"query_started":"2026-12-26T19:17:17.529904Z","query_ended":"2026-12-26T19:17:17.530087Z","raw_identity":"[\"1798312628186655\",\"17541\",\"42407\",\"1798312637518727\",\"1798312637529904\",\"1798312637530087\"]"}`
	const retained = `[{"read_id":7,"raw":{"start":"2026-12-26T19:17:17.543869Z","end":"2026-12-26T19:17:17.545173Z","backends":[{"pid":42407,"xact_start":"2026-12-26T19:17:17.536992Z","query_start":"2026-12-26T19:17:17.540728Z","query":"select column_name::text, data_type::text from information_schema.columns\n\t\twhere table_schema = current_schema() and table_name = $1","state":"active"}],"locks":[{"pid":42407,"transaction":"367/6","virtualxid":"367/6","locktype":"virtualxid","relation":0,"mode":"ExclusiveLock","granted":true,"waitstart":null,"drop_target_state":""}],"waiting_probes":[]},"raw_client":"2026-12-26T19:17:17.547050034Z","before":{"Start":"2026-12-26T19:17:17.541595Z","End":"2026-12-26T19:17:17.542132Z","Issued":"2026-12-26T19:17:17.541560757Z","Client":"2026-12-26T19:17:17.543285653Z","ServerStartMicros":1798312628186655,"DatabaseOID":17541,"Backends":[{"server_start_microseconds":1798312628186655,"database_oid":17541,"pid":42340,"backend_start_microseconds":1798312637363272},{"server_start_microseconds":1798312628186655,"database_oid":17541,"pid":42364,"backend_start_microseconds":1798312637429565},{"server_start_microseconds":1798312628186655,"database_oid":17541,"pid":42407,"backend_start_microseconds":1798312637518727}]},"after":{"Start":"2026-12-26T19:17:17.547097Z","End":"2026-12-26T19:17:17.547603Z","Issued":"2026-12-26T19:17:17.547050685Z","Client":"2026-12-26T19:17:17.547667836Z","ServerStartMicros":1798312628186655,"DatabaseOID":17541,"Backends":[{"server_start_microseconds":1798312628186655,"database_oid":17541,"pid":42340,"backend_start_microseconds":1798312637363272},{"server_start_microseconds":1798312628186655,"database_oid":17541,"pid":42364,"backend_start_microseconds":1798312637429565},{"server_start_microseconds":1798312628186655,"database_oid":17541,"pid":42407,"backend_start_microseconds":1798312637518727}]}},{"read_id":8,"raw":{"start":"2026-12-26T19:17:17.554408Z","end":"2026-12-26T19:17:17.556498Z","backends":[{"pid":42407,"xact_start":"2026-12-26T19:17:17.554644Z","query_start":"2026-12-26T19:17:17.554644Z","query":"-- pgmigrate:non-transactional\ndrop index concurrently if exists control_drop_note;\n","state":"active"}],"locks":[{"pid":42407,"transaction":"367/25","virtualxid":"","locktype":"relation","relation":16932,"mode":"ShareUpdateExclusiveLock","granted":true,"waitstart":null,"drop_target_state":""},{"pid":42407,"transaction":"367/25","virtualxid":"","locktype":"relation","relation":16940,"mode":"AccessExclusiveLock","granted":true,"waitstart":null,"drop_target_state":"live"},{"pid":42407,"transaction":"367/25","virtualxid":"367/25","locktype":"virtualxid","relation":0,"mode":"ExclusiveLock","granted":true,"waitstart":null,"drop_target_state":""}],"waiting_probes":[]},"raw_client":"2026-12-26T19:17:17.556602219Z","before":{"Start":"2026-12-26T19:17:17.551918Z","End":"2026-12-26T19:17:17.552617Z","Issued":"2026-12-26T19:17:17.551784846Z","Client":"2026-12-26T19:17:17.553968174Z","ServerStartMicros":1798312628186655,"DatabaseOID":17541,"Backends":[{"server_start_microseconds":1798312628186655,"database_oid":17541,"pid":42340,"backend_start_microseconds":1798312637363272},{"server_start_microseconds":1798312628186655,"database_oid":17541,"pid":42364,"backend_start_microseconds":1798312637429565},{"server_start_microseconds":1798312628186655,"database_oid":17541,"pid":42407,"backend_start_microseconds":1798312637518727}]},"after":{"Start":"2026-12-26T19:17:17.559833Z","End":"2026-12-26T19:17:17.560399Z","Issued":"2026-12-26T19:17:17.556602874Z","Client":"2026-12-26T19:17:17.56059382Z","ServerStartMicros":1798312628186655,"DatabaseOID":17541,"Backends":[{"server_start_microseconds":1798312628186655,"database_oid":17541,"pid":42340,"backend_start_microseconds":1798312637363272},{"server_start_microseconds":1798312628186655,"database_oid":17541,"pid":42364,"backend_start_microseconds":1798312637429565},{"server_start_microseconds":1798312628186655,"database_oid":17541,"pid":42407,"backend_start_microseconds":1798312637518727}]}},{"read_id":9,"raw":{"start":"2026-12-26T19:17:17.567731Z","end":"2026-12-26T19:17:17.570884Z","backends":[{"pid":42407,"xact_start":null,"query_start":"2026-12-26T19:17:17.565005Z","query":"insert into \"schema_migrations\" (version, name, checksum, applied_checksum) values ($1::bigint, $2, $3, $4)","state":"idle"}],"locks":[],"waiting_probes":[]},"raw_client":"2026-12-26T19:17:17.57098539Z","before":{"Start":"2026-12-26T19:17:17.564539Z","End":"2026-12-26T19:17:17.565073Z","Issued":"2026-12-26T19:17:17.560669879Z","Client":"2026-12-26T19:17:17.566549943Z","ServerStartMicros":1798312628186655,"DatabaseOID":17541,"Backends":[{"server_start_microseconds":1798312628186655,"database_oid":17541,"pid":42340,"backend_start_microseconds":1798312637363272},{"server_start_microseconds":1798312628186655,"database_oid":17541,"pid":42364,"backend_start_microseconds":1798312637429565},{"server_start_microseconds":1798312628186655,"database_oid":17541,"pid":42407,"backend_start_microseconds":1798312637518727}]},"after":{"Start":"2026-12-26T19:17:17.571032Z","End":"2026-12-26T19:17:17.571558Z","Issued":"2026-12-26T19:17:17.570986027Z","Client":"2026-12-26T19:17:17.571611774Z","ServerStartMicros":1798312628186655,"DatabaseOID":17541,"Backends":[{"server_start_microseconds":1798312628186655,"database_oid":17541,"pid":42340,"backend_start_microseconds":1798312637363272},{"server_start_microseconds":1798312628186655,"database_oid":17541,"pid":42364,"backend_start_microseconds":1798312637429565},{"server_start_microseconds":1798312628186655,"database_oid":17541,"pid":42407,"backend_start_microseconds":1798312637518727}]}}]`
	const retainedAudit = `[{"at":"2026-12-26T19:17:17.564154Z","pid":42407,"transaction":"367/25","xact_start":null,"version":0,"relation":16940,"mode":"AccessExclusiveLock","granted":true,"locktype":"drop hold","object":"public.control_drop_note","server_start_microseconds":1798312628186655,"database_oid":17541,"backend_start_microseconds":1798312637518727},{"at":"2026-12-26T19:17:17.566746Z","pid":42407,"transaction":"367/31","xact_start":"2026-12-26T19:17:17.564954Z","version":20261208010000,"relation":17560,"mode":"RowExclusiveLock","granted":true,"locktype":"relation","object":"","server_start_microseconds":1798312628186655,"database_oid":17541,"backend_start_microseconds":1798312637518727},{"at":"2026-12-26T19:17:17.566877Z","pid":42407,"transaction":"367/31","xact_start":"2026-12-26T19:17:17.564954Z","version":20261208010000,"relation":16821,"mode":"RowExclusiveLock","granted":true,"locktype":"relation","object":"","server_start_microseconds":1798312628186655,"database_oid":17541,"backend_start_microseconds":1798312637518727}]`
	var record ownershipRecord
	var audit []auditRow
	var samples []struct {
		ReadID int            `json:"read_id"`
		Raw    observation    `json:"raw"`
		Client time.Time      `json:"raw_client"`
		Before identityCensus `json:"before"`
		After  identityCensus `json:"after"`
	}
	for text, target := range map[string]any{connected: &record, retained: &samples, retainedAudit: &audit} {
		if err := json.Unmarshal([]byte(text), target); err != nil {
			t.Fatal(err)
		}
	}
	file, _ := evidenceLedger(t)
	appendEvidenceRecord(t, file, record)
	collector := newOwnershipCollector(newOwnershipReader(file, run, child), run, child)
	collector.readID = 6
	var w watched
	for _, sample := range samples {
		sample.Raw.Client = sample.Client
		censuses := []identityCensus{sample.Before, sample.After}
		collector.censusForTest = func(context.Context, *pgx.Conn) (identityCensus, error) {
			next := censuses[0]
			censuses = censuses[1:]
			return next, nil
		}
		read, err := collector.read(t.Context(), nil, observerScope{Excluded: []int32{42340, 42364}}, nil, 16940,
			func(context.Context, *pgx.Conn, observerScope, []int32, uint32) (observation, error) {
				return sample.Raw, nil
			})
		if err != nil || read.readID != sample.ReadID {
			t.Fatalf("replayed read %d as %d: %v", sample.ReadID, read.readID, err)
		}
		w.reads = append(w.reads, read)
	}
	const failure = "unresolved applying evidence for child dispatch_migration_locks_lfiauplzge4v_a4 backend 42407/1798312637518727 transaction 367/25 lock 16940/relation/AccessExclusiveLock contention=false granted=true at reads [8]: activity transaction starts after observation start"
	if got := collector.unresolvedObligations(); !slices.Equal(got, []string{failure}) {
		t.Fatalf("replayed failures %q; want the retained run's own failure", got)
	}
	w.settleObligations(collector, releaseAtExit)
	if got := collector.unresolvedObligations(); len(got) != 0 {
		t.Fatalf("the retained short drop stayed a failure: %q", got)
	}
	cat := catalog{byOID: map[uint32]relationInfo{
		16932: {OID: 16932, Name: "control_drop", Kind: "r"},
		16940: {OID: 16940, Name: "control_drop_note", Kind: "i", Parent: 16932},
	}}
	for _, row := range []struct {
		name, relation string
		audit          []auditRow
	}{{"with_its_drop_audit", "control_drop_note", audit}, {"without_its_drop_audit", "control_drop", audit[1:]}} {
		t.Run(row.name, func(t *testing.T) {
			var drops []observedTransaction
			for _, tx := range nameTransactions(run, reduceTimeline(w.reads, row.audit, "", w.obligations...), cat, nil, nil, 16940) {
				if tx.Transaction == "367/25" {
					drops = append(drops, tx)
				}
			}
			if len(drops) != 1 || drops[0].Committed || !drops[0].EndObserved || len(drops[0].Locks) != 1 {
				t.Fatalf("replayed drops %+v; want one uncommitted transaction with its one strong lock", drops)
			}
			lock := drops[0].Locks[0]
			if lock.Relation != row.relation || !lock.Granted || lock.Unresolved || lock.Hold != 27015*time.Microsecond ||
				clockText(lock.GrantAfter) != "19:17:17.543869" || clockText(lock.GrantBy) != "19:17:17.556498" || clockText(drops[0].End) != "19:17:17.570884" {
				t.Errorf("replayed drop lock %+v ending %s; want it on %s, held for at most 27.015 ms from read 7 to read 9", lock, clockText(drops[0].End), row.relation)
			}
		})
	}
}
