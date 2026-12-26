package main

import (
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func transactionAdmissionCollector(t *testing.T) (*ownershipCollector, incarnationKey) {
	t.Helper()
	file, reader := evidenceLedger(t)
	identity := evidenceIdentity(7, 2000000)
	appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity))
	return newOwnershipCollector(reader, "run", "child"), incarnationKey{Run: "run", Child: "child", backendIdentity: identity}
}

func transactionAdmissionAudit(start float64, relation uint32, mode string) auditRow {
	return auditRow{At: at(15), PID: 7, Transaction: "3/19", XactStart: atPointer(start), Version: 1, Relation: relation,
		LockType: "relation", Mode: mode, Granted: true, ServerStartMicros: 1000000, DatabaseOID: 42, BackendStartMicros: 2000000}
}

func TestTransactionAdmissionRejectsInsideQBeforeAssociation(t *testing.T) {
	collector, incarnation := transactionAdmissionCollector(t)
	key := applyingTxKey{incarnation: incarnation, transaction: "3/19"}
	raw := evidenceObservation(10, 7, "3/19", open(7, "3/19"))
	raw.Backends[0].XactStart = atPointer(10.5)
	raw.Backends[0].QueryStart, raw.Backends[0].Query = atPointer(10.6), "lock table things"
	original, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	read := evidenceRead(t, collector, evidenceCensus(incarnation.backendIdentity), evidenceCensus(incarnation.backendIdentity), raw)
	retained, err := json.Marshal(read.raw)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(read.raw, raw) || !slices.Equal(original, retained) || !read.raw.Client.Equal(raw.Client) {
		t.Fatal("transaction admission changed original rows or clocks")
	}
	if read.incarnation[incarnation].state != resolvedPresent || !sampledApplyingBackends([]qualifiedRead{read})[incarnation] {
		t.Fatal("transaction rejection erased independent backend coverage")
	}
	if read.rawTransactions[incarnation].coherent || stateForTransaction(read, key).state != unresolved ||
		stateForLock(read, key, lockKey{0, "virtualxid", "ExclusiveLock"}).state != unresolved ||
		len(read.applyingRows()) != 0 || len(sampledApplyingIncarnations([]qualifiedRead{read})) != 0 {
		t.Fatalf("inside-Q start supplied transaction, action or lock authority: %+v", read)
	}
	if len(read.rows) != 1 || read.rows[0].State != unresolved || len(collector.starts) != 0 || len(collector.identities[incarnation]) != 0 {
		t.Fatal("inside-Q start populated durable start or alias state")
	}
	if reduced := reduceTimeline([]qualifiedRead{read}, nil, "lock table things"); len(reduced) != 0 {
		t.Fatalf("rejected virtualxid seeded a reducer/file-send track: %+v", reduced)
	}
	if end := endAfterStarted([]qualifiedRead{read}, key, atPointer(2), at(5)); end.State != unresolved || !end.At.IsZero() || !slices.Equal(end.UnresolvedReads, []int{read.readID}) {
		t.Fatalf("inside-Q start supplied an end bound: %+v", end)
	}
}

func TestTransactionAdmissionEqualityRetainsExistingChecks(t *testing.T) {
	for _, contradictory := range []bool{false, true} {
		t.Run(map[bool]string{false: "equal", true: "equal-but-conflicting-locks"}[contradictory], func(t *testing.T) {
			collector, incarnation := transactionAdmissionCollector(t)
			raw := evidenceObservation(10, 7, "3/19", open(7, "3/19"), relationRow(7, "3/19", thingsOID, "ShareLock", true))
			raw.Backends[0].XactStart = atPointer(10)
			if contradictory {
				raw.Locks = append(raw.Locks, waitingRow(7, "3/19", thingsOID, "ShareLock", 9))
			}
			read := evidenceRead(t, collector, evidenceCensus(incarnation.backendIdentity), evidenceCensus(incarnation.backendIdentity), raw)
			key := applyingTxKey{incarnation: incarnation, transaction: "3/19"}
			if contradictory {
				if stateForTransaction(read, key).state != unresolved || len(read.applyingRows()) != 0 || len(collector.starts) != 0 {
					t.Fatal("equality bypassed the existing conflicting-lock check")
				}
			} else if stateForTransaction(read, key).state != resolvedPresent || len(read.applyingRows()) != 2 || !collector.starts[key].Equal(at(10)) {
				t.Fatalf("equality was rejected instead of applying existing checks: %+v", read)
			}
		})
	}
}

