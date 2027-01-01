// Package accesslogtest reads JSON and text access lines and their ordered fields in tests.
package accesslogtest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

const Message = "dispatch: request"

const ShareMessage = "dispatch: caller share"

// Lines returns access lines in logged, omitting records with other messages.
func Lines(logged string) []string {
	return linesOf(logged, Message)
}

// ShareLines returns caller-share records in logged.
func ShareLines(logged string) []string {
	return linesOf(logged, ShareMessage)
}

func linesOf(logged, message string) []string {
	var lines []string
	for line := range strings.SplitSeq(logged, "\n") {
		if strings.HasPrefix(line, "{") {
			if Field(line, "message") == message {
				lines = append(lines, line)
			}
			continue
		}
		if textField(line, "msg") == message {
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
	return memberText(raw)
}

// Members is every member of line in the order the line writes them, each a key and its value as
// Field reads it, a key written twice listed twice, so a reader can tell a member written once
// from one written twice. In a line that stops parsing part way, it is the members before that
// point.
func Members(line string) [][2]string {
	if strings.HasPrefix(line, "{") {
		return jsonMembers(line)
	}
	return textMembers(line)
}

// EditFields returns the members of line that a document edit adds to it (accesslog.Edit).
func EditFields(line string) map[string]string {
	fields := make(map[string]string)
	for _, member := range Members(line) {
		if strings.HasPrefix(member[0], "edit_") {
			fields[member[0]] = member[1]
		}
	}
	return fields
}

func memberText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return string(bytes.TrimSpace(raw))
}

func jsonMembers(line string) [][2]string {
	decoder := json.NewDecoder(strings.NewReader(line))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil
	}
	var members [][2]string
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return members
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return members
		}
		members = append(members, [2]string{key.(string), memberText(raw)})
	}
	return members
}

func textField(line, key string) string {
	for _, member := range textMembers(line) {
		if member[0] == key {
			return member[1]
		}
	}
	return ""
}

func textMembers(line string) [][2]string {
	var members [][2]string
	rest := line
	for rest != "" {
		name, after, found := strings.Cut(rest, "=")
		if !found {
			return members
		}
		var value string
		if strings.HasPrefix(after, `"`) {
			quoted, err := strconv.QuotedPrefix(after)
			if err != nil {
				return members
			}
			value, _ = strconv.Unquote(quoted)
			after = after[len(quoted):]
		} else {
			value, after, _ = strings.Cut(after, " ")
			after = " " + after
		}
		members = append(members, [2]string{name, value})
		rest = strings.TrimPrefix(after, " ")
	}
	return members
}

func ShareLine(minute time.Time, kind, caller string, milliseconds int64, share string, total int64) string {
	return fmt.Sprintf(`msg="%s" minute=%s caller_kind=%s caller=%s db_ms=%d share=%s process_db_ms=%d`,
		ShareMessage, minute.UTC().Format(time.RFC3339), kind, caller, milliseconds, share, total)
}

// Charge is one charge a ledger reports through accesslog.Shares.OnChargeForTest.
type Charge struct {
	Kind, Key string
	Spent     time.Duration
}

// Timings returns the four numeric database and roster timing fields of line.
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

// Series is one label set of a histogram as its exposition text holds it: how many observations
// it counted and their sum.
type Series struct {
	Count int64
	Sum   float64
}

// HistogramSeries reads the series of the histogram metric whose labels are labels, as the text
// writes them (`{api="v1",form="full",code="2xx"}`), from text, the exposition text a registry
// or /metrics serves, and whether text holds it at all: a label set nothing observed has no
// lines. A count or a sum that does not parse fails t.
func HistogramSeries(t testing.TB, text, metric, labels string) (Series, bool) {
	t.Helper()
	var series Series
	found := false
	for line := range strings.SplitSeq(text, "\n") {
		space := strings.LastIndexByte(line, ' ')
		if space < 0 {
			continue
		}
		var err error
		switch line[:space] {
		case metric + "_count" + labels:
			series.Count, err = strconv.ParseInt(line[space+1:], 10, 64)
			found = true
		case metric + "_sum" + labels:
			series.Sum, err = strconv.ParseFloat(line[space+1:], 64)
		}
		if err != nil {
			t.Fatalf("the histogram sample %q: %v", line, err)
		}
	}
	return series, found
}
