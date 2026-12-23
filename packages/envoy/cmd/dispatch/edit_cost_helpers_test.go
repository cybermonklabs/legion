package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// The edit-cost helpers run agent-edit-share through runSubcommand, supply request-log lines
// on stdin and print named expected-failure markers for the Job's comparison runs.
// Each command test checks its exit status before reading output, so an unavailable command
// fails at that named assertion instead of an unrelated output comparison.
//
// The command reads its lines on stdin, which runSubcommand does not hand it: a subcommand gets
// its arguments, the settings and the two writers, and nothing else (subcommands.go). So a run
// points the process's own stdin at a file of the lines and puts it back afterwards, which is why
// these tests are not parallel.

// editCostCheck names this check in the EDITCOST-EXPECTED marker read by the verdict program.
const editCostCheck = "c-edit-cost"

// failAsExpectedAtBase fails the row with `EDITCOST-EXPECTED <check> <row>`, allowing
// scripts/edit-cost-job/verdict to distinguish its expected failure from other failures.
func failAsExpectedAtBase(tb testing.TB, check, row, format string, args ...any) {
	tb.Helper()
	tb.Fatalf("EDITCOST-EXPECTED %s %s: %s", check, row, fmt.Sprintf(format, args...))
}

// runAgentEditShare runs `envoy-dispatch agent-edit-share args...` through runSubcommand with
// lines on stdin and returns its status and combined stdout/stderr.
// The caller must not run in parallel because stdin belongs to the process.
func runAgentEditShare(t *testing.T, env map[string]string, lines string, args ...string) (int, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lines")
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatalf("write the lines the run reads: %v", err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open the lines the run reads: %v", err)
	}
	defer func() { _ = file.Close() }()
	previous := os.Stdin
	os.Stdin = file
	defer func() { os.Stdin = previous }()
	var stdout, stderr bytes.Buffer
	code := runSubcommand(context.Background(), append([]string{"agent-edit-share"}, args...), envGetter(env), &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

// requestLine is one request of Dispatch's access log: what the command keeps of its line (its
// time, method, route, path, status, elapsed_ms and caller_kind) beside the fields it skips
// unread. The line's own time is the request's end, and its span runs from that time less
// elapsed back to the request's start (internal/dispatch/accesslog, serveLogged).
type requestLine struct {
	// at is when the request ended, which is the line's time.
	at time.Time
	// elapsed is how long the request took, which the line writes as elapsed_ms.
	elapsed time.Duration
	method  string
	// route is the pattern the mux mounted, as the line writes it.
	route string
	// path is the request's own path, with its ids.
	path string
	// callerKind is one of accesslog's caller kinds, `session` for an agent's edit.
	callerKind string
	// caller is whom the authentication layer noted, which the command never reads and no
	// output line may hold.
	caller string
	status int
}

// text is line as Dispatch writes it: slog's text form, with the fields in the order and the
// quoting internal/dispatch/accesslog's recorder writes them in (its write method), from the
// request's own times. The values of the fields the command skips unread - caller, host, address,
// peer, user_agent and credential - are the shapes a captured production line holds, so a line
// cut in a quoted value, or an output byte of one of them, would show.
func (line requestLine) text(tb testing.TB) string {
	tb.Helper()
	var out bytes.Buffer
	handler := slog.NewTextHandler(&out, nil)
	record := slog.NewRecord(line.at, slog.LevelInfo, accesslog.Message, 0)
	record.Add(
		"method", line.method,
		"route", line.route,
		"path", line.path,
		"caller_kind", line.callerKind,
		"caller", line.caller,
		"host", "dispatch.example",
		"address", "203.0.113.7",
		"peer", "10.52.0.9",
		"user_agent", `dispatch-cli/1.4.2 (edit "cost" rows)`,
		"status", line.status,
		"elapsed_ms", line.elapsed.Milliseconds(),
		"bytes", 2048,
		"db_ms", 3,
		"db_calls", 9,
		"db_wait_ms", 0,
		"roster_wait_ms", 0,
		"credential", "token:alice@example.com",
	)
	if err := handler.Handle(context.Background(), record); err != nil {
		tb.Fatalf("write the request's line: %v", err)
	}
	return strings.TrimRight(out.String(), "\n")
}

// otherMessageLine is a line of another message, as the log holds between the request lines: the
// command counts it as an other line and reads no field of it.
func otherMessageLine(tb testing.TB, at time.Time) string {
	tb.Helper()
	var out bytes.Buffer
	handler := slog.NewTextHandler(&out, nil)
	record := slog.NewRecord(at, slog.LevelInfo, "dispatch: block index", 0)
	if err := handler.Handle(context.Background(), record); err != nil {
		tb.Fatalf("write the other message's line: %v", err)
	}
	return strings.TrimRight(out.String(), "\n")
}
