package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestB9ContentionAttemptsRefusesAmbiguousMultiWait(t *testing.T) {
	t.Parallel()
	const name = "20261226170000_multi_wait.up.sql"
	base := time.Date(2026, 12, 26, 17, 0, 0, 0, time.UTC)
	things := relationInfo{OID: 17000, Name: "things", Schema: "public", Relname: "things", Kind: "r"}
	other := relationInfo{OID: 17001, Name: "other", Schema: "public", Relname: "other", Kind: "r"}
	migration := &target{
		Migration: pgmigrate.Migration{Name: name},
		Catalog: catalog{
			byOID:  map[uint32]relationInfo{things.OID: things, other.OID: other},
			byName: map[string]relationInfo{things.Name: things, other.Name: other},
		},
		Statements: []pgmigrate.StatementLock{
			statementOf("select from things", "things", "AccessShareLock", 100*time.Millisecond),
			statementOf("update things set kind='x'", "things", "RowExclusiveLock", 2*time.Second),
		},
	}
	reason := (&pgmigrate.LockTimeoutError{
		Migration: name,
		Timeout:   pgmigrate.LockTimeout,
		Wait:      &pgmigrate.LockWait{LockType: "relation", Mode: "RowExclusiveLock", Object: "things"},
	}).Error()
	attempts := []childAttempt{{
		At: base.Add(3 * time.Second), Key: "migration", Name: name, Attempt: 1,
		Phase: phaseSQL, LockTimeout: "5000ms", Reason: reason,
	}}

	t.Run("one_observed_shape_across_polls_and_holders", func(t *testing.T) {
		t.Parallel()
		waits := []retryContention{
			{At: base.Add(100 * time.Millisecond), End: base.Add(110 * time.Millisecond), PID: 70, Transaction: "7/1", Holder: 80, Relation: things.OID, LockType: "relation", Mode: "RowExclusiveLock"},
			{At: base.Add(900 * time.Millisecond), End: base.Add(910 * time.Millisecond), PID: 70, Transaction: "7/1", Holder: 80, Relation: things.OID, LockType: "relation", Mode: "RowExclusiveLock"},
			{At: base.Add(900 * time.Millisecond), End: base.Add(910 * time.Millisecond), PID: 70, Transaction: "7/1", Holder: 81, Relation: things.OID, LockType: "relation", Mode: "RowExclusiveLock"},
		}
		e := readRetry(migration, runOptions{Relation: things, Holders: []string{holdAccessExclusive}}, childRun{Attempts: attempts})
		e.attachContention(migration, waits, []uint32{80, 81})
		if len(e.Contention) != 1 || e.Contention[0].Mode != "RowExclusiveLock" ||
			!e.boundsKnown() || e.Bounds[0].Bound != 2*time.Second {
			t.Fatalf("single-shape attribution = contention %+v bounds %+v; want 2s bound", e.Contention, e.Bounds)
		}
	})

	for _, tc := range []struct {
		name string
		edit func(*retryContention)
	}{
		{"two_transparent_shapes", func(wait *retryContention) { wait.Mode = "AccessShareLock" }},
		{"different_relations", func(wait *retryContention) { wait.Relation = other.OID }},
		{"different_lock_types", func(wait *retryContention) { wait.LockType = "tuple" }},
		{"different_transactions", func(wait *retryContention) { wait.Transaction = "7/2" }},
		{"different_backends", func(wait *retryContention) { wait.PID = 71 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			early := retryContention{At: base.Add(50 * time.Millisecond), End: base.Add(100 * time.Millisecond),
				PID: 70, Transaction: "7/1", Holder: 80, Relation: things.OID, LockType: "relation", Mode: "RowExclusiveLock"}
			tc.edit(&early)
			terminal := retryContention{At: base.Add(1500 * time.Millisecond), End: base.Add(2900 * time.Millisecond),
				PID: 70, Transaction: "7/1", Holder: 80, Relation: things.OID, LockType: "relation", Mode: "RowExclusiveLock"}
			for _, waits := range [][]retryContention{{early, terminal}, {terminal, early}} {
				e := readRetry(migration, runOptions{Relation: things, Holders: []string{holdAccessExclusive}}, childRun{Attempts: attempts})
				e.attachContention(migration, waits, []uint32{80})
				if e.boundsKnown() {
					t.Fatalf("ambiguous attempt was credited: contention %+v bounds %+v", e.Contention, e.Bounds)
				}
			}
		})
	}

	t.Run("same_mode_with_different_request_bounds_stays_unresolved", func(t *testing.T) {
		t.Parallel()
		ambiguous := *migration
		ambiguous.Statements = append(slices.Clone(migration.Statements),
			statementOf("update things set kind='y'", "things", "RowExclusiveLock", time.Second))
		waits := []retryContention{{
			At: base.Add(1500 * time.Millisecond), End: base.Add(2900 * time.Millisecond),
			PID: 70, Transaction: "7/1", Holder: 80, Relation: things.OID, LockType: "relation", Mode: "RowExclusiveLock",
		}}
		e := readRetry(&ambiguous, runOptions{Relation: things, Holders: []string{holdAccessExclusive}}, childRun{Attempts: attempts})
		e.attachContention(&ambiguous, waits, []uint32{80})
		if e.boundsKnown() || len(e.Bounds) != 1 || e.Bounds[0].Known {
			t.Fatalf("indistinguishable requests with different bounds were credited: %+v", e.Bounds)
		}
	})
}

