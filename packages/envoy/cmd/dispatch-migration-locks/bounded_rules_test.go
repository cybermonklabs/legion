package main

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestOneTableChangedForeignKeyPair(t *testing.T) {
	t.Parallel()
	first, second, third := savedTable(101, "first"), savedTable(102, "second"), savedTable(103, "third")
	original := foreignKey{OID: 201, TableOID: first.OID, ReferencedOID: second.OID}
	replacement := foreignKey{OID: 202, TableOID: second.OID, ReferencedOID: first.OID}
	other := foreignKey{OID: 203, TableOID: first.OID, ReferencedOID: third.OID}
	for _, row := range []struct {
		name   string
		before []foreignKey
		after  []foreignKey
		locked []savedRelation
		want   string
	}{
		{"added", []foreignKey{}, []foreignKey{original}, []savedRelation{first, second}, statusPass},
		{"dropped", []foreignKey{original}, []foreignKey{}, []savedRelation{first, second}, statusPass},
		{"unchanged", []foreignKey{original}, []foreignKey{original}, []savedRelation{first, second}, statusFail},
		{"added_and_dropped", []foreignKey{}, []foreignKey{}, []savedRelation{first, second}, statusFail},
		{"replaced_same_unordered_pair", []foreignKey{original}, []foreignKey{replacement}, []savedRelation{first, second}, statusPass},
		{"different_pairs", []foreignKey{original}, []foreignKey{other}, []savedRelation{first, second}, statusFail},
		{"two_added_keys_different_pairs", []foreignKey{}, []foreignKey{original, other}, []savedRelation{first, second}, statusFail},
		{"third_locked_table", []foreignKey{}, []foreignKey{original}, []savedRelation{first, second, third}, statusFail},
		{"unrelated_pair", []foreignKey{}, []foreignKey{other}, []savedRelation{first, second}, statusFail},
		{"one_locked_endpoint", []foreignKey{}, []foreignKey{original}, []savedRelation{first}, statusPass},
		{"missing_catalog", nil, []foreignKey{original}, []savedRelation{first, second}, statusIncomplete},
		{"missing_endpoint", []foreignKey{}, []foreignKey{{OID: 201, TableOID: 101}}, []savedRelation{first, second}, statusFail},
		{"self_key_and_unrelated_table", []foreignKey{}, []foreignKey{{OID: 204, TableOID: 101, ReferencedOID: 101}}, []savedRelation{first, second}, statusFail},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			catalog := func(keys []foreignKey) map[uint32]foreignKey {
				if keys == nil {
					return nil
				}
				result := make(map[uint32]foreignKey, len(keys))
				for _, key := range keys {
					result[key.OID] = key
				}
				return result
			}
			tx := transactionFact{Label: "transaction", ForeignKeys: changedForeignKeys(catalog(row.before), catalog(row.after))}
			for _, table := range row.locked {
				tx.Locks = append(tx.Locks, existingLock{Relation: table, Mode: shareRowExclusive})
			}
			v := verdict{Rule: ruleOneTable}
			judgeOneTable(migrationFacts{Transactions: []transactionFact{tx}}, &v)
			if v.status() != row.want {
				t.Errorf("one-table=%s, want %s: %+v", v.status(), row.want, v)
			}
		})
	}
}

func TestChangedForeignKeysComparesByOIDPresenceOnly(t *testing.T) {
	t.Parallel()
	before := map[uint32]foreignKey{
		201: {OID: 201, TableOID: 101, ReferencedOID: 102},
		202: {OID: 202, TableOID: 101, ReferencedOID: 102},
	}
	after := map[uint32]foreignKey{
		202: {OID: 202, TableOID: 101, ReferencedOID: 102},
		203: {OID: 203, TableOID: 101, ReferencedOID: 103},
	}
	changes := changedForeignKeys(before, after)
	if changes == nil || !slices.Equal(changes.Before, []foreignKey{before[201]}) || !slices.Equal(changes.After, []foreignKey{after[203]}) {
		t.Fatalf("changes=%+v, want dropped oid 201 and added oid 203 alone", changes)
	}
}

