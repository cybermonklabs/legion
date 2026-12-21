// Retention and statement protection use the same oracle in store and process tests.

package auditpartitiontest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// mutationStatements is every statement that would change or remove rows of relation: an UPDATE
// and a DELETE of every row, an UPDATE moving rows to another month, an UPDATE and a DELETE that
// match no row, and a TRUNCATE.
func mutationStatements(relation string) []string {
	return []string{
		"update " + relation + " set detail = '{}'",
		"update " + relation + " set at = at - interval '40 days'",
		"update " + relation + " set actor = 'changed' where false",
		"delete from " + relation,
		"delete from " + relation + " where false",
		"truncate " + relation,
	}
}

// unrefused is a statement against a relation of the partitioned audit table that was not
// refused, and what it answered.
type unrefused struct {
	relation, statement string
	err                 error
}

// auditRelations is the partitioned audit table and each partition pg_inherits lists for it, by
// name.
func auditRelations(t *testing.T, ctx context.Context, q auditQuerier) []string {
	t.Helper()
	rows, err := q.Query(ctx, `select 'audit'::regclass::text
		union all (select inhrelid::regclass::text from pg_inherits where inhparent = 'audit'::regclass order by 1)`)
	if err != nil {
		t.Fatal(err)
	}
	relations, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return relations
}

