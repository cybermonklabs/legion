package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// stopCauseVersion is the version of the migration this file tests, so the test can migrate through
// everything before it whatever lands beside it.
const stopCauseVersion = 20261219212319

// stopCauseRelease names the release whose way back the migration's header carries, as a failure to
// read that block names it.
const stopCauseRelease = "the release whose stopped task records its cause"

// stopCauses is each task of LEGION-208, its state, the cause it stores (empty for none) and whether
// it has an episode, as text in task id order.
const stopCauses = `select task || ' ' || state || ' ' || quote_literal(coalesce(stop_cause, '')) || ' ' || (stop_episode > 0)::text
	from plan_tasks where issue = 'LEGION-208' order by task`

// The words of a lost role's stop and of a lost model's, as workflow's Walk.lostWork writes them
// into plan_tasks.stopped_reason, and the owner's stop and the stop of a failed step with no step to
// return to, as workflow's taskStopped and stopUnreturned write theirs.
const (
	lostRoleReason   = "step 2 names the role auditor, which the deployment no longer defines"
	lostModelReason  = "step 1 names the role designer, whose model gpt-9 the deployment no longer lists; it lists claude-opus"
	ownerReason      = "task a of LEGION-208 was stopped by its owner"
	unreturnedReason = "step 1 (tester) failed and no earlier step of the type implementation can take the work"
)

