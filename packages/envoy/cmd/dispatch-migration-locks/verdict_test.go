package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"
)

func savedTable(oid uint32, name string) savedRelation {
	return savedRelation{
		relationIdentity: relationIdentity{OID: oid, Schema: "public", Name: name, Kind: "r", Owner: "applier"},
		RootOID:          oid, RootName: "public." + name,
	}
}

func witnessed(phase string, waited time.Duration) probeFact {
	return probeFact{Phase: phase, Blocked: true, Waited: waited}
}

func strongTable(relation savedRelation) tableFact {
	quick := []probeFact{witnessed(phaseQueued, 20*time.Millisecond), witnessed(phaseGranted, 20*time.Millisecond)}
	return tableFact{Relation: relation, Readers: slices.Clone(quick), Writers: slices.Clone(quick),
		Holds: []holdFact{{Upper: 30 * time.Millisecond}}}
}

func heldInOneTransaction(locks ...existingLock) []transactionFact {
	oneSecond := time.Second
	return []transactionFact{{Label: "transaction", Locks: locks, ForeignKeys: &foreignKeyChanges{}, StatementTimeout: &oneSecond}}
}

func safeFacts() migrationFacts {
	existing := savedTable(101, "existing")
	oneSecond := time.Second
	return migrationFacts{
		Migration:        "20261227000001_safe.up.sql",
		LockTimeout:      500 * time.Millisecond,
		StatementTimeout: &oneSecond,
		Elapsed:          40 * time.Millisecond,
		Transactions:     heldInOneTransaction(existingLock{Relation: existing, Mode: shareRowExclusive}),
		Tables:           []tableFact{strongTable(existing)},
	}
}

