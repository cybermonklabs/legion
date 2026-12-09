package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// servingInventory is what a serving role is granted on the audit expansion's objects, the
// inventory the role split grants: INSERT and SELECT on audit and USAGE of its sequence, as
// before; SELECT on the generations and on the backfilled facts; SELECT and UPDATE on the export
// progress, the exporter's compare-and-set; EXECUTE on the two default helpers; and nothing on the
// registry, which a serving role reaches only through audit_source_generation. Beside it, the
// SELECT on the tables the grant log's join reads that serving already holds, and USAGE of the
// schema; no DELETE or TRUNCATE on any of them.
//
// The EXECUTE on audit_projection_spans_v1, at its exact eight-argument signature, is not one of
// the expansion's original schema rights: the audit projection's span reads require it. The
// exporter's per-row fills and its runs (audit_projection.go, audit_projection_run.go) select
// through it. It is STABLE and SECURITY INVOKER, and its body reads no table, calls only built-in
// functions and runs no dynamic SQL, so it gives no read that the SELECT on audit does not already
// give. Its PUBLIC EXECUTE stays revoked, and no other helper or function is granted with it.
var servingInventory = []string{
	"grant usage on schema %[1]s to %[2]s",
	"grant insert, select on audit to %[2]s",
	"grant usage on sequence audit_id_seq to %[2]s",
	"grant select on audit_generations to %[2]s",
	"grant select, update on audit_export_cursor to %[2]s",
	"grant select on audit_facts_backfill to %[2]s",
	"grant execute on function audit_at(), audit_source_generation() to %[2]s",
	"grant execute on function audit_projection_spans_v1(xid8, text, uuid, uuid, uuid, text, jsonb, jsonb) to %[2]s",
	"grant select on enrollments, launcher_credentials, requests, request_secrets to %[2]s",
}

