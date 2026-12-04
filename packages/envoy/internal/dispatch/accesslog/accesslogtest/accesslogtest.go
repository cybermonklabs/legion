// Package accesslogtest reads Dispatch's access-log lines back in a test: the lines a log holds
// (Lines), the status a line names and the lines of a 5xx (Status and FaultLines), and the four
// timings a line carries after bytes (Timings), in the order accesslog writes them. Four packages
// read them so: accesslog itself, whose tests write the line; internal/dispatch/store, whose
// tracer adds to the timings; and internal/dispatch/api and internal/dispatch/routes, whose
// routes write the line for real. It is an ordinary package rather than a _test.go file because
// Go cannot share test-only code across packages (internal/logtest says the same), and it imports
// nothing of accesslog, whose own tests import it: they hold Message to accesslog.Message.
package accesslogtest

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Message is the msg every access-log line carries, accesslog.Message, which accesslog's own
// tests hold this copy to.
const Message = "dispatch: request"

// Lines are the access-log lines of logged, a log written by slog's text handler as cmd/dispatch
// installs it, in order.
func Lines(logged string) []string {
	var lines []string
	for _, line := range strings.Split(logged, "\n") {
		if strings.Contains(line, `msg="`+Message+`"`) {
			lines = append(lines, line)
		}
	}
	return lines
}

// statusField is the status of an access-log line, between the spaces that part it from the
// fields beside it.
var statusField = regexp.MustCompile(` status=(\d+) `)

// Status is the status an access-log line names, and whether it names one.
func Status(line string) (int, bool) {
	match := statusField.FindStringSubmatch(line)
	if match == nil {
		return 0, false
	}
	status, err := strconv.Atoi(match[1])
	return status, err == nil
}

// FaultLines are the access-log lines of logged, as Lines reads them, whose status is a 5xx: what
// a server's fault writes, and what a client's leaving, logged 499, does not.
func FaultLines(logged string) []string {
	var faults []string
	for _, line := range Lines(logged) {
		if status, named := Status(line); named && status >= 500 && status < 600 {
			faults = append(faults, line)
		}
	}
	return faults
}

// timings is the run of an access-log line's fields from status on: status, elapsed_ms and bytes
// next to each other, as a production look reads them
// (packages/dispatch/e2e/acceptance/priorities-production.sh), then the four timings, then the
// line's end or its next field.
var timings = regexp.MustCompile(` status=\d+ elapsed_ms=\d+ bytes=\d+ db_ms=(\d+) db_calls=(\d+) db_wait_ms=(\d+) roster_wait_ms=(\d+)(?: |$)`)

// Timings is the four timings an access-log line carries where the line writes them, in their
// order: db_ms, db_calls, db_wait_ms and roster_wait_ms. A line that does not carry them there
// fails t.
func Timings(t testing.TB, line string) [4]int64 {
	t.Helper()
	match := timings.FindStringSubmatch(line)
	if match == nil {
		t.Fatalf("access-log line %q does not carry status, elapsed_ms, bytes, db_ms, db_calls, db_wait_ms and roster_wait_ms in one run", line)
	}
	var read [4]int64
	for index := range read {
		read[index], _ = strconv.ParseInt(match[index+1], 10, 64)
	}
	return read
}