// unrefusedMutations runs each of mutationStatements against the parent and every partition, as
// their actual owner, each in a savepoint it rolls back, and answers each one that was not refused
// with SQLSTATE 23514. The administrator session selects the owner only within this transaction.
func unrefusedMutations(t *testing.T, ctx context.Context, db auditSession) []unrefused {
	t.Helper()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var owner string
	if err := tx.QueryRow(ctx, `select pg_get_userbyid(relowner) from pg_class where oid = 'audit'::regclass`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	execAll(t, ctx, tx, "set local role "+pgx.Identifier{owner}.Sanitize())
	var misses []unrefused
	for _, relation := range auditRelations(t, ctx, tx) {
		for _, statement := range mutationStatements(relation) {
			sp, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_, err = sp.Exec(ctx, statement)
			if err := sp.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if refused := (*pgconn.PgError)(nil); !errors.As(err, &refused) || refused.Code != "23514" {
				misses = append(misses, unrefused{relation, statement, err})
			}
		}
	}
	return misses
}

// triggerProblems names each relation of the partitioned table that lacks an enabled
// statement-level BEFORE UPDATE OR DELETE OR TRUNCATE trigger of refuse_audit_change, and each
// partition that lacks an enabled row-level BEFORE UPDATE OR DELETE one cloned from the parent's.
// The refusals themselves are what unrefusedMutations proves; this says which trigger is missing.
func triggerProblems(t *testing.T, ctx context.Context, q auditQuerier) []string {
	t.Helper()
	rows, err := q.Query(ctx, `select c.oid::regclass::text,
			exists (select from pg_trigger tg where tg.tgrelid = c.oid and tg.tgenabled <> 'D'
				and tg.tgtype & 1 = 0 and tg.tgtype & 2 <> 0 and tg.tgtype & 8 <> 0 and tg.tgtype & 16 <> 0 and tg.tgtype & 32 <> 0
				and tg.tgfoid = 'refuse_audit_change()'::regprocedure),
			exists (select from pg_trigger tg where tg.tgrelid = c.oid and tg.tgenabled <> 'D'
				and tg.tgtype & 1 <> 0 and tg.tgtype & 2 <> 0 and tg.tgtype & 8 <> 0 and tg.tgtype & 16 <> 0
				and tg.tgfoid = 'refuse_audit_change()'::regprocedure and (c.relkind = 'p' or tg.tgparentid <> 0))
		from pg_class c
		where c.oid = 'audit'::regclass or c.oid in (select inhrelid from pg_inherits where inhparent = 'audit'::regclass)
		order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var problems []string
	for rows.Next() {
		var relation string
		var statementLevel, rowLevel bool
		if err := rows.Scan(&relation, &statementLevel, &rowLevel); err != nil {
			t.Fatal(err)
		}
		if !statementLevel {
			problems = append(problems, relation+" has no statement-level refusal of UPDATE, DELETE and TRUNCATE")
		}
		if !rowLevel {
			problems = append(problems, relation+" has no row-level refusal from the parent")
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return problems
}

// describePartitions is each partition's name, relation and range, for comparing two readings.
func describePartitions(parts []auditPartition) []string {
	described := make([]string, 0, len(parts))
	for _, p := range parts {
		switch {
		case p.isDefault:
			described = append(described, fmt.Sprintf("%s %d default", p.name, p.oid))
		case p.from == nil:
			described = append(described, fmt.Sprintf("%s %d [minvalue, %s)", p.name, p.oid, p.to.UTC()))
		default:
			described = append(described, fmt.Sprintf("%s %d [%s, %s)", p.name, p.oid, p.from.UTC(), p.to.UTC()))
		}
	}
	return described
}

// RunNoStatementRemovesAnAuditRow is TestNoStatementRemovesAnAuditRow. It holds the converted audit
// table to INFRA-7123 R7's keep-every-row rule. On the parent and on every partition pg_inherits
// lists, history, each month, the default and a month created later by
// create_audit_month_partition, every UPDATE and DELETE, one matching no row included, and every
// TRUNCATE is refused with SQLSTATE 23514 as the table's actual owner, and every row reads as it
// did. Each relation carries a statement-level refusal and each
// partition the parent's row-level one. create_audit_month_partition refuses to create a month
// whose rows the default partition already holds, with SQLSTATE 23514, and changes no partition
// and moves no row.
//
// Control, in a scratch conversion that leaves out the default partition's statement protection
// (every-partition-refuses): its no-match UPDATE and DELETE and its TRUNCATE pass, so the test
// fails, while the parent's row-level trigger still refuses the statements that touch its row.
func RunNoStatementRemovesAnAuditRow(t *testing.T) {
	sql := conversionSQL(t)
	ctx := t.Context()
	databaseURL := expandedURL(t)
	st := openAuditStore(t, databaseURL)
	admin := storetest.AdminPool(t, st.Pool)
	now := time.Now()
	for i := range 3 {
		insertAuditAt(t, ctx, st.Pool, now.AddDate(0, 0, i-3), fmt.Sprintf("fixture:history-%d", i))
	}
	mustConvertRuntime(t, databaseURL, sql)
	migration := MigrationSession(t, storetest.MigrationURL(t, databaseURL))
	parts := readAuditPartitions(t, ctx, st.Pool)
	if len(parts) < 5 || parts[0].from != nil || !parts[len(parts)-1].isDefault {
		t.Fatalf("the partitions are %q, want history, three months or more and the default", describePartitions(parts))
	}
	end := *parts[len(parts)-2].to
	laterMonth := end.AddDate(0, 2, 0)
	var created string
	if err := migration.QueryRow(ctx, `select create_audit_month_partition($1)::text`, laterMonth).Scan(&created); err != nil {
		t.Fatalf("create the partition of %s: %v", laterMonth.Format("2006-01"), err)
	}
	// A row in each kind of partition but the months left empty: the first month, the default
	// (the month between the precreated ones and the later one) and the later month.
	insertAuditAt(t, ctx, st.Pool, parts[1].from.AddDate(0, 0, 1), "fixture:month")
	insertAuditAt(t, ctx, st.Pool, end.AddDate(0, 1, 3), "fixture:default")
	insertAuditAt(t, ctx, st.Pool, laterMonth.AddDate(0, 0, 3), "fixture:later")
	relations := auditRelations(t, ctx, st.Pool)
	if !slices.Contains(relations, created) || len(relations) != len(parts)+2 {
		t.Fatalf("the parent and its partitions are %q, want the parent, %q and the later %s", relations, describePartitions(parts), created)
	}

	before := readAuditTuples(t, ctx, st.Pool)
	for _, miss := range unrefusedMutations(t, ctx, admin) {
		t.Errorf("every-partition-refuses: %s answered %v, want it refused with SQLSTATE 23514: audit is only appended to", miss.statement, miss.err)
	}
	for _, problem := range triggerProblems(t, ctx, st.Pool) {
		t.Errorf("every-partition-refuses: %s", problem)
	}
	if after := readAuditTuples(t, ctx, st.Pool); len(after) != len(before) {
		t.Errorf("after the refused statements audit holds %d rows, held %d", len(after), len(before))
	} else {
		for id, tuple := range before {
			if after[id] != tuple {
				t.Errorf("after the refused statements %s", tupleChange(id, after[id], tuple))
			}
		}
	}

	heldMonth := end.AddDate(0, 6, 0)
	insertAuditAt(t, ctx, st.Pool, heldMonth.AddDate(0, 0, 10), "fixture:default-held")
	partsBefore, tuplesBefore := describePartitions(readAuditPartitions(t, ctx, st.Pool)), readAuditTuples(t, ctx, st.Pool)
	_, err := migration.Exec(ctx, `select create_audit_month_partition($1)`, heldMonth)
	if refused := (*pgconn.PgError)(nil); !errors.As(err, &refused) || refused.Code != "23514" {
		t.Errorf("creating the partition of %s, whose row the default holds, answered %v, want it refused with SQLSTATE 23514", heldMonth.Format("2006-01"), err)
	}
	if got := describePartitions(readAuditPartitions(t, ctx, st.Pool)); !slices.Equal(got, partsBefore) {
		t.Errorf("after the refused create the partitions are %q, were %q", got, partsBefore)
	}
	tuplesAfter := readAuditTuples(t, ctx, st.Pool)
	for id, tuple := range tuplesBefore {
		if tuplesAfter[id] != tuple {
			t.Errorf("after the refused create %s", tupleChange(id, tuplesAfter[id], tuple))
		}
	}

	t.Run("control: with no statement protection on the default partition, every-partition-refuses fails", func(t *testing.T) {
		ctx := t.Context()
		databaseURL := expandedURL(t)
		st := openAuditStore(t, databaseURL)
		insertAuditAt(t, ctx, st.Pool, time.Now().AddDate(0, 0, -1), "fixture:history")
		if code, out := applyConversion(t, databaseURL, conversionMutant(t, sql, defaultProtectLine, "")); code != 0 {
			t.Fatalf("the mutated conversion exited %d before reaching the assertion it is the control of:\n%s", code, out)
		}
		parts := readAuditPartitions(t, ctx, st.Pool)
		def := parts[len(parts)-1]
		if !def.isDefault {
			t.Fatalf("the partitions are %q, want the default last", describePartitions(parts))
		}
		insertAuditAt(t, ctx, st.Pool, parts[len(parts)-2].to.AddDate(1, 0, 0), "fixture:default")
		misses := unrefusedMutations(t, ctx, storetest.AdminPool(t, st.Pool))
		var passed []string
		for _, miss := range misses {
			if miss.relation != def.name {
				t.Errorf("only the default partition lost its statement protection, but %s answered %v", miss.statement, miss.err)
			}
			passed = append(passed, miss.statement)
		}
		t.Logf("every-partition-refuses fails as its control should: on %s these passed: %q", def.name, passed)
		for _, want := range []string{"truncate " + def.name, "delete from " + def.name + " where false"} {
			if !slices.Contains(passed, want) {
				t.Errorf("with no statement protection on %s, %q was still refused; the statements that passed are %q", def.name, want, passed)
			}
		}
		if slices.Contains(passed, "delete from "+def.name) {
			t.Errorf("deleting the row of %s passed: the parent's row-level refusal did not reach it", def.name)
		}
		if problems := triggerProblems(t, ctx, st.Pool); !slices.ContainsFunc(problems, func(p string) bool { return strings.HasPrefix(p, def.name+" has no statement-level") }) {
			t.Errorf("with no statement protection on %s, the trigger inventory answers %q", def.name, problems)
		}
	})
}
