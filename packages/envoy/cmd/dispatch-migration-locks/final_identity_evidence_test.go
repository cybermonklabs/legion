package main

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func finalIdentityEvidenceRead(t *testing.T, raw observation) (qualifiedRead, *ownershipCollector) {
	t.Helper()
	file, reader := evidenceLedger(t)
	identity := evidenceIdentity(7, 2000000)
	collector := newOwnershipCollector(reader, "run", "child")
	calls := 0
	collector.censusForTest = func(context.Context, *pgx.Conn) (identityCensus, error) {
		calls++
		census := evidenceCensus(identity)
		if calls == 1 {
			census.Start, census.End, census.Issued, census.Client = at(8), at(9), at(8), at(9)
		} else if calls == 2 {
			census.Start, census.End, census.Issued, census.Client = at(13), at(14), at(13), at(14)
		} else {
			t.Fatalf("candidate read used %d identity censuses", calls)
		}
		return census, nil
	}
	read, err := collector.read(context.Background(), nil, observerScope{}, nil, 0,
		func(context.Context, *pgx.Conn, observerScope, []int32, uint32) (observation, error) {
			appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity))
			return raw, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("candidate read used %d identity censuses, want A and B", calls)
	}
	return read, collector
}

func TestFinalIdentityCandidateNeedsExplicitAuditJoin(t *testing.T) {
	identity := evidenceIdentity(7, 2000000)
	key := incarnationKey{Run: "run", Child: "child", backendIdentity: identity}
	txKey := applyingTxKey{incarnation: key, transaction: "3/19"}
	raw := evidenceObservation(10, 7, "3/19", open(7, "3/19"), waitingRow(7, "3/19", thingsOID, "ShareLock", 0))
	backendStart := time.UnixMicro(identity.BackendStartMicros)
	raw.Backends[0].BackendStart = &backendStart
	read, collector := finalIdentityEvidenceRead(t, raw)
	reads := []qualifiedRead{read}
	rowsBefore := slices.Clone(read.rows)
	incarnationsBefore, purposesBefore := maps.Clone(read.incarnation), maps.Clone(read.purpose)
	transactionsBefore := maps.Clone(read.transaction)
	obligationsBefore := collector.unresolvedObligations()
	if len(read.applyingRows()) != 0 || stateForTransaction(read, txKey).state != unresolved ||
		stateForTransaction(read, txKey).reason != reasonMissingRegistration || len(obligationsBefore) != 1 {
		t.Fatalf("S0-absent read did not retain its unresolved applying obligation: %+v", read)
	}
	audit := []auditRow{{At: at(30), PID: 7, Transaction: "3/20", XactStart: atPointer(20), Version: 1,
		Relation: thingsOID, LockType: "relation", Mode: "ShareLock", Granted: true,
		ServerStartMicros: 1000000, DatabaseOID: 42, BackendStartMicros: 2000000}}
	reducedBefore := reduceTimeline(reads, audit, "")
	candidates := finalIdentityCandidates(reads, "run", "child")
	if len(candidates) != 1 {
		t.Fatalf("independent S0-absent/S1-connected A/Q/B presence produced %d candidates", len(candidates))
	}
	candidate := candidates[0]
	if candidate.Key != key || candidate.ReadID != read.readID || candidate.ActivityRowIndex != 0 || candidate.Connection != 1 ||
		candidate.S0Sequence != 0 || candidate.S1Sequence != 1 || candidate.S0Offset != 0 || candidate.S1Offset != read.ledgerEnd.Offset ||
		candidate.Connected != evidenceRecord(1, 1, identity) {
		t.Fatalf("candidate lost its original read, activity row or publication identity: %+v", candidate)
	}
	if err := matchingAuditCoverage(reads, audit, "run", "child", nil); err == nil {
		t.Error("the same read qualified without its explicitly supplied provisional candidate")
	}
	if err := matchingAuditCoverage(reads, audit, "run", "child", candidates); err != nil {
		t.Errorf("exact explicit candidate did not match its later same-connection version transaction: %v", err)
	}
	if len(sampledApplyingBackends(reads)) != 0 || len(sampledApplyingIncarnations(reads)) != 0 || len(read.applyingRows()) != 0 ||
		read.purpose[key] != purposeUnknown || stateForTransaction(read, txKey).state != unresolved ||
		stateForLock(read, txKey, lockKey{thingsOID, "relation", "ShareLock"}).state != unresolved {
		t.Error("final identity evidence promoted ordinary backend, transaction or live lock evidence")
	}
	if !reflect.DeepEqual(read.raw, raw) || !reflect.DeepEqual(read.rows, rowsBefore) ||
		!reflect.DeepEqual(read.incarnation, incarnationsBefore) || !reflect.DeepEqual(read.purpose, purposesBefore) ||
		!reflect.DeepEqual(read.transaction, transactionsBefore) || !slices.Equal(collector.unresolvedObligations(), obligationsBefore) ||
		!reflect.DeepEqual(reduceTimeline(reads, audit, ""), reducedBefore) {
		t.Error("candidate selection or matching changed original evidence or an unresolved material obligation")
	}
	if len(reducedBefore) != 1 {
		t.Fatalf("unresolved lock rows entered the reduced timeline: %+v", reducedBefore)
	}
	tx := transactionOf(t, reducedBefore, "3/20")
	lock := lockOf(t, reducedBefore, "3/20", thingsOID, "ShareLock")
	if !tx.Committed || tx.Incarnation.Run != "" || tx.Incarnation.Child != "" || tx.EndObserved || !tx.End.IsZero() ||
		tx.EndState != unresolved || tx.FileSent != nil || !lock.Unresolved || lock.Hold != 0 ||
		lock.WaitStart != nil || lock.WaitSeenEnd != nil {
		t.Fatalf("candidate invented a scoped reducer key, transaction endpoint or qualifying hold: transaction %+v, lock %+v", tx, lock)
	}
}

