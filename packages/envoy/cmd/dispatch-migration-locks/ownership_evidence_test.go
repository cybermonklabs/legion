package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func evidenceIdentity(pid int32, start int64) backendIdentity {
	return backendIdentity{ServerStartMicros: 1000000, DatabaseOID: 42, PID: pid, BackendStartMicros: start}
}

func evidenceRecord(sequence, connection uint64, identity backendIdentity) ownershipRecord {
	return ownershipRecord{Version: ownershipFormatVersion, Sequence: sequence, Run: "run", Child: "child", Connection: connection,
		Identity: identity, Kind: "connected", Purpose: purposeApplying, QueryStarted: at(-2), QueryEnded: at(-1), RawIdentity: "actual server identity"}
}

func evidenceLedger(t *testing.T) (*os.File, *ownershipReader) {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "ownership-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return file, newOwnershipReader(file, "run", "child")
}

func appendEvidenceRecord(t *testing.T, file *os.File, record ownershipRecord) []byte {
	t.Helper()
	frame, err := encodeOwnershipFrame(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(frame); err != nil {
		t.Fatal(err)
	}
	return frame
}

func evidenceCensus(identities ...backendIdentity) identityCensus {
	return identityCensus{Start: at(0), End: at(1), Issued: at(0), Client: at(1), ServerStartMicros: 1000000, DatabaseOID: 42, Backends: identities}
}

func evidenceObservation(start float64, pid int32, transaction string, rows ...lockRow) observation {
	o := syntheticPoll(start, start+1, rows...)
	o.Client = at(start + 2)
	o.Backends = []backendState{{PID: pid, XactStart: atPointer(-10), State: "active"}}
	if transaction == "" {
		o.Backends[0].XactStart = nil
	}
	return o
}

func evidenceRead(t *testing.T, collector *ownershipCollector, before, after identityCensus, raw observation) qualifiedRead {
	t.Helper()
	calls := 0
	collector.censusForTest = func(context.Context, *pgx.Conn) (identityCensus, error) {
		calls++
		if calls == 1 {
			return before, nil
		}
		if calls != 2 {
			t.Fatalf("read used %d identity censuses", calls)
		}
		return after, nil
	}
	read, err := collector.read(context.Background(), nil, observerScope{}, nil, 0,
		func(context.Context, *pgx.Conn, observerScope, []int32, uint32) (observation, error) { return raw, nil })
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("read used %d identity censuses, want independent A and B", calls)
	}
	return read
}

func TestOwnershipLedgerBoundaries(t *testing.T) {
	t.Run("live_tail_is_pending_until_complete", func(t *testing.T) {
		file, reader := evidenceLedger(t)
		record := evidenceRecord(1, 1, evidenceIdentity(7, 2000000))
		frame, err := encodeOwnershipFrame(record)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(frame[:len(frame)-1]); err != nil {
			t.Fatal(err)
		}
		pending, err := reader.boundary(false)
		if err != nil || !pending.Pending || pending.Sequence != 0 || pending.Offset != 0 || len(pending.Registry) != 0 {
			t.Fatalf("partial live frame became a registration: %+v, %v", pending, err)
		}
		if _, err := file.Write(frame[len(frame)-1:]); err != nil {
			t.Fatal(err)
		}
		complete, err := reader.boundary(false)
		if err != nil || complete.Pending || complete.Sequence != 1 || complete.Offset != int64(len(frame)) || len(complete.Registry) != 1 {
			t.Fatalf("completed frame was not consumed: %+v, %v", complete, err)
		}
		marker := record
		marker.Sequence, marker.Kind, marker.Purpose = 2, "watch-only", purposeWatchOnly
		marker.QueryStarted, marker.QueryEnded, marker.RawIdentity = time.Time{}, time.Time{}, ""
		appendEvidenceRecord(t, file, marker)
		later, err := reader.boundary(true)
		key := incarnationKey{Run: "run", Child: "child", backendIdentity: record.Identity}
		if err != nil || later.Registry[key].Purpose != purposeWatchOnly || complete.Registry[key].Purpose != purposeApplying {
			t.Fatalf("boundary registry changed retroactively: before %+v, after %+v, %v", complete, later, err)
		}
	})
	t.Run("terminal_partial_is_error", func(t *testing.T) {
		file, reader := evidenceLedger(t)
		if _, err := file.Write([]byte("DML")); err != nil {
			t.Fatal(err)
		}
		if _, err := reader.boundary(true); err == nil {
			t.Fatal("terminal incomplete frame was accepted")
		}
	})
	for _, test := range []struct {
		name   string
		mutate func(*ownershipRecord)
	}{
		{"sequence_gap", func(r *ownershipRecord) { r.Sequence = 2 }},
		{"wrong_child", func(r *ownershipRecord) { r.Child = "old-child" }},
		{"wrong_run", func(r *ownershipRecord) { r.Run = "old-run" }},
		{"unregistered_marker", func(r *ownershipRecord) {
			r.Kind, r.Purpose = "watch-only", purposeWatchOnly
			r.QueryStarted, r.QueryEnded, r.RawIdentity = time.Time{}, time.Time{}, ""
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			file, reader := evidenceLedger(t)
			record := evidenceRecord(1, 1, evidenceIdentity(7, 2000000))
			test.mutate(&record)
			appendEvidenceRecord(t, file, record)
			if _, err := reader.boundary(false); err == nil {
				t.Fatal("invalid registration was accepted")
			}
			if _, err := reader.boundary(false); err == nil {
				t.Fatal("ledger failure was cleared by a later read")
			}
		})
	}
	t.Run("corrupt_complete_frame_is_error", func(t *testing.T) {
		file, reader := evidenceLedger(t)
		frame, err := encodeOwnershipFrame(evidenceRecord(1, 1, evidenceIdentity(7, 2000000)))
		if err != nil {
			t.Fatal(err)
		}
		frame[0] = 'X'
		if _, err := file.Write(frame); err != nil {
			t.Fatal(err)
		}
		if _, err := reader.boundary(false); err == nil {
			t.Fatal("corrupt frame was treated as a pending tail")
		}
	})
}

