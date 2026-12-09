package auditpartitiontest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// PartitionStage is the release scope the caller reviewed, never a catalog observation.
type PartitionStage string

const (
	Support1         PartitionStage = "support-1"
	Support2         PartitionStage = "support-2"
	CanonicalCleanup PartitionStage = "canonical-cleanup"
)

// RunEveryNamedPartitionIsProtected keeps every relation protection at every stage.
// Support releases require the temporary numeric GiST; only canonical cleanup requires
// its absence and exercises repeated numeric IDs on the isolated converted fixture.
// The marks role proves conversion preservation, not production rights integration.
func RunEveryNamedPartitionIsProtected(t *testing.T, stage PartitionStage) {
	switch stage {
	case Support1, Support2, CanonicalCleanup:
	default:
		t.Fatalf("unknown reviewed partition stage %q", stage)
	}
	t.Run(string(stage), func(t *testing.T) {
		t.Run("physical-audit-and-backfill", func(t *testing.T) {
			runNamedPartitionProtection(t, stage)
		})
		t.Run("audit_marks", runAuditMarksProtection)
	})
}

func runNamedPartitionProtection(t *testing.T, stage PartitionStage) {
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
	if stage == CanonicalCleanup {
		t.Run("GiST-absence-and-bounded-traversal", func(t *testing.T) {
			for _, problem := range temporaryGiSTProblems(t, ctx, st.Pool, false) {
				t.Error(problem)
			}
			requireRetiredBoundedTraversal(t, ctx, st)
		})
	} else {
		t.Run("GiST-on-audit-and-every-physical-child", func(t *testing.T) {
			for _, problem := range temporaryGiSTProblems(t, ctx, st.Pool, true) {
				t.Error(problem)
			}
		})
	}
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

const temporaryGiSTMeaning = "GiST (at, id, (id >> 32), (id & 4294967295::bigint))"

var temporaryGiSTExpression = strings.NewReplacer("(", "", ")", "", " ", "", "'4294967295'", "4294967295")

// temporaryNumericGiST compares pg_get_indexdef's actual key expressions, not index names.
// PostgreSQL adds parentheses and may quote the bigint constant when deparsing it.
func temporaryNumericGiST(keys []string) bool {
	if len(keys) != 4 || keys[0] != "at" || keys[1] != "id" {
		return false
	}
	return temporaryGiSTExpression.Replace(keys[2]) == "id>>32" &&
		temporaryGiSTExpression.Replace(keys[3]) == "id&4294967295::bigint"
}

// temporaryGiSTProblems visits every physical relation, including a later-created child.
// An invalid or partial index cannot satisfy support; even an invalid temporary index
// must be gone at cleanup.
func temporaryGiSTProblems(t *testing.T, ctx context.Context, q auditQuerier, required bool) []string {
	t.Helper()
	var problems []string
	for _, relation := range auditRelations(t, ctx, q) {
		rows, err := q.Query(ctx, `select pg_get_indexdef(i.indexrelid),
				i.indisvalid and i.indisready,
				i.indpred is null and i.indnatts = i.indnkeyatts,
				array(select pg_get_indexdef(i.indexrelid, k, true)
					from generate_series(1, i.indnkeyatts) k order by k)
			from pg_index i join pg_class c on c.oid = i.indexrelid
			join pg_am am on am.oid = c.relam
			where i.indrelid = $1::regclass and am.amname = 'gist'
			order by i.indexrelid`, relation)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for rows.Next() {
			var definition string
			var valid, complete bool
			var keys []string
			if err := rows.Scan(&definition, &valid, &complete, &keys); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			if !temporaryNumericGiST(keys) {
				continue
			}
			if !required {
				problems = append(problems, relation+" retains temporary numeric "+temporaryGiSTMeaning+": "+definition)
			} else if valid && complete {
				found = true
			} else {
				problems = append(problems, relation+" has an invalid, unready, partial or covering temporary numeric index: "+definition)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			t.Fatal(err)
		}
		if required && !found {
			problems = append(problems, relation+" lacks a valid, ready, nonpartial temporary numeric "+temporaryGiSTMeaning)
		}
	}
	return problems
}

// runAuditMarksProtection gives only a role of this isolated fixture the approved
// minimum rights before conversion. No production policy or serving role is changed.
// Passing proves preservation of that baseline, not delivery of its production producer.
func runAuditMarksProtection(t *testing.T) {
	ctx := t.Context()
	role := scenarioRole(t, "audit_partition_marks")
	databaseURL := expandedURL(t)
	st := openAuditStore(t, databaseURL)
	name := pgx.Identifier{role}.Sanitize()
	schema := pgx.Identifier{tablesSchema(t, st)}.Sanitize()
	execAll(t, ctx, st.Pool,
		"grant "+name+" to current_user",
		"grant usage on schema "+schema+" to "+name,
		"grant select, insert, delete on audit_marks to "+name,
		// These are the existing serving rights the real marker and closure read need.
		"grant execute on function audit_source_generation() to "+name,
		"grant select on audit_generations to "+name)
	serving := openAuditStore(t, databaseURL, "role="+role)
	var current string
	if err := serving.Pool.QueryRow(ctx, `select current_user`).Scan(&current); err != nil {
		t.Fatal(err)
	}
	if current != role {
		t.Fatalf("the isolated marks store runs as %q, want %q", current, role)
	}
	var relation uint32
	if err := st.Pool.QueryRow(ctx, `select 'audit_marks'::regclass::oid`).Scan(&relation); err != nil {
		t.Fatal(err)
	}
	access := relationAccess(t, ctx, st.Pool, relation, []string{role})
	requireAuditMarksPrivileges(t, ctx, st.Pool, role)
	if rows := readAuditMarkRows(t, ctx, serving.Pool); len(rows) != 0 {
		t.Fatalf("the isolated marks fixture starts with %d rows, want none", len(rows))
	}
	// A real aged insert gives the production pruner a row it must delete.
	execAll(t, ctx, serving.Pool, `insert into audit_marks (marked_at, marker_xid, source_generation)
		values (clock_timestamp() - interval '25 hours', pg_current_xact_id(), audit_source_generation())`)
	oldRows := readAuditMarkRows(t, ctx, serving.Pool)
	if len(oldRows) != 1 {
		t.Fatalf("the isolated serving insert left %d marks, want one", len(oldRows))
	}
	if wrote, err := store.WriteAuditMark(ctx, serving); err != nil || !wrote {
		t.Fatalf("the isolated serving marker before conversion: wrote %t, %v", wrote, err)
	}
	before := readAuditMarkRows(t, ctx, serving.Pool)
	if len(before) != 2 {
		t.Fatalf("the isolated serving marker left %d marks, want two", len(before))
	}
	// The conversion requires at least one retained audit row.
	var now time.Time
	if err := st.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	insertAuditAt(t, ctx, st.Pool, now.Add(-time.Hour), "fixture:marks-history")
	auditBefore := ReadTuples(t, ctx, st.Pool)
	mustConvert(t, databaseURL, conversionSQL(t))
	if got := relationAccess(t, ctx, st.Pool, relation, []string{role}); !slices.Equal(got, access) {
		t.Errorf("conversion changed audit_marks owner, ACL or effective rights: got %q, want %q", got, access)
	}
	requireAuditMarksPrivileges(t, ctx, st.Pool, role)
	if got := readAuditMarkRows(t, ctx, serving.Pool); !slices.Equal(got, before) {
		t.Error("conversion changed an existing audit_marks tuple or row")
	}
	// A future endpoint cannot be closed by any fixture mark, regardless of other
	// tests' snapshot horizons. This drives the real closure read under the role.
	if closed, err := store.AuditPeriodClosed(ctx, serving, now.AddDate(0, 1, 0)); err != nil || closed {
		t.Errorf("the isolated serving closure read: closed %t, %v; want false, nil", closed, err)
	}
	if wrote, err := store.WriteAuditMark(ctx, serving); err != nil || !wrote {
		t.Fatalf("the isolated serving marker after conversion: wrote %t, %v", wrote, err)
	}
	beforePrune := readAuditMarkRows(t, ctx, serving.Pool)
	if len(beforePrune) != 3 {
		t.Fatalf("the post-conversion insert left %d marks, want three", len(beforePrune))
	}
	for _, statement := range []string{`update audit_marks set marked_at = marked_at`, `truncate audit_marks`} {
		tx, err := serving.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, mutationErr := tx.Exec(ctx, statement)
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		var pgErr *pgconn.PgError
		if !errors.As(mutationErr, &pgErr) || pgErr.Code != "42501" {
			t.Errorf("the isolated serving %s answered %v, want SQLSTATE 42501", statement, mutationErr)
		}
	}
	if got := readAuditMarkRows(t, ctx, serving.Pool); !slices.Equal(got, beforePrune) {
		t.Error("the rolled-back UPDATE/TRUNCATE probes changed audit_marks")
	}
	if deleted, err := store.PruneAuditMarks(ctx, serving); err != nil || deleted != 1 {
		t.Errorf("the isolated serving prune deleted %d marks, %v; want one, nil; audit_marks DELETE must not inherit audit's blanket refusal", deleted, err)
	}
	want := slices.DeleteFunc(slices.Clone(beforePrune), func(row string) bool { return row == oldRows[0] })
	if got := readAuditMarkRows(t, ctx, serving.Pool); len(want) != 2 || !slices.Equal(got, want) {
		t.Error("pruning did not remove exactly the aged mark while keeping every fresh tuple")
	}
	if !auditBefore.Equal(ReadTuples(t, ctx, st.Pool)) {
		t.Error("the isolated marks operations changed a retained audit tuple")
	}
	t.Log("isolated minimum-rights conversion preservation only; canonical production audit_marks rights integration remains unproved")
}

func requireAuditMarksPrivileges(t *testing.T, ctx context.Context, q auditQuerier, role string) {
	t.Helper()
	rows, err := q.Query(ctx, `select privilege from unnest($1::text[]) p(privilege)
		where has_table_privilege($2, 'audit_marks', privilege) order by privilege`, tablePrivileges, role)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"DELETE", "INSERT", "SELECT"}) {
		t.Errorf("the isolated serving role has audit_marks rights %q, want exactly DELETE, INSERT and SELECT (no UPDATE or TRUNCATE)", got)
	}
}

