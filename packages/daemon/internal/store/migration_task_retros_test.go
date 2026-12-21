package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestTheTaskRetrosMigrationGivesEachRunsRetroToItsMergingTask(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(all, func(m migrations.Migration) bool { return strings.HasSuffix(m.Name, "_task_retros.up.sql") })
	if at < 0 {
		t.Fatal("missing task_retros migration: a run's retro still has no task identity")
	}
	migration := all[at]
	st := emptyStore(t)
	migrateThrough(t, st, migration.Version-1)

	exec := func(sql string) {
		t.Helper()
		if _, err := st.Pool().Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	// Each legacy plan has exactly one task that no other task needs. The same issue's
	// two generations change which task that is, so looking at the newest plan is wrong.
	exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at) values
		('LEGION-208', 1, 1, 'owner', 'plan-one', 'owner', now()),
		('LEGION-208', 2, 1, 'owner', 'plan-two', 'owner', now())`)
	exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, needs) values
		('LEGION-208', 1, 'a', 1, 'A', 'done', 'step', 3, '{}'),
		('LEGION-208', 1, 'b', 1, 'B', 'done', 'merge', 0, '{a}'),
		('LEGION-208', 2, 'a', 1, 'A again', 'done', 'merge', 0, '{b}'),
		('LEGION-208', 2, 'b', 1, 'B again', 'done', 'step', 3, '{}')`)
	exec(`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
		select t.issue, t.generation, t.task, s.position, s.role, s.type, s.agent_key,
			case when s.agent_key = 'owner' then '' when t.task = 'a' then s.role else s.role || '-2' end
		from plan_tasks t cross join (values (1, 'implementer', 'implementation', ''), (2, 'reviewer', 'review', ''),
			(3, 'acceptance', 'review', 'owner')) s (position, role, type, agent_key)
		where t.issue = 'LEGION-208'`)
	exec(`insert into run_retros (issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent, entry, ended_at, outcome, ended_by) values
		('LEGION-208', 1, 'LEGION-200', '2026-12-17T08:00:00Z', '2026-12-17T09:00:00Z', null, null, '', 0, null, '', ''),
		('LEGION-208', 2, 'LEGION-208', '2026-12-18T08:00:00Z', '2026-12-18T09:00:00Z', '2026-12-18T10:00:00Z', '2026-12-19T09:00:00Z',
		 'legion-legion-legion-208-implementer', 11, null, '', ''),
		('LEGION-209', 1, 'LEGION-209', '2026-12-17T08:00:00Z', '2026-12-17T09:00:00Z', '2026-12-17T10:00:00Z', '2026-12-18T09:00:00Z',
		 'legion-legion-legion-209-implementer', 22, '2026-12-17T11:00:00Z', 'passed', 'report'),
		('LEGION-210', 1, 'LEGION-210', '2026-12-17T08:00:00Z', null, null, null, '', 0, null, '', '')`)

	const runRows = `select to_jsonb(r)::text from run_retros r order by issue, generation`
	const retroRows = `select (to_jsonb(r) - 'task')::text from task_retros r order by issue, generation, task`
	const retroFields = `array['retro_started_at', 'opened_at', 'bound_at', 'agent', 'entry', 'ended_at', 'outcome', 'ended_by']`
	before := rowsAsText(t, st, runRows)
	metadata := rowsAsText(t, st, `select (to_jsonb(r) - `+retroFields+`)::text from run_retros r order by issue, generation`)
	retros := rowsAsText(t, st, `select (to_jsonb(r) - array['started_at', 'retro_beside_merge', 'task_attestations'])::text
		from run_retros r where retro_started_at is not null order by issue, generation`)
	checkUpgrade := func() {
		t.Helper()
		if got, want := rowsAsText(t, st, `select concat_ws('/', issue, generation, task) from task_retros order by issue, generation, task`),
			[]string{"LEGION-208/1/b", "LEGION-208/2/a", "LEGION-209/1/default"}; !slices.Equal(got, want) {
			t.Fatalf("retro owners = %q, want %q: no non-merging task and no retro for a run that never had one", got, want)
		}
		if got := rowsAsText(t, st, retroRows); !slices.Equal(got, retros) {
			t.Errorf("moved retro records = %q, want the original facts %q", got, retros)
		}
		if got := rowsAsText(t, st, runRows); !slices.Equal(got, metadata) {
			t.Errorf("run records after upgrade = %q, want only the unchanged run facts %q", got, metadata)
		}
	}

	if n := migrateThrough(t, st, migration.Version); n != 1 {
		t.Fatalf("upgrade through %s ran %d migrations, want that migration alone", migration.Name, n)
	}
	checkUpgrade()

	back := wayBackOf(t, migration.Version, migration.Name)
	for run := 1; run <= 2; run++ {
		if err := runWayBack(t, st, back); err != nil {
			t.Fatalf("way back run %d for %s: %v", run, migration.Name, err)
		}
		if got := rowsAsText(t, st, runRows); !slices.Equal(got, before) {
			t.Fatalf("way back run %d restored %q, want the original run and retro records %q", run, got, before)
		}
		if got := rowsAsText(t, st, `select (to_regclass('task_retros') is null)::text`); !slices.Equal(got, []string{"true"}) {
			t.Fatalf("way back run %d left task_retros installed", run)
		}
		if n := timesRecorded(t, st, migration.Version); n != 0 {
			t.Fatalf("way back run %d left %d version rows for %s, want none", run, n, migration.Name)
		}
	}
	if n := migrateThrough(t, st, migration.Version); n != 1 {
		t.Fatalf("roll forward through %s ran %d migrations, want that migration alone", migration.Name, n)
	}
	checkUpgrade()
}