func TestFinalIdentityCandidateMatchesEveryScopeField(t *testing.T) {
	read, _ := finalIdentityEvidenceRead(t, evidenceObservation(10, 7, "3/19", open(7, "3/19")))
	candidates := finalIdentityCandidates([]qualifiedRead{read}, "run", "child")
	key := incarnationKey{Run: "run", Child: "child", backendIdentity: evidenceIdentity(7, 2000000)}
	if !matchingFinalIdentityCandidate(candidates, key) || matchingFinalIdentityCandidate(nil, key) ||
		matchingFinalIdentityCandidate([]finalIdentityCandidate{{}}, incarnationKey{}) {
		t.Fatal("candidate matching lost exact identity or accepted absent identity evidence")
	}
	for _, test := range []struct {
		name   string
		mutate func(*incarnationKey)
	}{
		{"run", func(key *incarnationKey) { key.Run = "another-run" }},
		{"child", func(key *incarnationKey) { key.Child = "another-child" }},
		{"server", func(key *incarnationKey) { key.ServerStartMicros++ }},
		{"database", func(key *incarnationKey) { key.DatabaseOID++ }},
		{"pid", func(key *incarnationKey) { key.PID++ }},
		{"backend_start", func(key *incarnationKey) { key.BackendStartMicros++ }},
	} {
		t.Run(test.name, func(t *testing.T) {
			wrong := key
			test.mutate(&wrong)
			if matchingFinalIdentityCandidate(candidates, wrong) {
				t.Fatal("a different scoped incarnation matched a provisional candidate")
			}
			audit := []auditRow{{PID: wrong.PID, ServerStartMicros: wrong.ServerStartMicros, DatabaseOID: wrong.DatabaseOID,
				BackendStartMicros: wrong.BackendStartMicros, Version: 1, LockType: "relation"}}
			if err := matchingAuditCoverage([]qualifiedRead{read}, audit, wrong.Run, wrong.Child, candidates); err == nil {
				t.Fatal("a different scoped audit incarnation supplied final coverage")
			}
		})
	}
}