func TestB10StructuredPhaseIgnoresMigrationControlledReasonSubstrings(t *testing.T) {
	t.Parallel()
	const spoofedName = "20261226171500_(the first lock's copy).up.sql"
	reason := (&pgmigrate.LockTimeoutError{
		Migration: spoofedName,
		Timeout:   pgmigrate.LockTimeout,
		Wait:      &pgmigrate.LockWait{LockType: "relation", Mode: "AccessExclusiveLock", Object: `(the first lock's 2s)`},
	}).Error()

	t.Run("structured_phase_controls_sql_attribution", func(t *testing.T) {
		t.Parallel()
		line, err := json.Marshal(map[string]any{
			"migration":    spoofedName,
			"attempt":      1,
			"lock_timeout": "5000ms",
			"phase":        phaseSQL,
			"reason":       reason,
		})
		if err != nil {
			t.Fatal(err)
		}
		attempts, _, _ := readChildLog(string(line))
		if len(attempts) != 1 || attempts[0].Phase != phaseSQL {
			t.Fatalf("structured phase = %+v, want %q", attempts, phaseSQL)
		}
		target := &target{Migration: pgmigrate.Migration{Name: spoofedName}}
		retry := readRetry(target, runOptions{Relation: relationInfo{Name: "things"}}, childRun{Attempts: attempts, Exit: 1})
		if !slices.Equal(retry.Phases, []string{phaseSQL}) || retry.boundsKnown() {
			t.Fatalf("spoofed filename bypassed SQL bound resolution: %+v", retry)
		}
	})

	t.Run("structured_non_sql_phases_preserved", func(t *testing.T) {
		t.Parallel()
		for _, want := range []string{phaseFirstLock, phaseIndexBuild, phaseConcurrentDrop} {
			line, err := json.Marshal(map[string]any{
				"migration":    "20261226171501_ordinary.up.sql",
				"attempt":      1,
				"lock_timeout": "1000ms",
				"phase":        want,
				"reason":       "opaque reason without phase substrings",
			})
			if err != nil {
				t.Fatal(err)
			}
			attempts, _, _ := readChildLog(string(line))
			if len(attempts) != 1 || attempts[0].Phase != want {
				t.Fatalf("phase %q parsed as %+v", want, attempts)
			}
		}
	})

	t.Run("missing_phase_stays_unresolved", func(t *testing.T) {
		t.Parallel()
		line, err := json.Marshal(map[string]any{
			"migration":    spoofedName,
			"attempt":      1,
			"lock_timeout": "5000ms",
			"reason":       reason,
		})
		if err != nil {
			t.Fatal(err)
		}
		attempts, _, _ := readChildLog(string(line))
		if len(attempts) != 1 || attempts[0].Phase != "" {
			t.Fatalf("missing structured phase was inferred from reason: %+v", attempts)
		}
		migration := &target{Migration: pgmigrate.Migration{Name: spoofedName}}
		retry := readRetry(migration, runOptions{Relation: relationInfo{Name: "things"}}, childRun{Attempts: attempts, Exit: 1})
		if retry.boundsKnown() || len(retry.Bounds) != 1 || retry.Bounds[0].Known {
			t.Fatalf("missing phase acquired a known bound: %+v", retry.Bounds)
		}
	})

	t.Run("unknown_structured_phase_stays_unresolved", func(t *testing.T) {
		t.Parallel()
		line, err := json.Marshal(map[string]any{
			"migration":    "20261226171502_unknown.up.sql",
			"attempt":      1,
			"lock_timeout": "5000ms",
			"phase":        "unknown-phase",
			"reason":       reason,
		})
		if err != nil {
			t.Fatal(err)
		}
		attempts, _, _ := readChildLog(string(line))
		target := &target{Migration: pgmigrate.Migration{Name: "20261226171502_unknown.up.sql"}}
		retry := readRetry(target, runOptions{Relation: relationInfo{Name: "things"}}, childRun{Attempts: attempts, Exit: 1})
		if retry.boundsKnown() || len(retry.Bounds) != 1 || retry.Bounds[0].Known {
			t.Fatalf("unknown phase acquired a known bound: %+v", retry.Bounds)
		}
	})
}