func TestStatementBoundUsesExistingTableLocks(t *testing.T) {
	t.Parallel()
	table := savedTable(101, "existing")
	index := savedTable(102, "existing_id")
	index.Kind, index.TableOID = "i", table.OID
	view := savedTable(103, "view")
	view.Kind = "v"
	materialized := savedTable(104, "materialized")
	materialized.Kind = "m"
	partitioned := savedTable(105, "partitioned")
	partitioned.Kind = "p"
	for _, row := range []struct {
		name     string
		relation savedRelation
		mode     string
		bound    time.Duration
		observed bool
		want     string
	}{
		{"unlimited", table, share, 0, true, statusFail},
		{"one_second", table, share, time.Second, true, statusPass},
		{"shorter", table, shareRowExclusive, 750 * time.Millisecond, true, statusPass},
		{"above_one_second", table, exclusive, 1001 * time.Millisecond, true, statusFail},
		{"runner_default", table, accessExclusive, 5 * time.Minute, true, statusFail},
		{"missing_setting", table, share, 0, false, statusIncomplete},
		{"index_local_unlimited", index, accessExclusive, 0, true, statusPass},
		{"index_local_missing_setting", index, accessExclusive, 0, false, statusPass},
		{"validate_constraint", table, shareUpdateExclusive, 120 * time.Second, true, statusPass},
		{"ordinary_write", table, rowExclusive, 5 * time.Minute, true, statusPass},
		{"view_is_not_table", view, accessExclusive, 0, true, statusPass},
		{"materialized_view_is_not_table", materialized, accessExclusive, 0, true, statusPass},
		{"partitioned_table_unlimited", partitioned, share, 0, true, statusFail},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			facts := migrationFacts{Transactions: heldInOneTransaction(existingLock{Relation: row.relation, Mode: row.mode})}
			if row.observed {
				facts.StatementTimeout = &row.bound
				facts.Transactions[0].StatementTimeout = &row.bound
			} else {
				facts.Transactions[0].StatementTimeout = nil
			}
			v := verdict{Rule: ruleStatementBound}
			judgeStatementBound(facts, &v)
			if v.status() != row.want {
				t.Errorf("statement-bound=%s, want %s: %+v", v.status(), row.want, v)
			}
			if row.want == statusFail && (!strings.Contains(strings.Join(v.Failures, " "), "statement-bound=") || !strings.Contains(strings.Join(v.Failures, " "), row.relation.name())) {
				t.Errorf("statement refusal omits the effective bound or saved table: %+v", v)
			}
		})
	}
}

func TestStatementBoundDoesNotBorrowAnotherTransactionsSetting(t *testing.T) {
	t.Parallel()
	first, second := savedTable(101, "first"), savedTable(102, "second")
	short, unlimited := time.Second, time.Duration(0)
	facts := migrationFacts{
		StatementTimeout: &short,
		Transactions: []transactionFact{
			{Label: "captured", StatementTimeout: &short, Locks: []existingLock{{Relation: first, Mode: share}}},
			{Label: "under sessions", Locks: []existingLock{{Relation: second, Mode: share}}},
		},
	}
	v := verdict{Rule: ruleStatementBound}
	judgeStatementBound(facts, &v)
	if v.status() != statusIncomplete {
		t.Errorf("missing transaction setting=%s, want INCOMPLETE: %+v", v.status(), v)
	}
	facts.Transactions[1].StatementTimeout = &unlimited
	v = verdict{Rule: ruleStatementBound}
	judgeStatementBound(facts, &v)
	if v.status() != statusFail {
		t.Errorf("unlimited second transaction=%s, want FAIL: %+v", v.status(), v)
	}
}

