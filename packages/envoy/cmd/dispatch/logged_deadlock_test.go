package main

import (
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

// loggedDeadlocks is each line of a Dispatch process's log output that names a deadlock Postgres
// broke (pgerrcode.DeadlockDetected), trimmed. A line names one with pgx's error text, which ends
// in "(SQLSTATE <code>)" (read with store.TextNamesSQLState), or with the sqlstate field that
// Dispatch's own logs write for a database error without its message: a document room failure's
// sqlstate, and docs.LoggedFault's sqlstate, which a failed request logs inside its error group.
// failOnDeadlockLogged reads an earlier release's log beside this build's, so a field is read in
// either form, through logtest's reader: the JSON form nests the group as an object, error, and
// the text form writes it as the key error.sqlstate. The code's characters inside another value,
// such as an id, are no such sign.
func loggedDeadlocks(output string) []string {
	byField := map[string]bool{}
	for _, line := range logtest.ServerLinesEitherForm(output) {
		for _, code := range sqlStateFields(line) {
			if store.SQLStateOf(code).Is(pgerrcode.DeadlockDetected) {
				byField[line.Raw] = true
			}
		}
	}
	var deadlocks []string
	for line := range strings.Lines(output) {
		line = strings.TrimSuffix(line, "\n")
		if byField[line] || store.TextNamesSQLState(line, pgerrcode.DeadlockDetected) {
			deadlocks = append(deadlocks, strings.TrimSpace(line))
		}
	}
	return deadlocks
}

// sqlStateFields is each SQLSTATE code line holds in a sqlstate field of its own or of its error
// group.
func sqlStateFields(line logtest.Line) []string {
	var codes []string
	for _, name := range []string{"sqlstate", "error.sqlstate"} {
		if code, ok := line.Field(name); ok {
			codes = append(codes, code)
		}
	}
	if fault, ok := line.Attrs["error"].(map[string]any); ok {
		if code, ok := fault["sqlstate"].(string); ok {
			codes = append(codes, code)
		}
	}
	return codes
}

// loggedDeadlocks, which failOnDeadlockLogged (twobuild_ranks_across_projects_test.go) calls on
// both builds' logs, reads a deadlock in pgx's error text and in each sqlstate field, in the JSON
// lines this build's server writes and the text lines an earlier build's wrote, and reads neither
// another code in those places nor the deadlock code's characters inside another value. The lines
// of the room failure and the failed request are captured from docs' writers, the room failure's
// sqlstate (roomFailureSQLState) and docs.LoggedFault, given a *pgconn.PgError of the code, through
// logging.NewCloudHandler and through slog's text handler.
func TestOnlyALoggedDeadlockReadsAsADeadlock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, line string
		deadlock   bool
	}{
		{
			name:     "pgx's error text",
			line:     `time=2026-12-20T19:41:43.223Z level=ERROR msg="dispatch: move the issue" error="ERROR: deadlock detected (SQLSTATE 40P01)"`,
			deadlock: true,
		},
		{
			name:     "a room failure's sqlstate, JSON",
			line:     `{"time":"2026-12-20T19:40:40.184617998Z","severity":"WARNING","message":"dispatch: a document room failed","room":"DEMO/spec-md","error":"postgres","sqlstate":"40P01"}`,
			deadlock: true,
		},
		{
			name:     "a room failure's sqlstate, text",
			line:     `time=2026-12-20T19:41:43.223Z level=WARN msg="dispatch: a document room failed" room=DEMO/spec-md error=postgres sqlstate=40P01`,
			deadlock: true,
		},
		{
			name:     "a failed request's error.sqlstate, JSON",
			line:     `{"time":"2026-12-20T19:40:40.184708808Z","severity":"ERROR","message":"dispatch: API handler failed","error":{"sqlstate":"40P01","types":["*fmt.wrapError","*pgconn.PgError"]}}`,
			deadlock: true,
		},
		{
			name:     "a failed request's error.sqlstate, text",
			line:     `time=2026-12-20T19:41:43.224Z level=ERROR msg="dispatch: API handler failed" error.sqlstate=40P01 error.types="[*fmt.wrapError *pgconn.PgError]"`,
			deadlock: true,
		},
		{
			name: "another code in error.sqlstate, JSON",
			line: `{"time":"2026-12-20T19:40:40.184736948Z","severity":"ERROR","message":"dispatch: API handler failed","error":{"sqlstate":"40001","types":["*fmt.wrapError","*pgconn.PgError"]}}`,
		},
		{
			name: "the deadlock code's characters in a room's name, JSON",
			line: `{"time":"2026-12-20T19:40:40.184757288Z","severity":"WARNING","message":"dispatch: a document room failed","room":"DEMO-40P01/spec-md","error":"unclassified"}`,
		},
		{
			name: "another code in pgx's error text",
			line: `time=2026-12-20T19:41:43.223Z level=ERROR msg="dispatch: move the issue" error="ERROR: could not serialize access due to concurrent update (SQLSTATE 40001)"`,
		},
		{
			name: "an id that holds the deadlock code's characters, text",
			line: `time=2026-12-20T19:41:43.223Z level=INFO msg="dispatch: request" path=/api/v1/issues/X-40P019 status=200`,
		},
	} {
		got := loggedDeadlocks(row.line + "\n")
		if want := map[bool]int{true: 1, false: 0}[row.deadlock]; len(got) != want {
			t.Errorf("%s: loggedDeadlocks found %d lines, want %d:\n%s", row.name, len(got), want, row.line)
		}
	}
}
