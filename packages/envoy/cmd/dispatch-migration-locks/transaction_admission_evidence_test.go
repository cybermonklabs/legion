package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTransactionAdmissionAuditOnlyNeedsIndependentCoherentSample(t *testing.T) {
	collector, incarnation := transactionAdmissionCollector(t)
	census := evidenceCensus(incarnation.backendIdentity)
	raw := evidenceObservation(10, 7, "3/19", open(7, "3/19"))
	raw.Backends[0].XactStart = atPointer(10.5)
	rejected := evidenceRead(t, collector, census, census, raw)
	idle := evidenceRead(t, collector, census, census, evidenceObservation(20, 7, ""))
	audit := []auditRow{transactionAdmissionAudit(12, thingsOID, "ShareLock")}
	reads := []qualifiedRead{rejected, idle}
	reduced := reduceTimeline(reads, audit, "")
	tx := transactionOf(t, reduced, "3/19")
	lock := lockOf(t, reduced, "3/19", thingsOID, "ShareLock")
	if len(reduced) != 1 || tx.Incarnation != incarnation || !tx.Committed || tx.XactStart == nil || !tx.XactStart.Equal(at(12)) ||
		!tx.EndObserved || !tx.End.Equal(at(21)) || tx.FileSent != nil || lock.Unresolved || !lock.GrantAfter.Equal(at(12)) ||
		!lock.GrantBy.Equal(at(15)) || lock.Hold != 9*time.Millisecond || len(collector.starts) != 0 {
		t.Fatalf("independent idle Q did not preserve the actual audit-only start/end route: tx %+v lock %+v", tx, lock)
	}
	for _, opposite := range []string{"backend-only", "wrong-incarnation", "ambiguous-child", "final-S1-only"} {
		t.Run(opposite, func(t *testing.T) {
			candidateReads := []qualifiedRead{rejected}
			candidateAudit := slices.Clone(audit)
			switch opposite {
			case "wrong-incarnation":
				candidateReads = reads
				candidateAudit[0].BackendStartMicros++
			case "ambiguous-child":
				file, reader := evidenceLedger(t)
				reader.run, reader.child = "other-run", "other-child"
				record := evidenceRecord(1, 1, incarnation.backendIdentity)
				record.Run, record.Child = "other-run", "other-child"
				appendEvidenceRecord(t, file, record)
				other := newOwnershipCollector(reader, "other-run", "other-child")
				otherRead := evidenceRead(t, other, census, census, evidenceObservation(20, 7, ""))
				candidateReads = []qualifiedRead{rejected, idle, otherRead}
			case "final-S1-only":
				s1Raw := evidenceObservation(10, 7, "3/19", open(7, "3/19"))
				backendStart := time.UnixMicro(incarnation.BackendStartMicros)
				s1Raw.Backends[0].BackendStart = &backendStart
				s1, _ := finalIdentityEvidenceRead(t, s1Raw)
				if candidates := finalIdentityCandidates([]qualifiedRead{s1}, "run", "child"); len(candidates) != 1 {
					t.Fatal("opposite did not retain its final-only S1 identity candidate")
				}
				candidateReads = []qualifiedRead{s1}
			}
			negative := transactionOf(t, reduceTimeline(candidateReads, candidateAudit, ""), "3/19")
			if negative.Incarnation.Run != "" || negative.Incarnation.Child != "" || negative.EndObserved || !negative.End.IsZero() ||
				negative.FileSent != nil || len(negative.Locks) != 1 || !negative.Locks[0].Unresolved || negative.Locks[0].Hold != 0 {
				t.Fatalf("unqualified sampler supplied a scoped transaction or bound: %+v", negative)
			}
		})
	}
}