func TestFinalIdentityCandidateRejectsInvalidOriginalEvidence(t *testing.T) {
	key := incarnationKey{Run: "run", Child: "child", backendIdentity: evidenceIdentity(7, 2000000)}
	for _, test := range []struct {
		name   string
		mutate func(*qualifiedRead)
	}{
		{"fixture", func(read *qualifiedRead) { read.fixture = true }},
		{"missing_read_id", func(read *qualifiedRead) { read.readID = 0 }},
		{"no_activity", func(read *qualifiedRead) { read.raw.Backends = nil }},
		{"wrong_activity_pid", func(read *qualifiedRead) { read.raw.Backends[0].PID++ }},
		{"duplicate_activity", func(read *qualifiedRead) { read.raw.Backends = append(read.raw.Backends, read.raw.Backends[0]) }},
		{"contradictory_activity_start", func(read *qualifiedRead) { read.raw.Backends[0].BackendStart = atPointer(2001) }},
		{"duplicate_conflicting_activity", func(read *qualifiedRead) {
			other := read.raw.Backends[0]
			other.BackendStart = atPointer(2001)
			read.raw.Backends = append(read.raw.Backends, other)
		}},
		{"no_original_incarnation", func(read *qualifiedRead) { delete(read.incarnation, key) }},
		{"unresolved_original_incarnation", func(read *qualifiedRead) {
			evidence := read.incarnation[key]
			evidence.state, evidence.reason = unresolved, reasonOneEdgeIdentity
			read.incarnation[key] = evidence
		}},
		{"wrong_original_read_id", func(read *qualifiedRead) {
			evidence := read.incarnation[key]
			evidence.readID++
			read.incarnation[key] = evidence
		}},
		{"missing_initial_purpose", func(read *qualifiedRead) { delete(read.purpose, key) }},
		{"initial_exclusion", func(read *qualifiedRead) { read.purpose[key] = purposeExcluded }},
		{"registered_probe", func(read *qualifiedRead) { read.purpose[key] = purposeProbe }},
		{"initial_watch", func(read *qualifiedRead) { read.purpose[key] = purposeWatchOnly }},
		{"missing_a", func(read *qualifiedRead) { read.before.Backends = nil }},
		{"missing_b", func(read *qualifiedRead) { read.after.Backends = nil }},
		{"conflicting_a", func(read *qualifiedRead) {
			read.before.Backends = []backendIdentity{evidenceIdentity(7, 3000000)}
		}},
		{"conflicting_b", func(read *qualifiedRead) {
			read.after.Backends = []backendIdentity{evidenceIdentity(7, 3000000)}
		}},
		{"duplicate_a", func(read *qualifiedRead) { read.before.Backends = append(read.before.Backends, key.backendIdentity) }},
		{"duplicate_b", func(read *qualifiedRead) { read.after.Backends = append(read.after.Backends, key.backendIdentity) }},
		{"wrong_a_server", func(read *qualifiedRead) { read.before.ServerStartMicros++ }},
		{"wrong_b_database", func(read *qualifiedRead) { read.after.DatabaseOID++ }},
		{"invalid_a_bounds", func(read *qualifiedRead) { read.before.End = read.before.Start.Add(-time.Microsecond) }},
		{"invalid_b_bounds", func(read *qualifiedRead) { read.after.Start = time.Time{} }},
		{"missing_q_bounds", func(read *qualifiedRead) { read.raw.Start = time.Time{} }},
		{"invalid_q_bounds", func(read *qualifiedRead) { read.raw.End = read.raw.Start.Add(-time.Microsecond) }},
		{"s0_already_registered", func(read *qualifiedRead) {
			read.ledgerStart.Registry[key] = read.ledgerEnd.Registry[key]
			read.ledgerStart.Sequence, read.ledgerStart.Size, read.ledgerStart.Offset = 1, 1, 1
			read.ledgerEnd.Sequence++
			read.ledgerEnd.Size++
			read.ledgerEnd.Offset++
		}},
		{"missing_s1_registration", func(read *qualifiedRead) { delete(read.ledgerEnd.Registry, key) }},
		{"pending_s0", func(read *qualifiedRead) { read.ledgerStart.Pending = true }},
		{"pending_s1", func(read *qualifiedRead) { read.ledgerEnd.Pending = true }},
		{"unconsumed_s0_bytes", func(read *qualifiedRead) { read.ledgerStart.Size++ }},
		{"unconsumed_s1_bytes", func(read *qualifiedRead) { read.ledgerEnd.Size++ }},
		{"negative_s0_offset", func(read *qualifiedRead) { read.ledgerStart.Size, read.ledgerStart.Offset = -1, -1 }},
		{"no_s1_sequence_advance", func(read *qualifiedRead) { read.ledgerEnd.Sequence = read.ledgerStart.Sequence }},
		{"no_s1_byte_advance", func(read *qualifiedRead) { read.ledgerEnd.Size, read.ledgerEnd.Offset = 0, 0 }},
		{"connection_already_registered", func(read *qualifiedRead) {
			otherKey := incarnationKey{Run: "run", Child: "child", backendIdentity: evidenceIdentity(8, 3000000)}
			read.ledgerStart.Registry[otherKey] = read.ledgerEnd.Registry[key]
			read.ledgerStart.Sequence, read.ledgerStart.Size, read.ledgerStart.Offset = 1, 1, 1
			read.ledgerEnd.Sequence++
			registration := read.ledgerEnd.Registry[key]
			registration.Connected.Sequence++
			read.ledgerEnd.Registry[key] = registration
		}},
		{"connection_registered_twice", func(read *qualifiedRead) {
			otherKey := incarnationKey{Run: "run", Child: "child", backendIdentity: evidenceIdentity(8, 3000000)}
			read.ledgerEnd.Registry[otherKey] = read.ledgerEnd.Registry[key]
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			read, _ := finalIdentityEvidenceRead(t, evidenceObservation(10, 7, "3/19", open(7, "3/19")))
			test.mutate(&read)
			if got := finalIdentityCandidates([]qualifiedRead{read}, "run", "child"); len(got) != 0 {
				t.Fatalf("invalid original evidence supplied a final identity candidate: %+v", got)
			}
		})
	}
}