func TestB13ContradictoryLockRowsRemainUnresolvedAndRecordObligation(t *testing.T) {
	t.Parallel()
	identity := evidenceIdentity(7, 2000000)
	incarnation := incarnationKey{Run: "run", Child: "child", backendIdentity: identity}
	txKey := applyingTxKey{incarnation: incarnation, transaction: "3/19"}
	census := evidenceCensus(identity)

	t.Run("same_transaction_grant_and_wait_conflict", func(t *testing.T) {
		t.Parallel()
		ledger, reader := evidenceLedger(t)
		appendEvidenceRecord(t, ledger, evidenceRecord(1, 1, identity))
		collector := newOwnershipCollector(reader, "run", "child")

		first := evidenceRead(t, collector, census, census, evidenceObservation(10, identity.PID, "3/19",
			open(identity.PID, "3/19"),
			relationRow(identity.PID, "3/19", thingsOID, "ShareLock", true)))
		if len(first.applyingRows()) != 2 || len(collector.unresolvedObligations()) != 0 ||
			!sampledApplyingIncarnations([]qualifiedRead{first})[incarnation] {
			t.Fatalf("baseline read did not qualify cleanly: %+v", first)
		}

		contradictory := evidenceRead(t, collector, census, census, evidenceObservation(20, identity.PID, "3/19",
			open(identity.PID, "3/19"),
			relationRow(identity.PID, "3/19", thingsOID, "ShareLock", true),
			waitingRow(identity.PID, "3/19", thingsOID, "ShareLock", 15)))
		if contradictory.rawTransactions[incarnation].coherent {
			t.Fatalf("contradictory read kept rawTransactions.coherent=true: %+v", contradictory.rawTransactions[incarnation])
		}
		if len(sampledApplyingIncarnations([]qualifiedRead{contradictory})) != 0 {
			t.Fatalf("sampledApplyingIncarnations accepted contradictory read: %+v", contradictory)
		}
		if state := stateForTransaction(contradictory, txKey); state.state != unresolved || state.reason != reasonAmbiguousTransaction {
			t.Fatalf("contradictory transaction state = %+v, want unresolved/%s", state, reasonAmbiguousTransaction)
		}
		if len(contradictory.applyingRows()) != 0 || len(contradictory.rowKeys) != 0 {
			t.Fatalf("contradictory read retained positive rows: applying=%+v rowKeys=%+v", contradictory.applyingRows(), contradictory.rowKeys)
		}
		for _, row := range contradictory.rows {
			if row.State != unresolved || row.Reason != reasonAmbiguousTransaction {
				t.Fatalf("contradictory row attribution = %+v, want unresolved/%s", row, reasonAmbiguousTransaction)
			}
		}
		obligations := collector.unresolvedObligations()
		if len(obligations) != 1 || !strings.Contains(obligations[0], "lock 16968/relation/ShareLock contention=false granted=false") {
			t.Fatalf("contradictory wait obligation = %v, want one unseen ShareLock wait obligation", obligations)
		}
	})

	t.Run("post_alias_cleared_grant_and_wait_conflict", func(t *testing.T) {
		t.Parallel()
		ledger, reader := evidenceLedger(t)
		appendEvidenceRecord(t, ledger, evidenceRecord(1, 1, identity))
		collector := newOwnershipCollector(reader, "run", "child")

		_ = evidenceRead(t, collector, census, census, evidenceObservation(10, identity.PID, "3/19",
			open(identity.PID, "3/19"),
			relationRow(identity.PID, "3/19", thingsOID, "ShareLock", true)))

		contradictory := evidenceRead(t, collector, census, census, evidenceObservation(20, identity.PID, "3/19",
			open(identity.PID, "3/19"),
			relationRow(identity.PID, "3/0", thingsOID, "ShareLock", true),
			waitingRow(identity.PID, "3/19", thingsOID, "ShareLock", 15)))
		if contradictory.rawTransactions[incarnation].coherent ||
			len(sampledApplyingIncarnations([]qualifiedRead{contradictory})) != 0 ||
			len(contradictory.applyingRows()) != 0 {
			t.Fatalf("post-alias contradictory read qualified: coherent=%t applying=%+v",
				contradictory.rawTransactions[incarnation].coherent, contradictory.applyingRows())
		}
		obligations := collector.unresolvedObligations()
		if !slices.ContainsFunc(obligations, func(s string) bool {
			return strings.Contains(s, "lock 16968/relation/ShareLock contention=false granted=false")
		}) {
			t.Fatalf("post-alias contradictory wait dropped its obligation: %v", obligations)
		}
	})
}

