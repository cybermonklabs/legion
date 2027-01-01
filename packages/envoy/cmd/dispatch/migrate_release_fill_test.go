package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func seedReleaseFill(t *testing.T, db *store.Store, documents int) {
	t.Helper()
	migrateSQL(t, db, migrateProject)
	migrateSQL(t, db, `with seeded as (
			insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
			select ('00000000-0000-0000-0000-' || lpad(n::text, 12, '0'))::uuid,
			'REL-1', 'REL', 'doc-' || n, 'doc-' || n || '.md', 'doc', false, '{"kind":"session","id":"old"}'
			from generate_series(1, $1::int) n returning id
		)
		insert into artifact_versions (artifact_id, number, created_at, markdown)
		select id, 1, '2026-10-01 UTC', 'The document' from seeded`, documents)
}

const releaseFillStep = "7d1c0000-0000-4000-8000-0000000000d1"

func seedReleasePassWork(t *testing.T, db *store.Store) {
	t.Helper()
	migrateSQL(t, db, `
		insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('step', $1, 'step', 'project', 'live', '{"task":"build","generation":2,"started_at":"2026-10-02T00:00:00Z"}',
			'2026-10-02 UTC', '{"kind":"session","id":"old"}', 0)`, releaseFillStep)
	migrateSQL(t, db, `
		insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('step', $1, 'part_of', 'issue', 'REL-1', '2026-10-02 UTC', '{"kind":"session","id":"old"}', 0)`, releaseFillStep)
	migrateSQL(t, db, `
		delete from workflow_step_order;
		update workflow_step_fill set after_id = '', done = false`)
	if !migrateRead[bool](t, db, `
		select not done and not exists (select from workflow_step_order)
			and not exists (select from workflow_step_groups) and not exists (select from workflow_step_counts)
		from workflow_step_fill where singleton`) {
		t.Fatal("the workflow step order fill must start undone with the seeded run in no table of its order")
	}
}

func requireReleaseFillEffects(t *testing.T, db *store.Store) {
	t.Helper()
	if !migrateRead[bool](t, db, `
		select count(*) = 1 and bool_and(id = $1 and issue = 'REL-1' and task = 'build' and generation = 2
			and started = '2026-10-02T00:00:00000000000') from workflow_step_order`, releaseFillStep) {
		t.Error("workflow_step_order must hold exactly the seeded run, in its task and at its start")
	}
	if !migrateRead[bool](t, db, `
		select (select count(*) = 1 and bool_and(issue = 'REL-1' and task = 'build' and runs = 1 and id = $1) from workflow_step_groups)
			and (select count(*) = 1 and bool_and(issue = 'REL-1' and runs = 1) from workflow_step_counts)`, releaseFillStep) {
		t.Error("the workflow step order must count the seeded run once in its task and once in its issue")
	}
}