func TestEachVerdictFailsAlone(t *testing.T) {
	t.Parallel()
	first, second := savedTable(101, "existing"), savedTable(102, "another")
	partition := savedTable(104, "text_trees_v1")
	partition.RootOID, partition.RootName = 90, "public.text_trees"
	view := savedTable(105, "existing_view")
	view.Kind = "v"
	index := savedTable(106, "existing_id")
	index.Kind, index.TableOID = "i", first.OID
	catalogTable := savedTable(107, "pg_class")
	catalogTable.Schema, catalogTable.RootName = "pg_catalog", "pg_catalog.pg_class"
	materialized := savedTable(108, "existing_materialized")
	materialized.Kind = "m"

	const all = "PASS PASS PASS PASS PASS"
	for _, row := range []struct {
		name   string
		change func(*migrationFacts)
		want   string
	}{
		{"safe", func(*migrationFacts) {}, all},

		{"two_strong_tables_in_one_transaction", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{first, share}, existingLock{second, share})
			f.Tables = append(f.Tables, strongTable(second))
		}, "FAIL PASS PASS PASS PASS"},
		{"two_strong_tables_in_separate_transactions", func(f *migrationFacts) {
			oneSecond := time.Second
			f.Transactions = []transactionFact{
				{Label: "one", Locks: []existingLock{{first, share}}, StatementTimeout: &oneSecond},
				{Label: "two", Locks: []existingLock{{second, share}}, StatementTimeout: &oneSecond},
			}
			f.Tables = append(f.Tables, strongTable(second))
		}, all},
		{"two_ordinary_table_writes", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{first, rowExclusive}, existingLock{second, rowExclusive})
			f.Tables = []tableFact{{Relation: first, Completed: true}, {Relation: second, Completed: true}}
		}, all},
		{"share_update_exclusive_is_not_strong", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{first, shareUpdateExclusive}, existingLock{second, shareUpdateExclusive})
			f.Tables = []tableFact{{Relation: first, Completed: true}, {Relation: second, Completed: true}}
			f.LockTimeout = 5 * time.Second
		}, all},
		{"a_view_beside_its_table_is_one_table", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{first, accessExclusive}, existingLock{view, accessExclusive})
			f.Tables = append(f.Tables, strongTable(view))
		}, all},
		{"an_index_beside_its_table_is_one_table", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{first, accessExclusive}, existingLock{index, accessExclusive})
		}, all},

		{"statement_timeout_above_one_second", func(f *migrationFacts) {
			slow := 1001 * time.Millisecond
			f.StatementTimeout, f.Transactions[0].StatementTimeout = &slow, &slow
		}, "PASS FAIL PASS PASS PASS"},
		{"statement_timeout_zero", func(f *migrationFacts) {
			zero := time.Duration(0)
			f.StatementTimeout, f.Transactions[0].StatementTimeout = &zero, &zero
		}, "PASS FAIL PASS PASS PASS"},
		{"non_blocking_write_under_default_statement_timeout", func(f *migrationFacts) {
			fiveMinutes := 5 * time.Minute
			f.StatementTimeout = &fiveMinutes
			f.Transactions = []transactionFact{{Label: "transaction", Locks: []existingLock{{first, rowExclusive}}, StatementTimeout: &fiveMinutes}}
			f.Tables = []tableFact{{Relation: first, Completed: true}}
		}, all},

		{"reader_past_its_requests_bound", func(f *migrationFacts) {
			f.LockTimeout = 100 * time.Millisecond
			f.Tables[0].Readers[1].Waited = 601 * time.Millisecond
		}, "PASS PASS FAIL PASS PASS"},
		{"the_same_wait_under_a_longer_request_bound", func(f *migrationFacts) {
			f.LockTimeout = 400 * time.Millisecond
			f.Tables[0].Readers[1].Waited = 601 * time.Millisecond
		}, all},
		{"reader_timed_out", func(f *migrationFacts) { f.Tables[0].Readers[0].TimedOut = true }, "PASS PASS FAIL PASS PASS"},

		{"writer_blocking_request_above_500ms", func(f *migrationFacts) { f.LockTimeout = 501 * time.Millisecond }, "PASS PASS PASS FAIL PASS"},
		{"writer_blocking_request_without_a_bound", func(f *migrationFacts) { f.LockTimeout = 0 }, "PASS PASS PASS FAIL PASS"},
		{"queued_writer_past_500ms", func(f *migrationFacts) { f.Tables[0].Writers[0].TimedOut = true }, "PASS PASS PASS FAIL PASS"},
		{"granted_writer_past_500ms", func(f *migrationFacts) { f.Tables[0].Writers[1].Waited = 501 * time.Millisecond }, "PASS PASS PASS FAIL PASS"},

		{"hold_past_500ms_after_its_grant", func(f *migrationFacts) {
			f.Elapsed = 900 * time.Millisecond
			f.Tables[0].Holds[0].Upper = 501 * time.Millisecond
		}, "PASS PASS PASS PASS FAIL"},
		{"a_later_quick_run_does_not_erase_a_long_hold", func(f *migrationFacts) {
			f.Tables[0].Holds = []holdFact{{Upper: 700 * time.Millisecond}, {Upper: 10 * time.Millisecond}}
		}, "PASS PASS PASS PASS FAIL"},
		{"a_long_run_beside_another_runs_short_hold", func(f *migrationFacts) { f.Elapsed = 501 * time.Millisecond }, "PASS PASS PASS PASS INCOMPLETE"},
		{"a_long_run_with_no_lock_that_blocks", func(f *migrationFacts) {
			f.Elapsed = 900 * time.Millisecond
			f.Transactions = heldInOneTransaction(existingLock{first, rowExclusive})
			f.Tables = []tableFact{{Relation: first, Completed: true}}
		}, all},

		{"no_transaction_record", func(f *migrationFacts) { f.Transactions = nil }, "INCOMPLETE INCOMPLETE INCOMPLETE INCOMPLETE INCOMPLETE"},
		{"a_recorded_transaction_with_no_existing_lock", func(f *migrationFacts) {
			f.Transactions, f.Tables, f.LockTimeout = heldInOneTransaction(), nil, 5*time.Second
		}, all},
		{"a_missing_reader_probe", func(f *migrationFacts) { f.Tables[0].Readers = f.Tables[0].Readers[:1] }, "PASS PASS INCOMPLETE PASS PASS"},
		{"a_missing_writer_probe", func(f *migrationFacts) { f.Tables[0].Writers = f.Tables[0].Writers[1:] }, "PASS PASS PASS INCOMPLETE PASS"},
		{"an_unwitnessed_reader_probe", func(f *migrationFacts) { f.Tables[0].Readers[0].Blocked = false }, "PASS PASS INCOMPLETE PASS PASS"},
		{"a_touched_table_with_no_sessions", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{first, accessShare})
			f.Tables = nil
		}, "PASS PASS INCOMPLETE INCOMPLETE PASS"},
		{"a_writer_kept_waiting_with_no_strong_lock_recorded", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{first, accessShare})
			f.Tables = []tableFact{{Relation: first, Writers: []probeFact{{Phase: phaseQueued, Blocked: true, TimedOut: true}}}}
		}, "PASS PASS PASS FAIL PASS"},
		{"a_strong_index_lock_without_its_table", func(f *migrationFacts) {
			f.Transactions, f.Tables = heldInOneTransaction(existingLock{index, accessExclusive}), nil
		}, "PASS PASS INCOMPLETE INCOMPLETE PASS"},
		{"a_strong_index_with_direct_select_waits", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{index, accessExclusive}, existingLock{first, share})
			indexFact := strongTable(index)
			for i := range indexFact.Readers {
				indexFact.Readers[i].Request = lockRequest{Kind: "relation", OID: index.OID, Mode: accessShare}
			}
			f.Tables = append(f.Tables, indexFact)
		}, all},
		{"an_index_reader_waiting_on_its_table_is_not_an_index_witness", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{index, accessExclusive}, existingLock{first, share})
			indexFact := strongTable(index)
			for i := range indexFact.Readers {
				indexFact.Readers[i].Request = lockRequest{Kind: "relation", OID: first.OID, Mode: accessShare}
			}
			f.Tables = append(f.Tables, indexFact)
		}, "PASS PASS INCOMPLETE PASS PASS"},
		{"an_index_reader_that_passed_is_not_an_index_witness", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{index, accessExclusive}, existingLock{first, share})
			indexFact := strongTable(index)
			indexFact.Readers = []probeFact{{Phase: phaseQueued, Unblocked: true}, {Phase: phaseGranted, Unblocked: true}}
			f.Tables = append(f.Tables, indexFact)
		}, "PASS PASS INCOMPLETE PASS PASS"},
		{"an_index_writer_that_passed_is_not_an_index_witness", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{index, accessExclusive}, existingLock{first, share})
			indexFact := strongTable(index)
			for i := range indexFact.Readers {
				indexFact.Readers[i].Request = lockRequest{Kind: "relation", OID: index.OID, Mode: accessShare}
			}
			indexFact.Writers = []probeFact{{Phase: phaseQueued, Unblocked: true}, {Phase: phaseGranted, Unblocked: true}}
			f.Tables = append(f.Tables, indexFact)
		}, "PASS PASS PASS INCOMPLETE PASS"},
		{"a_read_only_materialized_view", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{materialized, accessExclusive})
			fact := strongTable(materialized)
			fact.WriterNotApplicable, fact.Writers = true, nil
			f.Tables = []tableFact{fact}
		}, all},
		{"a_materialized_view_still_needs_readers", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{materialized, accessExclusive})
			f.Tables = []tableFact{{Relation: materialized, WriterNotApplicable: true}}
		}, "PASS PASS INCOMPLETE PASS PASS"},
		{"a_materialized_view_still_needs_a_static_bound", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{materialized, accessExclusive})
			fact := strongTable(materialized)
			fact.WriterNotApplicable, fact.Writers = true, nil
			f.Tables, f.LockTimeout = []tableFact{fact}, 600*time.Millisecond
		}, "PASS PASS PASS FAIL PASS"},
		{"a_materialized_view_still_needs_a_hold_bound", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{materialized, accessExclusive})
			fact := strongTable(materialized)
			fact.WriterNotApplicable, fact.Writers = true, nil
			fact.Holds[0].Upper = 600 * time.Millisecond
			f.Tables = []tableFact{fact}
		}, "PASS PASS PASS PASS FAIL"},
		{"a_materialized_view_with_fabricated_writer_fails_incomplete", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{materialized, accessExclusive})
			fact := strongTable(materialized)
			fact.WriterNotApplicable = true
			f.Tables = []tableFact{fact}
		}, "PASS PASS PASS INCOMPLETE PASS"},
		{"an_ordinary_table_reported_not_applicable_fails_incomplete", func(f *migrationFacts) {
			f.Tables[0].WriterNotApplicable, f.Tables[0].Writers = true, nil
		}, "PASS PASS PASS INCOMPLETE PASS"},
		{"an_ordinary_table_with_probes_and_not_applicable_fails_incomplete", func(f *migrationFacts) {
			f.Tables[0].WriterNotApplicable = true
		}, "PASS PASS PASS INCOMPLETE PASS"},
		{"a_weakly_touched_ordinary_table_reported_not_applicable_fails_incomplete", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{first, accessShare})
			f.Tables = []tableFact{{Relation: first, Completed: true, WriterNotApplicable: true}}
		}, "PASS PASS PASS INCOMPLETE PASS"},
		{"a_partition_reported_not_applicable_fails_incomplete", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{partition, share})
			fact := strongTable(partition)
			fact.WriterNotApplicable, fact.Writers = true, nil
			f.Tables = []tableFact{fact}
		}, "PASS PASS PASS INCOMPLETE PASS"},
		{"a_plain_view_reported_not_applicable_fails_incomplete", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{view, accessExclusive})
			fact := strongTable(view)
			fact.WriterNotApplicable, fact.Writers = true, nil
			f.Tables = []tableFact{fact}
		}, "PASS PASS PASS INCOMPLETE PASS"},
		{"a_concurrent_index_lock_with_no_drop_witness", func(f *migrationFacts) {
			f.Transactions = []transactionFact{{Label: "concurrent operation", Locks: []existingLock{{index, accessExclusive}}}}
			f.Tables = nil
		}, "PASS PASS INCOMPLETE INCOMPLETE PASS"},
		{"an_index_lock_beside_another_indexs_drop", func(f *migrationFacts) {
			f.Transactions = []transactionFact{{Label: "concurrent operation", DroppedIndex: 999, Locks: []existingLock{{index, accessExclusive}}}}
			f.Tables = nil
		}, "PASS PASS INCOMPLETE INCOMPLETE PASS"},
		{"the_index_that_a_concurrent_operation_dropped", func(f *migrationFacts) {
			f.Transactions = []transactionFact{{Label: "concurrent operation", DroppedIndex: index.OID, Locks: []existingLock{{index, accessExclusive}, {first, shareUpdateExclusive}}}}
			f.Tables = []tableFact{{Relation: first, Completed: true}}
			f.LockTimeout = 5 * time.Minute
		}, all},
		{"a_weakly_read_catalog_needs_no_session", func(f *migrationFacts) {
			f.Transactions = heldInOneTransaction(existingLock{catalogTable, rowExclusive})
			f.Tables = nil
		}, all},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			facts := safeFacts()
			row.change(&facts)
			got := judge(facts)
			var out bytes.Buffer
			got.write(&out)
			if summary := got.summary(); summary != row.want {
				t.Errorf("one-table statement-bound reader-wait writer-bound hold = %s, want %s\n%s", summary, row.want, out.String())
			}
			if got.passed() != (row.want == all) {
				t.Errorf("the migration passed %t under %s", got.passed(), row.want)
			}
		})
	}
}