func TestFinalIdentityCandidateRejectsInvalidConnectedRecord(t *testing.T) {
	key := incarnationKey{Run: "run", Child: "child", backendIdentity: evidenceIdentity(7, 2000000)}
	for _, test := range []struct {
		name   string
		mutate func(*ownershipRegistration)
	}{
		{"current_watch_transition", func(registration *ownershipRegistration) { registration.Purpose = purposeWatchOnly }},
		{"current_probe", func(registration *ownershipRegistration) { registration.Purpose = purposeProbe }},
		{"current_exclusion", func(registration *ownershipRegistration) { registration.Purpose = purposeExcluded }},
		{"initial_direct_watch", func(registration *ownershipRegistration) { registration.Connected.Purpose = purposeWatchOnly }},
		{"initial_probe", func(registration *ownershipRegistration) { registration.Connected.Purpose = purposeProbe }},
		{"initial_exclusion", func(registration *ownershipRegistration) { registration.Connected.Purpose = purposeExcluded }},
		{"missing_connection", func(registration *ownershipRegistration) { registration.Connection = 0 }},
		{"wrong_connection", func(registration *ownershipRegistration) { registration.Connection++ }},
		{"missing_connected_connection", func(registration *ownershipRegistration) { registration.Connected.Connection = 0 }},
		{"wrong_run", func(registration *ownershipRegistration) { registration.Connected.Run = "other-run" }},
		{"wrong_child", func(registration *ownershipRegistration) { registration.Connected.Child = "other-child" }},
		{"wrong_server", func(registration *ownershipRegistration) { registration.Connected.Identity.ServerStartMicros++ }},
		{"wrong_database", func(registration *ownershipRegistration) { registration.Connected.Identity.DatabaseOID++ }},
		{"wrong_pid", func(registration *ownershipRegistration) { registration.Connected.Identity.PID++ }},
		{"wrong_backend_start", func(registration *ownershipRegistration) { registration.Connected.Identity.BackendStartMicros++ }},
		{"wrong_format_version", func(registration *ownershipRegistration) { registration.Connected.Version++ }},
		{"missing_sequence", func(registration *ownershipRegistration) { registration.Connected.Sequence = 0 }},
		{"connected_after_s1", func(registration *ownershipRegistration) { registration.Connected.Sequence++ }},
		{"not_connected", func(registration *ownershipRegistration) { registration.Connected.Kind = "watch-only" }},
		{"missing_query_start", func(registration *ownershipRegistration) { registration.Connected.QueryStarted = time.Time{} }},
		{"missing_query_end", func(registration *ownershipRegistration) { registration.Connected.QueryEnded = time.Time{} }},
		{"reversed_query_bounds", func(registration *ownershipRegistration) {
			registration.Connected.QueryEnded = registration.Connected.QueryStarted.Add(-time.Microsecond)
		}},
		{"missing_raw_identity", func(registration *ownershipRegistration) { registration.Connected.RawIdentity = "" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			read, _ := finalIdentityEvidenceRead(t, evidenceObservation(10, 7, "3/19", open(7, "3/19")))
			registration := read.ledgerEnd.Registry[key]
			test.mutate(&registration)
			read.ledgerEnd.Registry[key] = registration
			if got := finalIdentityCandidates([]qualifiedRead{read}, "run", "child"); len(got) != 0 {
				t.Fatalf("invalid connected registration supplied a final identity candidate: %+v", got)
			}
		})
	}
}

func TestFinalIdentityCandidateDoesNotRequireTransactionCoherence(t *testing.T) {
	for _, transaction := range []string{"3/19", ""} {
		t.Run(transaction, func(t *testing.T) {
			raw := evidenceObservation(10, 7, transaction, open(7, "3/19"), waitingRow(7, "3/19", thingsOID, "ShareLock", 0))
			read, _ := finalIdentityEvidenceRead(t, raw)
			candidates := finalIdentityCandidates([]qualifiedRead{read}, "run", "child")
			if len(candidates) != 1 {
				t.Fatalf("backend-only identity depended on transaction coherence: %+v", candidates)
			}
			key := candidates[0].Key
			if read.rawTransactions[key].coherent != (transaction != "") {
				t.Fatal("control lost its intended coherent or incoherent transaction evidence")
			}
			if len(sampledApplyingIncarnations([]qualifiedRead{read})) != 0 || len(read.applyingRows()) != 0 {
				t.Fatal("backend-only candidate supplied transaction-coherent evidence")
			}
		})
	}
}