func TestTransactionAdmissionLaterExplicitIdentityRecoversOnlyCurrentRead(t *testing.T) {
	collector, incarnation := transactionAdmissionCollector(t)
	census := evidenceCensus(incarnation.backendIdentity)
	raw := evidenceObservation(10, 7, "3/19", open(7, "3/19"))
	raw.Backends[0].XactStart = atPointer(10.5)
	first := evidenceRead(t, collector, census, census, raw)
	before, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	raw = evidenceObservation(20, 7, "3/19", open(7, "3/19"), relationRow(7, "3/19", thingsOID, "ShareLock", true))
	raw.Backends[0].XactStart = atPointer(12)
	raw.Backends[0].QueryStart, raw.Backends[0].Query = atPointer(13), "lock table things"
	second := evidenceRead(t, collector, census, census, raw)
	absent := evidenceRead(t, collector, census, census, evidenceObservation(30, 7, ""))
	key := applyingTxKey{incarnation: incarnation, transaction: "3/19"}
	if stateForTransaction(second, key).state != resolvedPresent || len(second.applyingRows()) != 2 || !collector.starts[key].Equal(at(12)) {
		t.Fatalf("rejected start pinned the later explicit current identity: %+v", second)
	}
	after, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(before, after) || stateForTransaction(first, key).state != unresolved || len(first.applyingRows()) != 0 {
		t.Fatal("later identity repaired an earlier envelope or replayed its actions")
	}
	reduced := reduceTimeline([]qualifiedRead{first, second, absent}, nil, "lock table things")
	tx := transactionOf(t, reduced, "3/19")
	lock := lockOf(t, reduced, "3/19", thingsOID, "ShareLock")
	if tx.XactStart == nil || !tx.XactStart.Equal(at(12)) || tx.FileSent == nil || !tx.FileSent.Equal(at(13)) ||
		!lock.GrantAfter.Equal(at(13)) || !lock.GrantBy.Equal(at(21)) || !tx.End.Equal(at(31)) {
		t.Fatalf("recovery shifted a bound into the rejected read: tx %+v lock %+v", tx, lock)
	}
}

func TestTransactionAdmissionRejectedEmptyOrChangedIDCannotEnd(t *testing.T) {
	for _, changedID := range []bool{false, true} {
		t.Run(map[bool]string{false: "empty", true: "different-raw-ID"}[changedID], func(t *testing.T) {
			collector, incarnation := transactionAdmissionCollector(t)
			census := evidenceCensus(incarnation.backendIdentity)
			first := evidenceRead(t, collector, census, census, evidenceObservation(0, 7, "3/19", open(7, "3/19"), waitingRow(7, "3/19", thingsOID, "ShareLock", -1)))
			raw := evidenceObservation(10, 7, "3/20")
			raw.Backends[0].XactStart = atPointer(10.5)
			if changedID {
				raw.Locks = []lockRow{open(7, "3/20")}
			}
			gap := evidenceRead(t, collector, census, census, raw)
			key := first.applyingRows()[0].Key
			if stateForTransaction(gap, key).state != unresolved || stateForLock(gap, key, lockKey{thingsOID, "relation", "ShareLock"}).state != unresolved {
				t.Fatal("rejected empty/changed-ID read supplied a false absence")
			}
			tx := transactionOf(t, reduceTimeline([]qualifiedRead{first, gap}, nil, ""), "3/19")
			if tx.EndObserved || !tx.End.IsZero() || tx.Locks[0].WaitSeenEnd != nil {
				t.Fatalf("rejected read ended a transaction or wait: %+v", tx)
			}
			absent := evidenceRead(t, collector, census, census, evidenceObservation(20, 7, ""))
			end := endAfter([]qualifiedRead{first, gap, absent}, key, at(1))
			if end.State != resolvedAbsent || !end.At.Equal(at(21)) || !slices.Equal(end.UnresolvedReads, []int{gap.readID}) {
				t.Fatalf("genuine later absence lost its own bound: %+v", end)
			}
		})
	}
}

