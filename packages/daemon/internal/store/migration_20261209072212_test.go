package store

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// childrenWaitOwnerVersion is the version of the migration this file tests, so the test migrates
// through everything before it whatever lands beside it.
const childrenWaitOwnerVersion = 20261209072212

// childrenWaitOwnerRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const childrenWaitOwnerRelease = "the release that names the owner of a wait on open children"

// ownerWaits is the wait of each issue that holds one, and its owner where the column stands, by
// key.
const ownerWaits = `select concat_ws(' ', key, phase, children_wait_start, children_wait_task, children_wait_reason,
	children_wait_since::text, children_wait_children::text) from issues where children_wait_start is not null order by key`

// ownerColumn reads whether issues.children_wait_owner stands.
const ownerColumn = `select count(*)::text from information_schema.columns where table_schema = current_schema()
	and table_name = 'issues' and column_name = 'children_wait_owner'`

// waitingIssueSQL is plain SQL, not a write of the daemon: an issue of the release before this
// migration standing at phase with a wait on its open child that holds the start of start, as that
// release's write of a wait leaves its row.
func waitingIssueSQL(key, phase, start string) string {
	return fmt.Sprintf(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		children_wait_start, children_wait_task, children_wait_reason, children_wait_since, children_wait_children, children_waited_at)
		values ('%[1]s', '%[1]s', 'LEGION', '%[1]s', '%[2]s', 1, 'in_progress', 'A', 1, '%[3]s', 'Continue %[1]s.',
		'a child of %[1]s is open', '2026-12-08T12:00:00Z', '{%[1]s-C}', '2026-12-08T12:00:00Z')`, key, phase, start)
}

// planSQL is plain SQL: the plan of key at generation 1, version 1 of its owner's document, holding
// each of tasks, each `task:state:kind:position`.
func planSQL(key string, tasks ...string) []string {
	statements := []string{fmt.Sprintf(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('%[1]s', 1, 1, 'owner', 'doc-%[1]s', 'legion-legion-%[2]s-architect', now())`, key, strings.ToLower(key))}
	for _, task := range tasks {
		parts := strings.Split(task, ":")
		statements = append(statements, fmt.Sprintf(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position)
			values ('%s', 1, '%s', 1, 'Do %s.', '%s', '%s', %s)`, key, parts[0], parts[0], parts[1], parts[2], parts[3]))
	}
	return statements
}

// defaultPlanSQL is plain SQL: the plan of one task, default, that 20261207052831_step_runs wrote
// for key's run with no plan rows, its task running at its reviewer's step.
func defaultPlanSQL(key string) []string {
	return []string{
		fmt.Sprintf(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('%s', 1, 0, 'default', '', '', now())`, key),
		fmt.Sprintf(`insert into plan_tasks (issue, generation, task, plan_version, block_text, steps_by_default, state, running_kind, position)
			values ('%s', 1, 'default', 0, 'The project''s default steps.', true, 'running', 'step', 4)`, key),
	}
}

// provableWaits is the store of the release before this migration holding plain-SQL waits each of
// whose owner the store proves: LEGION-801, its plan of one task a, waiting holding reviewing;
// LEGION-802, the task default 20261207052831_step_runs wrote, waiting holding reviewing; and
// LEGION-803, implementing with no wait.
func provableWaits() []string {
	statements := []string{waitingIssueSQL("LEGION-801", "awaiting_children", "reviewing"),
		waitingIssueSQL("LEGION-802", "awaiting_children", "reviewing"),
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-803', 'LEGION-803', 'LEGION', 'LEGION-803', 'implementing', 1, 'in_progress', 'A', 1)`}
	statements = append(statements, planSQL("LEGION-801", "a:running:step:2")...)
	return append(statements, defaultPlanSQL("LEGION-802")...)
}

// ownerStore is a store of every migration before this one, holding the plain-SQL rows statements
// write.
func ownerStore(t *testing.T, statements ...string) *Store {
	t.Helper()
	store := emptyStore(t)
	migrateThrough(t, store, childrenWaitOwnerVersion-1)
	execAll(t, store, statements...)
	return store
}

// migrateChildrenWaitOwner is Migrate over the embedded migrations through this one alone
// (Store.migrate), the set the release that ships it deploys, and answers how many it applied.
func migrateChildrenWaitOwner(t *testing.T, store *Store) (int, error) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	through := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version > childrenWaitOwnerVersion })
	if through < 0 {
		through = len(all)
	}
	return store.migrate(context.Background(), all[:through])
}

