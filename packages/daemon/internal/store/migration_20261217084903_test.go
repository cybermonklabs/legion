package store

import (
	"context"
	"errors"
	"math"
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
	requireTheWaysBackLeaveTheReleaseBefore(t, coreRunnerVersion-1, taskWorkflowImportsVersion-1)
}

func requireTheWaysBackLeaveTheReleaseBefore(t *testing.T, below, through int) {
	t.Helper()
	st := emptyStore(t)
	migrateThrough(t, st, through)
	runTheWaysBack(t, openWayBackConn(t, st), below, through, "LEGION")
	before := emptyStore(t)
	migrateThrough(t, before, below)
	applyNoWayBackBetween(t, before, below, through)
	if got, want := schemaShape(t, st), schemaShape(t, before); !reflect.DeepEqual(got, want) {
		extra, missing := shapeDiff(got, want)
		t.Fatalf("the ways back from %d to %d left a schema other than the release before's with the migrations of that interval that carry no way back: extra %q; missing %q",
			through, below, extra, missing)
	}
	migrateThrough(t, st, through)
	straight := emptyStore(t)
	migrateThrough(t, straight, through)
	if got, want := schemaShape(t, st), schemaShape(t, straight); !reflect.DeepEqual(got, want) {
		extra, missing := shapeDiff(got, want)
		t.Fatalf("the roll forward from %d to %d after the ways back left a schema other than a straight upgrade's: extra %q; missing %q",
			below, through, extra, missing)
	}
}

func applyNoWayBackAbove(t *testing.T, store *Store, version int) {
	t.Helper()
	applyNoWayBackBetween(t, store, version, math.MaxInt)
}

func applyNoWayBackBetween(t *testing.T, store *Store, below, through int) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version <= below || migration.Version > through {
			continue
		}
		if _, err := migrations.WayBack(migration.Version); errors.Is(err, migrations.ErrNoWayBack) {
			applyVersion(t, store, migration.Version)
		}
	}
}
