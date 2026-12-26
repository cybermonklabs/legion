package store

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestOutsideTakeHistoryUpgradesFromTheEnginePrimaryKey(t *testing.T) {
	t.Parallel()
	const engineMigration = 20261225065108
	const original = "SOURCE-17"
	const task = "default/build"
	const readiness = 7
	ctx := t.Context()
	s := emptyStore(t)
	migrateThrough(t, s, engineMigration)
	var team string
	if err := s.pool.QueryRow(ctx, `insert into task_issue_custody (issue) values ('WORK-1') returning team_run::text`).Scan(&team); err != nil {
		t.Fatal(err)
	}
	insert := func(issue, request string, revision int, refused bool) error {
		_, err := s.pool.Exec(ctx, `insert into task_take_requests
			(issue, task_key, team_run, request_id, readiness_revision, refused)
			values ($1, $2, $3::uuid, $4::uuid, $5, $6)`, issue, task, team, request, revision, refused)
		return err
	}
	wantUnique := func(err error, constraint string) {
		t.Helper()
		var refusal *pgconn.PgError
		if !errors.As(err, &refusal) || refusal.Code != "23505" || refusal.ConstraintName != constraint {
			t.Fatalf("insert returned %v, want unique refusal from %s", err, constraint)
		}
	}
	refused, replacement := uuid.NewString(), uuid.NewString()
	if refused == replacement {
		t.Fatal("the control must use distinct request IDs")
	}
	if err := insert(original, refused, readiness, true); err != nil {
		t.Fatal(err)
	}
	wantUnique(insert(original, replacement, readiness, false), "task_take_requests_pkey")

	if _, err := s.Migrate(ctx); err != nil {
		t.Fatalf("upgrade the already-applied engine migration: %v", err)
	}
	if err := insert(original, replacement, readiness, false); err != nil {
		t.Fatalf("reserve a new request at the same readiness after a refusal: %v", err)
	}
	var hadRefusal, hasReservation bool
	if err := s.pool.QueryRow(ctx, `select
		exists (select 1 from task_take_requests where request_id = $1::uuid and refused),
		exists (select 1 from task_take_requests where request_id = $2::uuid and not refused and attempt is null)`,
		refused, replacement).Scan(&hadRefusal, &hasReservation); err != nil || !hadRefusal || !hasReservation {
		t.Fatalf("history after upgrade: refused=%t, pending=%t, error=%v", hadRefusal, hasReservation, err)
	}
	wantUnique(insert(original, uuid.NewString(), readiness+1, false), "unconfirmed_task_take")
	wantUnique(insert("SOURCE-18", refused, readiness, true), "task_take_requests_request_id_key")
}
