// Package accesslogtest reads Dispatch's access-log lines back in a test: the lines a log holds
// (Lines), one member of a line as text (Field) and the four timings a line carries after bytes
// (Timings). A line is one JSON object, as accesslog writes it. Three packages read them so:
// accesslog itself, whose tests write the line; internal/dispatch/store, whose tracer adds to the
// timings; and internal/dispatch/api, whose routes write the line for real. It is an ordinary
// package rather than a _test.go file because Go cannot share test-only code across packages
// (internal/logtest says the same), and it imports nothing of accesslog, whose own tests import
// it: they hold Message to accesslog.Message.
package accesslogtest

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// Message is the message every access-log line carries, accesslog.Message, which accesslog's own
// tests hold this copy to.
const Message = "dispatch: request"

// Lines are the access-log lines of logged, a log of one JSON object a line as accesslog writes
// the line (logging.NewCloudHandler), in order. A line that is no JSON object, and a line of
// another message (the previous-shared-token warning's message starts with the same words), are
// left out.
func Lines(logged string) []string {
	var lines []string
	for line := range strings.SplitSeq(logged, "\n") {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var head struct {
			Message string `json:"message"`
		}
		if json.Unmarshal([]byte(line), &head) == nil && head.Message == Message {
			lines = append(lines, line)
		}
	}
	return lines
}

// Field is the member key of the JSON object line, as text: a string member as its string, and
// any other member (a number, true) as the JSON text it is written as, so `status` reads "200".
// It is "" for a line with no such member, and for a line that is no JSON object.
func Field(line, key string) string {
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

// Timings is the four timings an access-log line carries, as numbers: db_ms, db_calls,
// db_wait_ms and roster_wait_ms, in that order. A line that lacks one, or holds one that is no
// number, fails t.
func Timings(t testing.TB, line string) [4]int64 {
	t.Helper()
	var members struct {
		DBMS         *int64 `json:"db_ms"`
		DBCalls      *int64 `json:"db_calls"`
		DBWaitMS     *int64 `json:"db_wait_ms"`
		RosterWaitMS *int64 `json:"roster_wait_ms"`
	}
	if err := json.Unmarshal([]byte(line), &members); err != nil {
		t.Fatalf("access-log line %q does not carry db_ms, db_calls, db_wait_ms and roster_wait_ms as numbers: %v", line, err)
	}
	var read [4]int64
	for index, member := range []*int64{members.DBMS, members.DBCalls, members.DBWaitMS, members.RosterWaitMS} {
		if member == nil {
			t.Fatalf("access-log line %q does not carry db_ms, db_calls, db_wait_ms and roster_wait_ms", line)
		}
		read[index] = *member
	}
	return read
}
