package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

const rosterFailureMessage = "broker: an ordinary grade roster could not read some rows from GitHub"

// rosterFailureLine is a line of a roster that could not read some rows from GitHub.
type rosterFailureLine struct {
	level slog.Level
	cause error
	rows  int64
}

// String shows the line as a failure message names it: its level, its cause's text and its rows.
func (l rosterFailureLine) String() string {
	return fmt.Sprintf("%v error=%v rows=%d", l.level, l.cause, l.rows)
}

// rosterFailureLines are the lines among records of a roster that could not read some rows from
// GitHub, at any level.
func rosterFailureLines(records []slog.Record) []rosterFailureLine {
	var lines []rosterFailureLine
	for _, record := range records {
		if record.Message != rosterFailureMessage {
			continue
		}
		line := rosterFailureLine{level: record.Level, rows: -1}
		record.Attrs(func(a slog.Attr) bool {
			switch a.Key {
			case "error":
				line.cause, _ = a.Value.Any().(error)
			case "rows":
				line.rows = a.Value.Int64()
			}
			return true
		})
		lines = append(lines, line)
	}
	return lines
}

// rosterUnavailableLines counts the "broker: list the ordinary grade installations failed" lines
// among records, the line of a roster's 503.
func rosterUnavailableLines(records []slog.Record) int {
	count := 0
	for _, failure := range ordinaryGradeFailureLines(records) {
		if failure.message == "broker: "+ordinaryGradeRosterOp+" failed" {
			count++
		}
	}
	return count
}

// A roster writes its line for the rows it could not read from GitHub only when it answers 200.
// When a later read or write of the broker's own store fails the roster, it answers 503, and the
// 503's line at ERROR is its only line: a ticket the store cannot write after a row's token read
// failed, the retire requests the store cannot read after that, and the retire requests after a
// failed rate read. A roster that answers writes one line at WARN, with the count of the rows whose
// read failed, or of the rows it selected when its rate read failed.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault).
func TestOrdinaryGradeRosterLogsTheRowsItCouldNotReadOnlyWhenItAnswers(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	tokenFailure := errors.New("synthetic token failure 3e1a")
	rateFailure := errors.New("synthetic rate failure 5b27")
	const (
		unwritableTickets = `alter table ordinary_grade_observations rename column envelope to envelope_unwritable`
		unreadableRetires = `alter table ordinary_grade_installs rename column retire_requested_by to retire_requested_by_unreadable`
	)
	for _, row := range []struct {
		name string
		// rateFails makes the stored budget unverified and its rate read fail; otherwise the
		// token read for repository 42 fails.
		rateFails bool
		// broken, when set, is the statement that breaks the store before the roster.
		broken string
		// status is the roster's answer; cause and rows are its WARN line's when it answers 200.
		status int
		cause  error
		rows   int64
	}{
		{name: "a ticket the store cannot write after a failed token read", broken: unwritableTickets, status: http.StatusServiceUnavailable},
		{name: "retire requests the store cannot read after a failed token read", broken: unreadableRetires, status: http.StatusServiceUnavailable},
		{name: "retire requests the store cannot read after a failed rate read", rateFails: true, broken: unreadableRetires, status: http.StatusServiceUnavailable},
		{name: "a failed token read and a roster that answers", status: http.StatusOK, cause: tokenFailure, rows: 1},
		{name: "a failed rate read and a roster that answers", rateFails: true, status: http.StatusOK, cause: rateFailure, rows: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newRosterFixture(t, func(sources *OrdinaryGradeSources) {
				sources.RepositoryToken = func(_ context.Context, _, repositoryID int64) (string, string, error) {
					if !row.rateFails && repositoryID == 42 {
						return "", "", tokenFailure
					}
					return transportToken, rosterRepository(repositoryID), nil
				}
				sources.ReadRate = func(context.Context, int64, int64) (store.OrdinaryGradeRateReading, error) {
					return store.OrdinaryGradeRateReading{}, rateFailure
				}
			})
			f.admitAcross(t, time.Now().UTC().Truncate(time.Second).Add(-time.Hour), 2)
			if !row.rateFails {
				f.seedBudget(t, 6000)
			}
			if row.broken != "" {
				if _, err := f.st.Pool.Exec(t.Context(), row.broken); err != nil {
					t.Fatal(err)
				}
			}
			seen := len(capture.Records())
			out := f.do(t, http.MethodGet, rosterInstalls, nil)
			records := capture.Records()[seen:]
			if out.Code != row.status {
				t.Fatalf("roster = %d %s; want %d", out.Code, out.Body, row.status)
			}
			lines, unavailable := rosterFailureLines(records), rosterUnavailableLines(records)
			if row.status != http.StatusOK {
				if len(lines) != 0 || unavailable != 1 {
					t.Fatalf("roster that answered %d wrote %d lines for the rows it could not read, %+v, and %d lines of its 503; want none, and the 503's one line",
						out.Code, len(lines), lines, unavailable)
				}
				return
			}
			if len(lines) != 1 || unavailable != 0 {
				t.Fatalf("roster that answered 200 wrote %d lines for the rows it could not read, %+v, and %d 503 lines; want one, and no 503 line",
					len(lines), lines, unavailable)
			}
			if line := lines[0]; line.level != slog.LevelWarn || !errors.Is(line.cause, row.cause) || line.rows != row.rows {
				t.Fatalf("roster's line at %v names the cause %v and rows=%d; want WARN, the cause %v and rows=%d",
					line.level, line.cause, line.rows, row.cause, row.rows)
			}
		})
	}
}

