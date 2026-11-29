package store

import (
	"context"
	"slices"
	"testing"
)

// subOwnerRoleVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const subOwnerRoleVersion = 20261129054017

// roleCheckedTables is each table of the store that holds a check over a column named role, as
// PostgreSQL's catalog lists them: the tables TestEachRoleCheckTakesTheSubOwner writes a row of
// role sub-owner into.
const roleCheckedTables = `select distinct c.conrelid::regclass::text from pg_constraint c
	join pg_attribute a on a.attrelid = c.conrelid and a.attnum = any(c.conkey)
	where c.contype = 'c' and a.attname = 'role' and c.connamespace = current_schema()::regnamespace
	order by 1`

// The sub-owner of a task is an agent of its own whose claim's role is sub-owner
// (dispatch://INFRA-6501/spec, R4), so each check of the store over a role takes it: a row of role
// sub-owner lands in each table that holds such a check, two claims of that role on one issue among
// them, each under the claim token of its own agent. The tables are read from the catalog, so a
// check over a role that a later migration adds and this test writes no row into fails it by name.
// The rewrites widen their lists by that role alone: a role nobody defines is still refused, and so
// is a release that suspends no role naming one. The negative control is the store before the
// migration, where the three checks that list roles (claims_role_check, phases_role_check and
// issue_releases_role_check) each refuse the row (SQLSTATE 23514), named.
func TestEachRoleCheckTakesTheSubOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, subOwnerRoleVersion-1)
	exec := func(statement string, args ...any) error {
		_, err := store.Pool().Exec(ctx, statement, args...)
		return err
	}
	must := func(what, statement string, args ...any) {
		t.Helper()
		if err := exec(statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	must("record LEGION-208", `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'The widget', 'implementing', 1, 'in_progress', 'A', 1)`)
	must("record the plan of LEGION-208", `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'artifact-208', 'legion-legion-legion-208-architect', now())`)
	must("record its task f1", `insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
		values ('LEGION-208', 1, 'f1', 1, 'Build the widget.', 'waiting')`)
	var pause int64
	if err := store.Pool().QueryRow(ctx, `insert into project_pauses (project, began_at, by_kind, by_session, reason)
		values ('LEGION', now(), 'operator', '', 'an outage') returning id`).Scan(&pause); err != nil {
		t.Fatalf("record a pause: %v", err)
	}

	const (
		claimRow = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', 'LEGION-208', 'LEGION-208', $2, 1, '', '', 'idle', 0, 0, 0, 0)`
		phaseRow   = `insert into phases (issue, role, claim, handoff_commit, rounds, verdict) values ('LEGION-208', 'sub-owner', $1, '', 0, '')`
		releaseRow = `insert into issue_releases (project, issue, generation, first_row, boundary_row, last_row, started_row, role, kind, marked_at)
			values ('legion', $1, 1, 18, 20, 22, 3, $2, $3, now())`
		subOwnerF = "legion-legion-legion-208-sub-owner-f"
		subOwnerG = "legion-legion-legion-208-sub-owner-g"
	)
	for _, refused := range []struct {
		check, statement string
		args             []any
	}{
		{"claims_role_check", claimRow, []any{subOwnerF, "sub-owner"}},
		{"phases_role_check", phaseRow, []any{subOwnerF}},
		{"issue_releases_role_check", releaseRow, []any{"LEGION-208", "sub-owner", "idle"}},
	} {
		if err := exec(refused.statement, refused.args...); !refusedByCheck(err, refused.check) {
			t.Fatalf("a row of role sub-owner before the migration = %v, want %s to refuse it (23514)", err, refused.check)
		}
	}

	migrateThrough(t, store, subOwnerRoleVersion)
	tables := []string{"claims", "idle_release_declines", "issue_releases", "phases", "plan_steps", "project_pause_stops"}
	if got := rowsAsText(t, store, roleCheckedTables); !slices.Equal(got, tables) {
		t.Fatalf("the tables with a check over a role = %v, want %v: write a row of role sub-owner into each table this test does not name", got, tables)
	}
	for _, row := range []struct {
		table, statement string
		args             []any
	}{
		{"claims", claimRow, []any{subOwnerF, "sub-owner"}},
		{"claims", claimRow, []any{subOwnerG, "sub-owner"}},
		{"phases", phaseRow, []any{subOwnerF}},
		{"issue_releases", releaseRow, []any{"LEGION-208", "sub-owner", "idle"}},
		{"plan_steps", `insert into plan_steps (issue, generation, task, position, role, type) values ('LEGION-208', 1, 'f1', 1, 'sub-owner', 'implement')`, nil},
		{"project_pause_stops", `insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at)
			values ($1, 'LEGION', $2, 'LEGION-208', 'sub-owner', now())`, []any{pause, subOwnerF}},
		{"idle_release_declines", `insert into idle_release_declines (project, issue, declined_at, checked_at, role, reason)
			values ('legion', 'LEGION-208', now(), now(), 'sub-owner', 'unpushed_work')`, nil},
	} {
		if err := exec(row.statement, row.args...); err != nil {
			t.Fatalf("a row of role sub-owner in %s after the migration: %v", row.table, err)
		}
	}
	if got := rowsAsText(t, store, `select token from claims where issue = 'LEGION-208' and role = 'sub-owner' order by token`); !slices.Equal(got, []string{subOwnerF, subOwnerG}) {
		t.Fatalf("the claims of role sub-owner of LEGION-208 = %v, want the two agents' claims %s and %s", got, subOwnerF, subOwnerG)
	}

	if err := exec(claimRow, "legion-legion-legion-208-auditor", "auditor"); !refusedByCheck(err, "claims_role_check") {
		t.Fatalf("a claim of a role nobody defines = %v, want claims_role_check to refuse it (23514)", err)
	}
	if err := exec(releaseRow, "LEGION-209", "sub-owner", "unowned"); !refusedByCheck(err, "issue_releases_role_check") {
		t.Fatalf("a release that suspends no role naming the role sub-owner = %v, want issue_releases_role_check to refuse it (23514)", err)
	}
}
