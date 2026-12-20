package store

import (
	"reflect"
	"testing"
)

func TestPassedHeadOnBaseMigrationAndWayBack(t *testing.T) {
	t.Parallel()
	const version = 20261219223239
	before := emptyStore(t)
	migrateThrough(t, before, version-1)
	if got := columnShape(t, before, "plan_tasks", "passed_head_on_base"); got != "" {
		t.Fatalf("before migration the column exists: %s", got)
	}
	beforeShape := schemaShape(t, before)
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-2', 1, 1, 'owner', 'doc', 'legion-legion-legion-2-architect', now());
		insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
		values ('LEGION-2', 1, 'a', 1, 'Build it.', 'waiting')`)
	migrateThrough(t, st, version)
	if got := columnShape(t, st, "plan_tasks", "passed_head_on_base"); got == "" {
		t.Fatal("migration did not add plan_tasks.passed_head_on_base")
	}
	if got := rowsAsText(t, st, `select data_type || ' ' || is_nullable from information_schema.columns
		where table_schema = current_schema() and table_name = 'plan_tasks' and column_name = 'passed_head_on_base'`); !reflect.DeepEqual(got, []string{"text NO"}) {
		t.Fatalf("column type and nullability = %q, want text NO", got)
	}
	if got := rowsAsText(t, st, `select passed_head_on_base from plan_tasks where issue = 'LEGION-2'`); !reflect.DeepEqual(got, []string{""}) {
		t.Fatalf("new task's base ancestry = %q, want an empty head", got)
	}
	afterShape := schemaShape(t, st)
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('base_ancestry_read', 'LEGION-2', '{"generation":1}', 0, now(), ''),
		('close_read', 'LEGION-2', '{}', 0, now(), '');
		insert into processed_events (source, event_id) values
		('outbox', 'base-ancestry:old'), ('outbox', 'other')`)
	for range 2 {
		execAll(t, st, wayBackOf(t, version, "the release that reads passed heads on their base"))
	}
	if got := rowsAsText(t, st, `select kind from outbox order by kind`); !reflect.DeepEqual(got, []string{"close_read"}) {
		t.Fatalf("way back kept outbox kinds %q, want the unrelated read", got)
	}
	if got := rowsAsText(t, st, `select event_id from processed_events where source = 'outbox' order by event_id`); !reflect.DeepEqual(got, []string{"other"}) {
		t.Fatalf("way back kept processed events %q, want the unrelated event", got)
	}
	if got := schemaShape(t, st); !reflect.DeepEqual(got, beforeShape) {
		extra, missing := shapeDiff(got, beforeShape)
		t.Fatalf("way back changed the prior schema: extra %q; missing %q", extra, missing)
	}
	migrateThrough(t, st, version)
	if got := schemaShape(t, st); !reflect.DeepEqual(got, afterShape) {
		extra, missing := shapeDiff(got, afterShape)
		t.Fatalf("roll forward changed the new schema: extra %q; missing %q", extra, missing)
	}
}