func TestOwnershipQualificationBrackets(t *testing.T) {
	identity := evidenceIdentity(7, 2000000)
	key := applyingTxKey{incarnation: incarnationKey{Run: "run", Child: "child", backendIdentity: identity}, transaction: "3/19"}
	raw := evidenceObservation(10, 7, "3/19", open(7, "3/19"), waitingRow(7, "3/19", thingsOID, "ShareLock", 0))
	audit := []auditRow{{At: at(30), PID: identity.PID, ServerStartMicros: identity.ServerStartMicros, DatabaseOID: identity.DatabaseOID,
		BackendStartMicros: identity.BackendStartMicros, Transaction: "3/20", Version: 1, LockType: "relation"}}
	t.Run("registered_applying_and_unknown_startup", func(t *testing.T) {
		file, reader := evidenceLedger(t)
		appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity))
		collector := newOwnershipCollector(reader, "run", "child")
		startup := evidenceIdentity(8, 3000000)
		input := raw
		input.Backends = append(slices.Clone(raw.Backends), backendState{PID: 8, XactStart: atPointer(-1), Query: "changed application startup", State: "active"})
		input.Locks = append(slices.Clone(raw.Locks), waitingRow(8, "4/1", thingsOID, "AccessExclusiveLock", 0))
		read := evidenceRead(t, collector, evidenceCensus(identity, startup), evidenceCensus(identity, startup), input)
		if !reflect.DeepEqual(read.raw, input) || stateForTransaction(read, key).state != resolvedPresent || len(read.applyingRows()) != 2 {
			t.Fatalf("startup displaced known applying evidence or raw rows: %+v", read)
		}
		for _, row := range read.applyingRows() {
			if row.Row.PID != 7 || row.Key != key {
				t.Fatalf("startup became applying evidence: %+v", row)
			}
		}
		startupAudit := slices.Clone(audit)
		startupAudit[0].PID, startupAudit[0].BackendStartMicros = startup.PID, startup.BackendStartMicros
		if err := matchingAuditCoverage([]qualifiedRead{read}, startupAudit, "run", "child", nil); err == nil {
			t.Error("unpublished startup backend supplied version coverage")
		}
	})
	t.Run("post_read_registration_only_qualifies_next_read", func(t *testing.T) {
		file, reader := evidenceLedger(t)
		collector := newOwnershipCollector(reader, "run", "child")
		collector.censusForTest = func(context.Context, *pgx.Conn) (identityCensus, error) { return evidenceCensus(identity), nil }
		first, err := collector.read(context.Background(), nil, observerScope{}, nil, 0,
			func(context.Context, *pgx.Conn, observerScope, []int32, uint32) (observation, error) {
				appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity))
				return raw, nil
			})
		if err != nil {
			t.Fatal(err)
		}
		if len(first.applyingRows()) != 0 || stateForTransaction(first, key).state != unresolved {
			t.Fatalf("late registration promoted an earlier read: %+v", first)
		}
		if err := matchingAuditCoverage([]qualifiedRead{first}, audit, "run", "child", nil); err == nil {
			t.Error("post-read publication supplied version coverage for an earlier read")
		}
		second := evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(identity), raw)
		if stateForTransaction(second, key).state != resolvedPresent || len(second.applyingRows()) != 2 || first.readID == second.readID {
			t.Fatalf("new applying backend did not advance at its next boundary: first %+v, second %+v", first, second)
		}
		if err := matchingAuditCoverage([]qualifiedRead{second}, audit, "run", "child", nil); err != nil {
			t.Errorf("complete publication did not qualify the next read for version coverage: %v", err)
		}
	})
	t.Run("late_watch_marker_retains_earlier_history", func(t *testing.T) {
		file, reader := evidenceLedger(t)
		record := evidenceRecord(1, 1, identity)
		appendEvidenceRecord(t, file, record)
		collector := newOwnershipCollector(reader, "run", "child")
		first := evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(identity), raw)
		collector.censusForTest = func(context.Context, *pgx.Conn) (identityCensus, error) { return evidenceCensus(identity), nil }
		second, err := collector.read(context.Background(), nil, observerScope{}, nil, 0,
			func(context.Context, *pgx.Conn, observerScope, []int32, uint32) (observation, error) {
				record.Sequence, record.Kind, record.Purpose = 2, "watch-only", purposeWatchOnly
				record.QueryStarted, record.QueryEnded, record.RawIdentity = time.Time{}, time.Time{}, ""
				appendEvidenceRecord(t, file, record)
				return raw, nil
			})
		if err != nil {
			t.Fatal(err)
		}
		if stateForTransaction(first, key).state != resolvedPresent || stateForTransaction(second, key).state != unresolved || len(second.applyingRows()) != 0 {
			t.Fatalf("watch marker erased history or qualified ambiguous work: first %+v, second %+v", first, second)
		}
		absent := evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(identity), evidenceObservation(30, 7, ""))
		if stateForTransaction(absent, key).state != resolvedAbsent {
			t.Fatalf("independent transaction absence was replaced by watch purpose: %+v", absent)
		}
		for _, read := range []qualifiedRead{second, absent} {
			if err := matchingAuditCoverage([]qualifiedRead{read}, audit, "run", "child", nil); err == nil {
				t.Errorf("watch-only transition or backend supplied version coverage at read %d", read.readID)
			}
		}
	})
	t.Run("pending_marker_cannot_qualify_positive", func(t *testing.T) {
		file, reader := evidenceLedger(t)
		appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity))
		if _, err := file.Write([]byte("DML")); err != nil {
			t.Fatal(err)
		}
		read := evidenceRead(t, newOwnershipCollector(reader, "run", "child"), evidenceCensus(identity), evidenceCensus(identity), raw)
		if len(read.applyingRows()) != 0 || stateForTransaction(read, key).reason != reasonIncompleteLedger {
			t.Fatalf("pending publication supplied positive eligibility: %+v", read)
		}
		if err := matchingAuditCoverage([]qualifiedRead{read}, audit, "run", "child", nil); err == nil {
			t.Error("pending publication supplied version coverage")
		}
	})
}

