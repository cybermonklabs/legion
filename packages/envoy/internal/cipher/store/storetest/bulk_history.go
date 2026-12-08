package storetest

import (
	_ "embed"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store"
)

//go:embed bulk_history.sql
var bulkHistorySQL string

// SeedBulkHistory writes the decided history in bulk_history.sql: 1,000,000 granted requests
// over 10,000 enrollments, including the store's existing enrollment. One record in ten belongs
// to the store's measured approver; the remaining distribution is documented in the SQL.
// The real-process pending-cap harness runs that same file through psql.
//
// The store must hold exactly one enrollment and credential requests of exactly one approver;
// it fails t before writing otherwise. The helper keeps its template and history scratch tables.
// It writes some five million rows and runs for minutes. Never run a test that calls it on a
// developer pod's small PostgreSQL: such a test runs in CI, on a server of its own.
func SeedBulkHistory(t testing.TB, st *store.Store) {
	t.Helper()
	ctx := t.Context()
	var enrollments, approvers int
	if err := st.Pool.QueryRow(ctx, `select (select count(*) from enrollments),(select count(distinct approver) from credential_requests)`).Scan(&enrollments, &approvers); err != nil {
		t.Fatal(err)
	}
	if enrollments != 1 || approvers != 1 {
		t.Fatalf("SeedBulkHistory needs one enrollment and credential requests of one approver; the store holds %d enrollments and %d approvers", enrollments, approvers)
	}
	if _, err := st.Pool.Exec(ctx, `create table hot_history_template as
		select e.id enrollment_id, (select approver from credential_requests limit 1) approver from enrollments e`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool.Exec(ctx, bulkHistorySQL); err != nil {
		t.Fatal(err)
	}
}