// TestTheServingRightsInventoryCoversTheExpansion makes a NOLOGIN role, grants it servingInventory
// and nothing else, and as that role appends audit rows through AppendAudit, a row that names an
// enrollment among them, reads a generation's legacy and xid export selections and its lag and
// that row's projection source (auditProjectionSourceSQL), and compare-and-sets its progress row;
// and is refused (SQLSTATE 42501) a rotation, a read of the registry, and every UPDATE, DELETE
// and TRUNCATE of the audit table, the generations and the backfilled facts, and a DELETE and a
// TRUNCATE of the progress rows. Making a role needs
// CREATEROLE, which CI's server login holds; elsewhere the test is skipped (testdb.SkipOutsideCI).
// Everything it makes as the role, the role included, is made in one transaction it rolls back;
// the enrollment and credential it seeds first are committed outside it.
func TestTheServingRightsInventoryCoversTheExpansion(t *testing.T) {
	ctx := context.Background()
	s := expandedStore(t)
	var schema string
	if err := s.Pool.QueryRow(ctx, `select current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	enrollment, credential := uuid.NewString(), uuid.NewString()
	mustExec(t, s.Pool, `insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, expires_at)
		values ($1, 'ada@example.com', 'claimed-service', 'devbox', $2, '{}'::jsonb, now() + interval '30 days')`, credential, uuid.NewString())
	mustExec(t, s.Pool, `insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1, 'pod', 'pod-uid-1', 'ada@example.com', 'tp-1', $2, now() + interval '1 hour')`, enrollment, credential)

	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	role := pgx.Identifier{"audit_serving_" + randomSuffix(t)}.Sanitize()
	for _, statement := range []string{"create role " + role + " nologin", "grant " + role + " to current_user"} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "42501" {
				testdb.SkipOutsideCI(t, "this server's login cannot make a role to hold the serving inventory (%s): %v", statement, err)
			}
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, grant := range servingInventory {
		mustExec(t, tx, fmt.Sprintf(grant, pgx.Identifier{schema}.Sanitize(), role))
	}
	var generation uuid.UUID
	if err := tx.QueryRow(ctx, `select active from audit_generation_registry`).Scan(&generation); err != nil {
		t.Fatal(err)
	}

	// as runs work as the role in a savepoint, which it then releases when keep and rolls back
	// otherwise, and answers work's error. A rollback ends SET LOCAL ROLE with the savepoint; a
	// kept savepoint resets the role itself before its release, which would otherwise keep it.
	as := func(keep bool, work func(sp pgx.Tx) error) error {
		t.Helper()
		sp, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer sp.Rollback(ctx)
		mustExec(t, sp, "set local role "+role)
		err = work(sp)
		if err == nil && keep {
			mustExec(t, sp, "reset role")
			if err := sp.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
		return err
	}
	if err := as(true, func(sp pgx.Tx) error {
		return AppendAudit(ctx, sp, nil, loginEvent(credential),
			audit.EnrollmentCreated{EnrollmentID: enrollment, Actor: "launcher:" + credential, EnrollmentKind: "pod", RuntimeID: "pod-uid-1", Thumbprint: "tp-1"})
	}); err != nil {
		t.Fatalf("the serving role's append: %v", err)
	}
	var frozen string
	if err := tx.QueryRow(ctx, `select facts->'session'->>'runtime_id' from audit where enrollment_id = $1`, enrollment).Scan(&frozen); err != nil || frozen != "pod-uid-1" {
		t.Errorf("the serving role's enrollment.created row froze runtime %q, %v; want its enrollment's", frozen, err)
	}

	if err := as(false, func(sp pgx.Tx) error {
		var positions []AuditPosition
		const answerID = "serving-refusal-answer"
		if err := AppendAudit(ctx, sp, &positions, audit.RequestRefused{
			EnrollmentID: enrollment, Actor: "session:" + enrollment,
			Detail: audit.RefusalDetail{AnswerID: answerID, Code: "REQUEST_PENDING", Stage: "pending"},
		}); err != nil {
			return err
		}
		visible, err := auditRefusalVisible(ctx, sp, positions, audit.KindRequestRefused, answerID)
		if err == nil && !visible {
			return errors.New("the serving role could not observe its captured exact refusal position")
		}
		return err
	}); err != nil {
		t.Fatalf("the serving role's captured-position refusal read: %v", err)
	}
	for name, statement := range map[string]string{
		"the legacy selection": `select id, at from audit where source_generation = $1 and xact_id is null and id > 0 order by id limit 100`,
		"the xid selection": `select id, at, xact_id from audit where source_generation = $1 and (xact_id, id) > ('0'::xid8, 0)
			and xact_id < pg_snapshot_xmin(pg_current_snapshot()) order by xact_id, id limit 100`,
		"the lag sample": `select min(at), count(*) from audit where source_generation = $1 and xact_id is not null and id > 0`,
		"the generation": `select state, predecessor from audit_generations where id = $1`,
		"the progress":   `select phase, xact_id, last_id, confirmed_object from audit_export_cursor where source_generation = $1`,
		"the backfill":   `select count(*) from audit_facts_backfill where source_generation = $1`,
	} {
		if err := as(false, func(sp pgx.Tx) error { _, err := sp.Exec(ctx, statement, generation); return err }); err != nil {
			t.Errorf("the serving role's read of %s: %v", name, err)
		}
	}
	var at time.Time
	var id int64
	if err := tx.QueryRow(ctx, `select at, id from audit where enrollment_id = $1`, enrollment).Scan(&at, &id); err != nil {
		t.Fatal(err)
	}
	if err := as(false, func(sp pgx.Tx) error {
		rows, err := sp.Query(ctx, auditProjectionSourceSQL, generation, at, id)
		if err != nil {
			return err
		}
		read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) { return struct{}{}, nil })
		if err == nil && len(read) < 1+2*auditProjectionSegments {
			err = fmt.Errorf("the source query answered %d native rows, fewer than a header and two spans for each segment", len(read))
		}
		return err
	}); err != nil {
		t.Errorf("the serving role's read of the row's projection source: %v", err)
	}
	if err := as(false, func(sp pgx.Tx) error {
		tag, err := sp.Exec(ctx, `update audit_export_cursor set phase = 'xid', xact_id = '1'::xid8, last_id = 1,
				confirmed_object = 'audit/v1/object', confirmed_object_generation = 1
			where source_generation = $1 and phase = 'legacy' and xact_id is null and last_id = 0`, generation)
		if err == nil && tag.RowsAffected() != 1 {
			return errors.New("the compare-and-set matched no progress row")
		}
		return err
	}); err != nil {
		t.Errorf("the serving role's compare-and-set of the progress row: %v", err)
	}

	refusals := map[string]func(sp pgx.Tx) error{
		"a rotation": func(sp pgx.Tx) error { _, err := rotateAuditGeneration(ctx, sp, uuid.New()); return err },
		"a read of the registry": func(sp pgx.Tx) error {
			_, err := sp.Exec(ctx, `select active from audit_generation_registry`)
			return err
		},
	}
	updates := map[string]string{
		"audit": "actor = actor", "audit_generations": "state = state", "audit_facts_backfill": "facts = facts",
		"audit_generation_registry": "rotation = rotation",
	}
	for _, table := range []string{"audit", "audit_generations", "audit_facts_backfill", "audit_export_cursor", "audit_generation_registry"} {
		statements := []string{"delete from " + table + " where false", "truncate " + table}
		// The exporter's compare-and-set is the one UPDATE the inventory grants.
		if set, ok := updates[table]; ok {
			statements = append(statements, "update "+table+" set "+set+" where false")
		}
		for _, statement := range statements {
			refusals[statement] = func(sp pgx.Tx) error { _, err := sp.Exec(ctx, statement); return err }
		}
	}
	for name, work := range refusals {
		err := as(false, work)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Errorf("the serving role's %s answered %v; want it refused with SQLSTATE 42501", name, err)
		}
	}
}