func TestFinalIdentityCandidateKeepsOriginalBoundaryAfterLaterWatchMarker(t *testing.T) {
	raw := evidenceObservation(10, 7, "3/19", open(7, "3/19"))
	read, collector := finalIdentityEvidenceRead(t, raw)
	before := finalIdentityCandidates([]qualifiedRead{read}, "run", "child")
	marker := evidenceRecord(2, 1, evidenceIdentity(7, 2000000))
	marker.Kind, marker.Purpose = "watch-only", purposeWatchOnly
	marker.QueryStarted, marker.QueryEnded, marker.RawIdentity = time.Time{}, time.Time{}, ""
	appendEvidenceRecord(t, collector.reader.file, marker)
	terminal, err := collector.reader.boundary(true)
	if err != nil {
		t.Fatal(err)
	}
	key := incarnationKey{Run: "run", Child: "child", backendIdentity: marker.Identity}
	if terminal.Registry[key].Purpose != purposeWatchOnly || read.ledgerEnd.Registry[key].Purpose != purposeApplying {
		t.Fatal("later watch marker rewrote the original S1 boundary")
	}
	later := evidenceRead(t, collector, evidenceCensus(marker.Identity), evidenceCensus(marker.Identity), raw)
	after := finalIdentityCandidates([]qualifiedRead{read, later}, "run", "child")
	if len(before) != 1 || !reflect.DeepEqual(before, after) || len(later.applyingRows()) != 0 ||
		len(sampledApplyingBackends([]qualifiedRead{read, later})) != 0 || len(sampledApplyingIncarnations([]qualifiedRead{read, later})) != 0 {
		t.Fatalf("post-S1 watch marker erased a candidate or created live evidence: before %+v, after %+v", before, after)
	}
}

func TestFinalIdentityCandidateRejectsUnrelatedInvocationAndPoolNeighbor(t *testing.T) {
	read, _ := finalIdentityEvidenceRead(t, evidenceObservation(10, 7, "3/19", open(7, "3/19")))
	for _, invocation := range [][2]string{{"other-run", "child"}, {"run", "other-child"}, {"", "child"}, {"run", ""}} {
		if got := finalIdentityCandidates([]qualifiedRead{read}, invocation[0], invocation[1]); len(got) != 0 {
			t.Fatalf("another invocation borrowed candidate ownership: %+v", got)
		}
	}
	key := incarnationKey{Run: "run", Child: "child", backendIdentity: evidenceIdentity(7, 2000000)}
	registration := read.ledgerEnd.Registry[key]
	delete(read.ledgerEnd.Registry, key)
	neighbor := incarnationKey{Run: "run", Child: "child", backendIdentity: evidenceIdentity(8, 3000000)}
	registration.Connected.Identity = neighbor.backendIdentity
	read.ledgerEnd.Registry[neighbor] = registration
	if got := finalIdentityCandidates([]qualifiedRead{read}, "run", "child"); len(got) != 0 {
		t.Fatalf("another pool connection supplied the sampled incarnation's registration: %+v", got)
	}
}

func TestFinalIdentityCandidateRejectsContentionWithoutGenuineActivity(t *testing.T) {
	file, reader := evidenceLedger(t)
	identity := evidenceIdentity(7, 2000000)
	collector := newOwnershipCollector(reader, "run", "child")
	collector.censusForTest = func(context.Context, *pgx.Conn) (identityCensus, error) { return evidenceCensus(identity), nil }
	collector.contentionForTest = func(context.Context, *pgx.Conn, observerScope, []int32, []uint32) ([]retryContention, error) {
		appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity))
		return []retryContention{{At: at(10), End: at(11), PID: 7, Transaction: "3/19", Holder: 11,
			Relation: thingsOID, LockType: "relation", Mode: "ShareLock"}}, nil
	}
	contention, err := collector.contention(context.Background(), nil, observerScope{}, nil, []uint32{11})
	if err != nil {
		t.Fatal(err)
	}
	if len(contention.raw) != 1 || len(contention.qualifiedRead.raw.Backends) != 0 ||
		len(finalIdentityCandidates([]qualifiedRead{contention.qualifiedRead}, "run", "child")) != 0 {
		t.Fatalf("contention rows supplied an invented Q activity presence witness: %+v", contention)
	}
}
