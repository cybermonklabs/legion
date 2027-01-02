package store

import (
	"testing"

	"github.com/jackc/pgerrcode"
)

const deployReceiptReaderCensus = `select coalesce(string_agg(name, ', ' order by name), '') from (
  select c.relname || '.' || a.attname as name
    from pg_class c join pg_namespace n on n.oid = c.relnamespace
    join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
   where n.nspname = 'public'
     and c.relname = 'deploys'
     and not has_column_privilege('dispatch_reader', c.oid, a.attnum, 'SELECT')) ungranted`

// TestTheReadRoleReadsEveryDeployReceiptColumn measures the grant two ways: the catalog says the
// role may read every column of deploys, and a member of the role reads the columns that
// 20270101022739_deploys_current_and_receipts adds. The planted column is the control for both: a
// column that no migration grants appears in the census and its read is refused, in the same run,
// so a clean result cannot come from a census or a read that sees nothing.
func TestTheReadRoleReadsEveryDeployReceiptColumn(t *testing.T) {
	t.Parallel()
	st := openEmptyTestStore(t)
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, st, deployReceiptReaderCensus); got != "" {
		t.Errorf("dispatch_reader cannot read %s; 20270101022739_deploys_current_and_receipts grants each column it adds to deploys", got)
	}
	tx := readerTx(t, st)
	role := readerProbeRole(t, tx)
	const query = "select id, repo, program, current, receipt_repository_id, receipt_run_id, receipt_run_attempt, record_key," +
		" archive_digest, order_outcome, receipt_stored_at from public.deploys limit 1"
	if err := readAs(t, tx, role, query); err != nil {
		t.Errorf("%s as a member of dispatch_reader: %v", query, err)
	}
	readerSQL(t, tx, "alter table public.deploys add column planted_fingerprint text")
	var left string
	if err := tx.QueryRow(t.Context(), deployReceiptReaderCensus).Scan(&left); err != nil {
		t.Fatalf("the census over the planted column: %v", err)
	}
	if left != "deploys.planted_fingerprint" {
		t.Errorf("control: with a column no migration grants the census reads %q, want deploys.planted_fingerprint", left)
	}
	if err := readAs(t, tx, role, "select planted_fingerprint from public.deploys limit 1"); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Errorf("control: a column no migration grants reads %v to a member of dispatch_reader, want permission denied", err)
	}
}