// stopCauseFixture is a store migrated through stopCauseVersion holding the plan of LEGION-208 at
// generation 1, with task a in state, stopped for reason, storing cause where the table takes it.
func stopCauseFixture(t *testing.T, state, cause, reason string) *Store {
	t.Helper()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, stopCauseVersion)
	if _, err := st.Pool().Exec(ctx, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, stopped_reason, stop_cause, running_kind, position)
		values ('LEGION-208', 1, 'a', 1, 'Build the widget.', $1, $2, nullif($3, ''), 'step', 1)`, state, reason, cause); err != nil {
		t.Fatal(err)
	}
	return st
}

// 20261219212319 records the cause of a stop only where a writer of this release names it, and gives
// each stop an episode. Every stop recorded before it has no cause the record knows, whatever its
// reason says: the test seeds, by plain SQL before the migration, tasks stopped with an owner's
// reason, a lost role's, a lost model's and a failed step's, a running task, a task held escalated,
// a task that left the workflow after its stop, and the legacy merge row held for its children. The
// migration gives each stop and the legacy row a distinct episode and no cause, and every other row
// neither. The way back drops the columns, the constraint, the trigger, its function, the index and
// the sequence and deletes the version row, the tasks standing where they stood; Migrate then does
// the same again. The test reruns only the way-back block with its columns already gone, then after
// dropping plan_tasks.
//
// The fault it catches is a migration that reads a cause from a reason (an owner's stop whose words
// look like a lost role's would be told as a lost role's), and a stop with no episode, which the
// controller's notice could not be marked for.
func TestMigrationStopCauseMakesEveryOldStopUnknownWithAnEpisode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, stopCauseVersion-1)
	exec := func(sql string, args ...any) error {
		_, err := st.Pool().Exec(ctx, sql, args...)
		return err
	}
	if err := exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`); err != nil {
		t.Fatalf("record the plan of LEGION-208 before the migration: %v", err)
	}
	for _, task := range []struct{ id, state, reason, hold, kind string }{
		{"a", "stopped", ownerReason, "", "step"},
		{"b", "stopped", lostRoleReason, "", "step"},
		{"c", "stopped", lostModelReason, "", "step"},
		{"d", "stopped", unreturnedReason, "", "step"},
		{"e", "running", "", "", "step"},
		{"f", "held", "", "escalated", "step"},
		{"g", "left", lostRoleReason, "", "step"},
		{"h", "held", "", "children", "merge"},
	} {
		position := 1
		if task.kind == "merge" {
			position = 0
		}
		if err := exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, stopped_reason, hold_reason, running_kind, position)
			values ('LEGION-208', 1, $1, 1, 'Build the widget.', $2, $3, $4, $5, $6)`, task.id, task.state, task.reason, task.hold, task.kind, position); err != nil {
			t.Fatalf("record task %s of LEGION-208 before the migration: %v", task.id, err)
		}
	}
	if err := exec("update plan_tasks set stop_episode = 0"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("update plan_tasks set stop_episode before the migration = %v, want the column unknown: the fixture is not the old shape", err)
	}

	migrated := []string{
		"a stopped '' true",
		"b stopped '' true",
		"c stopped '' true",
		"d stopped '' true",
		"e running '' false",
		"f held '' false",
		"g left '' false",
		"h held '' true",
	}
	distinct := `select count(distinct stop_episode)::text from plan_tasks where issue = 'LEGION-208' and stop_episode > 0`
	check := func(when string) {
		t.Helper()
		if got := rowsAsText(t, st, stopCauses); !slices.Equal(got, migrated) {
			t.Fatalf("the tasks %s = %v, want %v", when, got, migrated)
		}
		if got := rowsAsText(t, st, distinct); !slices.Equal(got, []string{"5"}) {
			t.Fatalf("the distinct episodes %s = %v, want one for each of the five unknown stops", when, got)
		}
	}
	migrateThrough(t, st, stopCauseVersion)
	check("after the migration")

	wayBack := wayBackOf(t, stopCauseVersion, stopCauseRelease)
	for run := 1; run <= 2; run++ {
		if err := exec(wayBack); err != nil {
			t.Fatalf("run %d of the migration's way back: %v", run, err)
		}
	}
	for _, gone := range []string{"stop_cause", "stop_cause_stamp", "stop_episode"} {
		if err := exec(`update plan_tasks set ` + gone + ` = default`); err == nil || !strings.Contains(err.Error(), "does not exist") {
			t.Fatalf("a write of plan_tasks.%s after the way back = %v, want the column gone", gone, err)
		}
	}
	for what, query := range map[string]string{
		"version row": `select count(*)::text from schema_version where version = 20261219212319`,
		"sequence":    `select count(*)::text from pg_class where relname = 'plan_tasks_stop_episode_seq'`,
		"index":       `select count(*)::text from pg_class where relname = 'plan_tasks_unknown_stops'`,
		"functions":   `select count(*)::text from pg_proc where proname in ('plan_tasks_stop_episode', 'plan_tasks_legacy_held_episode')`,
	} {
		if got := rowsAsText(t, st, query); !slices.Equal(got, []string{"0"}) {
			t.Fatalf("the %s after the way back = %v, want none", what, got)
		}
	}
	// The release before stops task e after the way back, writing no cause, as it always did.
	if err := exec(`update plan_tasks set state = 'stopped', stopped_reason = $1 where task = 'e'`, ownerReason); err != nil {
		t.Fatalf("the release before's stop of task e after the way back = %v, want it written", err)
	}
	migrated[4] = "e stopped '' true"
	migrateThrough(t, st, stopCauseVersion)
	if got := rowsAsText(t, st, stopCauses); !slices.Equal(got, migrated) {
		t.Fatalf("the tasks after the roll forward = %v, want %v", got, migrated)
	}
	if got := rowsAsText(t, st, distinct); !slices.Equal(got, []string{"6"}) {
		t.Fatalf("the distinct episodes after the roll forward = %v, want six", got)
	}

	if err := exec(wayBack); err != nil {
		t.Fatalf("run the way back to drop the columns again: %v", err)
	}
	if err := exec(`drop table plan_tasks cascade`); err != nil {
		t.Fatalf("drop plan_tasks as the way back of 20261117034837 does: %v", err)
	}
	if err := exec(wayBack); err != nil {
		t.Fatalf("the way back once plan_tasks is gone: %v, want each statement to run with no error", err)
	}
}

// A writer of this release and one of the release before can write the same row at once. PostgreSQL
// orders them, and the trigger judges each write by its own statement: the new writer's stamp binds
// its cause, and the old writer's stop, naming none, leaves the cause unknown.
func TestMigrationStopCauseOrdersConcurrentWriters(t *testing.T) {
	t.Parallel()
	const newStop = `update plan_tasks set state = 'stopped', stopped_reason = $1, stop_cause = 'owner',
		stop_cause_stamp = nextval('plan_tasks_stop_episode_seq') where task = 'a'`
	const oldStop = `update plan_tasks set state = 'stopped', stopped_reason = $1 where task = 'a'`
	for _, tc := range []struct {
		name, first, firstReason, second, secondReason, want string
	}{
		{"old then new", oldStop, lostRoleReason, newStop, lostRoleReason, "owner"},
		{"new then old", newStop, ownerReason, oldStop, ownerReason, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := stopCauseFixture(t, "running", "", "")
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			first, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer first.Rollback(context.Background())
			if _, err := first.Exec(ctx, tc.first, tc.firstReason); err != nil {
				t.Fatal(err)
			}
			second, release, err := st.Pool().acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			// The pool's release counts the connection out; the connection goes back to pgx's pool
			// first (pg.Pool.Acquire), or closing the pool at cleanup waits for it.
			defer func() {
				second.Release()
				release()
			}()
			pid := second.Conn().PgConn().PID()
			done := make(chan error, 1)
			go func() {
				_, err := second.Exec(ctx, tc.second, tc.secondReason)
				done <- err
			}()
			ticker := time.NewTicker(20 * time.Millisecond)
			defer ticker.Stop()
			for {
				var blocked bool
				if err := st.Pool().QueryRow(ctx, `select cardinality(pg_blocking_pids($1)) > 0`, pid).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				if blocked {
					break
				}
				select {
				case err := <-done:
					t.Fatalf("the second writer returned before the first released its row: %v", err)
				case <-ctx.Done():
					t.Fatal("the second writer did not block on the first")
				case <-ticker.C:
				}
			}
			if err := first.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if got := rowsAsText(t, st, stopCauses); !slices.Equal(got, []string{"a stopped '" + tc.want + "' true"}) {
				t.Fatalf("the ordered writes read %v, want cause %q with an episode", got, tc.want)
			}
		})
	}
}
