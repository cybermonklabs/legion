package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestRetryCatalogRowBoundsRequireTheExactIndexRename(t *testing.T) {
	t.Parallel()
	const name = "rename.up.sql"
	table := relationInfo{OID: 17000, Name: "things", Schema: "public", Relname: "things", Kind: "r"}
	index := relationInfo{OID: 17001, Name: "things_idx", Schema: "public", Relname: "things_idx", Kind: "i", Parent: table.OID}
	other := relationInfo{OID: 17002, Name: "other_idx", Schema: "public", Relname: "other_idx", Kind: "i", Parent: table.OID}
	cat := catalog{byOID: map[uint32]relationInfo{table.OID: table, index.OID: index, other.OID: other}, byName: map[string]relationInfo{table.Name: table, index.Name: index, other.Name: other}}
	child := childRun{Attempts: []childAttempt{{Key: "migration", Name: name, Attempt: 1, Phase: phaseSQL, LockTimeout: "5s"}}}
	for _, row := range []struct {
		name, sql string
		known     bool
	}{
		{"same_index", "alter index things_idx rename to renamed_idx", true},
		{"other_index", "alter index other_idx rename to renamed_idx", false},
		{"not_a_rename", "lock table things in share update exclusive mode", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			statement := statementOf(row.sql, "things", "ShareUpdateExclusiveLock", 500*time.Millisecond)
			target := &target{Migration: pgmigrate.Migration{Name: name}, Catalog: cat, Statements: []pgmigrate.StatementLock{statement}}
			e := readRetry(target, runOptions{Relation: index, Holders: []string{holdCatalogRow}}, child)
			e.Contention = []attemptContention{{Attempt: 1, retryContention: retryContention{LockType: "transactionid", Mode: "ShareLock", Holder: 80}}}
			e.resolveBounds(target)
			if len(e.Bounds) != 1 || e.Bounds[0].Known != row.known || row.known && e.Bounds[0].Bound != 500*time.Millisecond {
				t.Fatalf("catalog-row attribution: %+v", e.Bounds)
			}
			if e.Contention[0].LockType != "transactionid" || e.Contention[0].Mode != "ShareLock" {
				t.Fatalf("actual contention was relabeled: %+v", e.Contention)
			}
		})
	}
}

func TestRetryContentionIsAttachedBeforeBoundsQualify(t *testing.T) {
	t.Parallel()
	const name = "observed_bound.up.sql"
	at := time.Date(2026, 12, 26, 14, 0, 0, 0, time.UTC)
	relation := relationInfo{OID: 17000, Name: "things", Schema: "public", Relname: "things", Kind: "r"}
	target := &target{Migration: pgmigrate.Migration{Name: name},
		Catalog: catalog{byOID: map[uint32]relationInfo{relation.OID: relation}, byName: map[string]relationInfo{relation.Name: relation}},
		Statements: []pgmigrate.StatementLock{
			statementOf("select from things", "things", "AccessShareLock", 100*time.Millisecond),
			statementOf("update things set kind='x'", "things", "RowExclusiveLock", 300*time.Millisecond),
		}}
	child := childRun{Attempts: []childAttempt{
		{At: at.Add(time.Second), Key: "migration", Name: name, Attempt: 1, Phase: phaseSQL, LockTimeout: "5s"},
		{At: at.Add(2 * time.Second), Key: "migration", Name: name, Attempt: 2, Phase: phaseSQL, LockTimeout: "5s"},
	}}
	waits := []retryContention{
		{At: at.Add(time.Millisecond), End: at.Add(2 * time.Millisecond), PID: 70, Transaction: "7/1", Holder: 80, Relation: relation.OID, LockType: "relation", Mode: "AccessShareLock"},
		{At: at.Add(time.Second + time.Millisecond), End: at.Add(time.Second + 2*time.Millisecond), PID: 71, Transaction: "7/2", Holder: 80, Relation: relation.OID, LockType: "relation", Mode: "RowExclusiveLock"},
	}
	e := readRetry(target, runOptions{Relation: relation, Holders: []string{holdAccessExclusive}}, child)
	e.attachContention(target, waits, []uint32{80})
	if !e.boundsKnown() || len(e.Contention) != 2 || e.Bounds[0].Bound != 100*time.Millisecond || e.Bounds[1].Bound != 300*time.Millisecond {
		t.Fatalf("observed per-attempt modes did not resolve bounds: %+v", e)
	}
	e.attachContention(target, waits[:1], []uint32{80})
	if e.boundsKnown() || e.Bounds[1].Known {
		t.Fatalf("missing attempt evidence qualified: %+v", e)
	}
}

func TestInactiveDependenciesCannotSupplyExecutableGateEvidence(t *testing.T) {
	t.Parallel()
	for _, inactive := range []bool{true, false} {
		request := statementOf("dependent code", "messages", "AccessExclusiveLock", 20*time.Second)
		request.Requests[0].Inactive = inactive
		relation := relationInfo{OID: 17000, Name: "messages", Schema: "public", Relname: "messages", Kind: "r"}
		cat := catalog{byOID: map[uint32]relationInfo{relation.OID: relation}, byName: map[string]relationInfo{relation.Name: relation}}
		target := &target{Statements: []pgmigrate.StatementLock{request}, Catalog: cat}
		selection := selectRelations(target.Statements, nil, cat)
		if !selection.names()["messages"] {
			t.Fatal("inactive dependency lost holder inventory")
		}
		j := judgement{Statements: target.Statements, Catalog: cat, Kept: selection.names(), List: everyPageList{"messages": {Relation: "messages", Source: "shell"}}}
		if j.everyPageList().passed() != inactive || j.writeBound().passed() != inactive || (refusedBound(target) == "") != inactive {
			t.Fatalf("inactive=%t promoted inventory to execution: page=%+v write=%+v refusal=%s", inactive, j.everyPageList(), j.writeBound(), refusedBound(target))
		}
		wantBudget := 70 * time.Second
		if inactive {
			wantBudget = proofMinBudget
		}
		if proofBudget(target) != wantBudget {
			t.Errorf("inactive=%t budget=%s want=%s", inactive, proofBudget(target), wantBudget)
		}
		j.Transactions = []observedTransaction{{Locks: []observedLock{{Relation: "messages", Mode: "AccessExclusiveLock", Granted: true}}}}
		if j.everyPageList().passed() || inactive && j.writeBound().passed() {
			t.Fatal("actual observed lock was erased with inactive static evidence")
		}
	}
}
