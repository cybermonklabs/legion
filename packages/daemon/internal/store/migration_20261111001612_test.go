package store

import (
	"context"
	"strings"
	"testing"
)

const releaseKindVersion = 20261111001612

func TestAReleaseMarkNamesItsRuleWith20261111001612(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, releaseKindVersion-1)
	mark := func(issue, role string) error {
		_, err := store.Pool().Exec(ctx, `insert into issue_releases
			(project, issue, generation, first_row, boundary_row, last_row, started_row, role)
			values ('legion', $1, 1, 18, 20, 22, 0, $2)`, issue, role)
		return err
	}
	markOfKind := func(issue, role, kind string) error {
		_, err := store.Pool().Exec(ctx, `insert into issue_releases
			(project, issue, generation, first_row, boundary_row, last_row, started_row, role, kind)
			values ('legion', $1, 1, 18, 20, 22, 0, $2, $3)`, issue, role, kind)
		return err
	}

	err := mark("LEGION-208", "")
	if err == nil || !strings.Contains(err.Error(), "issue_releases_role_check") {
		t.Fatalf("marking a release that names no role before the migration = %v, want the role constraint to refuse it: it is the mark the migration exists for", err)
	}
	t.Logf("before the migration the mark that names no role is refused: %v", err)

	if err := mark("LEGION-209", "implementer"); err != nil {
		t.Fatalf("mark the idle release standing before the migration: %v", err)
	}

	if applied := migrateThrough(t, store, releaseKindVersion); applied != 1 {
		t.Fatalf("migrate through the release's kind applied %d migrations, want it alone", applied)
	}

	var kind string
	if err := store.Pool().QueryRow(ctx, `select kind from issue_releases where issue = 'LEGION-209'`).Scan(&kind); err != nil {
		t.Fatalf("read the mark the migration found standing: %v", err)
	}
	if kind != "idle" {
		t.Fatalf("the mark standing across the migration = kind %q, want idle: the release in flight is the idle rule's", kind)
	}
	t.Logf("after the migration the release in flight still has its mark, and its kind is %q", kind)

	for _, row := range []struct{ issue, role, kind string }{
		{issue: "LEGION-210", role: "architect", kind: "idle"},
		{issue: "LEGION-211", role: "", kind: "unowned"},
	} {
		if err := markOfKind(row.issue, row.role, row.kind); err != nil {
			t.Fatalf("mark a %s release with role %q: %v", row.kind, row.role, err)
		}
	}
	t.Logf("after the migration both rules write their mark: an idle release naming its role, an unowned one naming none")

	for _, row := range []struct {
		name, issue, role, kind, constraint string
	}{
		{name: "an idle release that names no role", issue: "LEGION-212", role: "", kind: "idle",
			constraint: "issue_releases_role_check"},
		{name: "an unowned release that names a role", issue: "LEGION-213", role: "tester", kind: "unowned",
			constraint: "issue_releases_role_check"},
		{name: "a release of neither rule", issue: "LEGION-214", role: "tester", kind: "evicted",
			constraint: "issue_releases_kind_check"},
	} {
		err := markOfKind(row.issue, row.role, row.kind)
		if err == nil || !strings.Contains(err.Error(), row.constraint) {
			t.Fatalf("marking %s = %v, want %s to refuse it", row.name, err, row.constraint)
		}
		t.Logf("%s is refused: %v", row.name, err)
	}
}