// When rows of a roster fail one after the other, its one line at WARN names the cause of the
// first and counts them all. Run 1's token read fails at once. Run 2, in another repository, reads
// its tip only after run 1 gave up its turn at the roster's leases, which it does once its row has
// failed, and GitHub answers that read 500.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault).
func TestOrdinaryGradeRosterLineNamesTheFirstFailedRowAndCountsThemAll(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	first := errors.New("synthetic first token failure 9d4a")
	f := newRosterFixture(t, func(sources *OrdinaryGradeSources) {
		sources.RepositoryToken = func(_ context.Context, _, repositoryID int64) (string, string, error) {
			if repositoryID == 42 {
				return "", "", first
			}
			return transportToken, rosterRepository(repositoryID), nil
		}
	})
	refs := f.admitAcross(t, time.Now().UTC().Truncate(time.Second).Add(-time.Hour), 2)
	f.upstream = func(uri string) (int, string) {
		if uri == refs[1] {
			return http.StatusInternalServerError, ""
		}
		return http.StatusNotFound, ""
	}
	f.seedBudget(t, 6000)
	seen := len(capture.Records())
	roster, _ := f.roster(t)
	if len(roster.Rows) != 0 || !roster.PendingEvidenceUnavailable {
		t.Fatalf("roster = %d rows, pending_evidence_unavailable %t; want no row and the flag", len(roster.Rows), roster.PendingEvidenceUnavailable)
	}
	if calls := f.callsSince(0); len(calls) != 1 || calls[0] != refs[1] {
		t.Fatalf("roster read %v; want run 2's tip alone", calls)
	}
	lines := rosterFailureLines(capture.Records()[seen:])
	if len(lines) != 1 {
		t.Fatalf("roster wrote %d lines for the rows it could not read, %+v; want one", len(lines), lines)
	}
	line := lines[0]
	if line.level != slog.LevelWarn {
		t.Errorf("roster's line is at %v; want WARN", line.level)
	}
	if !errors.Is(line.cause, first) || strings.Contains(line.cause.Error(), "GitHub answered") {
		t.Errorf("roster's line names the cause %v; want the first row's, %v, and not the second's", line.cause, first)
	}
	if line.rows != 2 {
		t.Errorf("roster's line counts rows=%d; want 2", line.rows)
	}
}
