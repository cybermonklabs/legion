package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// authorWaitVersion is the migration that adds the author wait and its recorded decision.
const authorWaitVersion = 20261211140345

// The author wait and nullable decision let a testing or review start wait for the root's
// fresh-attester read (R24). The negative controls are the unknown author_decision column and
// refused author wait before the migration. After it, both can be written. The way back clears
// only author waits, deletes every step_author row, drops the decision column, restores the
// earlier wait vocabulary and runs twice without error, also after the step-wait and plan-table
// ways back removed those shapes. Roll-forward adds the empty decision column again.
// One-site control in migrations/20261211140345_author_wait.up.sql:
// old: -- delete from outbox where kind = 'step_author';
// new: -- delete from outbox where kind = 'step_author' and false;
// The outbox assertion fails with "the way back must remove every step_author row and keep ordinary joins".
func TestAuthorWaitMigrationRecordsDecisionsAndItsWayBackClearsThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, authorWaitVersion-1)
	exec := func(statement string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, statement := range planSQL("LEGION-208", "a:running:step:1", "b:running:step:1") {
		exec(statement)
	}
	const authorWait = `update plan_tasks set step_wait = 'author', step_wait_since = '2026-12-11 14:03:45+00' where task = 'a'`
	if _, err := st.Pool().Exec(ctx, `select author_decision from plan_tasks`); err == nil || !strings.Contains(err.Error(), "author_decision") {
		t.Fatalf("reading the decision before the migration = %v, want the unknown-column negative control", err)
	}
	if _, err := st.Pool().Exec(ctx, authorWait); !refusedBy(err, "23514", "plan_tasks_step_wait_check") {
		t.Fatalf("the author wait before the migration = %v, want the old wait check's negative control", err)
	}

	migrateThrough(t, st, authorWaitVersion)
	if got := rowsAsText(t, st, `select task from plan_tasks where author_decision is not null`); len(got) != 0 {
		t.Fatalf("the migration invented decisions for existing tasks: %v", got)
	}
	if got := rowsAsText(t, st, `select is_nullable || ':' || (column_default is null)::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'plan_tasks' and column_name = 'author_decision'`); !slices.Equal(got, []string{"YES:true"}) {
		t.Fatalf("the decision column must be nullable with no non-null default: %v", got)
	}
	exec(authorWait)
	exec(`update plan_tasks set author_decision = '{"position":1,"starts":2,"candidate":"legion-legion-legion-208-reviewer","fence":"fence-a","defaultCommit":"main-tip","verdict":"not_author","reason":"no overlap","decidedAt":"2026-12-11T14:03:45Z"}' where task = 'a'`)
	exec(`update plan_tasks set step_wait = 'attestation', step_wait_since = '2026-12-11 14:03:46+00' where task = 'b'`)
	if got := rowsAsText(t, st, `select task || ':' || step_wait || ':' || (step_wait_since is null)::text || ':' || coalesce(author_decision->>'fence', 'null')
		from plan_tasks order by task`); !slices.Equal(got, []string{"a:author:false:fence-a", "b:attestation:false:null"}) {
		t.Fatalf("a task must hold its author wait and recorded decision after the migration: %v", got)
	}
	exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('step_author', 'LEGION-208', '{"generation":1,"task":"a","position":1,"attempt":2,"candidate":"legion-legion-legion-208-reviewer","fence":"fence-a"}', 0, '2026-12-11 14:03:45+00', ''),
		('step_author', 'OTHER-1', '{}', 0, '2026-12-11 14:03:45+00', ''),
		('task_branch', 'LEGION-208', '{"generation":1,"task":"a","attempt":2}', 0, '2026-12-11 14:03:45+00', '')`)
	back := wayBackOf(t, authorWaitVersion, "the author wait and its decision")
	exec(back)
	exec(back)
	if got := rowsAsText(t, st, `select task || ':' || step_wait || ':' || (step_wait_since is null)::text from plan_tasks order by task`); !slices.Equal(got, []string{"a::true", "b:attestation:false"}) {
		t.Fatalf("the way back must end only author waits and clear their moments: %v", got)
	}
	if got := rowsAsText(t, st, `select kind || ':' || issue from outbox where kind in ('step_author', 'task_branch') order by id`); !slices.Equal(got, []string{"task_branch:LEGION-208"}) {
		t.Fatalf("the way back must remove every step_author row and keep ordinary joins: %v", got)
	}
	if got := rowsAsText(t, st, `select column_name from information_schema.columns where table_schema = current_schema()
		and table_name = 'plan_tasks' and column_name = 'author_decision'`); len(got) != 0 {
		t.Fatalf("the way back must drop author_decision: %v", got)
	}
	if got := timesRecorded(t, st, authorWaitVersion); got != 0 {
		t.Fatalf("the way back must delete its version row: %d", got)
	}
	if _, err := st.Pool().Exec(ctx, authorWait); !refusedBy(err, "23514", "plan_tasks_step_wait_check") {
		t.Fatalf("the way back must refuse author waits again: %v", err)
	}
	for _, wait := range []string{"", "join", "agent", "attestation"} {
		if wait == "" {
			exec(`update plan_tasks set step_wait = '', step_wait_since = null where task = 'b'`)
			continue
		}
		exec(`update plan_tasks set step_wait = '` + wait + `', step_wait_since = '2026-12-11 14:03:46+00' where task = 'b'`)
	}

	migrateThrough(t, st, authorWaitVersion)
	exec(authorWait)
	if got := rowsAsText(t, st, `select task from plan_tasks where author_decision is not null`); len(got) != 0 {
		t.Fatalf("roll-forward must not recreate discarded decisions: %v", got)
	}
	// These selected ways back exercise missing shapes, not a full release rollback sequence.
	exec(wayBackOf(t, stepWaitVersion, stepWaitRelease))
	exec(back)
	exec(back)
	exec(`drop table plan_tasks cascade`)
	exec(back)
	exec(back)
}
