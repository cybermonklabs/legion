package main

import (
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// logLineNamesDeadlock reports whether a line of a Dispatch process's log names a deadlock
// Postgres broke (pgerrcode.DeadlockDetected), in either form the log carries it: pgx's error
// text, which ends in "(SQLSTATE <code>)" (read with store.TextNamesSQLState), or the sqlstate
// field that Dispatch's own logs write for a database error without its message
// (docs.LoggedFault's error.sqlstate=<code>, which the API logs a failed request with), read with
// store.SQLStateOf. The code's characters inside another value, such as an id, are no such sign.
func logLineNamesDeadlock(line string) bool {
	if store.TextNamesSQLState(line, pgerrcode.DeadlockDetected) {
		return true
	}
	for rest := line; ; {
		_, after, found := strings.Cut(rest, "sqlstate=")
		if !found {
			return false
		}
		value, _, _ := strings.Cut(after, " ")
		if store.SQLStateOf(strings.TrimSpace(value)).Is(pgerrcode.DeadlockDetected) {
			return true
		}
		rest = after
	}
}

// logLineNamesDeadlock, which failOnDeadlockLogged (twobuild_ranks_across_projects_test.go) calls
// on each line of both builds' logs, reads a deadlock in pgx's error text and in the sqlstate field
// of docs.LoggedFault, and reads neither another code in those places nor the deadlock code's
// characters inside another value.
func TestOnlyALoggedDeadlockReadsAsADeadlock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, line string
		deadlock   bool
	}{
		{
			name:     "pgx's error text",
			line:     `level=ERROR msg="dispatch: move the issue" error="ERROR: deadlock detected (SQLSTATE ` + pgerrcode.DeadlockDetected + `)"`,
			deadlock: true,
		},
		{
			name:     "a failed request, logged with docs.LoggedFault",
			line:     `level=ERROR msg="dispatch: request failed" error.sqlstate=` + pgerrcode.DeadlockDetected + ` error.types="[*fmt.wrapError *pgconn.PgError]"`,
			deadlock: true,
		},
		{
			name:     "the sqlstate field last on its line",
			line:     `level=WARN msg="dispatch: a document room failed" room=r error=postgres sqlstate=` + pgerrcode.DeadlockDetected + "\n",
			deadlock: true,
		},
		{
			name: "another code in the sqlstate field",
			line: `level=ERROR msg="dispatch: request failed" error.sqlstate=` + pgerrcode.SerializationFailure + ` error.types="[*pgconn.PgError]"`,
		},
		{
			name: "another code in pgx's error text",
			line: `level=ERROR msg="dispatch: move the issue" error="ERROR: could not serialize access due to concurrent update (SQLSTATE ` + pgerrcode.SerializationFailure + `)"`,
		},
		{
			name: "an id that holds the deadlock code's characters",
			line: `level=INFO msg="dispatch: request" path=/api/v1/issues/X-` + pgerrcode.DeadlockDetected + `9 status=200`,
		},
	} {
		if got := logLineNamesDeadlock(row.line); got != row.deadlock {
			t.Errorf("%s: logLineNamesDeadlock = %v, want %v:\n%s", row.name, got, row.deadlock, row.line)
		}
	}
}