func TestAReportNamesWhatItRefuses(t *testing.T) {
	t.Parallel()
	facts := safeFacts()
	facts.LockTimeout = 5 * time.Second
	var out bytes.Buffer
	judge(facts).write(&out)
	refusal := ""
	for line := range strings.SplitSeq(out.String(), "\n") {
		if strings.Contains(line, "rule=writer-bound") {
			refusal = line
		}
	}
	for _, named := range []string{facts.Migration, "public.existing", "oid=101", shareRowExclusive, "lock-bound=5000ms"} {
		if !strings.Contains(refusal, named) {
			t.Errorf("the writer-bound refusal does not name %q: %q", named, refusal)
		}
	}
	if !strings.Contains(out.String(), "remedy: set local lock_timeout = '500ms'") {
		t.Errorf("the report gives no remedy to paste:\n%s", out.String())
	}
}

func TestMaterializedViewReportMarksWriterNotApplicable(t *testing.T) {
	t.Parallel()
	materialized := savedTable(108, "existing_materialized")
	materialized.Kind = "m"
	fact := strongTable(materialized)
	fact.WriterNotApplicable, fact.Writers = true, nil
	facts := migrationFacts{
		Migration:    "20261227000002_refresh.up.sql",
		LockTimeout:  500 * time.Millisecond,
		Elapsed:      40 * time.Millisecond,
		Transactions: heldInOneTransaction(existingLock{Relation: materialized, Mode: accessExclusive}),
		Tables:       []tableFact{fact},
	}
	got := judge(facts)
	var out bytes.Buffer
	got.write(&out)
	text := out.String()
	if !got.passed() {
		t.Fatalf("the materialized-view report did not pass:\n%s", text)
	}
	if !strings.Contains(text, "writer=not applicable (materialized view)") {
		t.Errorf("the report does not state that an ordinary writer is not applicable:\n%s", text)
	}
	if strings.Contains(text, "writer-wait=") {
		t.Errorf("the report still prints writer-wait for a materialized view:\n%s", text)
	}
	t.Run("materialized_view_index", func(t *testing.T) {
		t.Parallel()
		idx := savedRelation{
			relationIdentity: relationIdentity{OID: 109, Schema: "public", Name: "existing_materialized_id", Kind: "i", TableOID: materialized.OID},
			Table:            materialized.relationIdentity,
			Workload:         materialized.relationIdentity,
		}
		idxFact := strongTable(idx)
		idxFact.Readers = []probeFact{
			{Phase: phaseQueued, Blocked: true, Waited: time.Millisecond, Request: lockRequest{Kind: "relation", OID: idx.OID, Mode: accessShare}},
			{Phase: phaseGranted, Blocked: true, Waited: time.Millisecond, Request: lockRequest{Kind: "relation", OID: idx.OID, Mode: accessShare}},
		}
		idxFact.WriterNotApplicable, idxFact.Writers = true, nil
		mvFact := tableFact{
			Relation:            materialized,
			Completed:           true,
			WriterNotApplicable: true,
			Readers:             []probeFact{{Phase: phaseGranted, Unblocked: true, Waited: time.Millisecond}},
			Holds:               []holdFact{{Upper: 40 * time.Millisecond}},
		}
		idxFacts := migrationFacts{
			Migration:   "20261227000003_reindex_mv_idx.up.sql",
			LockTimeout: 500 * time.Millisecond,
			Elapsed:     40 * time.Millisecond,
			Transactions: heldInOneTransaction(
				existingLock{Relation: materialized, Mode: share},
				existingLock{Relation: idx, Mode: accessExclusive},
			),
			Tables: []tableFact{mvFact, idxFact},
		}
		got := judge(idxFacts)
		text := reportText(got)
		if !got.passed() {
			t.Fatalf("materialized-view index report did not pass:\n%s", text)
		}
		if lines := linesWith(text, "index=public.existing_materialized_id ", "writer=not applicable (materialized view)"); len(lines) != 1 {
			t.Errorf("materialized-view index report omitted writer=not applicable:\n%s", text)
		}
		if lines := linesWith(text, "index=public.existing_materialized_id ", "writer-wait="); len(lines) != 0 {
			t.Errorf("materialized-view index report printed writer-wait:\n%s", text)
		}
		ordinary := savedTable(110, "ordinary_table")
		badIdx := idx
		badIdx.TableOID, badIdx.Table, badIdx.Workload = ordinary.OID, ordinary.relationIdentity, ordinary.relationIdentity
		badFact := idxFact
		badFact.Relation = badIdx
		badFacts := idxFacts
		badFacts.Transactions = heldInOneTransaction(existingLock{Relation: ordinary, Mode: share}, existingLock{Relation: badIdx, Mode: accessExclusive})
		badFacts.Tables = []tableFact{strongTable(ordinary), badFact}
		refused := judge(badFacts)
		refusedText := reportText(refused)
		if statusOf(t, refused, ruleWriterBound) != statusIncomplete || refused.passed() {
			t.Errorf("ordinary-table index with WriterNotApplicable = %s, want writer-bound=INCOMPLETE\n%s", refused.summary(), refusedText)
		}
		if lines := linesWith(refusedText, "index=public.existing_materialized_id ", "reports writer=not applicable"); len(lines) != 1 {
			t.Errorf("ordinary-table index did not emit writer=not applicable rejection diagnostic:\n%s", refusedText)
		}
		if lines := linesWith(refusedText, "index=public.existing_materialized_id ", "writer-wait="); len(lines) != 1 {
			t.Errorf("ordinary-table index did not keep writer-wait formatting:\n%s", refusedText)
		}
		if lines := linesWith(refusedText, "index=public.existing_materialized_id ", "writer=not applicable (materialized view)"); len(lines) != 0 {
			t.Errorf("ordinary-table index wrongly formatted writer as materialized-view not applicable:\n%s", refusedText)
		}
		weakFacts := badFacts
		weakFacts.Transactions = heldInOneTransaction(existingLock{Relation: ordinary, Mode: accessShare}, existingLock{Relation: badIdx, Mode: accessShare})
		weakFacts.Tables = []tableFact{strongTable(ordinary), badFact}
		weakRefused := judge(weakFacts)
		weakText := reportText(weakRefused)
		if statusOf(t, weakRefused, ruleWriterBound) != statusIncomplete || weakRefused.passed() {
			t.Errorf("weak-locked ordinary-table index with WriterNotApplicable = %s, want writer-bound=INCOMPLETE\n%s", weakRefused.summary(), weakText)
		}
		if lines := linesWith(weakText, "index=public.existing_materialized_id ", "reports writer=not applicable"); len(lines) != 1 {
			t.Errorf("weak-locked ordinary-table index did not trigger kind check:\n%s", weakText)
		}
	})
}