func TestB14UngrantedVirtualXIDWaitRecordsAndDischargesObligation(t *testing.T) {
	t.Parallel()
	identity := evidenceIdentity(98, 2000000)
	census := evidenceCensus(identity)
	ledger, reader := evidenceLedger(t)
	collector := newOwnershipCollector(reader, "run", "child")

	vxidWait := lockRow{
		PID:         identity.PID,
		Transaction: "20/4",
		VirtualXID:  "19/2",
		LockType:    "virtualxid",
		Mode:        "ShareLock",
		Granted:     false,
		WaitStart:   atPointer(8),
	}
	unqualifiedRaw := evidenceObservation(10, identity.PID, "20/4",
		open(identity.PID, "20/4"),
		vxidWait)

	collector.censusForTest = func(context.Context, *pgx.Conn) (identityCensus, error) {
		return census, nil
	}
	_, err := collector.read(context.Background(), nil, observerScope{}, nil, 0,
		func(context.Context, *pgx.Conn, observerScope, []int32, uint32) (observation, error) {
			appendEvidenceRecord(t, ledger, evidenceRecord(1, 1, identity))
			return unqualifiedRaw, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	obligations := collector.unresolvedObligations()
	if len(obligations) != 1 || !strings.Contains(obligations[0], "lock 0/virtualxid/ShareLock contention=false granted=false") {
		t.Fatalf("ungranted virtualxid wait obligations = %v, want one obligation for 0/virtualxid/ShareLock granted=false", obligations)
	}

	qualified := evidenceRead(t, collector, census, census, evidenceObservation(20, identity.PID, "20/4",
		open(identity.PID, "20/4"),
		vxidWait))
	if len(qualified.applyingRows()) != 2 {
		t.Fatalf("qualified virtualxid read applying rows = %+v, want 2", qualified.applyingRows())
	}
	if obligations = collector.unresolvedObligations(); len(obligations) != 0 {
		t.Fatalf("matching qualified virtualxid wait did not discharge obligation: %v", obligations)
	}
}

func TestFailedPostQueryReadsKeepRawEvidenceWithoutPositiveCredit(t *testing.T) {
	t.Parallel()
	identity := evidenceIdentity(7, 2000000)
	incarnation := incarnationKey{Run: "run", Child: "child", backendIdentity: identity}
	census := evidenceCensus(identity)
	raw := evidenceObservation(10, identity.PID, "3/19", open(identity.PID, "3/19"),
		relationRow(identity.PID, "3/19", thingsOID, "ShareLock", true))
	for _, fault := range []string{"none", "census_b", "ledger_end", "reconciliation"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			ledger, reader := evidenceLedger(t)
			appendEvidenceRecord(t, ledger, evidenceRecord(1, 1, identity))
			collector := newOwnershipCollector(reader, "run", "child")
			censuses := 0
			collector.censusForTest = func(context.Context, *pgx.Conn) (identityCensus, error) {
				censuses++
				if fault == "census_b" && censuses == 2 {
					return identityCensus{}, errors.New("post-query census failed")
				}
				return census, nil
			}
			var probes []backendIdentity
			if fault == "reconciliation" {
				probe := identity
				probe.DatabaseOID++
				probes = []backendIdentity{probe}
			}
			read, err := collector.read(t.Context(), nil, observerScope{}, probes, 0,
				func(context.Context, *pgx.Conn, observerScope, []int32, uint32) (observation, error) {
					if fault == "ledger_end" {
						appendEvidenceRecord(t, ledger, evidenceRecord(2, 2, identity))
					}
					return raw, nil
				})
			if fault == "none" {
				if err != nil || read.readError != "" || len(read.applyingRows()) != 2 ||
					!sampledApplyingBackends([]qualifiedRead{read})[incarnation] ||
					!sampledApplyingIncarnations([]qualifiedRead{read})[incarnation] {
					t.Fatalf("successful read lost positive evidence: error %v read %+v", err, read)
				}
				return
			}
			if err == nil || read.readError == "" {
				t.Fatalf("failed read lost its diagnostic error: error %v read %+v", err, read)
			}
			if len(read.applyingRows()) != 0 || len(sampledApplyingBackends([]qualifiedRead{read})) != 0 ||
				len(sampledApplyingIncarnations([]qualifiedRead{read})) != 0 {
				t.Fatalf("failed read supplied positive evidence: %+v", read)
			}
			data, err := json.Marshal(read)
			if err != nil {
				t.Fatal(err)
			}
			var captured struct {
				ReadError string      `json:"read_error"`
				Raw       observation `json:"raw"`
			}
			if err := json.Unmarshal(data, &captured); err != nil {
				t.Fatal(err)
			}
			if captured.ReadError != read.readError || len(captured.Raw.Locks) != 2 || !captured.Raw.Start.Equal(raw.Start) {
				t.Fatalf("diagnostic serialization lost failed read evidence: %+v", captured)
			}
		})
	}
}