func TestOwnershipUnresolvedDisappearanceAndPIDReuse(t *testing.T) {
	file, reader := evidenceLedger(t)
	identity := evidenceIdentity(7, 2000000)
	appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity))
	collector := newOwnershipCollector(reader, "run", "child")
	key := applyingTxKey{incarnation: incarnationKey{Run: "run", Child: "child", backendIdentity: identity}, transaction: "3/19"}
	first := evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(identity), evidenceObservation(0, 7, "3/19", open(7, "3/19"), waitingRow(7, "3/19", thingsOID, "ShareLock", -1)))
	gone := evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(), evidenceObservation(100, 7, "3/19", open(7, "3/19"), relationRow(7, "3/19", thingsOID, "ShareLock", true)))
	if stateForTransaction(gone, key).state != unresolved || len(gone.applyingRows()) != 0 {
		t.Fatalf("A/L/B disappearance was treated as presence or absence: %+v", gone)
	}
	granted := evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(identity), evidenceObservation(200, 7, "3/19", open(7, "3/19"), relationRow(7, "3/19", thingsOID, "ShareLock", true)))
	absent := evidenceRead(t, collector, evidenceCensus(), evidenceCensus(), syntheticPoll(700, 701))
	reduced := reduceTimeline([]qualifiedRead{first, gone, granted, absent}, nil, "")
	tx := transactionOf(t, reduced, "3/19")
	lock := lockOf(t, reduced, "3/19", thingsOID, "ShareLock")
	if !tx.EndObserved || !tx.End.Equal(at(701)) || !slices.Equal(tx.UnresolvedReads, []int{gone.readID}) || !lock.GrantAfter.Equal(at(0)) || !lock.GrantBy.Equal(at(201)) || lock.Hold != 701*time.Millisecond || lock.WaitSeenEnd == nil || !lock.WaitSeenEnd.Equal(at(201)) {
		t.Fatalf("uncertainty shortened a hold, moved a lower bound or ended a wait: transaction %+v, lock %+v", tx, lock)
	}
	unfinished := transactionOf(t, reduceTimeline([]qualifiedRead{first, gone}, nil, ""), "3/19")
	if unfinished.EndObserved || !unfinished.End.IsZero() || unfinished.EndState != unresolved || !unfinished.ObservedThrough.Equal(gone.raw.End) {
		t.Fatalf("last poll fabricated an unresolved endpoint: %+v", unfinished)
	}
	end := endAfter([]qualifiedRead{first, gone, granted, absent}, key, at(1))
	if end.State != resolvedAbsent || !end.At.Equal(at(701)) || !slices.Equal(end.UnresolvedReads, []int{gone.readID}) {
		t.Fatalf("endAfter did not scan past unresolved data: %+v", end)
	}
	fresh := evidenceIdentity(7, 3000000)
	appendEvidenceRecord(t, file, evidenceRecord(2, 2, fresh))
	reused := evidenceRead(t, collector, evidenceCensus(fresh), evidenceCensus(fresh), evidenceObservation(800, 7, "4/1", open(7, "4/1"), relationRow(7, "4/1", thingsOID, "ShareLock", true)))
	if stateForTransaction(reused, key).state != unresolved {
		t.Fatalf("a reused bare PID supplied an old incarnation's end witness: %+v", reused)
	}
	for _, row := range reused.applyingRows() {
		if row.Key.incarnation.backendIdentity != fresh || row.Key.transaction != "4/1" {
			t.Fatalf("PID reuse inherited old transaction history: %+v", row)
		}
	}
}

func TestOwnershipUncertaintyBreaksClearedAliases(t *testing.T) {
	file, reader := evidenceLedger(t)
	identity := evidenceIdentity(7, 2000000)
	appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity))
	collector := newOwnershipCollector(reader, "run", "child")
	first := evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(identity), evidenceObservation(0, 7, "3/19", open(7, "3/19"), relationRow(7, "3/19", thingsOID, "ShareLock", true)))
	gap := evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(), evidenceObservation(10, 7, "3/19", relationRow(7, "3/19", thingsOID, "ShareLock", true)))
	tail := evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(identity), evidenceObservation(20, 7, "3/0", relationRow(7, "3/0", thingsOID, "ShareLock", true)))
	key := first.applyingRows()[0].Key
	if len(tail.applyingRows()) != 0 || stateForTransaction(tail, key).state != unresolved || stateForTransaction(gap, key).state != unresolved {
		t.Fatalf("cleared alias crossed an unresolved identity gap: %+v", tail)
	}
}

