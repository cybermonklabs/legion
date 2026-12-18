package store

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const planTaskGrammarVersion = 20261211082536

// Old rows and old-writer inserts keep NULL grammar, not an assumed base reading. The additive
// migration keeps its columns on rollback: a later old-writer update invalidates the text/version
// binding. The owner's-plan way back drops the table and clears this migration's row, so Migrate
// recreates the columns. Controls: read the column before upgrade, remove the version-row delete,
// or accept block_math without its exact text/version binding (record's plan tests).
func TestPlanTaskGrammarStartsUnknownAndReturnsAfterTheOwnersPlanWayBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	ctx := t.Context()
	migrateThrough(t, st, planTaskGrammarVersion-1)
	exec := func(statement string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const version = `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'artifact-208', 'legion-legion-legion-208-architect', now())`
	const oldTask = `insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
		values ('LEGION-208', 1, 'a', 1, '$x$', 'waiting')`
	exec(version)
	exec(oldTask)
	const reading = `select coalesce(block_math::text, 'unknown') from plan_tasks where issue = 'LEGION-208'`
	if _, err := st.Pool().Exec(ctx, reading); err == nil || !strings.Contains(err.Error(), "block_math") {
		t.Fatalf("read grammar before migration = %v, want the column unknown", err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := rowsAsText(t, st, reading), []string{"unknown"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("pre-migration reading = %v, want %v", got, want)
	}
	exec(`update plan_tasks set block_math = true, block_math_text = block_text, block_math_version = plan_version`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := rowsAsText(t, st, reading), []string{"true"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reading after ordinary reapply = %v, want %v", got, want)
	}
	if _, err := migrations.WayBack(planTaskGrammarVersion); !errors.Is(err, migrations.ErrNoWayBack) {
		t.Fatalf("grammar way back = %v, want columns retained", err)
	}
	undoTaskAttestations(t, st)
	// plan_roles holds a foreign key on issue_plans, so its way back runs before issue_plans drops.
	runPlanRolesWayBack(t, st)
	exec(strings.ReplaceAll(wayBackOf(t, ownerStepsVersion, ownerStepsRelease), "<PROJECT>", "LEGION"))
	if got := rowsAsText(t, st, `select version::text from schema_version where version = 20261211082536`); len(got) != 0 {
		t.Fatalf("owner's-plan way back left grammar migration recorded: %v", got)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	exec(version)
	exec(oldTask)
	if got, want := rowsAsText(t, st, reading), []string{"unknown"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("old writer after roll forward = %v, want %v", got, want)
	}
	exec(`update plan_tasks set block_math = true, block_math_text = block_text, block_math_version = plan_version`)
	if got, want := rowsAsText(t, st, reading), []string{"true"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("new reading after roll forward = %v, want %v", got, want)
	}
}
