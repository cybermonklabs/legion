package accesslogtest

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

const Message = "dispatch: request"

const ShareMessage = "dispatch: caller share"

func Lines(logged string) []string {
	return linesOf(logged, Message)
}

// ShareLines are the share lines of logged, a log written by slog's text handler as cmd/dispatch
// installs it, in order.
func ShareLines(logged string) []string {
	return linesOf(logged, ShareMessage)
}

func linesOf(logged, message string) []string {
	var lines []string
	for _, line := range strings.Split(logged, "\n") {
		if strings.Contains(line, `msg="`+message+`"`) {
			lines = append(lines, line)
		}
	}
	return lines
}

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

func ShareLine(minute time.Time, kind, caller string, milliseconds int64, share string, total int64) string {
	return fmt.Sprintf(`msg="%s" minute=%s caller_kind=%s caller=%s db_ms=%d share=%s process_db_ms=%d`,
		ShareMessage, minute.UTC().Format(time.RFC3339), kind, caller, milliseconds, share, total)
}

// Charge is one charge a ledger made, as accesslog.Shares.OnChargeForTest hands it on.
type Charge struct {
	Kind, Key    string
	Milliseconds int64
}

var timings = regexp.MustCompile(` status=\d+ elapsed_ms=\d+ bytes=\d+ db_ms=(\d+) db_calls=(\d+) db_wait_ms=(\d+) roster_wait_ms=(\d+)(?: |$)`)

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