func TestOwnershipCoverageNeedsIndependentSameChildSample(t *testing.T) {
	identity := evidenceIdentity(7, 2000000)
	audit := []auditRow{{At: at(30), PID: identity.PID, ServerStartMicros: identity.ServerStartMicros, DatabaseOID: identity.DatabaseOID,
		BackendStartMicros: identity.BackendStartMicros, Transaction: "3/20", Version: 1, LockType: "relation"}}
	file, reader := evidenceLedger(t)
	appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity))
	collector := newOwnershipCollector(reader, "run", "child")
	if err := matchingAuditCoverage(nil, audit, "run", "child", nil); err == nil {
		t.Fatal("ledger-only or audit-only coverage was accepted")
	}
	unresolvedRead := evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(), evidenceObservation(0, 7, "3/19", open(7, "3/19")))
	if err := matchingAuditCoverage([]qualifiedRead{unresolvedRead}, audit, "run", "child", nil); err == nil {
		t.Fatal("unresolved-only coverage was accepted")
	}
	read := evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(identity), evidenceObservation(10, 7, "3/19", open(7, "3/19")))
	if err := matchingAuditCoverage([]qualifiedRead{read}, audit, "run", "child", nil); err != nil {
		t.Fatalf("independent same-connection nontransactional version coverage was refused: %v", err)
	}
	if err := matchingAuditCoverage([]qualifiedRead{read}, audit, "restart-run", "child", nil); err == nil {
		t.Fatal("earlier run's sample supplied version coverage")
	}
	if err := matchingAuditCoverage([]qualifiedRead{read}, audit, "run", "restart-child", nil); err == nil {
		t.Fatal("earlier child's sample covered a restart")
	}
	for _, test := range []struct {
		name   string
		mutate func(*auditRow)
	}{
		{"reused-pid", func(row *auditRow) { row.BackendStartMicros++ }},
		{"another-pid", func(row *auditRow) { row.PID++ }},
		{"another-server", func(row *auditRow) { row.ServerStartMicros++ }},
		{"another-database", func(row *auditRow) { row.DatabaseOID++ }},
	} {
		t.Run(test.name, func(t *testing.T) {
			mismatched := slices.Clone(audit)
			test.mutate(&mismatched[0])
			if err := matchingAuditCoverage([]qualifiedRead{read}, mismatched, "run", "child", nil); err == nil {
				t.Fatal("another backend identity supplied version coverage")
			}
		})
	}
	fixture := fixtureObservations([]observation{read.raw})
	if err := matchingAuditCoverage(fixture, audit, "run", "child", nil); err == nil {
		t.Fatal("fixture metadata supplied live ownership coverage")
	}
}

func TestOwnershipBackendCoverageDoesNotQualifyIncoherentTransactions(t *testing.T) {
	file, reader := evidenceLedger(t)
	identity := evidenceIdentity(7, 2000000)
	appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity))
	collector := newOwnershipCollector(reader, "run", "child")
	incarnation := incarnationKey{Run: "run", Child: "child", backendIdentity: identity}
	key := applyingTxKey{incarnation: incarnation, transaction: "3/19"}
	raw := evidenceObservation(10, 7, "", open(7, "3/19"), waitingRow(7, "3/19", thingsOID, "ShareLock", 0))
	backendStart := time.UnixMicro(identity.BackendStartMicros)
	raw.Backends[0].BackendStart = &backendStart
	before, after := evidenceCensus(identity), evidenceCensus(identity)
	before.Start, before.End, before.Issued, before.Client = at(8), at(9), at(8), at(9)
	after.Start, after.End, after.Issued, after.Client = at(13), at(14), at(13), at(14)
	read := evidenceRead(t, collector, before, after, raw)
	if !reflect.DeepEqual(read.raw, raw) || read.incarnation[incarnation].state != resolvedPresent ||
		read.purpose[incarnation] != purposeApplying || read.rawTransactions[incarnation].coherent {
		t.Errorf("independent backend presence was conflated with transaction coherence: %+v", read)
	}
	if stateForTransaction(read, key).state != unresolved ||
		stateForLock(read, key, lockKey{thingsOID, "relation", "ShareLock"}).state != unresolved ||
		len(read.applyingRows()) != 0 || len(collector.unresolvedObligations()) != 1 {
		t.Errorf("incoherent transaction or wait supplied applying evidence: %+v", read)
	}
	audit := []auditRow{{At: at(5), PID: identity.PID, Transaction: "3/20", XactStart: atPointer(2), Version: 1,
		Relation: thingsOID, LockType: "relation", Mode: "ShareLock", Granted: true,
		ServerStartMicros: identity.ServerStartMicros, DatabaseOID: identity.DatabaseOID, BackendStartMicros: identity.BackendStartMicros}}
	if err := matchingAuditCoverage([]qualifiedRead{read}, audit, "run", "child", nil); err != nil {
		t.Errorf("independently sampled applying backend did not cover its version commit: %v", err)
	}
	absentBefore, absentAfter := evidenceCensus(), evidenceCensus()
	absentBefore.Start, absentBefore.End, absentBefore.Issued, absentBefore.Client = at(28), at(29), at(28), at(29)
	absentAfter.Start, absentAfter.End, absentAfter.Issued, absentAfter.Client = at(33), at(34), at(33), at(34)
	absent := evidenceRead(t, collector, absentBefore, absentAfter, syntheticPoll(30, 31))
	if absent.incarnation[incarnation].state != resolvedAbsent || len(collector.unresolvedObligations()) != 1 {
		t.Errorf("independent backend absence erased an unwitnessed wait obligation: %+v", absent)
	}
	reduced := reduceTimeline([]qualifiedRead{read, absent}, audit, "")
	if len(reduced) != 1 {
		t.Errorf("incoherent raw transaction entered the reduced timeline: %+v", reduced)
	}
	tx := transactionOf(t, reduced, "3/20")
	if !tx.Committed || tx.Incarnation.backendIdentity != identity || tx.Incarnation.Run != "" || tx.Incarnation.Child != "" ||
		tx.EndObserved || !tx.End.IsZero() || tx.EndState != unresolved || tx.FileSent != nil ||
		!tx.ObservedThrough.Equal(at(31)) || !slices.Equal(tx.UnresolvedReads, []int{read.readID, absent.readID}) {
		t.Errorf("backend-only coverage supplied an audit key or transaction endpoint: %+v", tx)
	}
	lock := lockOf(t, reduced, "3/20", thingsOID, "ShareLock")
	if len(tx.Locks) != 1 || !lock.Granted || !lock.Unresolved || lock.Hold != 0 || lock.WaitStart != nil || lock.WaitSeenEnd != nil {
		t.Errorf("backend-only coverage supplied a qualifying hold or wait endpoint: %+v", lock)
	}
}

