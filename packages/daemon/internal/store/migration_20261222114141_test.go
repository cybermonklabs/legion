package store

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestTheIssueTablesWayBackRefusesWhileTheFenceIsStillApplied(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, issueTablesVersion-1)
	before := databaseState(t, st)
	applyVersion(t, st, issueTablesVersion)
	applyVersion(t, st, issueTablesFenceVersion)
	wantTriggers := []string{"core_issue_tables_tree_fence", "core_issue_tables_truncate_fence"}
	gotTriggers := rowsAsText(t, st, `select tgname::text from pg_trigger
		where tgrelid = 'core_issue_tables'::regclass and not tgisinternal order by tgname`)
	if !slices.Equal(gotTriggers, wantTriggers) {
		t.Fatalf("the migrated issue table has triggers %q, want %q", gotTriggers, wantTriggers)
	}
	fenced := databaseState(t, st)

	splitWayBack := wayBackOf(t, issueTablesVersion, "the split of the obligation table per issue")
	var refusal *pgconn.PgError
	if err := runWayBack(t, st, splitWayBack); !errors.As(err, &refusal) || refusal.Code != "P0001" {
		t.Errorf("the split way back with the fence still applied returned %v, want a rollback refusal (P0001)", err)
	}
	if extra, missing := shapeDiff(databaseState(t, st), fenced); len(extra)+len(missing) != 0 {
		t.Errorf("the out-of-order way back changed the database: extra %q, missing %q", extra, missing)
	}
	if t.Failed() {
		return
	}

	for _, block := range []string{wayBackOf(t, issueTablesFenceVersion, "the issue-table fence"), splitWayBack} {
		if err := runWayBack(t, st, block); err != nil {
			t.Fatalf("run the fence and split ways back in order: %v", err)
		}
	}
	if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) != 0 {
		t.Fatalf("after the ordered ways back the database holds %q and lacks %q", extra, missing)
	}
}

func TestTheIssueTablesFenceMigrationRoundTripsItsSchema(t *testing.T) {
	t.Parallel()
	t.Run("control: way back leaves the truncate trigger", func(t *testing.T) {
		extra, missing := brokenWayBack(t, issueTablesFenceVersion, "the issue-table fence",
			"drop trigger if exists core_issue_tables_truncate_fence on core_issue_tables;")
		if len(missing) != 0 || len(extra) != 1 || !strings.HasPrefix(extra[0], "trigger CREATE TRIGGER core_issue_tables_truncate_fence BEFORE TRUNCATE ") {
			t.Fatalf("broken fence way back has extra %q and missing %q, want only the truncate trigger left", extra, missing)
		}
		t.Logf("the schema comparison caught the retained trigger: %s", extra[0])
	})
	t.Run("real way back", func(t *testing.T) {
		st := emptyStore(t)
		migrateThrough(t, st, issueTablesFenceVersion-1)
		block := wayBackOf(t, issueTablesFenceVersion, "the issue-table fence")
		backExtra, backMissing, againExtra, againMissing := roundTrip(t, st, issueTablesFenceVersion, block)
		if len(backExtra)+len(backMissing) != 0 {
			t.Errorf("after the fence way back the database holds %q and lacks %q", backExtra, backMissing)
		}
		if len(againExtra)+len(againMissing) != 0 {
			t.Errorf("after the second fence migration the database holds %q and lacks %q", againExtra, againMissing)
		}
	})
}
