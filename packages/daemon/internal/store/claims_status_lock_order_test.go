package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestClaimStatusLockOrderUpgradesAndRollsBackWithoutChangingClaims(t *testing.T) {
	t.Parallel()
	const version = 20261226053722
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		 values ('LEGION-240', 'LEGION-240', 'LEGION', 'fixture', 'admitted', 1, 'in_progress', 'A', 0)`,
		`insert into core_obligation_tables (core, project, state) values ('workflow', 'LEGION', '{}')`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		 launch_failures, prompt_failures, prompt_retires, uncertain_streak, updated_at, message_mark_at) values
		 ('legion-legion-legion-240-architect', 'legion', 'LEGION-240', 'LEGION-240', 'architect', 0, '', '', 'queued', 0, 0, 0, 0, now(), now()),
		 ('legion-other-legion-240-implementer', 'other', 'LEGION-240', 'LEGION-240', 'implementer', 0, '', '', 'queued', 0, 0, 0, 0, now(), now())`)

	definition := func() string {
		t.Helper()
		var body string
		if err := st.Pool().QueryRow(ctx, `select pg_get_functiondef('issues_status_moves_claims_over()'::regprocedure)`).Scan(&body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	old := definition()
	if strings.Contains(old, "core_obligation_tables") {
		t.Fatal("old schema already acquired the workflow composition lock")
	}

	assertState := func(tx pgx.Tx, wantStatus string, wantOver int, wantPublish int) {
		t.Helper()
		var status string
		var claims, markedOver, unmarked, publish int
		if err := tx.QueryRow(ctx, `select i.status,
		   (select count(*) from claims where issue = i.key),
		   (select count(*) from claims where issue = i.key and over),
		   (select count(*) from claims where issue = i.key and message_mark_at is null),
		   (select count(*) from outbox where issue = i.key and kind = 'role_holders_publish')
		 from issues i where i.key = 'LEGION-240'`).Scan(&status, &claims, &markedOver, &unmarked, &publish); err != nil {
			t.Fatal(err)
		}
		if status != wantStatus || claims != 2 || markedOver != wantOver || unmarked != wantOver || publish != wantPublish {
			t.Fatalf("status %q, %d claims, %d over, %d clear message marks, %d publications; want %q, 2, %d, %d, %d", status, claims, markedOver, unmarked, publish, wantStatus, wantOver, wantOver, wantPublish)
		}
	}
	assertOpen := func() {
		t.Helper()
		if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			assertState(tx, "in_progress", 0, 0)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	verifyCloseRollback := func() {
		t.Helper()
		abort := errors.New("abort the fixture close after the status trigger runs")
		err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `update issues set status = 'done' where key = 'LEGION-240'`); err != nil {
				return err
			}
			assertState(tx, "done", 2, 1)
			return abort
		})
		if !errors.Is(err, abort) {
			t.Fatalf("fixture close rollback: %v", err)
		}
		assertOpen()
	}
	verifyCloseRollback()

	apply := func(want int) {
		t.Helper()
		if count := migrateThrough(t, st, version); count != want {
			t.Fatalf("migrating through %d applied %d migrations, want %d", version, count, want)
		}
	}
	apply(1)
	ordered := definition()
	composition := strings.Index(ordered, "from core_obligation_tables")
	claims := strings.Index(ordered, "from claims where issue = new.key order by token for update")
	if composition < 0 || claims < composition {
		t.Fatalf("the upgraded function does not take the composition lock before claims: %s", ordered)
	}
	apply(0)
	verifyCloseRollback()
	wayBack, err := migrations.WayBack(version)
	if err != nil {
		t.Fatal(err)
	}
	execAll(t, st, wayBack)
	if restored := definition(); restored != old {
		t.Fatalf("way back did not restore the earlier function: %s", restored)
	}
	verifyCloseRollback()
	apply(1)
	if reapplied := definition(); reapplied != ordered {
		t.Fatalf("reapply did not restore the ordered function: %s", reapplied)
	}
	verifyCloseRollback()
	t.Log("existing rows, old function restoration, native migration replay, and transactional claim/outbox rollback verified")
}
