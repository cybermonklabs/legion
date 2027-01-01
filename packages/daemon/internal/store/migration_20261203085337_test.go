package store

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

const phaseStepKeyVersion = 20261203085337

const phaseStepKeyRelease = "the release that keys a phases row by its step"

func TestAPhasesRowIsTheRowOfAStepAndTheWayBackFoldsARolesRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, phaseStepKeyVersion-1)
	const releaseBeforesUpsert = `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, entry, step_task, step_place) values `
	const releaseBeforesTarget = ` on conflict (issue, role) do update set claim = excluded.claim, entry = excluded.entry`
	execAll(t, store, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'a plan', 'reviewing', 1, 'in_progress', 'A', 1),
		('LEGION-209', 'LEGION-209', 'LEGION', 'no plan', 'testing', 1, 'in_progress', 'B', 1)`)
	execAll(t, store, releaseBeforesUpsert+`('LEGION-208', 'implementer', 'a', 'head', 0, '', 1, 't', 1), ('LEGION-208', 'reviewer', 'r', '', 0, '', 2, 't', 2),
		('LEGION-209', 'tester', 'te', '', 0, '', 1, '', 0)`+releaseBeforesTarget)
	if _, err := store.Pool().Exec(ctx, releaseBeforesUpsert+`('LEGION-208', 'implementer', 'a', '', 0, '', 3, 't', 0)`); err == nil {
		t.Fatal("a second row of the implementer was taken before the migration, want the key (issue, role) to refuse it: the fixture is not the old shape")
	}
	if applied := migrateThrough(t, store, phaseStepKeyVersion); applied != 1 {
		t.Fatalf("migrate through the phase step key applied %d migrations, want this one", applied)
	}

	const key = `select string_agg(a.attname, ',' order by k.n) from pg_index i
		cross join lateral unnest(i.indkey) with ordinality k(attnum, n)
		join pg_attribute a on a.attrelid = i.indrelid and a.attnum = k.attnum
		where i.indrelid = 'phases'::regclass and i.indisprimary`
	if got, want := rowsAsText(t, store, key), []string{"issue,role,step_task,step_place"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the key of phases after the migration = %v, want %v", got, want)
	}
	const rows = `select row(issue, role, claim, entry, step_task, step_place)::text from phases order by issue, role, step_task, step_place`
	before := []string{"(LEGION-208,implementer,a,1,t,1)", "(LEGION-208,reviewer,r,2,t,2)", "(LEGION-209,tester,te,1,\"\",0)"}
	if got := rowsAsText(t, store, rows); !reflect.DeepEqual(got, before) {
		t.Fatalf("the rows after the migration = %v, want each as the release before left it: %v", got, before)
	}
	execAll(t, store, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, entry, step_task, step_place)
		values ('LEGION-208', 'implementer', 'a', '', 0, '', 3, 't', 0), ('LEGION-208', 'reviewer', 'r', '', 0, '', 2, 't', 4)`)
	_, err := store.Pool().Exec(ctx, releaseBeforesUpsert+`('LEGION-209', 'tester', 'te', '', 0, '', 2, '', 0)`+releaseBeforesTarget)
	if err == nil || !strings.Contains(err.Error(), "no unique or exclusion constraint matching the ON CONFLICT specification") {
		t.Fatalf("the release before's upsert over the new key = %v, want it refused for its conflict target", err)
	}
	t.Logf("the release before's upsert over the new key is refused: %v", err)

	execAll(t, store, wayBackOf(t, phaseStepKeyVersion, phaseStepKeyRelease))
	if got, want := rowsAsText(t, store, key), []string{"issue,role"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the key of phases after the way back = %v, want %v", got, want)
	}
	folded := []string{"(LEGION-208,implementer,a,3,t,0)", "(LEGION-208,reviewer,r,2,t,4)", "(LEGION-209,tester,te,1,\"\",0)"}
	if got := rowsAsText(t, store, rows); !reflect.DeepEqual(got, folded) {
		t.Fatalf("the rows after the way back = %v, want each role's row of the highest entry, then the later step, alone: %v", got, folded)
	}
	execAll(t, store, releaseBeforesUpsert+`('LEGION-209', 'tester', 'te', '', 0, '', 2, '', 0)`+releaseBeforesTarget)
	if got := rowsAsText(t, store, `select entry::text from phases where issue = 'LEGION-209'`); !reflect.DeepEqual(got, []string{"2"}) {
		t.Fatalf("the tester's entry after the release before's upsert = %v, want 2", got)
	}
	if got := rowsAsText(t, store, `select count(*)::text from schema_version where version = 20261203085337`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the version rows of the migration after the way back = %v, want none", got)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	restorePositionalStorage(t, store)
	if got, want := rowsAsText(t, store, key), []string{"issue,role,step_task,step_place"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the key of phases after the roll forward = %v, want %v", got, want)
	}
}

func TestTheStepRecordsWayBackRunsOnceTheStepKeysWayBackFoldedARolesRows(t *testing.T) {
	t.Parallel()
	s := newRollBackStore(t)
	s.issue("LEGION-208", "LEGION-208", "retro", "", 1)
	s.exec(`update phases set entry = 1, source = row('t'::text, 1) where issue = 'LEGION-208' and role = 'implementer'`)
	s.exec(`insert into phases (issue, role, claim, handoff_commit, verdict, pass, entry, source.step_task, source.step_place)
		values ('LEGION-208', 'implementer', '', '', '', 1, 3, 't', 0)`)
	s.row("LEGION-208", "retro", 0, "open")
	s.exec(taskRetrosWayBack(t))

	stepRecords := wayBackOf(t, migrations.StepRecordsRollForward, stepRecordsRelease)
	_, err := s.store.Pool().Exec(t.Context(), stepRecords)
	if err == nil || !strings.Contains(err.Error(), "more than one row returned by a subquery used as an expression") {
		t.Fatalf("the step records' way back over a role's two rows = %v, want it refused for the witness's one row of each role", err)
	}
	t.Logf("the step records' way back before the step key's: %v", err)
	if got := rowsAsText(t, s.store, `select count(*)::text from step_starts_rollback`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the refused way back kept %v witnesses, want none", got)
	}

	s.wayBack()
	if got := rowsAsText(t, s.store, `select concat_ws(' ', witness->>'pass', witness->'entries'->>'implementer') from step_starts_rollback
		where issue = 'LEGION-208'`); !reflect.DeepEqual(got, []string{"1 3"}) {
		t.Fatalf("the witness after the step key's way back = %v, want the pass and the entry of the row it kept, %q", got, "1 3")
	}
}
