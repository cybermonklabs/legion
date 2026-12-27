package store

import (
	"context"
	"errors"
	"reflect"
	"slices"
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
	before := emptyStore(t)
	migrateThrough(t, before, coreRunnerVersion-1)
	applyNoWayBackAbove(t, before, coreRunnerVersion-1)
	if got, want := slices.DeleteFunc(schemaShape(t, st), severalMergesRollbackResidue), schemaShape(t, before); !reflect.DeepEqual(got, want) {
		extra, missing := shapeDiff(got, want)
		t.Fatalf("the way back left a schema other than the release before's with the migrations that carry no way back: extra %q; missing %q", extra, missing)
	}
}

func applyNoWayBackAbove(t *testing.T, store *Store, version int) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	prerequisiteCleanup := map[int]string{
		coreRunnerVersion: `drop table core_effects, core_events, core_subjects`,
		20261217084904:    `drop table core_live_obligations, core_outage_origins, core_obligation_tables`,
		20261217084905:    `drop table core_start_errors`,
		20261221033520:    `drop table close_comments`,
		20261221115720:    `drop table experiment_owner_plan_selections`,
		treeFenceVersion:  `drop function legion_tree_fence() cascade;
			drop function legion_fence_cascades(oid, text, text[], oid[])`,
		20261222161400:    `alter table task_attestations
				drop constraint task_attestations_pkey,
				drop column task_block_id, drop column attester_block_id, drop column step_id,
				add primary key (issue, generation, task, attester, position);
			alter table step_starts drop column block_id;
			alter table plan_tasks drop column block_id`,
	}
	var temporaryVersions []int
	for _, migration := range all {
		if migration.Version <= version {
			continue
		}
		if _, needed := prerequisiteCleanup[migration.Version]; needed {
			applyVersion(t, store, migration.Version)
			temporaryVersions = append(temporaryVersions, migration.Version)
		} else if _, err := migrations.WayBack(migration.Version); errors.Is(err, migrations.ErrNoWayBack) {
			applyVersion(t, store, migration.Version)
		}
	}
	for _, temporary := range slices.Backward(temporaryVersions) {
		execAll(t, store, prerequisiteCleanup[temporary])
		if _, err := store.Pool().Exec(t.Context(), `delete from schema_version where version = $1`, temporary); err != nil {
			t.Fatalf("remove the expected schema's temporary migration %d: %v", temporary, err)
		}
	}
}