func TestTransactionAdmissionTemporalGapBreaksClearedAliases(t *testing.T) {
	collector, incarnation := transactionAdmissionCollector(t)
	census := evidenceCensus(incarnation.backendIdentity)
	first := evidenceRead(t, collector, census, census, evidenceObservation(0, 7, "3/19", open(7, "3/19"), relationRow(7, "3/19", thingsOID, "ShareLock", true)))
	raw := evidenceObservation(10, 7, "3/19", relationRow(7, "3/19", thingsOID, "ShareLock", true))
	raw.Backends[0].XactStart = atPointer(10.5)
	gap := evidenceRead(t, collector, census, census, raw)
	tail := evidenceRead(t, collector, census, census, evidenceObservation(20, 7, "3/0", relationRow(7, "3/0", thingsOID, "ShareLock", true)))
	key := first.applyingRows()[0].Key
	if stateForTransaction(gap, key).state != unresolved || stateForTransaction(tail, key).state != unresolved || len(tail.applyingRows()) != 0 {
		t.Fatal("cleared-row alias crossed a temporal admission gap")
	}
	if !collector.starts[key].Equal(at(-10)) {
		t.Fatal("temporal rejection reset genuinely admitted history")
	}
}

func TestTransactionAdmissionMaterialObligationSurvivesCompletionAndAudit(t *testing.T) {
	for _, granted := range []bool{false, true} {
		t.Run(map[bool]string{false: "wait", true: "strong-grant"}[granted], func(t *testing.T) {
			collector, incarnation := transactionAdmissionCollector(t)
			census := evidenceCensus(incarnation.backendIdentity)
			row := relationRow(7, "3/19", thingsOID, "ShareLock", granted)
			if !granted {
				row.WaitStart = atPointer(10.2)
			}
			raw := evidenceObservation(10, 7, "3/19", open(7, "3/19"), row)
			raw.Backends[0].XactStart = atPointer(10.5)
			rejected := evidenceRead(t, collector, census, census, raw)
			absent := evidenceRead(t, collector, census, census, evidenceObservation(20, 7, ""))
			audit := []auditRow{transactionAdmissionAudit(12, thingsOID, "ShareLock")}
			result := runResult{Reads: []qualifiedRead{rejected, absent}, Children: []childRun{{Label: "run", Application: "child", Exit: 0}}}
			result.completeCoverage(1, audit, nil, true)
			_ = reduceTimeline(result.Reads, audit, "")
			if len(collector.unresolvedObligations()) != 1 || len(rejected.applyingRows()) != 0 {
				t.Fatal("disappearance, audit or successful completion erased an unwitnessed material obligation")
			}
			result.Failures = append(result.Failures, collector.unresolvedObligations()...)
			result.completeCoverage(1, audit, nil, true)
			if result.Retried {
				t.Fatal("unwitnessed material evidence qualified final retry credit")
			}
		})
	}
}