func TestStatementBoundDoesNotQualifyTheStoresPreSQLRequest(t *testing.T) {
	t.Parallel()
	facts := safeFacts()
	facts.Migration = documentBlockPositionMigration
	bound := time.Second
	facts.StatementTimeout, facts.Transactions[0].StatementTimeout = &bound, &bound
	v := verdict{Rule: ruleStatementBound}
	judgeStatementBound(facts, &v)
	if v.status() != statusIncomplete || !strings.Contains(strings.Join(v.Incomplete, " "), "pre-SQL") {
		t.Errorf("pre-SQL request=%s, want INCOMPLETE naming missing request-time evidence: %+v", v.status(), v)
	}
}

func TestStatementBoundReportsStrongestTableModeOnce(t *testing.T) {
	t.Parallel()
	table := savedTable(101, "existing")
	over := 5 * time.Minute
	facts := migrationFacts{
		StatementTimeout: &over,
		Transactions: []transactionFact{{
			Label:            "transaction",
			StatementTimeout: &over,
			Locks: []existingLock{
				{Relation: table, Mode: share},
				{Relation: table, Mode: accessExclusive},
				{Relation: table, Mode: shareRowExclusive},
			},
		}},
	}
	v := verdict{Rule: ruleStatementBound}
	judgeStatementBound(facts, &v)
	if v.status() != statusFail || len(v.Failures) != 1 || !strings.Contains(v.Failures[0], accessExclusive) {
		t.Fatalf("statement-bound = %+v, want one failure naming %s", v, accessExclusive)
	}
}

func TestHoldRejectsSQLStartBoundForPreSQLDocumentBlocksLock(t *testing.T) {
	t.Parallel()
	facts := safeFacts()
	facts.Migration = documentBlockPositionMigration
	v := verdict{Rule: ruleHold}
	judgeHold(facts, &v)
	if v.status() != statusIncomplete {
		t.Errorf("hold without ElapsedFromBegin = %s, want INCOMPLETE: %+v", v.status(), v)
	}
	facts.ElapsedFromBegin = true
	v = verdict{Rule: ruleHold}
	judgeHold(facts, &v)
	if v.status() != statusPass {
		t.Errorf("hold with ElapsedFromBegin = %s, want PASS: %+v", v.status(), v)
	}
}

func TestBoundedReportOrderAndForeignKeyHoldRemedy(t *testing.T) {
	t.Parallel()
	first, second := savedTable(101, "child"), savedTable(102, "parent")
	bound := time.Second
	facts := migrationFacts{
		Migration:        "20261227000003_fk.up.sql",
		LockTimeout:      500 * time.Millisecond,
		StatementTimeout: &bound,
		Elapsed:          40 * time.Millisecond,
		Transactions: []transactionFact{{
			Label:            "transaction",
			StatementTimeout: &bound,
			ForeignKeys:      &foreignKeyChanges{After: []foreignKey{{OID: 201, TableOID: first.OID, ReferencedOID: second.OID}}},
			Locks:            []existingLock{{Relation: first, Mode: shareRowExclusive}, {Relation: second, Mode: shareRowExclusive}},
		}},
		Tables: []tableFact{strongTable(first), strongTable(second)},
	}
	got := judge(facts)
	wantRules := []string{ruleOneTable, ruleStatementBound, ruleReaderWait, ruleWriterBound, ruleHold}
	var gotRules []string
	for _, v := range got.Verdicts {
		gotRules = append(gotRules, v.Rule)
	}
	if !slices.Equal(gotRules, wantRules) || !got.passed() {
		t.Fatalf("rules=%v summary=%s passed=%t, want %v passing", gotRules, got.summary(), got.passed(), wantRules)
	}
	facts.Tables[0].Holds[0].Upper = 550 * time.Millisecond
	failed := judge(facts)
	if failed.summary() != "PASS PASS PASS PASS FAIL" || failed.passed() {
		t.Fatalf("over-bound first endpoint summary=%s, want hold failure alone", failed.summary())
	}
	if !strings.Contains(strings.Join(failed.Verdicts[4].Failures, " "), "shorter lock_timeout below 500ms") {
		t.Errorf("foreign-key hold failure does not name shorter lock_timeout remedy: %+v", failed.Verdicts[4].Failures)
	}
}
