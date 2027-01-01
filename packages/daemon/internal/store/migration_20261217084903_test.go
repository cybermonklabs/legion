package store

import (
	"context"
	"errors"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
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
	head := schemaShape(t, st)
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
	checkWaysBackLeaveTheReleaseBefore(t, st, head, coreRunnerVersion-1, math.MaxInt)
}

func TestTheReleaseBeforeHoldsWhatAMigrationWithNoWayBackAddsToATableOnlyWhileTheRollbackKeepsThatTable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	added := []migrations.Migration{{
		Version: 29991231235958,
		Name:    "29991231235958_goal_check_note.up.sql",
		SQL: `-- 29991231235958_goal_check_note.up.sql — a fixture: a note on goal_checks, which the way back of 20261224080503_goal_checks drops.
--
-- It carries no way back.
alter table goal_checks add column note text;
`,
	}, {
		Version: 29991231235959,
		Name:    "29991231235959_task_retro_note.up.sql",
		SQL: `-- 29991231235959_task_retro_note.up.sql — a fixture: a note and an index on task_retros, which the way back of 20261228153500_task_retros keeps.
--
-- It carries no way back.
alter table task_retros add column note text;
create index task_retros_issue_fixture on task_retros (issue);
`,
	}}
	st := emptyStore(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if applied, err := st.migrate(ctx, added); err != nil || applied != len(added) {
		t.Fatalf("apply the fixtures: applied %d of %d, %v", applied, len(added), err)
	}
	head := schemaShape(t, st)
	runTheWaysBack(t, openWayBackConn(t, st), coreRunnerVersion-1, 0, "LEGION")
	checkWaysBackLeaveTheReleaseBefore(t, st, head, coreRunnerVersion-1, math.MaxInt, added...)
}

func checkWaysBackLeaveTheReleaseBefore(t *testing.T, rolledBack *Store, head []string, below, from int, noWayBack ...migrations.Migration) {
	t.Helper()
	all := append(migrationsThrough(t, from), noWayBack...)
	path := emptyStore(t)
	through := func(version int) {
		t.Helper()
		at := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version > version })
		if at < 0 {
			at = len(all)
		}
		if _, err := path.pool.pg.Migrate(t.Context(), all[:at]); err != nil {
			t.Fatalf("migrate through %d: %v", version, err)
		}
	}
	through(below)
	base := schemaShape(t, path)
	want := map[string]bool{}
	for _, line := range base {
		want[line] = true
	}
	recovery := "version " + strconv.Itoa(quietTreeNoticeRecoveryVersion)
	kept := slices.DeleteFunc(slices.Clone(head), func(line string) bool {
		return !keptAfterSliceRollback(line) && !severalMergesRollbackResidue(line) && line != recovery
	})
	stays := shapeTables(base)
	maps.Copy(stays, shapeTables(kept))
	made := map[string]bool{}
	for _, migration := range all {
		if migration.Version <= below {
			continue
		}
		_, err := migrations.WayBack(migration.Version)
		fixture := slices.ContainsFunc(noWayBack, func(m migrations.Migration) bool { return m.Version == migration.Version })
		if !fixture && !errors.Is(err, migrations.ErrNoWayBack) {
			continue
		}
		through(migration.Version - 1)
		earlier := schemaShape(t, path)
		through(migration.Version)
		added, removed := shapeDiff(schemaShape(t, path), earlier)
		for _, line := range removed {
			delete(want, line)
			delete(made, line)
		}
		existed := shapeTables(earlier)
		for table := range shapeTables(added) {
			if !existed[table] {
				stays[table] = true
			}
		}
		for _, line := range added {
			want[line] = true
			made[line] = true
		}
	}
	functions := map[string]bool{}
	for line := range want {
		if name, ok := strings.CutPrefix(line, "function "); ok {
			name, _, _ = strings.Cut(name, "(")
			functions[name] = true
		}
	}
	for line := range made {
		if table := shapeTable(line); table != "" && !stays[table] {
			delete(want, line)
			continue
		}
		if _, call, ok := strings.Cut(line, " EXECUTE FUNCTION "); ok && strings.HasPrefix(line, "trigger ") {
			if name, _, _ := strings.Cut(call, "("); !functions[name] {
				delete(want, line)
			}
		}
	}
	for _, line := range kept {
		want[line] = true
	}
	ignoreResidue := func(line string) bool {
		return severalMergesRollbackResidue(line) && !made[line]
	}
	got := slices.DeleteFunc(schemaShape(t, rolledBack), ignoreResidue)
	expected := slices.DeleteFunc(slices.Sorted(maps.Keys(want)), ignoreResidue)
	if extra, missing := shapeDiff(got, expected); len(extra)+len(missing) != 0 {
		t.Fatalf("the ways back above %d left a schema other than the release before's with the migrations that carry no way back: extra %q; missing %q", below, extra, missing)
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

func shapeTables(lines []string) map[string]bool {
	tables := map[string]bool{}
	for _, line := range lines {
		if column, ok := strings.CutPrefix(line, "column "); ok {
			table, _, _ := strings.Cut(column, ".")
			tables[table] = true
		}
	}
	return tables
}

func shapeTable(line string) string {
	for _, kind := range []string{"column ", "constraint "} {
		if rest, ok := strings.CutPrefix(line, kind); ok {
			table, _, _ := strings.Cut(rest, ".")
			return table
		}
	}
	var before string
	switch {
	case strings.HasPrefix(line, "index "):
		before, _, _ = strings.Cut(line, " USING ")
	case strings.HasPrefix(line, "trigger "):
		before, _, _ = strings.Cut(line, " FOR EACH ")
	default:
		return ""
	}
	at := strings.LastIndex(before, " ON ")
	if at < 0 {
		return ""
	}
	table, _, _ := strings.Cut(strings.TrimPrefix(before[at+len(" ON "):], "ONLY "), " ")
	if _, name, qualified := strings.Cut(table, "."); qualified {
		return name
	}
	return table
}
