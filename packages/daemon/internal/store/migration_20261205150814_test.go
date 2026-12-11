package store

import (
	"context"
	"errors"
	"maps"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// 20261205150814 keeps the roles an owner's plan defines, each with the version of the plan that
// wrote it. A role's name is a name as a plan writes it, lower case and at most 32 characters, so a
// role spelled another way or longer is refused by the table's own check (SQLSTATE 23514, named)
// rather than stored as a role no step can name; a role of a version the issue's plans do not hold
// is refused by the foreign key (SQLSTATE 23503); and the delete of a version deletes the roles it
// wrote. The insert of the same role with what a plan takes is stored: that is the control, which
// shows each refusal is the constraint's and not a row the write could not reach.
func TestMigrationPlanRolesRefusesABadRoleAndGoesWithItsVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	exec := func(sql string) error {
		_, err := store.Pool().Exec(ctx, sql)
		return err
	}
	if err := exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 0, 1, 'owner', 'artifact-208', 'legion-legion-legion-208-architect', now())`); err != nil {
		t.Fatalf("seed the plan: %v", err)
	}
	insert := func(role string, version int) string {
		return `insert into plan_roles (issue, generation, role, plan_version, type, model, prompt)
			values ('LEGION-208', 0, '` + role + `', ` + strconv.Itoa(version) + `, 'testing', 'listed-model', 'Probe the change.')`
	}
	for _, tc := range []struct {
		name, refused, code, constraint string
	}{
		{name: "a role spelled with a capital", refused: insert("Bad", 1), code: "23514", constraint: "plan_roles_role_check"},
		{name: "a role of 33 characters", refused: insert("p"+strings.Repeat("r", 32), 1), code: "23514", constraint: "plan_roles_role_check"},
		{name: "a role of a version the plans do not hold", refused: insert("prober", 2), code: "23503", constraint: "plan_roles_issue_generation_plan_version_fkey"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := exec(tc.refused)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != tc.code || pgErr.ConstraintName != tc.constraint {
				t.Fatalf("the refused insert = %v, want %s to refuse it (SQLSTATE %s)", err, tc.constraint, tc.code)
			}
		})
	}
	if err := exec(insert("p"+strings.Repeat("r", 31), 1)); err != nil {
		t.Fatalf("a role of 32 characters at the plan's version = %v, want it stored", err)
	}
	if err := exec(insert("prober", 1)); err != nil {
		t.Fatalf("the role prober at the plan's version = %v, want it stored", err)
	}
	if err := exec(`delete from issue_plans where issue = 'LEGION-208' and generation = 0 and version = 1`); err != nil {
		t.Fatalf("delete the plan's version: %v", err)
	}
	var left int
	if err := store.Pool().QueryRow(ctx, `select count(*) from plan_roles where issue = 'LEGION-208'`).Scan(&left); err != nil {
		t.Fatalf("count the roles left: %v", err)
	}
	if left != 0 {
		t.Fatalf("plan_roles holds %d roles of a deleted version, want none: they go with the version that wrote them", left)
	}
}

// Existing rows keep their legacy head and get an empty, non-null object. The map round-trips
// across a restart. The way back removes it, and roll-forward recovers only the current owner.
func TestMigrationPlanRolesKeepsReviewHeadsAndDropsThemOnTheWayBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, planRolesVersion-1)
	if columnStands(t, st, "reviewed_heads") {
		t.Fatal("reviewed_heads stands before the migration")
	}
	for _, statement := range []string{
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'LEGION', 'Review history', 'step', 1, 'in_progress', 'A', 1)`,
		`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, reviewed_head, entry, step_task, step_place)
			values ('LEGION-208', 'critic', '', '', 0, '', 'legacy', 7, 'a', 2)`,
	} {
		if _, err := st.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("seed the earlier release's review row: %v", err)
		}
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	row := phaseRowOf(t, st, "LEGION-208", "critic")
	if row.ReviewedHead != "legacy" || row.Reviews != nil {
		t.Fatalf("upgraded row = %+v, want the legacy head and an empty map", row)
	}
	var columnDefault, nullable string
	if err := st.Pool().QueryRow(ctx, `select column_default, is_nullable from information_schema.columns
		where table_schema = current_schema() and table_name = 'phases' and column_name = 'reviewed_heads'`).Scan(&columnDefault, &nullable); err != nil {
		t.Fatal(err)
	}
	if columnDefault != "'{}'::jsonb" || nullable != "NO" {
		t.Fatalf("reviewed_heads default %q, nullable %q; want '{}'::jsonb, NO", columnDefault, nullable)
	}
	for _, tc := range []struct {
		value, code, constraint string
	}{
		{value: "null", code: "23502"},
		{value: "'[]'::jsonb", code: "23514", constraint: "phases_reviewed_heads_object"},
	} {
		_, err := st.Pool().Exec(ctx, "update phases set reviewed_heads = "+tc.value+" where issue = 'LEGION-208'")
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != tc.code ||
			tc.constraint != "" && pgErr.ConstraintName != tc.constraint {
			t.Fatalf("reviewed_heads = %s: %v, want SQLSTATE %s, constraint %q", tc.value, err, tc.code, tc.constraint)
		}
	}
	history, err := record.ReviewHistory("legion", row)
	if err != nil {
		t.Fatal(err)
	}
	const own claim.Token = "legion-legion-legion-208-critic"
	const second claim.Token = "legion-legion-legion-208-critic-2"
	row.Reviews, row.Claim, row.Entry = history, second, 8
	if err := record.RecordReview("legion", &row, "second"); err != nil {
		t.Fatal(err)
	}
	want := map[claim.Token]record.ReviewRead{own: {Head: "legacy", Entry: 7}, second: {Head: "second", Entry: 8}}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, row)
	}); err != nil {
		t.Fatal(err)
	}
	// The earlier release kept a worker's entry on its phase row; PutPhase leaves it unchanged.
	if _, err := st.Pool().Exec(ctx, `update phases set entry = 8
		where issue = 'LEGION-208' and role = 'critic' and step_task = 'a' and step_place = 2`); err != nil {
		t.Fatalf("seed the earlier release's second review entry: %v", err)
	}
	for _, current := range []*Store{st, reopenStore(t, st)} {
		if got := phaseRowOf(t, current, row.Issue, row.Role); got.ReviewedHead != "second" || !maps.Equal(got.Reviews, want) {
			t.Fatalf("stored history = %+v, want second and %v", got, want)
		}
	}
	for run := 1; run <= 2; run++ {
		runPlanRolesWayBack(t, st)
		if columnStands(t, st, "reviewed_heads") || timesRecorded(t, st, planRolesVersion) != 0 {
			t.Fatalf("way back run %d left reviewed_heads or its migration version", run)
		}
		var head string
		if err := st.Pool().QueryRow(ctx, "select reviewed_head from phases where issue = 'LEGION-208'").Scan(&head); err != nil || head != "second" {
			t.Fatalf("earlier release's reviewed_head = %q, %v; want second", head, err)
		}
	}
	if applied, err := st.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("roll-forward applied %d migrations, %v; want this migration alone", applied, err)
	}
	row = phaseRowOf(t, st, row.Issue, row.Role)
	if row.Reviews != nil || row.ReviewedHead != "second" {
		t.Fatalf("roll-forward history = %+v, want an empty map and the current owner's legacy head", row)
	}
	fallback, err := record.ReviewHistory("legion", row)
	if want := (map[claim.Token]record.ReviewRead{second: {Head: "second", Entry: 8}}); err != nil || !maps.Equal(fallback, want) {
		t.Fatalf("roll-forward fallback = %v, %v; want %v", fallback, err, want)
	}
}
