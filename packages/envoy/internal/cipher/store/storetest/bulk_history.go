package storetest

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/jackc/pgx/v5"
)

//go:embed bulk_history.sql
var bulkHistorySQL string

// SeedBulkHistory writes the decided history in bulk_history.sql on tx: 1,000,000 granted
// requests over 10,000 enrollments, including the store's existing enrollment. One record in ten
// belongs to the store's measured approver; the remaining distribution is documented in the SQL.
// Call it inside BulkFixture's load: it registers every record it writes in
// bulk_fixture_affected (RegisterBulkHistoryKeys), and BulkFixture derives exactly those
// memberships and migrates them ready. The real-process pending-cap harness runs the same file
// through its adapter inside BulkFixture, using its own explicit template, and registers the same
// keys: that stack does not meet SeedBulkHistory's one-enrollment/one-approver precondition.
//
// The store must hold exactly one enrollment and credential requests of exactly one approver;
// it answers an error before writing otherwise. The helper keeps its template and history scratch
// tables. It writes some five million rows and runs for minutes. Never run a test that calls it on
// a developer pod's small PostgreSQL: such a test runs in CI, on a server of its own.
func SeedBulkHistory(ctx context.Context, tx pgx.Tx) error {
	var enrollments, approvers int
	if err := tx.QueryRow(ctx, `select (select count(*) from enrollments),(select count(distinct approver) from credential_requests)`).Scan(&enrollments, &approvers); err != nil {
		return err
	}
	if enrollments != 1 || approvers != 1 {
		return fmt.Errorf("SeedBulkHistory needs one enrollment and credential requests of one approver; the store holds %d enrollments and %d approvers", enrollments, approvers)
	}
	if _, err := tx.Exec(ctx, `create table hot_history_template as
		select e.id enrollment_id, (select approver from credential_requests limit 1) approver from enrollments e`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, bulkHistorySQL); err != nil {
		return err
	}
	return RegisterBulkHistoryKeys(ctx, tx)
}

// RegisterBulkHistoryKeys puts the record id of every credential request and request that
// bulk_history.sql wrote, read from its hot_history scratch table, into BulkFixture's
// bulk_fixture_affected, so that BulkFixture derives a membership anchor for each of them.
// It runs inside BulkFixture's load, after the history SQL, and writes no source row.
func RegisterBulkHistoryKeys(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `insert into bulk_fixture_affected(record_id)
		select replace(request_id::text,'-','')||replace(grant_id::text,'-','') from hot_history on conflict do nothing`)
	return err
}
