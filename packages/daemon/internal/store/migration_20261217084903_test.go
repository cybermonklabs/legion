package store

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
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
