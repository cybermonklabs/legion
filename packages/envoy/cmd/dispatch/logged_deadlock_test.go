package main

import (
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/sqlstate/sqlstatetest"
)

func loggedDeadlocks(output string) []string {
	return linesOfFailures(output, "", pgerrcode.DeadlockDetected)
}

func loggedMissingObjects(output string) []string {
	return linesOfFailures(output, "does not exist", pgerrcode.UndefinedTable, pgerrcode.UndefinedColumn, pgerrcode.UndefinedFunction)
}

func linesOfFailures(output, words string, codes ...string) []string {
	byField := map[string]bool{}
	for _, line := range dispatchlog.ServerLinesEitherForm(output) {
		for _, code := range sqlStateFields(line) {
			if store.SQLStateOf(code).Is(codes...) {
				byField[line.Raw] = true
			}
		}
	}
	var failures []string
	for line := range strings.Lines(output) {
		line = strings.TrimSuffix(line, "\n")
		if byField[line] || sqlstatetest.InText(line, codes...) || words != "" && strings.Contains(line, words) {
			failures = append(failures, strings.TrimSpace(line))
		}
	}
	return failures
}

func sqlStateFields(line dispatchlog.Line) []string {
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

func TestOnlyALoggedMissingObjectReadsAsOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, line string
		missing    bool
	}{
		{"a missing column in pgx's error text", `time=2026-12-20T19:41:43.223Z level=WARN msg="dispatch: refresh" error="ERROR: column i.search does not exist (SQLSTATE 42703)"`, true},
		{"a missing table in sqlstate, JSON", `{"time":"2026-12-20T19:40:40.184617998Z","severity":"WARNING","message":"dispatch: refresh","error":"postgres","sqlstate":"42P01"}`, true},
		{"a missing function in error.sqlstate, JSON", `{"time":"2026-12-20T19:40:40.184708808Z","severity":"ERROR","message":"dispatch: API handler failed","error":{"sqlstate":"42883","types":["*pgconn.PgError"]}}`, true},
		{"Postgres's words with no code", `{"time":"2026-12-20T19:40:40.184708808Z","severity":"INFO","message":"dispatch: refresh","cause":"relation \"search_term_queue\" does not exist"}`, true},
		{"another code in pgx's error text", `time=2026-12-20T19:41:43.223Z level=ERROR msg="dispatch: refresh" error="ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)"`, false},
		{"a refresh that looked first and skips itself", `{"time":"2026-12-20T19:40:40.184708808Z","severity":"INFO","message":"dispatch: the search term statistics refresh reads and writes nothing, since an input it reads is gone","gone":"issues.search"}`, false},
	} {
		got := loggedMissingObjects(row.line + "\n")
		if want := map[bool]int{true: 1, false: 0}[row.missing]; len(got) != want {
			t.Errorf("%s: loggedMissingObjects found %d lines, want %d:\n%s", row.name, len(got), want, row.line)
		}
	}
}
