package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
)

const issuePlansVersion = 20261117034837

func TestMigrationIssuePlansRefusesABadRoleAndAPlace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	exec := func(sql string) error {
		_, err := store.Pool().Exec(ctx, sql)
		return err
	}
	for _, seed := range []string{
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-208', 0, 1, 'owner', 'artifact-208', 'legion-legion-legion-208-architect', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
			values ('LEGION-208', 0, 'a', 1, 'Build the widget.', 'waiting')`,
	} {
		if err := exec(seed); err != nil {
			t.Fatalf("seed the plan: %v", err)
		}
	}
	for _, tc := range []struct {
		name, refused, stored, constraint string
	}{
		{
			name: "a role spelled with a capital",
			refused: `insert into retained_task_roles (issue, generation, task, member, role, type)
				values ('LEGION-208', 0, 'a', row(1, false), 'Implementer', 'implementation')`,
			stored: `insert into retained_task_roles (issue, generation, task, member, role, type)
				values ('LEGION-208', 0, 'a', row(1, false), 'implementer', 'implementation')`,
			constraint: "plan_steps_role_check",
		},
		{
			name:       "a running act of a kind no plan has",
			refused:    `update plan_tasks set running_kind = 'review' where issue = 'LEGION-208' and task = 'a'`,
			stored:     `update plan_tasks set running_kind = 'step', progress.position = 1 where issue = 'LEGION-208' and task = 'a'`,
			constraint: "plan_tasks_running_kind_check",
		},
		{
			name:       "a state no task is in",
			refused:    `update plan_tasks set state = 'parked' where issue = 'LEGION-208' and task = 'a'`,
			stored:     `update plan_tasks set state = 'left' where issue = 'LEGION-208' and task = 'a'`,
			constraint: "plan_tasks_state_check",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := exec(tc.refused)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != tc.constraint {
				t.Fatalf("the refused write = %v, want the check %s to refuse it", err, tc.constraint)
			}
			if err := exec(tc.stored); err != nil {
				t.Fatalf("the same write with what a plan takes = %v, want it stored", err)
			}
		})
	}
}

func TestTheIssuePlansMigrationLeavesEveryRowItFindsWithNoStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, issuePlansVersion-1)
	for _, seed := range []string{
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'reviewing', 1, 'needs_review', 'A', 1)`,
		`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, entry, entry_task)
			values ('LEGION-208', 'implementer', 'legion-LEGION-208-implementer', 'abc123', 2, '', 3, 'Continue root. Issue: LEGION-208. Phase: implementing.')`,
	} {
		if _, err := store.Pool().Exec(ctx, seed); err != nil {
			t.Fatalf("record before the migration: %v", err)
		}
	}
	for _, column := range []string{"phases set step_task = 'a'", "phases set step_place = 1"} {
		_, err := store.Pool().Exec(ctx, "update "+column)
		if err == nil || !strings.Contains(err.Error(), "does not exist") {
			t.Fatalf("update %s before the migration = %v, want the column unknown: the fixture is not the old shape", column, err)
		}
	}

	migrateThrough(t, store, issuePlansVersion)
	var task, handoff string
	var place, rounds int
	var entry int64
	if err := store.Pool().QueryRow(ctx, `select step_task, step_place, handoff_commit, rounds, entry
		from phases where issue = 'LEGION-208' and role = 'implementer'`).Scan(&task, &place, &handoff, &rounds, &entry); err != nil {
		t.Fatalf("read the implementer's row at the issue-plans migration boundary: %v", err)
	}
	if task != "" || place != 0 {
		t.Fatalf("the implementer's row at the issue-plans migration boundary runs step %d of task %q, want no step: no plan ran before it", place, task)
	}
	if handoff != "abc123" || rounds != 2 || entry != 3 {
		t.Fatalf("the implementer's row at the issue-plans migration boundary holds handoff %q, rounds %d, entry %d, want abc123, 2, 3", handoff, rounds, entry)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the issue plans: %v", err)
	}
	var implementer record.PhaseRow
	if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := record.NewStore().Phases(ctx, tx, "LEGION-208")
		if err != nil {
			return err
		}
		implementer = recordtest.RowNow(rows, nil, "LEGION-208", claim.RoleImplementer)
		return nil
	}); err != nil {
		t.Fatalf("read LEGION-208 after the migration: %v", err)
	}
	if implementer.HandoffCommit != "abc123" || implementer.Entry != 3 {
		t.Fatalf("the implementer's row after the migration = %+v, want the row the release before left", implementer)
	}
	if implementer.StepTask != "default" || implementer.StepPlace != 2 {
		t.Fatalf("the implementer's row after the step-run upgrade runs step %d of task %q, want step 2 of task default", implementer.StepPlace, implementer.StepTask)
	}
}