// refusedByCheck says whether err is the refusal of the check named constraint.
func refusedByCheck(err error, constraint string) bool {
	return err != nil && strings.Contains(err.Error(), constraint)
}

// 20261209072212 names the owner of each wait on open children the store holds, the one task of its
// issue's generation, finished tasks counted, and copies nothing of the wait: its start, task,
// reason, moment and children stay as they stood. Its new check holds a wait whole, the owner among
// it, lets a wait stand beside another phase, and holds awaiting_children to a wait. A wait whose
// generation holds two tasks, or none, names no owner the store can prove: the migration stops,
// naming the issue, and leaves the store as it stood, the column, the old check and the version
// row among it. Each case runs on a store of its own.
//
// The fault it catches is an ambiguous wait given the first task as its owner rather than refused
// (control 4(c)): the ambiguous case migrates.
func TestTheChildrenWaitOwnerMigrationBackfillsOnlyAProvableOwner(t *testing.T) {
	t.Parallel()
	t.Run("a provable owner", func(t *testing.T) {
		t.Parallel()
		store := ownerStore(t, provableWaits()...)
		waits := rowsAsText(t, store, ownerWaits)
		if applied, err := migrateChildrenWaitOwner(t, store); err != nil || applied != 1 {
			t.Fatalf("migrate through the owner = %d migrations, %v; want this one", applied, err)
		}
		if got := rowsAsText(t, store, `select key || ' ' || coalesce(children_wait_owner, '-') from issues order by key`); !reflect.DeepEqual(got,
			[]string{"LEGION-801 a", "LEGION-802 default", "LEGION-803 -"}) {
			t.Fatalf("the owners after the migration = %q, want a's and default's, and none where no wait stands", got)
		}
		if got := rowsAsText(t, store, ownerWaits); !reflect.DeepEqual(got, waits) {
			t.Fatalf("the waits after the migration =\n%s\nwant them as they stood:\n%s", strings.Join(got, "\n"), strings.Join(waits, "\n"))
		}
		ctx := context.Background()
		if _, err := store.Pool().Exec(ctx, `update issues set children_wait_owner = null where key = 'LEGION-801'`); !refusedByCheck(err, "issues_children_wait_shape") {
			t.Fatalf("a wait with no owner = %v, want issues_children_wait_shape to refuse it", err)
		}
		if _, err := store.Pool().Exec(ctx, `update issues set phase = 'awaiting_children' where key = 'LEGION-803'`); !refusedByCheck(err, "issues_children_wait_shape") {
			t.Fatalf("awaiting_children with no wait = %v, want issues_children_wait_shape to refuse it", err)
		}
		execAll(t, store, `update issues set phase = 'implementing' where key = 'LEGION-801'`)
	})
	for _, tc := range []struct {
		name string
		plan []string
	}{
		{name: "an ambiguous owner", plan: planSQL("LEGION-804", "a:running:step:2", "b:running:step:1")},
		{name: "a wait whose generation holds no task", plan: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := ownerStore(t, append(append(provableWaits(), waitingIssueSQL("LEGION-804", "awaiting_children", "reviewing")), tc.plan...)...)
			waits := rowsAsText(t, store, ownerWaits)

			applied, err := migrateChildrenWaitOwner(t, store)

			if err == nil || !strings.Contains(err.Error(), "LEGION-804") || applied != 0 {
				t.Fatalf("migrate over %s's wait = %d migrations, %v; want none, refused naming LEGION-804", "LEGION-804", applied, err)
			}
			if got := rowsAsText(t, store, ownerColumn); !reflect.DeepEqual(got, []string{"0"}) {
				t.Fatalf("issues.children_wait_owner after the refusal = %q columns, want none: the refusal changes nothing", got)
			}
			if got := timesRecorded(t, store, childrenWaitOwnerVersion); got != 0 {
				t.Fatalf("the version rows of the migration after the refusal = %d, want none", got)
			}
			if got := rowsAsText(t, store, ownerWaits); !reflect.DeepEqual(got, waits) {
				t.Fatalf("the waits after the refusal = %q, want them as they stood: %q", got, waits)
			}
			if _, err := store.Pool().Exec(context.Background(), `update issues set phase = 'implementing' where key = 'LEGION-801'`); !refusedByCheck(err, "issues_children_wait_shape") {
				t.Fatalf("a wait outside awaiting_children after the refusal = %v, want the old issues_children_wait_shape to refuse it", err)
			}
		})
	}
}