func TestOwnershipContentionAndSecondReadOwnTheirBrackets(t *testing.T) {
	file, reader := evidenceLedger(t)
	identity := evidenceIdentity(7, 2000000)
	record := evidenceRecord(1, 1, identity)
	appendEvidenceRecord(t, file, record)
	collector := newOwnershipCollector(reader, "run", "child")
	var events []string
	collector.censusForTest = func(context.Context, *pgx.Conn) (identityCensus, error) {
		events = append(events, "census")
		return evidenceCensus(identity), nil
	}
	read := func(context.Context, *pgx.Conn, observerScope, []int32, uint32) (observation, error) {
		events = append(events, "lock")
		return evidenceObservation(0, 7, "3/19", open(7, "3/19"), waitingRow(7, "3/19", thingsOID, "ShareLock", -1)), nil
	}
	first, err := collector.read(context.Background(), nil, observerScope{}, nil, 0, read)
	if err != nil {
		t.Fatal(err)
	}
	collector.contentionForTest = func(context.Context, *pgx.Conn, observerScope, []int32, []uint32) ([]retryContention, error) {
		events = append(events, "contention")
		record.Sequence, record.Kind, record.Purpose = 2, "watch-only", purposeWatchOnly
		record.QueryStarted, record.QueryEnded, record.RawIdentity = time.Time{}, time.Time{}, ""
		appendEvidenceRecord(t, file, record)
		return []retryContention{{At: at(1), End: at(2), PID: 7, Transaction: "3/19", Holder: 11, Relation: thingsOID, LockType: "relation", Mode: "ShareLock"}}, nil
	}
	contention, err := collector.contention(context.Background(), nil, observerScope{}, nil, []uint32{11})
	if err != nil {
		t.Fatal(err)
	}
	second, err := collector.read(context.Background(), nil, observerScope{}, nil, thingsOID, read)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"census", "lock", "census", "census", "contention", "census", "census", "lock", "census"}
	if !slices.Equal(events, want) || len(first.applyingRows()) == 0 || len(contention.raw) != 1 || len(contention.applyingRows()) != 0 || len(second.applyingRows()) != 0 || first.readID == second.readID {
		t.Fatalf("C or L2 borrowed L1's bracket or lost raw contention: events %v, first %+v, C %+v, L2 %+v", events, first, contention, second)
	}
}

func TestOwnershipProbeCensusDoesNotNeedObserverActivity(t *testing.T) {
	_, reader := evidenceLedger(t)
	identity := evidenceIdentity(8, 3000000)
	collector := newOwnershipCollector(reader, "run", "child")
	collector.censusForTest = func(context.Context, *pgx.Conn) (identityCensus, error) { return evidenceCensus(identity), nil }
	read, err := collector.read(context.Background(), nil, observerScope{}, []backendIdentity{identity}, 0,
		func(context.Context, *pgx.Conn, observerScope, []int32, uint32) (observation, error) {
			return syntheticPoll(0, 1), nil
		})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for key, evidence := range read.incarnation {
		if key.backendIdentity == identity && evidence.state == resolvedPresent && read.purpose[key] == purposeProbe {
			found = true
		}
	}
	if !found || len(read.applyingRows()) != 0 {
		t.Fatalf("registered probe presence was lost because normal Q excludes probes: %+v", read)
	}
	audit := []auditRow{{At: at(30), PID: identity.PID, ServerStartMicros: identity.ServerStartMicros, DatabaseOID: identity.DatabaseOID,
		BackendStartMicros: identity.BackendStartMicros, Transaction: "3/20", Version: 1, LockType: "relation"}}
	if err := matchingAuditCoverage([]qualifiedRead{read}, audit, "run", "child", nil); err == nil {
		t.Error("probe census supplied applying version coverage")
	}
}

