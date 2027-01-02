package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestThePauseDueGitHubReviewNoticeMigrationAndItsWayBack: the migration adds github_review_notice
// to the predicate of outbox_pause_due, changes nothing else of it and no queued row; its way back,
// run twice, restores the predicate before it and removes its version, and the roll-forward applies
// it again.
func TestThePauseDueGitHubReviewNoticeMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const version = 20270102103321
	st := emptyStore(t)
	st.Pool().UseProject("LEGION")
	migrateThrough(t, st, version-1)
	predicate := func() string {
		t.Helper()
		var p string
		var valid bool
		if err := st.Pool().QueryRow(ctx, `select pg_get_expr(i.indpred, i.indrelid), i.indisvalid
			from pg_index i join pg_class c on c.oid = i.indexrelid where c.relname = 'outbox_pause_due'`).Scan(&p, &valid); err != nil {
			t.Fatal(err)
		}
		if !valid {
			t.Fatal("outbox_pause_due is not valid")
		}
		return p
	}
	applied := func() string {
		return strings.Join(rowsAsText(t, st, `select version::text from schema_version where version = $1`, version), ",")
	}
	rows := func() string {
		return strings.Join(rowsAsText(t, st, `select row_to_json(o)::text from (select id, kind, issue, payload,
			attempts, next_at, last_error from outbox order by id) o`), "\n")
	}
	before := predicate()
	if strings.Contains(before, "github_review_notice") {
		t.Fatalf("the predicate before the migration already holds github_review_notice: %s", before)
	}
	if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('notice', 'LEGION-1', '{"keep":true}', 2, now(), 'retry'),
		('github_review_notice', 'LEGION-2', '{"kind":"github-review"}', 0, now(), '')`); err != nil {
		t.Fatal(err)
	}
	queued := rows()
	if n := migrateThrough(t, st, version); n != 1 {
		t.Fatalf("the upgrade applied %d migrations; want this one", n)
	}
	after := predicate()
	if !strings.Contains(after, "'github_review_notice'::text") || strings.Replace(after, "'github_review_notice'::text, ", "", 1) != before {
		t.Fatalf("the predicate after the migration = %s; want %s with github_review_notice added", after, before)
	}
	if got := applied(); got != "20270102103321" {
		t.Fatalf("the upgrade recorded %q, want this migration", got)
	}
	if got := rows(); got != queued {
		t.Fatalf("the upgrade changed queued rows:\n%s\nwant\n%s", got, queued)
	}
	block := wayBackOf(t, version, "the pause-due github_review_notice migration")
	for run := 1; run <= 2; run++ {
		if _, err := st.Pool().Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("way back run %d: %v", run, err)
		}
		if got := predicate(); got != before {
			t.Fatalf("the predicate after way back run %d = %s, want %s", run, got, before)
		}
		if got := applied(); got != "" {
			t.Fatalf("way back run %d left the version %q", run, got)
		}
		if got := rows(); got != queued {
			t.Fatalf("way back run %d changed queued rows", run)
		}
	}
	if n := migrateThrough(t, st, version); n != 1 {
		t.Fatalf("the roll-forward applied %d migrations; want this one again", n)
	}
	if got := predicate(); got != after {
		t.Fatalf("the predicate after the roll-forward = %s, want %s", got, after)
	}
}
