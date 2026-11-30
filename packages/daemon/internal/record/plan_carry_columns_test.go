package record

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// wantEveryColumnCarried fails t unless every row of table at LEGION-208's generation 1 has a copy
// at generation 2 over every column of table but the generation and except. The columns are read
// from the table itself (information_schema), not from a list the test keeps, so a column a later
// migration adds is compared whatever its name, and the census cannot go stale. A copy that leaves
// a column with a default out writes that default, so each such column must hold another value in
// some seeded row, or the comparison could not see it left out: a fixture that does not seed a
// column added later fails here too, naming it. The control: the same comparison with the
// generation named, which the copy does change, finds every row different.
func wantEveryColumnCarried(t *testing.T, tx pgx.Tx, table string, minimum int, except ...string) {
	t.Helper()
	ctx := context.Background()
	if except == nil {
		except = []string{}
	}
	rows, err := tx.Query(ctx, `select column_name, coalesce(column_default, 'null') from information_schema.columns
		where table_schema = 'public' and table_name = $1 and column_name <> 'generation' and not (column_name = any($2))
		order by column_name`, table, except)
	must(t, err)
	type column struct{ name, fallback string }
	columns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (column, error) {
		var c column
		err := row.Scan(&c.name, &c.fallback)
		return c, err
	})
	must(t, err)
	if len(columns) < minimum {
		t.Fatalf("%s has the columns %+v beside the generation and %q, want at least %d: the census read nothing", table, columns, except, minimum)
	}
	names := make([]string, len(columns))
	for i, c := range columns {
		names[i] = c.name
		var seeded int
		must(t, tx.QueryRow(ctx, fmt.Sprintf(`select count(*) from %s where issue = 'LEGION-208' and generation = 1 and %s is distinct from %s`,
			table, c.name, c.fallback)).Scan(&seeded))
		if seeded == 0 {
			t.Fatalf("no row of %s at generation 1 holds %s other than its default %s: a copy that left it out would pass; seed it", table, c.name, c.fallback)
		}
	}
	differ := func(list []string) int {
		t.Helper()
		var n int
		must(t, tx.QueryRow(ctx, fmt.Sprintf(`select count(*) from (
			select %[1]s from %[2]s where issue = 'LEGION-208' and generation = 1
			except select %[1]s from %[2]s where issue = 'LEGION-208' and generation = 2) d`, strings.Join(list, ", "), table)).Scan(&n))
		return n
	}
	var held int
	must(t, tx.QueryRow(ctx, fmt.Sprintf(`select count(*) from %s where issue = 'LEGION-208' and generation = 1`, table)).Scan(&held))
	if n := differ(names); n != 0 {
		t.Fatalf("%d rows of %s at generation 1 have no copy at generation 2 over the columns %q: CarryPlan leaves a column of %s behind", n, table, names, table)
	}
	if n := differ(append(names, "generation")); held == 0 || n != held {
		t.Fatalf("with the generation named, %d rows of %s differ, want all %d: the comparison cannot fail", n, table, held)
	}
}

// A carried plan holds every column of plan_steps that a step's start reads: CarryPlan copies each
// step to the new generation with every column but the generation, so a column added to the table
// and left out of the copy fails here, whatever its name (wantEveryColumnCarried). The case that
// found it is leave_session: the default steps' agent that took a key's name is written with the
// key's session to leave, and a plan carried to the next generation before that agent's first
// start must carry it, or the start resumes the key's session.
func TestACarriedPlanHoldsEveryColumnOfItsSteps(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		for _, statement := range []string{
			`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
				values ('LEGION-208', 1, 0, 'default', '', '', now())`,
			`insert into plan_tasks (issue, generation, task, plan_version, block_text, steps_by_default, state)
				values ('LEGION-208', 1, 'default', 0, 'The project''s default steps.', true, 'waiting')`,
			`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent, leave_session)
				values ('LEGION-208', 1, 'default', 1, 'tester', 'testing', '', 'tester', 'ses-key-k'),
				('LEGION-208', 1, 'default', 2, 'reviewer', 'review', 'k', 'reviewer', '')`,
		} {
			_, err := tx.Exec(ctx, statement)
			must(t, err)
		}
		must(t, NewStore().CarryPlan(ctx, tx, "LEGION-208", 1, 2, false))
		wantEveryColumnCarried(t, tx, "plan_steps", 8)
	})
}