func TestOwnershipMissingEvidenceAndScopeNeverBecomeAbsence(t *testing.T) {
	key := applyingTxKey{incarnation: incarnationKey{Run: "run", Child: "child", backendIdentity: evidenceIdentity(7, 2000000)}, transaction: "3/19"}
	if stateForTransaction(qualifiedRead{}, key).state != unresolved || stateForLock(qualifiedRead{}, key, lockKey{thingsOID, "relation", "ShareLock"}).state != unresolved {
		t.Fatal("missing evidence was interpreted as absence")
	}
	file, reader := evidenceLedger(t)
	appendEvidenceRecord(t, file, evidenceRecord(1, 1, key.incarnation.backendIdentity))
	collector := newOwnershipCollector(reader, "run", "child")
	calls := 0
	collector.censusForTest = func(context.Context, *pgx.Conn) (identityCensus, error) {
		calls++
		census := evidenceCensus(key.incarnation.backendIdentity)
		if calls == 2 {
			census.ServerStartMicros++
		}
		return census, nil
	}
	_, err := collector.read(context.Background(), nil, observerScope{}, nil, 0,
		func(context.Context, *pgx.Conn, observerScope, []int32, uint32) (observation, error) {
			return syntheticPoll(0, 1), nil
		})
	if err == nil || !strings.Contains(err.Error(), "scope") {
		t.Fatalf("server restart became a PID fallback: %v", err)
	}
}

func TestOwnershipEvidenceSidecarRetainsRawAndResolution(t *testing.T) {
	file, reader := evidenceLedger(t)
	identity := evidenceIdentity(7, 2000000)
	appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity))
	collector := newOwnershipCollector(reader, "run", "child")
	raw := evidenceObservation(10, 7, "3/19", open(7, "3/19"), waitingRow(7, "3/19", thingsOID, "ShareLock", 0))
	read := evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(identity), raw)
	data, err := json.Marshal(read)
	if err != nil {
		t.Fatal(err)
	}
	var captured struct {
		Fixture     bool           `json:"fixture"`
		ReadID      int            `json:"read_id"`
		Raw         observation    `json:"raw"`
		Client      time.Time      `json:"raw_client"`
		Before      identityCensus `json:"before"`
		After       identityCensus `json:"after"`
		LedgerStart struct {
			Sequence uint64            `json:"sequence"`
			Registry []json.RawMessage `json:"registry"`
		} `json:"ledger_start"`
		Transactions []struct {
			Evidence struct {
				State evidenceState `json:"state"`
				Rows  []int         `json:"row_indexes"`
			} `json:"evidence"`
		} `json:"transactions"`
		Rows []rawRowAttribution `json:"rows"`
	}
	if err := json.Unmarshal(data, &captured); err != nil {
		t.Fatal(err)
	}
	captured.Raw.Client = captured.Client
	if captured.Fixture || captured.ReadID != read.readID || !reflect.DeepEqual(captured.Raw, raw) || captured.Before.ServerStartMicros != 1000000 ||
		captured.After.DatabaseOID != 42 || captured.LedgerStart.Sequence != 1 || len(captured.LedgerStart.Registry) != 1 ||
		len(captured.Transactions) != 1 || captured.Transactions[0].Evidence.State != resolvedPresent || !slices.Equal(captured.Transactions[0].Evidence.Rows, []int{0, 1}) || len(captured.Rows) != 2 {
		t.Fatalf("sidecar omitted raw identity/bounds/rows/resolution: %s", data)
	}
}

func TestOwnershipMaterialUncertaintyCannotBeErasedByDisappearance(t *testing.T) {
	file, reader := evidenceLedger(t)
	identity := evidenceIdentity(7, 2000000)
	appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity))
	collector := newOwnershipCollector(reader, "run", "child")
	_ = evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(), evidenceObservation(0, 7, "3/19", open(7, "3/19"), waitingRow(7, "3/19", thingsOID, "ShareLock", -1)))
	if len(collector.unresolvedObligations()) != 1 {
		t.Fatal("a withheld applying wait lost its required activation evidence")
	}
	_ = evidenceRead(t, collector, evidenceCensus(), evidenceCensus(), syntheticPoll(10, 11))
	if len(collector.unresolvedObligations()) != 1 {
		t.Fatal("later disappearance replayed a withheld activation")
	}
	_ = evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(identity), evidenceObservation(20, 7, "3/19", open(7, "3/19"), waitingRow(7, "3/19", thingsOID, "ShareLock", -1)))
	if len(collector.unresolvedObligations()) != 0 {
		t.Fatal("a genuine later matching wait could not satisfy its continuing obligation")
	}
}

func TestOwnershipCensusIsIndependentAutocommit(t *testing.T) {
	ctx := judgingContext(t)
	c := testChecker(t, io.Discard)
	database := c.server.nextName("identity_census")
	if err := c.server.create(ctx, database, "template1"); err != nil {
		t.Fatal(err)
	}
	observer, err := c.server.trustedConnect(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.WithoutCancel(ctx))
	_, reader := evidenceLedger(t)
	collector := newOwnershipCollector(reader, "run", "child")
	var appearing *pgx.Conn
	read, err := collector.read(ctx, observer, observerScope{}, nil, 0,
		func(ctx context.Context, conn *pgx.Conn, scope observerScope, probes []int32, droppedOID uint32) (observation, error) {
			if conn.PgConn().TxStatus() != 'I' {
				t.Fatal("census A kept a transaction open around Q")
			}
			var connectErr error
			appearing, connectErr = c.server.connect(ctx, database)
			if connectErr != nil {
				return observation{}, connectErr
			}
			return observe(ctx, conn, scope, probes, droppedOID)
		})
	if appearing != nil {
		defer appearing.Close(context.WithoutCancel(ctx))
	}
	if err != nil {
		t.Fatal(err)
	}
	pid := int32(appearing.PgConn().PID())
	contains := func(census identityCensus) bool {
		return slices.ContainsFunc(census.Backends, func(identity backendIdentity) bool { return identity.PID == pid })
	}
	if contains(read.before) || !contains(read.after) || observer.PgConn().TxStatus() != 'I' ||
		read.before.Client.After(read.raw.Client) || read.raw.Client.After(read.after.Client) ||
		read.before.End.After(read.raw.Start) || read.raw.End.After(read.after.Start) || len(read.applyingRows()) != 0 {
		t.Fatalf("A/Q/B reused a snapshot, overlapped transactions, changed raw bounds or promoted an unknown backend: %+v", read)
	}
	if _, err := observer.Exec(ctx, "begin"); err != nil {
		t.Fatal(err)
	}
	if _, err := readIdentityCensus(ctx, observer); err == nil {
		t.Fatal("identity census accepted an observer already in a transaction")
	}
	if _, err := observer.Exec(ctx, "rollback"); err != nil {
		t.Fatal(err)
	}
}