func readAuditMarkRows(t *testing.T, ctx context.Context, q auditQuerier) []string {
	t.Helper()
	rows, err := q.Query(ctx, `select m.tableoid::text || '/' || m.ctid::text || '/' || m.xmin::text || '/' || to_jsonb(m)::text
		from audit_marks m order by marked_at, marker_xid, source_generation`)
	if err != nil {
		t.Fatal(err)
	}
	result, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// requireRetiredBoundedTraversal is reachable only at canonical cleanup. Its repeated
// IDs exist only in this retired, isolated fixture. It uses the reviewed private source
// and cursor operation, not the numeric reader or a test-written selection query.
// It proves no canonical HTTP envelope, handler or production retirement gate.
func requireRetiredBoundedTraversal(t *testing.T, ctx context.Context, st *store.Store) {
	t.Helper()
	original := ReadTuples(t, ctx, st.Pool)
	var first auditTupleKey
	for key := range original.rows {
		if first.at.IsZero() || key.at.Before(first.at) {
			first = key
		}
	}
	if first.at.IsZero() {
		t.Fatal("the retired bounded fixture has no retained identity to repeat")
	}
	insertAuditAt(t, ctx, st.Pool, first.at.Add(-2*time.Microsecond), "fixture:retired-same-generation", first.id)
	if rotation, err := store.RotateAuditGeneration(ctx, st, uuid.New()); err != nil || rotation.Result != store.Rotated {
		t.Fatalf("rotate the isolated retired fixture: %+v, %v", rotation, err)
	}
	insertAuditAt(t, ctx, st.Pool, first.at.Add(-time.Microsecond), "fixture:retired-next-generation", first.id)
	before := ReadTuples(t, ctx, st.Pool)
	if len(before.rows) != len(original.rows)+2 {
		t.Fatal("the isolated retired fixture did not keep both repeated-ID appends")
	}
	for key, tuple := range original.rows {
		if got := before.rows[key]; got != tuple {
			t.Error(tupleChange(key, got, tuple))
		}
	}
	want := make(map[audit.ProjectionIdentity]bool, len(before.rows))
	var since, until time.Time
	for key := range before.rows {
		generation, err := uuid.Parse(key.generation)
		if err != nil {
			t.Fatal(err)
		}
		want[audit.ProjectionIdentity{SourceGeneration: generation, At: key.at, AuditID: key.id}] = true
		if since.IsZero() || key.at.Before(since) {
			since = key.at
		}
		if key.at.After(until) {
			until = key.at
		}
	}
	cursor := audit.PublicCursor{Since: since, Until: until.Add(time.Microsecond), PublicVersion: audit.PublicEventVersion1}
	identities := before.Identities(t)
	// Limit one forces continuation across every repeated numeric ID. The row count
	// bounds the test itself even if a broken reader repeats its last page forever.
	for page := 0; page <= len(identities); page++ {
		var got []audit.ProjectionIdentity
		selected, err := store.ReadPublicCursor(ctx, st, cursor, 1, func(event *store.PublicEvent) (bool, error) {
			var buffer [4096]byte
			for {
				n, done, err := event.Window(ctx, buffer[:])
				if err != nil {
					return false, err
				}
				if done {
					break
				}
				if n == 0 {
					return false, errors.New("the bounded event made no output progress")
				}
			}
			got = append(got, event.Identity())
			return true, nil
		})
		if err != nil {
			t.Fatalf("bounded traversal page %d through store.ReadPublicCursor: %v", page, err)
		}
		if selected != len(got) || selected > 1 {
			t.Fatalf("bounded traversal page %d selected %d rows and completed %d, want at most one of each", page, selected, len(got))
		}
		if selected == 0 {
			for id := range want {
				t.Errorf("bounded traversal omitted complete identity %s/%s/%d", uuid.UUID(id.SourceGeneration), id.At.Format(time.RFC3339Nano), id.AuditID)
			}
			after := ReadTuples(t, ctx, st.Pool)
			if !before.Equal(after) || !slices.Equal(identities, after.Identities(t)) {
				t.Error("bounded traversal changed a retained full identity or tuple")
			}
			return
		}
		id := got[0]
		if !want[id] {
			t.Fatalf("bounded traversal repeated or invented complete identity %s/%s/%d", uuid.UUID(id.SourceGeneration), id.At.Format(time.RFC3339Nano), id.AuditID)
		}
		delete(want, id)
		if cursor.After != nil && (id.At.Before(cursor.After.At) || id.At.Equal(cursor.After.At) && id.AuditID <= cursor.After.AuditID) {
			t.Fatal("bounded traversal did not advance in (at, id) order")
		}
		cursor.After = &id
	}
	t.Fatal("bounded traversal did not reach its empty completion page within the retained identity count")
}