func TestTransactionAdmissionAdmittedConflictPersistsWithoutAudit(t *testing.T) {
	collector, incarnation := transactionAdmissionCollector(t)
	census := evidenceCensus(incarnation.backendIdentity)
	key := applyingTxKey{incarnation: incarnation, transaction: "3/19"}
	first := evidenceRead(t, collector, census, census, evidenceObservation(0, 7, "3/19", open(7, "3/19"),
		waitingRow(7, "3/19", thingsOID, "ShareLock", -1), relationRow(7, "3/19", thingsOID+1, "AccessExclusiveLock", true)))
	raw := evidenceObservation(10, 7, "3/19", open(7, "3/19"), waitingRow(7, "3/19", thingsOID, "ShareLock", -1), relationRow(7, "3/19", thingsOID+1, "AccessExclusiveLock", true))
	raw.Backends[0].XactStart = atPointer(2)
	conflicting := evidenceRead(t, collector, census, census, raw)
	if stateForTransaction(conflicting, key).state != unresolved || conflicting.rawTransactions[incarnation].coherent ||
		stateForLock(conflicting, key, lockKey{thingsOID, "relation", "ShareLock"}).state != unresolved || len(conflicting.applyingRows()) != 0 {
		t.Fatal("admitted-start conflict supplied raw, transaction or lock coherence")
	}
	raw = evidenceObservation(20, 7, "3/19", open(7, "3/19"), relationRow(7, "3/19", thingsOID, "ShareLock", true), relationRow(7, "3/19", thingsOID+1, "AccessExclusiveLock", true))
	raw.Locks[2].DropTargetState = dropTargetDead
	laterA := evidenceRead(t, collector, census, census, raw)
	if stateForTransaction(laterA, key).state != unresolved || laterA.rawTransactions[incarnation].coherent || len(laterA.applyingRows()) != 0 {
		t.Fatal("later matching A start cleared a persistent competing-start conflict")
	}
	absent := evidenceRead(t, collector, census, census, evidenceObservation(30, 7, ""))
	if stateForTransaction(absent, key).state != resolvedAbsent || !collector.starts[key].Equal(at(-10)) ||
		!slices.ContainsFunc(collector.unresolvedObligations(), func(failure string) bool { return strings.Contains(failure, "admitted transaction-start conflict") }) {
		t.Fatal("absence suppressed a named conflict or replaced the admitted start")
	}
	reduced := reduceTimeline([]qualifiedRead{first, conflicting, laterA, absent}, nil, "")
	tx := transactionOf(t, reduced, "3/19")
	if !tx.EndObserved || !tx.End.Equal(at(31)) || tx.XactStart == nil || !tx.XactStart.Equal(at(-10)) {
		t.Fatalf("persistent conflict lost original start or genuine diagnostic end: %+v", tx)
	}
	for _, lock := range tx.Locks {
		if !lock.Unresolved || lock.WaitSeenEnd != nil || lock.DropHoldConfirmed {
			t.Fatalf("conflicting track supplied a qualifying wait, hold or drop: %+v", lock)
		}
	}
	assertTransactionAdmissionFailure(t, reduced)
}

func TestTransactionAdmissionAuditMismatchIsNamedEvenAfterEnd(t *testing.T) {
	for _, bRead := range []string{"none", "qualifying", "temporally-rejected"} {
		t.Run(bRead, func(t *testing.T) {
			collector, incarnation := transactionAdmissionCollector(t)
			census := evidenceCensus(incarnation.backendIdentity)
			first := evidenceRead(t, collector, census, census, evidenceObservation(0, 7, "3/19", open(7, "3/19"), relationRow(7, "3/19", thingsOID, "RowExclusiveLock", true)))
			reads := []qualifiedRead{first}
			if bRead != "none" {
				raw := evidenceObservation(10, 7, "3/19", open(7, "3/19"))
				raw.Backends[0].XactStart = atPointer(2)
				if bRead == "temporally-rejected" {
					raw.Backends[0].XactStart = atPointer(10.5)
				}
				reads = append(reads, evidenceRead(t, collector, census, census, raw))
			}
			reads = append(reads, evidenceRead(t, collector, census, census, evidenceObservation(20, 7, "")))
			if bRead == "temporally-rejected" && len(collector.unresolvedObligations()) != 0 {
				t.Fatal("temporal B rejection alone created an admitted-start conflict")
			}
			auditStart := 2.0
			if bRead == "temporally-rejected" {
				auditStart = 10.5
			}
			audit := []auditRow{transactionAdmissionAudit(auditStart, thingsOID+1, "AccessExclusiveLock"), transactionAdmissionAudit(auditStart, thingsOID+2, "ShareLock")}
			before, err := json.Marshal(audit)
			if err != nil {
				t.Fatal(err)
			}
			reduced := reduceTimeline(reads, audit, "")
			after, err := json.Marshal(audit)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(before, after) {
				t.Fatal("mismatched audit rows were changed instead of retained diagnostically")
			}
			tx := transactionOf(t, reduced, "3/19")
			if tx.Committed || !tx.EndObserved || !tx.End.Equal(at(21)) || len(tx.Locks) != 1 || tx.Locks[0].Relation != thingsOID || !tx.Locks[0].Unresolved {
				t.Fatalf("audit mismatch merged a competing committed hold or qualified A: %+v", tx)
			}
			failures := assertTransactionAdmissionFailure(t, reduced)
			for _, relation := range []string{"16969", "16970"} {
				if !slices.ContainsFunc(failures, func(failure string) bool { return strings.Contains(failure, "audit relation "+relation+"/") }) {
					t.Fatalf("unseen audit strong lock has no named mismatch failure: %v", failures)
				}
			}
		})
	}
}

