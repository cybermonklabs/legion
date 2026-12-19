package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// TestTheAuditTableRefusesEveryChangeToItsRows: migration 0054's trigger holds audit to appends.
// Every UPDATE, DELETE and TRUNCATE of it is refused with SQLSTATE 23514, a statement that matches
// no row included, from an administrator and from a role granted every right on it, which the
// trigger does not ask about. The row the test appended reads as it was
// written after every refusal, and an INSERT and a SELECT still pass for both.
//
// Control, in the test: with the trigger dropped, every one of those statements passes, so it is
// the trigger that refuses them.
func TestTheAuditTableRefusesEveryChangeToItsRows(t *testing.T) {
	st := storetest.Open(t)
	admin := storetest.AdminPool(t, st.Pool)
	ctx := t.Context()
	schema := pgx.Identifier{tablesSchema(t, st)}.Sanitize()
	// One transaction, rolled back at the end, holds the role and every write, so nothing the test
	// makes outlives it: CREATE ROLE is transactional, and the role is the server's, not the
	// database's.
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	writer := pgx.Identifier{"audit_writer_" + uuid.NewString()}.Sanitize()
	for _, statement := range []string{
		"create role " + writer,
		"grant usage on schema " + schema + " to " + writer,
		"grant all on audit to " + writer,
		"grant usage on sequence audit_id_seq to " + writer,
		// The defaults of at and source_generation (the audit expansion) run these two, which no
		// role but the table's owner may run until it is granted them.
		"grant execute on function audit_at(), audit_source_generation() to " + writer,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var id int64
	var at time.Time
	if err := tx.QueryRow(ctx, `insert into audit (kind, actor, detail) values ('grant.used', 'session:test', '{"reason":"original"}') returning id, at`).Scan(&id, &at); err != nil {
		t.Fatalf("append an audit row: %v", err)
	}
	mutations := []string{
		`update audit set detail = '{}'`,
		`update audit set at = now() - interval '2 days'`,
		`delete from audit`,
		`truncate audit`,
		`update audit set actor = 'changed' where false`,
		`delete from audit where false`,
	}
	// attempt runs statement as role ("none" is the administrator) in a savepoint it rolls
	// back, and answers the statement's error; SET LOCAL ROLE goes with the savepoint.
	attempt := func(role, statement string) error {
		t.Helper()
		sp, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer sp.Rollback(ctx)
		if _, err := sp.Exec(ctx, "set local role "+role); err != nil {
			t.Fatalf("set local role %s: %v", role, err)
		}
		_, err = sp.Exec(ctx, statement)
		return err
	}
	for caller, role := range map[string]string{"the administrator": "none", "a role granted every right on audit": writer} {
		for _, statement := range mutations {
			var refused *pgconn.PgError
			if err := attempt(role, statement); !errors.As(err, &refused) || refused.Code != "23514" {
				t.Errorf("%s as %s answered %v, want it refused with SQLSTATE 23514: audit is only appended to", statement, caller, err)
			}
		}
		if err := attempt(role, `insert into audit (kind, actor) values ('grant.used', 'session:test')`); err != nil {
			t.Errorf("an append as %s answered %v, want it to pass", caller, err)
		}
		if err := attempt(role, `select count(*) from audit`); err != nil {
			t.Errorf("a read as %s answered %v, want it to pass", caller, err)
		}
	}
	var actor, reason string
	var still time.Time
	var rows int
	if err := tx.QueryRow(ctx, `select actor, detail->>'reason', at, (select count(*) from audit) from audit where id = $1`, id).Scan(&actor, &reason, &still, &rows); err != nil {
		t.Fatalf("read the appended row back: %v", err)
	}
	if actor != "session:test" || reason != "original" || !still.Equal(at) || rows != 1 {
		t.Errorf("after the refusals the row reads actor %q, reason %q, at %s, beside %d rows; want it as written, alone", actor, reason, still, rows)
	}

	if _, err := tx.Exec(ctx, `drop trigger audit_append_only on audit`); err != nil {
		t.Fatalf("drop the trigger for the control: %v", err)
	}
	for _, statement := range mutations {
		if err := attempt("none", statement); err != nil {
			t.Errorf("control: with the trigger dropped, %s answered %v, want it to pass, so the test would not see what refuses it", statement, err)
		}
	}
}
