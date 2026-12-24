package dispatch

import "github.com/jackc/pgx/v5"

// runsTable is the record's table, which a statement below is built around.
const runsTable = "ci_check_runs" // allowed: a name alone is no write

// backfill writes the record directly, which only the intake may.
func backfill(exec func(string, ...any), copyFrom func(pgx.Identifier)) {
	exec("UPDATE\n\tci_check_runs SET read_at = now()")              // want `^cirecordwriters: a write of ci_check_runs, a table of Dispatch's CI record, in cmd/dispatch/backfill\.go, which cirecordwriters\.Writers does not name for it: "update ci_check_runs set read_at = now\(\)"\. Publish the answer on the GitHub lane`
	exec("insert into " + runsTable + " (check_run_id) values ($1)") // want `^cirecordwriters: a write of ci_check_runs`
	copyFrom(pgx.Identifier{runsTable})                              // want `^cirecordwriters: a write of ci_check_runs`
	copyFrom(pgx.Identifier{"ci_event_parked"})                      // want `^cirecordwriters: a write of ci_event_parked`
	exec("select check_run_id from ci_check_runs")                   // allowed: a read
	exec("ci_event_gaps")                                            // allowed: a name outside a pgx.Identifier is no write
}
