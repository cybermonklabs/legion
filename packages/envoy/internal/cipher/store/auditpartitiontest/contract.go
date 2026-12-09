package auditpartitiontest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/store"
)

// RunEveryNamedPartitionIsProtected inventories the isolated conversion at support 1.
// That reviewed release scope, not the observed catalog, requires the temporary GiST.
// Support 2 keeps the same index and relation protections; canonical cleanup removes it.
func RunEveryNamedPartitionIsProtected(t *testing.T) {
	t.Run("support-1", func(t *testing.T) {
		t.Run("physical-audit-and-backfill", runNamedPartitionProtection)
		t.Run("audit_marks", func(t *testing.T) {
			t.Skip("task marks: audit_marks exists; prove serving SELECT, INSERT and DELETE, but no UPDATE or TRUNCATE, after conversion; DELETE must remain available for pruning, not inherit audit's blanket refusal")
		})
		t.Run("GiST-on-audit-and-every-physical-child", func(t *testing.T) {
			t.Skip("task frozen-reader: require the support-1 GiST meaning (at, id, (id >> 32), (id & 4294967295::bigint)) on audit and every child, including the later-created month; support 2 must retain it too")
		})
	})
	t.Run("canonical-cleanup/GiST-absence-and-bounded-traversal", func(t *testing.T) {
		t.Skip("tasks numeric-retirement/bounded-pages: at reviewed canonical cleanup require the temporary GiST absent on audit and every child, and bounded traversal to return every full identity, including repeated numeric IDs")
	})
}