// The rest of a carried plan is the same census over its other two tables (wantEveryColumnCarried):
// CarryPlan copies each version with every column but the generation, and so each task where the
// hand-over carries its run (carried), its hold, its branch, the needs whose join conflicted, the
// start a wait on children held of it (record.PlanTask.HeldStart), its step's wait for its agent
// and since when, and what the start that found it waiting kept for after the wait
// (record.PlanTask.WaitedStart) among them, since the carried run keeps its wait and its return
// sends each task's held start, and a step that waits goes on waiting for its agent. A plan carried
// from its start (not carried) starts each task again, so it copies every column of plan_tasks but
// the ones that say where the task stands, the start a wait held of it, the wait of its step and
// what its start kept, what it counted and the branch it took, which it writes as a task that waits
// at no act with no hold, no held start, no step wait and no kept start, every count 0, no branch
// and no conflicted join. Those are the one list the census leaves out of that copy, so a column
// added to either table is copied or the test fails. Task b is stopped, on a branch of its own with
// a conflicted join, task c held as escalated, task d running with a start of reviewing that a wait
// on children holds, and task e running at its second step, which a move back out of reviewing
// started and which waits for its agent, so each column of plan_tasks holds a value other than its
// default in some row.
//
// The fault it catches is a carried run that loses the starts its tasks hold, whose return then
// sends the issue's one wait alone (its control: the carried copy writing no held start, under
// which d's held start is not carried), and one that loses the wait of a step, whose agent would
// then be given two steps.
func TestACarriedPlanHoldsEveryColumnOfItsVersionsAndTasks(t *testing.T) {
	// restarted is every column of plan_tasks a plan carried from its start writes anew, with the
	// value each holds then.
	restarted := []struct{ column, value string }{
		{"state", "waiting"}, {"stopped_reason", ""}, {"hold_reason", ""}, {"running_kind", ""}, {"position", "0"}, {"pass", "0"},
		{"rounds", "0"}, {"conflict_rounds", "0"}, {"backward_moves", "{}"}, {"cap_told", "0"}, {"branch", ""}, {"join_conflicts", "{}"},
		{"children_wait_start", ""}, {"children_wait_task", ""}, {"children_wait_reason", ""},
		// A task carried from its start stands at no act, so no step of it waits for its agent, since
		// any moment (a null step_wait_since compares as no other value), and no start of its step
		// kept anything for after a wait: each was of a place it no longer stands at.
		{"step_wait", ""}, {"step_wait_since", ""}, {"start_reason", ""},
		{"step_wait_from", ""}, {"start_report", ""}, {"start_task", ""}, {"start_moved_back", "false"},
	}
	for _, tc := range []struct {
		name    string
		carried bool
	}{
		{"a hand-over that carries its run", true},
		{"a plan carried from its start", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st := migratedStore(t)
			inTx(t, st, func(tx pgx.Tx) {
				for _, statement := range []string{
					`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at, earlier_givers)
						values ('LEGION-208', 1, 2, 'owner', 'artifact-plan', 'legion-legion-legion-207-architect', now() - interval '1 hour',
						'{legion-legion-legion-206-architect}')`,
					`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, part_of, parent_ref, owner_role, merges, steps_by_default,
						state, stopped_reason, running_kind, position, pass, rounds, conflict_rounds, backward_moves, cap_told, branch, join_conflicts)
						values ('LEGION-208', 1, 'b', 2, 'Build the widget.', '{a}', 'a', 'dispatch://LEGION-208/plan#a', 'architect', true, true,
						'stopped', 'the owner stopped it', 'step', 1, 2, 1, 1, '{"reviewing-implementing": 1}', 1, 'legion/LEGION-208.b', '{a}')`,
					`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, hold_reason, running_kind, position)
						values ('LEGION-208', 1, 'c', 2, 'Build the gadget.', 'held', 'escalated', 'step', 1)`,
					`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position,
						children_wait_start, children_wait_task, children_wait_reason)
						values ('LEGION-208', 1, 'd', 2, 'Build the gizmo.', 'running', 'step', 1, 'reviewing', 'Review the gizmo.',
						'the implementer completed implementing, while these Dispatch children of LEGION-208 were open: LEGION-209 (todo)')`,
					`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position,
						step_wait, step_wait_since, start_reason, step_wait_from, start_report, start_task, start_moved_back)
						values ('LEGION-208', 1, 'e', 2, 'Build the doohickey.', 'running', 'step', 2, 'agent', '2026-11-30 06:00:00+00',
						'the reviewer sent the work back', 'reviewing', ' Pull request: #42.', 'Do the held work.', true)`,
					`insert into plan_steps (issue, generation, task, position, role, type)
						values ('LEGION-208', 1, 'b', 1, 'implementer', 'implementation')`,
				} {
					_, err := tx.Exec(ctx, statement)
					must(t, err)
				}
				must(t, NewStore().CarryPlan(ctx, tx, "LEGION-208", 1, 2, tc.carried))
				wantEveryColumnCarried(t, tx, "issue_plans", 6)
				var anew []struct{ column, value string }
				minimum := 28
				if !tc.carried {
					anew, minimum = restarted, 9
				}
				columns := make([]string, len(anew))
				for i, r := range anew {
					columns[i] = r.column
				}
				wantEveryColumnCarried(t, tx, "plan_tasks", minimum, columns...)
				for _, r := range anew {
					var other int
					must(t, tx.QueryRow(ctx, fmt.Sprintf(`select count(*) from plan_tasks where issue = 'LEGION-208' and generation = 2 and %s::text <> $1`, r.column),
						r.value).Scan(&other))
					if other != 0 {
						t.Fatalf("%d tasks carried from their start hold %s other than %q: each waits at no act with no hold and no held start, every count 0 and no branch",
							other, r.column, r.value)
					}
				}
			})
		})
	}
}
