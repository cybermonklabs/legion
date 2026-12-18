// Package accesslogtest reads Dispatch's access-log lines back in a test: the lines a log holds
// (Lines), one member of a line as text (Field) and the four timings a line carries after bytes
// (Timings). A line is one JSON object, as accesslog writes it to its output, or one line of a
// logger a test hands its server (accesslog.HandlerOn), in that logger's form: slog's text form
// in api's tests. Three packages read them so: accesslog itself, whose tests write the line;
// internal/dispatch/store, whose tracer adds to the timings; and internal/dispatch/api, whose
// routes write the line for real. It is an ordinary package rather than a _test.go file because
// Go cannot share test-only code across packages (internal/logtest says the same), and it imports
// nothing of accesslog, whose own tests import it: they hold Message to accesslog.Message.
package accesslogtest

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

// Message is the message every access-log line carries, accesslog.Message, which accesslog's own
// tests hold this copy to.
const Message = "dispatch: request"

// Lines are the access-log lines of logged, in order: each line that is a JSON object whose
// message is Message, as accesslog writes the line (logging.NewCloudHandler), or a text line whose
// msg is Message, as slog's text handler writes it. A line of another message (the
// previous-shared-token warning's message starts with the same words) is left out.
func Lines(logged string) []string {
	var lines []string
	for line := range strings.SplitSeq(logged, "\n") {
		if strings.HasPrefix(line, "{") {
			if Field(line, "message") == Message {
				lines = append(lines, line)
			}
			continue
		}
		if textField(line, "msg") == Message {
			lines = append(lines, line)
		}
	}
	return lines
}

// Field is the member key of line, as text. In a JSON object, a string member is its string and
// any other member (a number, true) the JSON text it is written as, so `status` reads "200". In a
// text line, it is the value after `key=`, unquoted where the handler quoted it. It is "" for a
// line with no such member.
func Field(line, key string) string {
	if !strings.HasPrefix(line, "{") {
		return textField(line, key)
	}
	var members map[string]json.RawMessage
	if json.Unmarshal([]byte(line), &members) != nil {
		return ""
	}
	raw, found := members[key]
	if !found {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return string(bytes.TrimSpace(raw))
}

// textField is the value of key in a line of slog's text handler: `key=value` pairs apart by one
// space, a value with a space, a quote or an equals sign written as a Go quoted string.
func textField(line, key string) string {
	rest := line
	for rest != "" {
		name, after, found := strings.Cut(rest, "=")
		if !found {
			return ""
		}
		var value string
		if strings.HasPrefix(after, `"`) {
			quoted, err := strconv.QuotedPrefix(after)
			if err != nil {
				return ""
			}
			value, _ = strconv.Unquote(quoted)
			after = after[len(quoted):]
		} else {
			value, after, _ = strings.Cut(after, " ")
			after = " " + after
		}
		if name == key {
			return value
		}
		rest = strings.TrimPrefix(after, " ")
	}
	return ""
}

// Timings is the four timings an access-log line carries, as numbers: db_ms, db_calls,
// db_wait_ms and roster_wait_ms, in that order. A line that lacks one, or holds one that is no
// number, fails t.
func Timings(t testing.TB, line string) [4]int64 {
	t.Helper()
	var read [4]int64
	for index, key := range []string{"db_ms", "db_calls", "db_wait_ms", "roster_wait_ms"} {
		value, err := strconv.ParseInt(Field(line, key), 10, 64)
		if err != nil {
			t.Fatalf("access-log line %q does not carry db_ms, db_calls, db_wait_ms and roster_wait_ms as numbers: %s: %v", line, key, err)
		}
		read[index] = value
	}
	return read
}