// The way back of 20261209072212, the last paragraph of its header (migrations.WayBack), checks
// every wait before it changes anything: each must stand in awaiting_children, as the release
// before reads a wait, with its issue's generation holding exactly one task, finished tasks
// counted, which is the wait's owner. A store that passes gets the check
// 20261114232555_awaiting_children wrote back, word for word, loses the column and the version row,
// and keeps every wait whole; run twice, the second run changes nothing; and the roll forward names
// each owner again. A wait beside an active free sibling, and a wait of a plan of several tasks
// whose free siblings already finished, stop the way back before it writes anything, naming the
// issue, each case on a store of its own, so neither refusal can roll back the safe case.
//
// The fault it catches is a way back that runs over an unsafe wait, freezing the free sibling's
// work or losing the owner (control 4(d)): the refusal cases change the store.
func TestTheChildrenWaitOwnerMigrationWayBackRestoresTheOldShape(t *testing.T) {
	t.Parallel()
	t.Run("a safe way back and its roll forward", func(t *testing.T) {
		t.Parallel()
		store := ownerStore(t, provableWaits()...)
		if applied, err := migrateChildrenWaitOwner(t, store); err != nil || applied != 1 {
			t.Fatalf("migrate through the owner = %d migrations, %v; want this one", applied, err)
		}
		waits := rowsAsText(t, store, ownerWaits)
		back := wayBackOf(t, childrenWaitOwnerVersion, childrenWaitOwnerRelease)
		for run := range 2 {
			if err := runWayBack(t, store, back); err != nil {
				t.Fatalf("the way back, run %d: %v", run+1, err)
			}
		}
		if got := rowsAsText(t, store, ownerColumn); !reflect.DeepEqual(got, []string{"0"}) {
			t.Fatalf("issues.children_wait_owner after the way back = %q columns, want none", got)
		}
		if got := timesRecorded(t, store, childrenWaitOwnerVersion); got != 0 {
			t.Fatalf("the version rows of the migration after the way back = %d, want none", got)
		}
		if got := rowsAsText(t, store, ownerWaits); !reflect.DeepEqual(got, waits) {
			t.Fatalf("the waits after the way back = %q, want them whole: %q", got, waits)
		}
		const shape = `select pg_get_constraintdef(oid) from pg_constraint where conname = 'issues_children_wait_shape'`
		restored := rowsAsText(t, store, shape)
		fresh := emptyStore(t)
		migrateThrough(t, fresh, awaitingChildrenVersion)
		if want := rowsAsText(t, fresh, shape); !reflect.DeepEqual(restored, want) {
			t.Fatalf("issues_children_wait_shape after the way back = %q, want the check 20261114232555 wrote: %q", restored, want)
		}
		if _, err := store.Pool().Exec(context.Background(), `update issues set phase = 'implementing' where key = 'LEGION-801'`); !refusedByCheck(err, "issues_children_wait_shape") {
			t.Fatalf("a wait outside awaiting_children after the way back = %v, want the old check to refuse it", err)
		}

		if applied, err := migrateChildrenWaitOwner(t, store); err != nil || applied != 1 {
			t.Fatalf("the roll forward = %d migrations, %v; want this one again", applied, err)
		}
		if got := rowsAsText(t, store, `select key || ' ' || coalesce(children_wait_owner, '-') from issues order by key`); !reflect.DeepEqual(got,
			[]string{"LEGION-801 a", "LEGION-802 default", "LEGION-803 -"}) {
			t.Fatalf("the owners after the roll forward = %q, want each named again", got)
		}
		if got := rowsAsText(t, store, ownerWaits); !reflect.DeepEqual(got, waits) {
			t.Fatalf("the waits after the roll forward = %q, want them as they stood: %q", got, waits)
		}
	})
	for _, tc := range []struct {
		name  string
		rows  []string
		issue string
	}{
		{name: "an active free sibling", issue: "LEGION-806", rows: append([]string{
			`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
				children_wait_start, children_wait_task, children_wait_reason, children_wait_since, children_wait_children, children_waited_at, children_wait_owner)
				values ('LEGION-806', 'LEGION-806', 'LEGION', 'LEGION-806', 'implementing', 1, 'in_progress', 'A', 1, 'reviewing', 'Continue LEGION-806.',
				'a child of LEGION-806 is open', '2026-12-08T12:00:00Z', '{LEGION-806-C}', '2026-12-08T12:00:00Z', 'a')`},
			planSQL("LEGION-806", "a:running:step:2", "b:running:step:1")...)},
		{name: "a plan of several tasks whose free siblings already finished", issue: "LEGION-807", rows: append([]string{
			`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
				children_wait_start, children_wait_task, children_wait_reason, children_wait_since, children_wait_children, children_waited_at, children_wait_owner)
				values ('LEGION-807', 'LEGION-807', 'LEGION', 'LEGION-807', 'awaiting_children', 1, 'in_progress', 'A', 1, 'reviewing', 'Continue LEGION-807.',
				'a child of LEGION-807 is open', '2026-12-08T12:00:00Z', '{LEGION-807-C}', '2026-12-08T12:00:00Z', 'a')`},
			planSQL("LEGION-807", "a:running:step:2", "b:done:step:1")...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := ownerStore(t, provableWaits()...)
			if applied, err := migrateChildrenWaitOwner(t, store); err != nil || applied != 1 {
				t.Fatalf("migrate through the owner = %d migrations, %v; want this one", applied, err)
			}
			execAll(t, store, tc.rows...)
			const owners = `select key || ' ' || coalesce(children_wait_owner, '-') from issues order by key`
			before, waits := rowsAsText(t, store, owners), rowsAsText(t, store, ownerWaits)

			err := runWayBack(t, store, wayBackOf(t, childrenWaitOwnerVersion, childrenWaitOwnerRelease))

			if err == nil || !strings.Contains(err.Error(), tc.issue) {
				t.Fatalf("the way back over %s's wait = %v, want it refused, naming %s", tc.issue, err, tc.issue)
			}
			if got := rowsAsText(t, store, ownerColumn); !reflect.DeepEqual(got, []string{"1"}) {
				t.Fatalf("issues.children_wait_owner after the refused way back = %q columns, want it kept", got)
			}
			if got := timesRecorded(t, store, childrenWaitOwnerVersion); got != 1 {
				t.Fatalf("the version rows of the migration after the refused way back = %d, want it kept", got)
			}
			if got := rowsAsText(t, store, owners); !reflect.DeepEqual(got, before) {
				t.Fatalf("the owners after the refused way back = %q, want each kept: %q", got, before)
			}
			if got := rowsAsText(t, store, ownerWaits); !reflect.DeepEqual(got, waits) {
				t.Fatalf("the waits after the refused way back = %q, want them whole: %q", got, waits)
			}
		})
	}
}
