package store

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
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
	wayBackLeftTheReleaseBefore(t, st, coreRunnerVersion-1, 0)
}

var taskCustodyOverTheTreeFence = []int{
	taskWorkflowImportsVersion, taskLaunchCustodyVersion, 20261228153505, 20261228153507, 20261228153508,
	20261228153510, 20261228153511, 20261228153521, 20261228153533,
}

func wayBackLeftTheReleaseBefore(t *testing.T, st *Store, below, through int) {
	t.Helper()
	before := emptyStore(t)
	migrateThrough(t, before, below)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	var overTheFence []int
	for _, migration := range all {
		if migration.Version <= below || through != 0 && migration.Version > through {
			continue
		}
		if _, err := migrations.WayBack(migration.Version); !errors.Is(err, migrations.ErrNoWayBack) {
			continue
		}
		if slices.Contains(taskCustodyOverTheTreeFence, migration.Version) {
			overTheFence = append(overTheFence, migration.Version)
			continue
		}
		applyVersion(t, before, migration.Version)
	}
	want := withShapeChangesOf(t, schemaShape(t, before), overTheFence)
	if through == 0 || through >= quietTreeNoticeRecoveryVersion {
		want = append(want, "version "+strconv.Itoa(quietTreeNoticeRecoveryVersion))
	}
	kept := func(line string) bool { return severalMergesRollbackResidue(line) || keptAfterSliceRollback(line) }
	got, want := slices.DeleteFunc(schemaShape(t, st), kept), slices.DeleteFunc(want, kept)
	slices.Sort(want)
	if !reflect.DeepEqual(got, want) {
		extra, missing := shapeDiff(got, want)
		t.Fatalf("the way back left a schema other than the release before's with the migrations that carry no way back: extra %q; missing %q", extra, missing)
	}
}

func withShapeChangesOf(t *testing.T, shape []string, versions []int) []string {
	t.Helper()
	if len(versions) == 0 {
		return shape
	}
	store := emptyStore(t)
	for _, version := range versions {
		migrateThrough(t, store, version-1)
		before := schemaShape(t, store)
		migrateThrough(t, store, version)
		added, removed := shapeDiff(schemaShape(t, store), before)
		shape = slices.DeleteFunc(shape, func(line string) bool { return slices.Contains(removed, line) })
		for _, line := range added {
			if !treeFenceTrigger(line) {
				shape = append(shape, line)
			}
		}
	}
	return shape
}

func treeFenceTrigger(line string) bool {
	return strings.HasPrefix(line, "trigger ") && strings.Contains(line, " EXECUTE FUNCTION legion_tree_fence(")
}

func applyNoWayBackAbove(t *testing.T, store *Store, version int) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version <= version {
			continue
		}
		if _, err := migrations.WayBack(migration.Version); errors.Is(err, migrations.ErrNoWayBack) {
			applyVersion(t, store, migration.Version)
		}
	}
}
