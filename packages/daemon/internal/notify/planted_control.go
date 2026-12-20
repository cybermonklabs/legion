package notify

import (
	"errors"
	"os"

	"github.com/jackc/pgx/v5/pgconn"
)

// INFRA-6469 control, never merged: no BUILD rule compiles this file, so it reaches a test only as
// a file of //packages/daemon:go_source_files. Each declaration is a fault one source walk of the
// daemon must catch.

// dispatch_approval_scan_test: a daemon file that decodes a JSON member named approval and that no
// entry of the approval inventory names.
type plantedApproval struct {
	Approval string `json:"approval"`
}

type plantedClaim struct{ PluginContract int }

// api_contract_walk_test: a comparison of a contract number that no row of
// contractComparisonRows names.
func plantedContractCompare(c plantedClaim, want int) bool {
	return c.PluginContract == want
}

// record_copy_writers_test: a writer of the Dispatch copy that is not blockers.Mirror.put.
func plantedCopyWrite(s interface{ PutDispatchIssue() }) {
	s.PutDispatchIssue()
}

// pg_source_walk_test: advisory SQL outside the lock registry.
const plantedAdvisory = "SELECT pg_advisory_lock(1)"

// textcheck_test (testexec.RequireGuarded): a production write of a file a program runs, made
// with no fork lock.
func plantedInstall(name string) error {
	return os.WriteFile(name, nil, 0o755)
}

// fault_boundary_inventory_test: a read of a SQL state outside every boundary policy.
func plantedSQLState(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}
