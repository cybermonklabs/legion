package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

const subOwnerRoleVersion = 20261222090754

// Each old constraint refuses its sub-owner row before the migration and again after rollback.
// The ordinary worker rows are the control: the same three tables remain writable throughout.
func TestTheStoreAcceptsSubOwnerRolesAndGuardsRollback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, subOwnerRoleVersion-1)
	mustExec := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const issue = "LEGION-208"
	mustExec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, 'LEGION', 'an issue', 'step', 1, 'in_progress', 'A', 1)`, issue)
	cases := []struct {
		table, constraint, insert, remove string
	}{
		{"phases", "phases_role_check", `insert into phases (issue, role, claim, handoff_commit, verdict)
			values ($1, $2, '', '', '')`, `delete from phases where issue = $1 and role = 'sub-owner'`},
		{"claims", "claims_role_check", `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ('legion-legion-legion-208-' || $2, 'legion', $1, $1, $2, 1, 'ses', '', 'working', 0, 0, 0, 0)`,
			`delete from claims where issue = $1 and role = 'sub-owner'`},
		{"issue_releases", "issue_releases_role_check", `insert into issue_releases (project, issue, generation,
			first_row, boundary_row, last_row, started_row, role, kind)
			values ('legion', $1, 1, 18, 20, 22, 0, $2, 'idle')`, `delete from issue_releases where issue = $1 and role = 'sub-owner'`},
	}
	refuses := func(when, statement, role, constraint string) {
		t.Helper()
		_, err := st.Pool().Exec(ctx, statement, issue, role)
		var refused *pgconn.PgError
		if !errors.As(err, &refused) || refused.Code != "23514" || refused.ConstraintName != constraint {
			t.Fatalf("%s, role %s: %v; want check violation from %s", when, role, err, constraint)
		}
	}
	for _, tc := range cases {
		refuses("before migrating", tc.insert, "sub-owner", tc.constraint)
	}

	migrateThrough(t, st, subOwnerRoleVersion)
	wayBack := wayBackOf(t, subOwnerRoleVersion, "the release that runs sub-owners")
	for _, tc := range cases {
		refuses("after migrating", tc.insert, "Bad-Role", tc.constraint)
		mustExec(tc.insert, issue, "sub-owner")
		if err := runWayBack(t, st, wayBack); err == nil || !strings.Contains(err.Error(), tc.table) {
			t.Fatalf("the way back with a sub-owner row in %s: %v; want a refusal naming the table", tc.table, err)
		}
		mustExec(tc.remove, issue)
	}
	// Only ordinary roles remain when the prior constraint is restored.
	for _, tc := range cases {
		mustExec(tc.insert, issue, "tester")
	}
	if err := runWayBack(t, st, wayBack); err != nil {
		t.Fatalf("the way back without sub-owner rows: %v", err)
	}
	for _, tc := range cases {
		refuses("after rollback", tc.insert, "sub-owner", tc.constraint)
		var rows int
		if err := st.Pool().QueryRow(ctx, `select count(*) from `+tc.table+` where issue = $1 and role = 'tester'`, issue).Scan(&rows); err != nil || rows != 1 {
			t.Fatalf("the ordinary row of %s was not retained: rows = %d, %v", tc.table, rows, err)
		}
	}
}
