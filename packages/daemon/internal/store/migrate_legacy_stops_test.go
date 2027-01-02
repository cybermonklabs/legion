package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestTheWorkflowMoveKeepsClaimStopsAndTheirWriteBoundary(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, 20261225235258)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq)
		select issue, issue, 'LEGION', issue, 'testing', 1, 'in_progress', 'in_progress', 'A', 7
		from unnest(array['LEGION-911','LEGION-912','LEGION-913','LEGION-914']) issue`,
		`insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq)
		 values ('LEGION-915','LEGION-915','LEGION','Quiet','done',1,'todo','todo','A',7)`,
		`insert into claims (token, project, tree, issue, role, generation, state, suspended_by, retired_at_write_mark,
			last_start_row, session, session_file, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select 'legion-legion-' || lower(issue) || '-architect', 'legion', issue, issue, 'architect', 2, state, source, retired_mark,
			20, 'old-session', '', 0, 0, 0, 0
		from (values ('LEGION-911','suspended','operator',0), ('LEGION-912','suspended','controller',0),
			('LEGION-913','retired','',80), ('LEGION-914','suspended','project_release',0),
			('LEGION-915','suspended','operator',0)) seed(issue, state, source, retired_mark)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, write_mark)
		select id, 'supervise', issue, jsonb_strip_nulls(jsonb_build_object('op','start','role','architect','tree',issue,'generation',1,'claim',token)),
			0, now(), '', mark
		from (values (31,'LEGION-911',null,21), (32,'LEGION-912',null,22),
			(51,'LEGION-913',null,81), (52,'LEGION-913','legion-legion-legion-913-architect',80),
			(53,'LEGION-913',null,79), (54,'LEGION-914',null,81)) seed(id, issue, token, mark)`,
		`select setval(pg_get_serial_sequence('outbox', 'id'), 54)`)
	ctx := t.Context()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, tc := range []struct {
			issue string
			row   int64
			hold  bool
			deny  bool
		}{
			{"LEGION-911", 31, true, true},
			{"LEGION-912", 32, true, true},
			{"LEGION-913", 51, true, false},
			{"LEGION-913", 52, true, true},
			{"LEGION-913", 53, true, true},
			{"LEGION-914", 54, false, false},
			{"LEGION-915", 0, true, true},
		} {
			token, err := claim.NewToken("legion", tc.issue, claim.RoleArchitect)
			if err != nil {
				return err
			}
			held, err := ClaimTx(ctx, tx, token)
			if err != nil {
				return err
			}
			if held.Generation != 2 || held.Session != "old-session" || held.StopHolds() != tc.hold {
				t.Errorf("%s: generation=%d, session=%q, hold=%t; want original generation and session, hold=%t",
					token, held.Generation, held.Session, held.StopHolds(), tc.hold)
			}
			stop, err := ClaimStartStop(ctx, tx, token, tc.row)
			if err != nil {
				return err
			}
			if (stop != 0) != tc.deny {
				t.Errorf("%s row %d: stop=%d, want refused=%t", token, tc.row, stop, tc.deny)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var staged bool
	if err := st.Pool().QueryRow(ctx, `select exists (select 1 from task_workflow_imports where issue = 'LEGION-915')`).Scan(&staged); err != nil || staged {
		t.Fatalf("the quiet claim must be protected even outside the staged set: staged=%t, error=%v", staged, err)
	}
	retired, err := claim.NewToken("legion", "LEGION-913", claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	row, err := StartTaskRetryPastStop(ctx, st.Pool(), retired, 20)
	if err != nil || row <= 54 {
		t.Fatalf("authorized retry has row %d, error=%v; want a new row after every old order", row, err)
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		held, err := ClaimStopHolds(ctx, tx, retired)
		if err != nil {
			return err
		}
		refused, err := ClaimStartStop(ctx, tx, retired, 52)
		if err != nil {
			return err
		}
		if held || refused == 0 {
			t.Errorf("authorized retry left hold=%t and old row 52's refusal=%d; want a lifted hold without reviving the old order", held, refused)
		}
		if _, err := tx.Exec(ctx, `delete from claims where token = $1`, string(retired)); err != nil {
			return err
		}
		refused, err = KeepClaimStartStop(ctx, tx, retired, 52)
		if err != nil {
			return err
		}
		if refused == 0 {
			t.Error("discarding the retired claim made its original outbox order eligible")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
