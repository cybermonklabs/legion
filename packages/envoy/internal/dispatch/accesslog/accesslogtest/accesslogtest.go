// Package accesslogtest reads Dispatch's access-log lines back in a test: the lines a log holds
// (Lines), every key=value field of a line, in the line's order (Fields and Value), and the four
// timings a line carries after bytes (Timings), in the order accesslog writes them. Three packages
// read them so: accesslog itself, whose tests write the line; internal/dispatch/store, whose tracer
// adds to the timings; and internal/dispatch/api, whose routes write the line for real. It is an
// ordinary package rather than a _test.go file because Go cannot share test-only code across
// packages (internal/logtest says the same), and it imports nothing of accesslog, whose own tests
// import it: they hold Message to accesslog.Message.
package accesslogtest

import (
	"regexp"
	"slices"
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

// Field is one key=value pair of a line slog's text handler wrote.
type Field struct{ Key, Value string }

// Fields is every key=value pair of line, a line slog's text handler wrote, in the order the line
// holds them, each value as the line was given it: a value the handler quoted (one that is empty or
// holds a space, an = or a quote) is read whole and unquoted, so a word inside it that reads as
// key=value is no field of its own. A line it cannot read so, an empty one included, fails t.
func Fields(t testing.TB, line string) []Field {
	t.Helper()
	if line == "" {
		t.Fatalf("access-log line %q holds no key=value pair", line)
	}
	var fields []Field
	for rest := line; rest != ""; {
		key, after, found := strings.Cut(rest, "=")
		if !found || key == "" || strings.ContainsAny(key, ` "`) {
			t.Fatalf("access-log line %q holds no key=value pair at %q", line, rest)
		}
		var value string
		if strings.HasPrefix(after, `"`) {
			quoted, err := strconv.QuotedPrefix(after)
			if err != nil {
				t.Fatalf("access-log line %q holds a quoted value it does not end at %q: %v", line, after, err)
			}
			value, _ = strconv.Unquote(quoted)
			after = after[len(quoted):]
		} else {
			end := strings.IndexByte(after, ' ')
			if end < 0 {
				end = len(after)
			}
			value, after = after[:end], after[end:]
		}
		if after != "" && after[0] != ' ' {
			t.Fatalf("access-log line %q runs on after the value of %s at %q", line, key, after)
		}
		fields = append(fields, Field{key, value})
		rest = strings.TrimPrefix(after, " ")
	}
	return fields
}

// Value is the value fields hold under key, and whether they hold key at all.
func Value(fields []Field, key string) (string, bool) {
	at := slices.IndexFunc(fields, func(field Field) bool { return field.Key == key })
	if at < 0 {
		return "", false
	}
	return fields[at].Value, true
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