func TestTransactionAdmissionContentionDoesNotBorrowOrResetOrdinaryCaches(t *testing.T) {
	collector, incarnation := transactionAdmissionCollector(t)
	census := evidenceCensus(incarnation.backendIdentity)
	first := evidenceRead(t, collector, census, census, evidenceObservation(0, 7, "3/19", open(7, "3/19"), relationRow(7, "3/19", thingsOID, "ShareLock", true)))
	starts := maps.Clone(collector.starts)
	identity := collector.identities[incarnation][7]
	collector.censusForTest = func(context.Context, *pgx.Conn) (identityCensus, error) { return census, nil }
	collector.contentionForTest = func(context.Context, *pgx.Conn, observerScope, []int32, []uint32) ([]retryContention, error) {
		return []retryContention{{At: at(10), End: at(11), PID: 7, Transaction: "3/20", Holder: 11, Relation: thingsOID, LockType: "relation", Mode: "ShareLock"}}, nil
	}
	contention, err := collector.contention(context.Background(), nil, observerScope{}, nil, []uint32{11})
	if err != nil {
		t.Fatal(err)
	}
	waits := contention.applyingRows()
	if len(waits) != 1 || waits[0].Transaction != "3/20" || waits[0].Holder != 11 || waits[0].Incarnation != incarnation ||
		len(contention.activity) != 0 || len(contention.rawTransactions) != 0 || !maps.Equal(starts, collector.starts) ||
		!reflect.DeepEqual(identity, collector.identities[incarnation][7]) {
		t.Fatalf("independent contention inherited a start or changed ordinary caches: %+v", contention)
	}
	attempts := []childAttempt{{At: at(12), Key: "migration", Name: "migration.up.sql", Attempt: 1}}
	if matched := contentionAttempts(attempts, waits, []uint32{11}); len(matched) != 1 || matched[0].Attempt != 1 || matched[0].Mode != "ShareLock" || matched[0].Relation != thingsOID {
		t.Fatalf("explicit contention lost holder/mode/relation/attempt proof: %+v", matched)
	}
	if matched := contentionAttempts(attempts, waits, []uint32{12}); len(matched) != 0 {
		t.Fatal("wrong holder acquired contention proof")
	}
	tail := evidenceRead(t, collector, census, census, evidenceObservation(20, 7, "3/0", relationRow(7, "3/0", thingsOID, "ShareLock", true)))
	if stateForTransaction(tail, first.applyingRows()[0].Key).state != resolvedPresent {
		t.Fatal("contention broke an ordinary cleared-row continuity chain")
	}
}

func TestTransactionAdmissionOptionalDropReadUsesOwnTemporalGuard(t *testing.T) {
	collector, incarnation := transactionAdmissionCollector(t)
	census := evidenceCensus(incarnation.backendIdentity)
	first := evidenceRead(t, collector, census, census, evidenceObservation(0, 7, "3/19", open(7, "3/19"), relationRow(7, "3/19", thingsOID, "AccessExclusiveLock", true)))
	if !unconfirmedDropHold(first.raw, thingsOID) {
		t.Fatal("fixture did not request the optional second ordinary read")
	}
	raw := evidenceObservation(10, 7, "3/19", relationRow(7, "3/19", thingsOID, "AccessExclusiveLock", true))
	raw.Backends[0].XactStart = atPointer(10.5)
	raw.Locks[0].DropTargetState = dropTargetDead
	collector.censusForTest = func(context.Context, *pgx.Conn) (identityCensus, error) { return census, nil }
	second, err := collector.read(context.Background(), nil, observerScope{}, nil, thingsOID,
		func(context.Context, *pgx.Conn, observerScope, []int32, uint32) (observation, error) { return raw, nil })
	if err != nil {
		t.Fatal(err)
	}
	if second.readID == first.readID || len(second.applyingRows()) != 0 || stateForTransaction(second, first.applyingRows()[0].Key).state != unresolved {
		t.Fatal("optional drop read borrowed the first read's transaction authority")
	}
	absent := evidenceRead(t, collector, census, census, evidenceObservation(20, 7, ""))
	lock := lockOf(t, reduceTimeline([]qualifiedRead{first, second, absent}, nil, ""), "3/19", thingsOID, "AccessExclusiveLock")
	if lock.DropHoldConfirmed || !lock.GrantBy.Equal(at(1)) || !lock.GrantAfter.Equal(at(-10)) || lock.Hold != 31*time.Millisecond {
		t.Fatalf("rejected second read supplied drop confirmation or changed bounds: %+v", lock)
	}
}