func TestTransactionAdmissionTemporalBDoesNotClearExistingConflict(t *testing.T) {
	collector, incarnation := transactionAdmissionCollector(t)
	census := evidenceCensus(incarnation.backendIdentity)
	first := evidenceRead(t, collector, census, census, evidenceObservation(0, 7, "3/19", open(7, "3/19")))
	raw := evidenceObservation(10, 7, "3/19", open(7, "3/19"))
	raw.Backends[0].XactStart = atPointer(2)
	second := evidenceRead(t, collector, census, census, raw)
	raw = evidenceObservation(20, 7, "3/19", open(7, "3/19"))
	raw.Backends[0].XactStart = atPointer(20.5)
	third := evidenceRead(t, collector, census, census, raw)
	absent := evidenceRead(t, collector, census, census, evidenceObservation(30, 7, ""))
	if len(collector.unresolvedObligations()) == 0 {
		t.Fatal("later temporal rejection erased an admitted-start conflict")
	}
	assertTransactionAdmissionFailure(t, reduceTimeline([]qualifiedRead{first, second, third, absent}, nil, ""))
}

func TestTransactionAdmissionConflictAfterEarlierAbsenceRemainsNamed(t *testing.T) {
	collector, incarnation := transactionAdmissionCollector(t)
	census := evidenceCensus(incarnation.backendIdentity)
	first := evidenceRead(t, collector, census, census, evidenceObservation(0, 7, "3/19", open(7, "3/19")))
	absent := evidenceRead(t, collector, census, census, evidenceObservation(10, 7, ""))
	raw := evidenceObservation(20, 7, "3/19", open(7, "3/19"))
	raw.Backends[0].XactStart = atPointer(12)
	conflicting := evidenceRead(t, collector, census, census, raw)
	reduced := reduceTimeline([]qualifiedRead{first, absent, conflicting}, nil, "")
	if tx := transactionOf(t, reduced, "3/19"); !tx.EndObserved || !tx.End.Equal(at(11)) {
		t.Fatalf("conflict replaced the original diagnostic end: %+v", tx)
	}
	assertTransactionAdmissionFailure(t, reduced)
}

func TestTransactionAdmissionValidVirtualXIDRetainsGrantLowerBound(t *testing.T) {
	collector, incarnation := transactionAdmissionCollector(t)
	census := evidenceCensus(incarnation.backendIdentity)
	first := evidenceRead(t, collector, census, census, evidenceObservation(0, 7, "3/19", open(7, "3/19")))
	granted := evidenceRead(t, collector, census, census, evidenceObservation(10, 7, "3/19", open(7, "3/19"), relationRow(7, "3/19", thingsOID, "ShareLock", true)))
	absent := evidenceRead(t, collector, census, census, evidenceObservation(20, 7, ""))
	reduced := reduceTimeline([]qualifiedRead{first, granted, absent}, nil, "")
	lock := lockOf(t, reduced, "3/19", thingsOID, "ShareLock")
	if lock.Unresolved || !lock.GrantAfter.Equal(at(0)) || !lock.GrantBy.Equal(at(11)) || lock.Hold != 21*time.Millisecond {
		t.Fatalf("valid early virtualxid lost its conservative lower bound: %+v", lock)
	}
}

func assertTransactionAdmissionFailure(t *testing.T, reduced []reducedTransaction) []string {
	t.Helper()
	named := nameTransactions("run", reduced, catalog{byOID: map[uint32]relationInfo{}}, nil, nil, 0)
	judged := judge(judgement{Transactions: named})
	collector, incarnation := transactionAdmissionCollector(t)
	census := evidenceCensus(incarnation.backendIdentity)
	coherent := evidenceRead(t, collector, census, census, evidenceObservation(20, 7, ""))
	result := runResult{Reads: []qualifiedRead{coherent}, Transactions: named, Children: []childRun{{Label: "run", Application: "child", Exit: 0}}}
	audit := []auditRow{transactionAdmissionAudit(2, thingsOID, "ShareLock")}
	result.completeCoverage(1, audit, nil, true)
	if !result.Retried || len(result.Failures) != 0 {
		t.Fatalf("control did not establish independent retry coverage: %+v", result)
	}
	result.Failures = append(result.Failures, judged.Failures...)
	result.completeCoverage(1, audit, nil, true)
	if result.Retried || !slices.ContainsFunc(judged.Failures, func(failure string) bool { return strings.Contains(failure, "admitted transaction-start conflict") }) {
		t.Fatalf("persistent conflict without a named strong lock qualified or was omitted: %+v", judged)
	}
	if judged.passed() || judged.HoldTimer.Judged {
		t.Fatalf("named conflict was lost at judgement: %+v", judged)
	}
	return judged.Failures
}
