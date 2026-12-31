package store

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

const engineTimerNoticesDroppedVersion = 20261228153526

func TestMigrationDropsTheLookAndRetroBoundsAndTheirWayBackPutsTheBoundsBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, lastVersionWithRetroBounds)
	indexPredicate := func() string {
		t.Helper()
		var predicate string
		if err := store.Pool().QueryRow(ctx, `select pg_get_expr(indpred, indrelid) from pg_index
			where indexrelid = 'outbox_project_kind_due'::regclass`).Scan(&predicate); err != nil {
			t.Fatalf("read outbox_project_kind_due: %v", err)
		}
		return predicate
	}
	before := indexPredicate()
	for _, kind := range []string{"'check_look'", "'retro_bound'", "'check_bound'"} {
		if !strings.Contains(before, kind) {
			t.Fatalf("outbox_project_kind_due before the migration: %s, want %s", before, kind)
		}
	}
	execAll(t, store,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		 values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'admitted', 1, 'todo', 'A', 1)`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		 ('check_look', 'LEGION-208', '{"look":2,"openedAt":"2026-12-24T00:00:00Z"}', 0, now(), ''),
		 ('retro_bound', 'LEGION-208', '{"generation":1,"task":"a"}', 0, now(), ''),
		 ('check_bound', 'LEGION-208', '{"openedAt":"2026-12-24T00:00:00Z"}', 0, now(), ''),
		 ('notice', 'LEGION-208', '{"kind":"worker-died","role":"implementer"}', 0, now(), '')`)
	if _, err := store.Pool().Exec(ctx, insertEndedRetro, "LEGION-208", "bound"); err != nil {
		t.Fatalf("seed a run retro ended at its bound: %v", err)
	}
	execAll(t, store,
		`insert into task_retros (issue, generation, task, tree, retro_started_at, opened_at, bound_at, agent, entry, ended_at, outcome, ended_by)
		 values ('LEGION-208', 1, 'a', 'LEGION-208', now(), now(), now(), 'legion-legion-legion-208-implementer', 0, now(), 'stopped', 'bound'),
		   ('LEGION-208', 1, 'b', 'LEGION-208', now(), now(), now(), 'legion-legion-legion-208-implementer-2', 0, null, '', '')`)

	if applied := migrateThrough(t, store, engineTimerNoticesDroppedVersion); applied != 1 {
		t.Fatalf("the migration applied %d migrations, want it alone", applied)
	}
	after := indexPredicate()
	if strings.Contains(after, "'check_look'") || strings.Contains(after, "'retro_bound'") || !strings.Contains(after, "'check_bound'") {
		t.Fatalf("outbox_project_kind_due after the migration: %s, want check_bound and neither retired timer kind", after)
	}
	if got, want := rowsAsText(t, store, `select kind from outbox order by id`), []string{"check_bound", "notice"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("outbox kinds after the migration = %v, want %v: every queued look and retro bound deleted, nothing else", got, want)
	}
	ends := func() []string {
		t.Helper()
		return rowsAsText(t, store, `select 'run ' || issue || ' ' || ended_by from run_retros
			union all select 'task ' || task || ' ' || ended_by from task_retros order by 1`)
	}
	if got, want := ends(), []string{"run LEGION-208 agent_gone", "task a agent_gone", "task b "}; !reflect.DeepEqual(got, want) {
		t.Fatalf("retro ends after the migration = %q, want %q: a retro ended at its bound reads as ended with its agent gone", got, want)
	}
	execAll(t, store,
		`insert into task_retros (issue, generation, task, tree, retro_started_at, opened_at, agent, entry)
		 values ('LEGION-208', 1, 'c', 'LEGION-208', now(), now(), 'legion-legion-legion-208-implementer-3', 0)`)
	if _, err := store.Pool().Exec(ctx, `update task_retros set ended_at = now(), outcome = 'stopped', ended_by = 'bound'
		where issue = 'LEGION-208' and task = 'b'`); err == nil {
		t.Fatal("task_retros took a retro ended at its bound after the migration")
	}
	if _, err := store.Pool().Exec(ctx, insertEndedRetro, "LEGION-209", "bound"); err == nil {
		t.Fatal("run_retros took a retro ended at its bound after the migration")
	}

	block, err := migrations.WayBack(engineTimerNoticesDroppedVersion)
	if err != nil {
		t.Fatalf("read the way back of %d: %v", engineTimerNoticesDroppedVersion, err)
	}
	if err := runWayBack(t, store, block); err != nil {
		t.Fatalf("run the way back of %d: %v", engineTimerNoticesDroppedVersion, err)
	}
	if got := indexPredicate(); got != before {
		t.Fatalf("outbox_project_kind_due after the way back = %s, want the release before's %s", got, before)
	}
	if got, want := ends(), []string{"run LEGION-208 bound", "task a bound", "task b ", "task c "}; !reflect.DeepEqual(got, want) {
		t.Fatalf("retro ends after the way back = %q, want %q", got, want)
	}
	if got := rowsAsText(t, store, `select task from task_retros where bound_at is null`); len(got) != 0 {
		t.Fatalf("task retros with no bound after the way back = %v, want a stand-in bound on each", got)
	}
	if _, err := store.Pool().Exec(ctx, `insert into task_retros (issue, generation, task, tree, retro_started_at, opened_at, agent, entry)
		values ('LEGION-208', 1, 'd', 'LEGION-208', now(), now(), 'legion-legion-legion-208-implementer-4', 0)`); err == nil {
		t.Fatal("task_retros took a retro with no bound after the way back")
	}
	if applied := migrateThrough(t, store, engineTimerNoticesDroppedVersion); applied != 1 {
		t.Fatalf("the roll forward after the way back applied %d migrations, want the migration alone", applied)
	}
	if got, want := ends(), []string{"run LEGION-208 agent_gone", "task a agent_gone", "task b ", "task c "}; !reflect.DeepEqual(got, want) {
		t.Fatalf("retro ends after the roll forward = %q, want %q", got, want)
	}
}