func runNamedPartitionProtection(t *testing.T) {
	ctx := t.Context()
	databaseURL := expandedURL(t)
	st := openAuditStore(t, databaseURL)
	AddShape(t, ctx, st.Pool)

	var now time.Time
	if err := st.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	thisMonth := monthStart(now)
	// The latest retained row is just below B, two UTC month starts ahead of the
	// database clock. This leaves a month of margin for conversion, even at rollover.
	bound := thisMonth.AddDate(0, 2, 0)
	end := bound.AddDate(0, 3, 0)
	laterMonth := end.AddDate(0, 2, 0)
	historyTimes := []time.Time{
		thisMonth.AddDate(0, -2, 5), thisMonth.Add(-time.Microsecond),
		thisMonth, now, bound.Add(-time.Microsecond),
	}
	for i, at := range historyTimes {
		insertLegacyAuditAt(t, ctx, st.Pool, at, fmt.Sprintf("fixture:inventory-history-%d", i))
	}
	// Current-month rows are a subrange of audit_history, not another relation.
	before := Capture(t, ctx, st.Pool)
	pass, err := store.BackfillAuditFacts(ctx, st)
	if err != nil || !pass.Complete() || pass.Inserted != int64(len(historyTimes)) {
		t.Fatalf("backfill before conversion: inserted %d, complete %t, error %v; want %d frozen rows", pass.Inserted, pass.Complete(), err, len(historyTimes))
	}
	readFrozen := func(t *testing.T) string {
		t.Helper()
		var frozen string
		if err := st.Pool.QueryRow(ctx, `select coalesce(jsonb_object_agg(source_generation::text || '/' || audit_id::text,to_jsonb(b)),'{}')::text from audit_facts_backfill b`).Scan(&frozen); err != nil {
			t.Fatal(err)
		}
		return frozen
	}
	frozen := readFrozen(t)

	mustConvert(t, databaseURL, conversionSQL(t), "history_before="+bound.Format(time.DateOnly))
	converted, problems := before.Inspect(t, ctx, st.Pool)
	t.Run("audit", func(t *testing.T) {
		for assertion, list := range problems {
			for _, problem := range list {
				t.Errorf("%s: %s", assertion, problem)
			}
		}
	})
	// Coverage expects contiguous months, so use it before adding the gapped later month.
	before.Coverage(t, ctx, st.Pool, []time.Time{bound}, []time.Time{end})
	first := appendTokenLogin(t, ctx, st)
	for _, problem := range converted.SequenceProblems(first.id) {
		t.Errorf("sequence-progress: %s", problem)
	}
	if first.relation != before.before.relation {
		t.Error("the current writer's row is not in the original historical relation")
	}

	tuples := ReadTuples(t, ctx, st.Pool)
	if _, err := st.Pool.Exec(ctx, `select create_audit_month_partition($1::date)`, laterMonth.Format(time.DateOnly)); err != nil {
		t.Fatalf("create the later month %s: %v", laterMonth.Format("2006-01"), err)
	}
	if !tuples.Equal(ReadTuples(t, ctx, st.Pool)) {
		t.Error("creating the later month changed a retained audit tuple")
	}

	monthName := func(at time.Time) string { return "audit_y" + at.Format("2006m01") }
	want := []Partition{{Name: "audit_history", To: &bound}}
	for i := range 3 {
		from, to := bound.AddDate(0, i, 0), bound.AddDate(0, i+1, 0)
		want = append(want, Partition{Name: monthName(from), From: &from, To: &to})
	}
	laterEnd := laterMonth.AddDate(0, 1, 0)
	want = append(want, Partition{Name: monthName(laterMonth), From: &laterMonth, To: &laterEnd}, Partition{Name: "audit_default", Default: true})
	parts := Partitions(t, ctx, st.Pool)
	if len(parts) != len(want) {
		t.Errorf("pg_inherits lists %d children, want %d: history, three initial months, the later month and default", len(parts), len(want))
	}
	sameBound := func(got, want *time.Time) bool {
		if got == nil || want == nil {
			return got == want
		}
		return got.Equal(*want)
	}
	for _, expected := range want {
		t.Run(expected.Name, func(t *testing.T) {
			i := slices.IndexFunc(parts, func(p Partition) bool { return p.Name == expected.Name })
			if i < 0 {
				t.Fatal("pg_inherits lacks the expected physical child")
			}
			got := parts[i]
			if got.Default != expected.Default || !sameBound(got.From, expected.From) || !sameBound(got.To, expected.To) {
				t.Errorf("bounds [%v, %v), default %t; want [%v, %v), default %t", got.From, got.To, got.Default, expected.From, expected.To, expected.Default)
			}
		})
	}
	for assertion, list := range before.CatalogProblems(t, ctx, st.Pool) {
		for _, problem := range list {
			t.Errorf("%s after creating the later month: %s", assertion, problem)
		}
	}

	// Put rows in every physical child, on both sides of B and month boundaries,
	// and beyond the precreated months. These labels add no mutation-probe rows.
	nextMonth := bound.AddDate(0, 1, 0)
	for i, sample := range []struct {
		at       time.Time
		relation string
	}{
		{bound, monthName(bound)},
		{nextMonth.Add(-time.Microsecond), monthName(bound)},
		{nextMonth, monthName(nextMonth)},
		{bound.AddDate(0, 2, 0), monthName(bound.AddDate(0, 2, 0))},
		{end, "audit_default"},
		{laterMonth.Add(-time.Microsecond), "audit_default"},
		{laterMonth, monthName(laterMonth)},
		{laterEnd, "audit_default"},
	} {
		id := insertLegacyAuditAt(t, ctx, st.Pool, sample.at, fmt.Sprintf("fixture:inventory-month-%d", i))
		var relation string
		if err := st.Pool.QueryRow(ctx, `select tableoid::regclass::text from audit where id = $1`, id).Scan(&relation); err != nil {
			t.Fatal(err)
		}
		if relation != sample.relation {
			t.Errorf("row at %s is in %s, want %s", sample.at, relation, sample.relation)
		}
	}

	t.Run("all-audit-relations-refuse", func(t *testing.T) {
		// One call: each of the six mutations runs once per physical relation,
		// including audit_history only once for both history and current-month rows.
		for _, problem := range RefusalProblems(t, ctx, st) {
			t.Error(problem)
		}
	})
	t.Run("audit_facts_backfill", func(t *testing.T) {
		if frozen != readFrozen(t) {
			t.Error("conversion or later partition maintenance changed existing frozen backfill rows")
		}
		tuples := ReadTuples(t, ctx, st.Pool)
		pass, err := store.BackfillAuditFacts(ctx, st)
		if err != nil || !pass.Complete() || pass.Inserted != 8 {
			t.Fatalf("backfill after conversion: inserted %d, complete %t, error %v; want the eight fresh NULL-facts rows", pass.Inserted, pass.Complete(), err)
		}
		frozen := readFrozen(t)
		for _, problem := range BackfillRefusalProblems(t, ctx, st.Pool) {
			t.Error(problem)
		}
		pass, err = store.BackfillAuditFacts(ctx, st)
		if err != nil || !pass.Complete() || pass.Inserted != 0 {
			t.Errorf("repeat backfill: inserted %d, complete %t, error %v; want no new frozen row", pass.Inserted, pass.Complete(), err)
		}
		if frozen != readFrozen(t) {
			t.Error("refused mutations or repeat backfill changed frozen facts or freeze times")
		}
		if !tuples.Equal(ReadTuples(t, ctx, st.Pool)) {
			t.Error("backfill or its refusal probes changed a retained audit tuple")
		}
	})
}

type auditBeginner interface {
	Begin(context.Context) (pgx.Tx, error)
}

// BackfillRefusalProblems runs on the caller's owning session, without changing roles.
// Each mutation must answer SQLSTATE 23514, not merely fail for lack of a privilege.
// A connection and an owner pool both retain that authority when they begin the transaction.
func BackfillRefusalProblems(t *testing.T, ctx context.Context, db auditBeginner) []string {
	t.Helper()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var problems []string
	for _, sql := range []string{`update audit_facts_backfill set facts='{}'`, `update audit_facts_backfill set frozen_at=now() where false`, `delete from audit_facts_backfill`, `delete from audit_facts_backfill where false`, `truncate audit_facts_backfill`} {
		sp, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, mutationErr := sp.Exec(ctx, sql)
		if err := sp.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		var pgErr *pgconn.PgError
		if !errors.As(mutationErr, &pgErr) || pgErr.Code != "23514" {
			problems = append(problems, sql+" was not refused with 23514")
		}
	}
	return problems
}