func TestOwnershipContentionAndSecondReadRejectEdgeMismatchIndependently(t *testing.T) {
	identity := evidenceIdentity(7, 2000000)
	for _, producer := range []string{"contention", "second-lock"} {
		t.Run(producer, func(t *testing.T) {
			file, reader := evidenceLedger(t)
			appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity))
			collector := newOwnershipCollector(reader, "run", "child")
			raw := evidenceObservation(0, 7, "3/19", open(7, "3/19"), waitingRow(7, "3/19", thingsOID, "ShareLock", -1))
			first := evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(identity), raw)
			calls := 0
			collector.censusForTest = func(context.Context, *pgx.Conn) (identityCensus, error) {
				calls++
				if calls == 1 {
					return evidenceCensus(identity), nil
				}
				return evidenceCensus(), nil
			}
			if producer == "contention" {
				collector.contentionForTest = func(context.Context, *pgx.Conn, observerScope, []int32, []uint32) ([]retryContention, error) {
					return []retryContention{{At: at(1), End: at(2), PID: 7, Transaction: "3/19", Holder: 11, Relation: thingsOID, LockType: "relation", Mode: "ShareLock"}}, nil
				}
				read, err := collector.contention(context.Background(), nil, observerScope{}, nil, []uint32{11})
				if err != nil {
					t.Fatal(err)
				}
				if len(read.raw) != 1 || len(read.applyingRows()) != 0 {
					t.Fatalf("C inherited L1's identity bracket: %+v", read)
				}
			} else {
				read, err := collector.read(context.Background(), nil, observerScope{}, nil, thingsOID,
					func(context.Context, *pgx.Conn, observerScope, []int32, uint32) (observation, error) { return raw, nil })
				if err != nil {
					t.Fatal(err)
				}
				if len(read.raw.Locks) != 2 || len(read.applyingRows()) != 0 || stateForTransaction(read, first.applyingRows()[0].Key).state != unresolved {
					t.Fatalf("L2 inherited L1's identity bracket: %+v", read)
				}
			}
			if calls != 2 || len(first.applyingRows()) != 2 {
				t.Fatal("producer did not retain its own A/B or erased earlier L1 evidence")
			}
		})
	}
}

func TestOwnershipContentionPositiveUsesItsActualIdentityBracket(t *testing.T) {
	file, reader := evidenceLedger(t)
	identity, startup := evidenceIdentity(7, 2000000), evidenceIdentity(8, 3000000)
	appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity))
	collector := newOwnershipCollector(reader, "run", "child")
	collector.censusForTest = func(context.Context, *pgx.Conn) (identityCensus, error) {
		return evidenceCensus(identity, startup), nil
	}
	collector.contentionForTest = func(context.Context, *pgx.Conn, observerScope, []int32, []uint32) ([]retryContention, error) {
		return []retryContention{
			{At: at(1), End: at(2), PID: 7, Transaction: "3/19", Holder: 11, Relation: thingsOID, LockType: "relation", Mode: "ShareLock"},
			{At: at(1), End: at(2), PID: 8, Transaction: "4/1", Holder: 11, Relation: thingsOID, LockType: "relation", Mode: "ShareLock"},
		}, nil
	}
	read, err := collector.contention(context.Background(), nil, observerScope{}, nil, []uint32{11})
	if err != nil {
		t.Fatal(err)
	}
	qualified := read.applyingRows()
	if len(read.raw) != 2 || len(qualified) != 1 || qualified[0].PID != 7 || qualified[0].Incarnation.backendIdentity != identity ||
		qualified[0].Transaction != "3/19" || qualified[0].Holder != 11 {
		t.Fatalf("actual applying contention was lost or unknown startup qualified: %+v", read)
	}
}

func TestOwnershipAuditOnlyEndUsesIndependentRawAbsence(t *testing.T) {
	file, reader := evidenceLedger(t)
	identity := evidenceIdentity(7, 2000000)
	appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity))
	collector := newOwnershipCollector(reader, "run", "child")
	before := evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(identity), evidenceObservation(0, 7, ""))
	gap := evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(), evidenceObservation(10, 7, ""))
	after := evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(identity), evidenceObservation(20, 7, ""))
	audit := []auditRow{{At: at(5), PID: 7, Transaction: "3/19", XactStart: atPointer(2), Version: 1, Relation: thingsOID,
		LockType: "relation", Mode: "ShareLock", Granted: true, ServerStartMicros: identity.ServerStartMicros, DatabaseOID: identity.DatabaseOID, BackendStartMicros: identity.BackendStartMicros}}
	tx := transactionOf(t, reduceTimeline([]qualifiedRead{before, gap, after}, audit, ""), "3/19")
	if !tx.EndObserved || !tx.End.Equal(at(21)) || !slices.Equal(tx.UnresolvedReads, []int{gap.readID}) || tx.Incarnation.backendIdentity != identity {
		t.Fatalf("audit-only transaction ended at an unresolved cycle or lost exact identity: %+v", tx)
	}
	unfinished := transactionOf(t, reduceTimeline([]qualifiedRead{before, gap}, audit, ""), "3/19")
	if unfinished.EndObserved || !unfinished.End.IsZero() || !unfinished.Locks[0].Unresolved {
		t.Fatalf("audit-only last poll fabricated a successful endpoint: %+v", unfinished)
	}
}

