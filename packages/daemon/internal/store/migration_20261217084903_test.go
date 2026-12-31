package store

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

const coreRunnerVersion = 20261217084903

func severalMergesRollbackResidue(line string) bool {
	return strings.HasPrefix(line, "column task_retros.") ||
		strings.HasPrefix(line, "constraint task_retros.") && !strings.HasPrefix(line, "constraint task_retros.task_retros_issue_generation_fkey ") ||
		strings.HasPrefix(line, "index task_retros_pkey ") ||
		strings.HasPrefix(line, "index task_retros_open_tree ") ||
		line == "column plan_tasks.does_not_merge boolean NO false" ||
		line == "constraint plan_tasks.plan_tasks_does_not_merge_not_null NOT NULL does_not_merge"
}

func TestTheWayBackOfTheComposedCoreLeavesOnlyRowsTheReleaseBeforeDecodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	head := schemaShape(t, st)
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('core_outage', 'LEGION-208', '{"action": "join"}', 0, now(), ''),
		('core_point', 'LEGION-208', '{"core": "workflow", "project": "LEGION", "id": 4, "due": 1, "obligation": {"kind": "step", "subject": "s", "episode": 3}, "point": "work"}', 0, now(), ''),
		('notice', 'LEGION-208', '{"kind": "core-obligation-owner", "obligation": {"kind": "step", "subject": "s", "episode": 1}}', 0, now(), ''),
		('controller_notice', 'LEGION-208', '{"kind": "core-obligation-controller", "obligation": {"kind": "step", "subject": "s", "episode": 1}}', 0, now(), ''),
		('controller_notice', 'LEGION-208', '{"kind": "core-obligation-alert", "reason": "open at its alert point", "obligation": {"kind": "step", "subject": "s", "episode": 1}}', 0, now(), ''),
		('dispatch_message', 'LEGION-208', '{"body": "open at its alert point"}', 0, now(), ''),
		('notice', 'LEGION-208', '{"kind": "worker-background-stalled"}', 0, now(), ''),
		('supervise', 'LEGION-208', '{"op": "start", "role": "implementer", "task": "continue", "owedEffect": 3, "obligation": {"kind": "step", "subject": "s", "episode": 3}, "obligationGeneration": 1}', 0, now(), ''),
		('dispatch_status', 'LEGION-208', '{}', 0, now(), '')`)
	runTheWaysBack(t, openWayBackConn(t, st), coreRunnerVersion-1, 0, "LEGION")
	if got, want := rowsAsText(t, st, `select kind || ' ' || payload::text from outbox order by id`), []string{
		`dispatch_message {"body": "open at its alert point"}`,
		`notice {"kind": "worker-background-stalled"}`,
		`supervise {"op": "start", "role": "implementer", "task": "continue"}`,
		`dispatch_status {}`,
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the outbox after the way back = %q, want %q: each row the release before cannot decode deleted, the start's three keys taken off and every other row and key kept", got, want)
	}
	// checkWaysBackLeaveTheReleaseBefore starts at lastVersionBeforeTaskImport, so it cannot see what
	// the ways back above it do to a schema below it; this store rolled back from the newest schema.
	if got, want := slices.DeleteFunc(schemaShape(t, st), severalMergesRollbackResidue), releaseBeforeWithNoWayBack(t, coreRunnerVersion-1, 0, head); !reflect.DeepEqual(got, want) {
		extra, missing := shapeDiff(got, want)
		t.Fatalf("the way back from the newest schema left a schema other than the release before's with the migrations that carry no way back: extra %q; missing %q", extra, missing)
	}
	checkWaysBackLeaveTheReleaseBefore(t, coreRunnerVersion-1)
}

// lastVersionBeforeTaskImport is the newest schema that a project may roll back from:
// docs/rollbacks/20261228153458_task_workflow_imports.md forbids a rollback past that migration.
// It carries no way back and calls legion_tree_fence, which the way back of 20261222035058 drops, so
// no schema below the fence takes it. The ways back from the newest schema down to
// idleReleaseRemovedVersion have their own comparison, in
// TestTheSlicesWaysBackFromThisReleaseLeaveTheReleaseBeforeAndRollForward.
const lastVersionBeforeTaskImport = taskWorkflowImportsVersion - 1

// checkWaysBackLeaveTheReleaseBefore runs the ways back from lastVersionBeforeTaskImport to below, and
// compares the schema with that of below and the migrations between them that carry no way back.
func checkWaysBackLeaveTheReleaseBefore(t *testing.T, below int) {
	t.Helper()
	rolledBack := emptyStore(t)
	migrateThrough(t, rolledBack, lastVersionBeforeTaskImport)
	runTheWaysBack(t, openWayBackConn(t, rolledBack), below, lastVersionBeforeTaskImport, "LEGION")
	before := emptyStore(t)
	migrateThrough(t, before, below)
	applyNoWayBackAbove(t, before, below, lastVersionBeforeTaskImport)
	if extra, missing := shapeDiff(schemaShape(t, rolledBack), schemaShape(t, before)); len(extra)+len(missing) != 0 {
		t.Fatalf("the ways back left a schema other than the release before's with the migrations that carry no way back: extra %q; missing %q", extra, missing)
	}
}

func applyNoWayBackAbove(t *testing.T, store *Store, version, through int) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version <= version || through != 0 && migration.Version > through {
			continue
		}
		if _, err := migrations.WayBack(migration.Version); errors.Is(err, migrations.ErrNoWayBack) {
			applyVersion(t, store, migration.Version)
		}
	}
}

// releaseBeforeWithNoWayBack is the schema a rollback from top (0 for the last migration) to the
// release at below leaves, built from the embedded migrations: the release before's schema, changed
// as each migration above below and at or below top that carries no way back changed the schema it
// ran on. Such a migration can make a trigger that calls a function of a migration that carries a
// way back; that way back drops the function, and the trigger with it (the tree fence's
// "drop function ... cascade"), so a trigger those migrations made whose function the schema does
// not hold is not in it. Each line of head, the schema the rollback starts from, that a way back
// keeps on purpose is in it too: keptAfterSliceRollback's, and the version row of
// quietTreeNoticeRecoveryVersion, which the release before ignores.
func releaseBeforeWithNoWayBack(t *testing.T, below, top int, head []string) []string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	path := emptyStore(t)
	migrateThrough(t, path, below)
	want := map[string]bool{}
	for _, line := range schemaShape(t, path) {
		want[line] = true
	}
	made := map[string]bool{}
	for _, migration := range all {
		if migration.Version <= below || top != 0 && migration.Version > top {
			continue
		}
		if _, err := migrations.WayBack(migration.Version); !errors.Is(err, migrations.ErrNoWayBack) {
			continue
		}
		migrateThrough(t, path, migration.Version-1)
		earlier := schemaShape(t, path)
		migrateThrough(t, path, migration.Version)
		added, removed := shapeDiff(schemaShape(t, path), earlier)
		for _, line := range removed {
			delete(want, line)
			delete(made, line)
		}
		for _, line := range added {
			want[line] = true
			made[line] = true
		}
	}
	functions := map[string]bool{}
	for line := range want {
		if name, ok := strings.CutPrefix(line, "function "); ok {
			name, _, _ = strings.Cut(name, "(")
			functions[name] = true
		}
	}
	for line := range made {
		if _, call, ok := strings.Cut(line, " EXECUTE FUNCTION "); ok && strings.HasPrefix(line, "trigger ") {
			if name, _, _ := strings.Cut(call, "("); !functions[name] {
				delete(want, line)
			}
		}
	}
	recovery := "version " + strconv.Itoa(quietTreeNoticeRecoveryVersion)
	for _, line := range head {
		if keptAfterSliceRollback(line) || line == recovery {
			want[line] = true
		}
	}
	return slices.Sorted(maps.Keys(want))
}