func TestOwnershipConflictingActivityAndLocksRemainUnresolved(t *testing.T) {
	identity := evidenceIdentity(7, 2000000)
	for _, conflict := range []string{"missing-activity", "duplicate-activity", "contradictory-activity", "conflicting-lock", "conflicting-transaction"} {
		t.Run(conflict, func(t *testing.T) {
			file, reader := evidenceLedger(t)
			appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity))
			collector := newOwnershipCollector(reader, "run", "child")
			raw := evidenceObservation(0, 7, "3/19", open(7, "3/19"), relationRow(7, "3/19", thingsOID, "ShareLock", true))
			first := evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(identity), raw)
			raw.Start, raw.End = at(10), at(11)
			switch conflict {
			case "missing-activity":
				raw.Backends = nil
			case "duplicate-activity":
				raw.Backends = append(raw.Backends, raw.Backends[0])
			case "contradictory-activity":
				raw.Backends = slices.Clone(raw.Backends)
				backendStart := time.UnixMicro(identity.BackendStartMicros + 1)
				raw.Backends[0].BackendStart = &backendStart
			case "conflicting-lock":
				raw.Locks = append(raw.Locks, waitingRow(7, "3/19", thingsOID, "ShareLock", 0))
			case "conflicting-transaction":
				raw.Locks = append(raw.Locks, relationRow(7, "3/20", thingsOID, "ShareLock", true))
			}
			second := evidenceRead(t, collector, evidenceCensus(identity), evidenceCensus(identity), raw)
			key := first.applyingRows()[0].Key
			if stateForTransaction(second, key).state != unresolved || len(second.applyingRows()) != 0 {
				t.Fatalf("contradictory Q data supplied a positive or disappearance witness: %+v", second)
			}
			audit := []auditRow{{At: at(15), PID: identity.PID, ServerStartMicros: identity.ServerStartMicros, DatabaseOID: identity.DatabaseOID,
				BackendStartMicros: identity.BackendStartMicros, Transaction: "3/20", Version: 1, LockType: "relation"}}
			coverageErr := matchingAuditCoverage([]qualifiedRead{second}, audit, "run", "child", nil)
			wantCoverage := conflict == "conflicting-lock" || conflict == "conflicting-transaction"
			if (coverageErr == nil) != wantCoverage {
				t.Errorf("backend coverage for %s: %v, want accepted=%t", conflict, coverageErr, wantCoverage)
			}
			tx := transactionOf(t, reduceTimeline([]qualifiedRead{first, second}, nil, ""), "3/19")
			if tx.EndObserved || !tx.End.IsZero() || !slices.Equal(tx.UnresolvedReads, []int{second.readID}) {
				t.Fatalf("reduction lost the unresolved conflict: %+v", tx)
			}
		})
	}
}

func TestOwnershipLedgerConnectionAndPurposeTransitions(t *testing.T) {
	identity := evidenceIdentity(7, 2000000)
	for _, fault := range []string{"duplicate-connection", "duplicate-incarnation", "wrong-marker-identity", "repeated-watch-marker", "changed-scope"} {
		t.Run(fault, func(t *testing.T) {
			file, reader := evidenceLedger(t)
			first := evidenceRecord(1, 1, identity)
			appendEvidenceRecord(t, file, first)
			if _, err := reader.boundary(false); err != nil {
				t.Fatal(err)
			}
			next := evidenceRecord(2, 2, evidenceIdentity(8, 3000000))
			switch fault {
			case "duplicate-connection":
				next.Connection = 1
			case "duplicate-incarnation":
				next.Identity = identity
			case "wrong-marker-identity":
				next.Connection, next.Kind, next.Purpose = 1, "watch-only", purposeWatchOnly
				next.QueryStarted, next.QueryEnded, next.RawIdentity = time.Time{}, time.Time{}, ""
			case "repeated-watch-marker":
				next = ownershipRecord{Version: ownershipFormatVersion, Sequence: 2, Run: "run", Child: "child", Connection: 1, Identity: identity, Kind: "watch-only", Purpose: purposeWatchOnly}
				appendEvidenceRecord(t, file, next)
				if _, err := reader.boundary(false); err != nil {
					t.Fatal(err)
				}
				next.Sequence++
			case "changed-scope":
				next.Identity.DatabaseOID++
			}
			appendEvidenceRecord(t, file, next)
			if _, err := reader.boundary(false); err == nil {
				t.Fatal("ledger accepted an invalid connection identity/purpose transition")
			}
		})
	}
	t.Run("live_empty_eof_allows_later_registration", func(t *testing.T) {
		file, reader := evidenceLedger(t)
		empty, err := reader.boundary(false)
		if err != nil || empty.Pending || empty.Size != 0 || empty.Sequence != 0 {
			t.Fatalf("ordinary live EOF was treated as terminal: %+v, %v", empty, err)
		}
		appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity))
		registered, err := reader.boundary(true)
		if err != nil || registered.Sequence != 1 {
			t.Fatalf("reader did not resume after ordinary live EOF: %+v, %v", registered, err)
		}
	})
}
