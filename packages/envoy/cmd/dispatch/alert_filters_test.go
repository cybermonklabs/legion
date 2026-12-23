package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logging"
)

// The deployment's two alert policies of the owed index build select the server's ERROR lines with
// Cloud Logging filters that live outside this repository, in theorem-labs/agent-infra. A test
// holds such a filter to a line the server wrote as that repository's dispatch/outboxalert_test.go
// holds its filters to its lines (matchesOutboxLogFilter, logEntries), written out here.

// indexBuildFailedLine is the line api writes at ERROR for an owed build that failed in a way no
// retry fixes, the contract with the deployment's failed alert.
const indexBuildFailedLine = "dispatch: an index build failed"

// The two forms of a clause in the subset of Cloud Logging's query language the policies write: a
// field compared with a quoted value by "=", "=~" or ":", and a field compared with a whole number
// by ">".
var (
	alertFilterComparison  = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_.]*)(=~|=|:)("(?:[^"\\\x00-\x1f]|\\["\\])*")`)
	alertFilterGreaterThan = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_.]*)>([0-9]+)`)
)

// matchesAlertFilter reads filter in Cloud Logging's query language
// (https://cloud.google.com/logging/docs/view/logging-query-language), in the subset the policies
// write, and says whether it selects entry. NOT binds before OR, and OR before AND. "=" compares
// the whole string without regard to case. "=~" searches the field with the RE2 expression the
// quoted value holds once Cloud Logging's \" quoting is undone, which is Go's regexp. ":" asks
// whether the field holds the value without regard to case. ">" compares a number with a whole
// number. A comparison of a field that is absent, or a ">" of a field that holds no number, does
// not match. Both sides of an AND and an OR are read, so a part of the filter it cannot read is an
// error wherever it stands.
func matchesAlertFilter(filter string, entry map[string]any) (bool, error) {
	rest := filter
	var failed error
	fail := func(format string, args ...any) bool {
		if failed == nil {
			failed = fmt.Errorf("cannot read filter %q: "+format, append([]any{filter}, args...)...)
		}
		return false
	}
	take := func(token string) bool {
		rest = strings.TrimLeft(rest, " ")
		var ok bool
		rest, ok = strings.CutPrefix(rest, token)
		return ok
	}
	field := func(path string) any {
		var value any = entry
		for key := range strings.SplitSeq(path, ".") {
			object, _ := value.(map[string]any)
			value = object[key]
		}
		return value
	}
	var parseAnd, parseOr, parseTerm func() bool
	parseTerm = func() bool {
		if failed != nil {
			return false
		}
		if take("NOT ") {
			return !parseTerm()
		}
		if take("(") {
			matched := parseAnd()
			if !take(")") {
				return fail("missing closing parenthesis near %q", rest)
			}
			return matched
		}
		if m := alertFilterGreaterThan.FindStringSubmatch(rest); m != nil {
			rest = rest[len(m[0]):]
			bound, err := strconv.ParseFloat(m[2], 64)
			if err != nil {
				return fail("the number %q: %v", m[2], err)
			}
			value, number := field(m[1]).(float64)
			return number && value > bound
		}
		m := alertFilterComparison.FindStringSubmatch(rest)
		if m == nil {
			return fail("want a comparison near %q", rest)
		}
		rest = rest[len(m[0]):]
		value, err := strconv.Unquote(m[3])
		if err != nil {
			return fail("the comparison value %q: %v", m[3], err)
		}
		text, present := field(m[1]).(string)
		switch m[2] {
		case "=":
			return present && strings.EqualFold(text, value)
		case ":":
			return present && strings.Contains(strings.ToLower(text), strings.ToLower(value))
		}
		re, err := regexp.Compile(value)
		if err != nil {
			return fail("the RE2 expression %q: %v", value, err)
		}
		return present && re.MatchString(text)
	}
	parseOr = func() bool {
		matched := parseTerm()
		for take("OR ") {
			right := parseTerm()
			matched = matched || right
		}
		return matched
	}
	parseAnd = func() bool {
		matched := parseOr()
		for take("AND ") {
			right := parseOr()
			matched = matched && right
		}
		return matched
	}
	matched := parseAnd()
	if failed == nil && strings.TrimSpace(rest) != "" {
		fail("unexpected tail %q", rest)
	}
	return matched && failed == nil, failed
}

// alertFilterQuoted is a quoted value of a filter, its \" and \\ quoting still in it.
var alertFilterQuoted = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

// alertFilterField is a field a filter's clause compares, read with its quoted values taken out.
var alertFilterField = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_.]*)(?:=~|=|:|>)`)

// alertFilterPayload is the clauses of filter, at its top level and joined by AND again, that read
// more than the entry's resource: those that select a line. The other clauses select the
// deployment's cluster, namespace and container under its private project, which no test process
// runs in and which this repository does not name. It is an error where no clause reads more.
func alertFilterPayload(filter string) (string, error) {
	var clauses []string
	depth, quoted, from := 0, false, 0
	for at := 0; at < len(filter); at++ {
		switch c := filter[at]; {
		case quoted && c == '\\':
			at++
		case c == '"':
			quoted = !quoted
		case quoted:
		case c == '(':
			depth++
		case c == ')':
			depth--
		case depth == 0 && strings.HasPrefix(filter[at:], " AND "):
			clauses = append(clauses, filter[from:at])
			at += len(" AND ") - 1
			from = at + 1
		}
	}
	clauses = append(clauses, filter[from:])
	var payload []string
	for _, clause := range clauses {
		for _, m := range alertFilterField.FindAllStringSubmatch(alertFilterQuoted.ReplaceAllString(clause, `""`), -1) {
			if !strings.HasPrefix(m[1], "resource.") {
				payload = append(payload, strings.TrimSpace(clause))
				break
			}
		}
	}
	if len(payload) == 0 {
		return "", fmt.Errorf("no clause of filter %q reads more than the entry's resource", filter)
	}
	return strings.Join(payload, " AND "), nil
}

// alertLogEntries are the two entries a Cloud Logging write makes of line, a whole line of the
// server's slog text handler, as dispatch/outboxalert_test.go's logEntries makes them of a record:
// text, a container's stderr line as GKE keeps it, severity ERROR whatever its level, with the line
// as its textPayload; and structured, the line's record as the cloud handler writes it
// (logging.NewCloudHandler), whose severity Cloud Logging moves to the entry, with the other fields
// in its jsonPayload, each of the line's attributes a string as the line spells it.
func alertLogEntries(line string) (text, structured map[string]any, err error) {
	var at time.Time
	var level slog.Level
	var message string
	var attrs []slog.Attr
	for _, m := range logAttribute.FindAllStringSubmatch(line, -1) {
		value := m[2]
		if unquoted, err := strconv.Unquote(value); err == nil {
			value = unquoted
		}
		switch m[1] {
		case slog.TimeKey:
			if at, err = time.Parse(time.RFC3339Nano, value); err != nil {
				return nil, nil, fmt.Errorf("read the time of %q: %w", line, err)
			}
		case slog.LevelKey:
			if err := level.UnmarshalText([]byte(value)); err != nil {
				return nil, nil, fmt.Errorf("read the level of %q: %w", line, err)
			}
		case slog.MessageKey:
			message = value
		default:
			attrs = append(attrs, slog.String(m[1], value))
		}
	}
	if at.IsZero() || message == "" {
		return nil, nil, fmt.Errorf("%q is no line of slog's text handler: it has no time or no msg", line)
	}
	record := slog.NewRecord(at, level, message, 0)
	record.AddAttrs(attrs...)
	var written bytes.Buffer
	if err := logging.NewCloudHandler(&written).Handle(context.Background(), record); err != nil {
		return nil, nil, fmt.Errorf("write the record of %q: %w", line, err)
	}
	var payload map[string]any
	if err := json.Unmarshal(written.Bytes(), &payload); err != nil {
		return nil, nil, fmt.Errorf("read the cloud handler's record of %q: %w", line, err)
	}
	severity := payload["severity"]
	delete(payload, "severity")
	return map[string]any{"severity": "ERROR", "textPayload": line},
		map[string]any{"severity": severity, "jsonPayload": payload}, nil
}

// alertFilterSelects says whether filter's clauses that select a line (alertFilterPayload) select
// each of the two entries of line (alertLogEntries): the text entry's answer, then the structured
// one's.
func alertFilterSelects(filter, line string) (text, structured bool, err error) {
	payload, err := alertFilterPayload(filter)
	if err != nil {
		return false, false, err
	}
	textEntry, structuredEntry, err := alertLogEntries(line)
	if err != nil {
		return false, false, err
	}
	if text, err = matchesAlertFilter(payload, textEntry); err != nil {
		return false, false, err
	}
	structured, err = matchesAlertFilter(payload, structuredEntry)
	return text, structured, err
}

// serverLogLine is the line the server's default handler, slog's text handler on its stderr
// (startup_preflight.go), writes of a record of level, message and attrs, without its newline.
func serverLogLine(t *testing.T, level slog.Level, message string, attrs ...slog.Attr) string {
	t.Helper()
	record := slog.NewRecord(time.Date(2026, 12, 23, 1, 2, 3, 456_000_000, time.UTC), level, message, 0)
	record.AddAttrs(attrs...)
	var line bytes.Buffer
	if err := slog.NewTextHandler(&line, nil).Handle(context.Background(), record); err != nil {
		t.Fatalf("write the line of %q: %v", message, err)
	}
	return strings.TrimSuffix(line.String(), "\n")
}

// The matcher's small case. A synthetic pair of filters, failed and overdue, each written in the
// textPayload=~ form, in the severity and jsonPayload.message form, and in both joined by OR under
// a resource clause, as the policies write them, each with Cloud Logging's \" quoting, selects its
// own ERROR line's entries in the forms it reads and no entry of the other line, of its own message
// at INFO, or of another message at ERROR. A filter whose clauses all read the resource, and one
// the matcher cannot read, are errors, as the multi-process tests' alert filters subtest takes them.
func TestTheAlertFilterMatcherReadsBothPayloadForms(t *testing.T) {
	t.Parallel()
	textForm := func(message string) string { return `textPayload=~"level=ERROR msg=\"` + message + `\""` }
	jsonForm := func(message string) string { return `severity="ERROR" AND jsonPayload.message="` + message + `"` }
	bothForms := func(message string) string {
		return `resource.type="k8s_container" AND resource.labels.container_name="envoy-dispatch" AND (` +
			textForm(message) + ` OR (` + jsonForm(message) + `))`
	}
	failed := serverLogLine(t, slog.LevelError, indexBuildFailedLine, slog.String("index", "public.ib_k"),
		slog.String("table", "public.ib_t"), slog.String("sqlstate", "23505"), slog.String("error", `ERROR: could not create unique index "ib_k" (SQLSTATE 23505)`))
	overdue := serverLogLine(t, slog.LevelError, indexBuildOverdueLine, slog.String("index", "public.ib_k"),
		slog.String("table", "public.ib_t"), slog.Time("owed_since", time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)), slog.Bool("building", false))
	lines := map[string]string{
		"failed":          failed,
		"overdue":         overdue,
		"failed at INFO":  serverLogLine(t, slog.LevelInfo, indexBuildFailedLine, slog.String("index", "public.ib_k")),
		"overdue at INFO": serverLogLine(t, slog.LevelInfo, indexBuildOverdueLine, slog.String("index", "public.ib_k")),
		"another message": serverLogLine(t, slog.LevelError, "dispatch: reading the owed index builds failed", slog.String("error", "an index build failed")),
	}
	for _, row := range []struct {
		filter, form, selects string
		text, structured      bool
	}{
		{textForm(indexBuildFailedLine), "textPayload", "failed", true, false},
		{jsonForm(indexBuildFailedLine), "jsonPayload", "failed", false, true},
		{bothForms(indexBuildFailedLine), "both", "failed", true, true},
		{textForm(indexBuildOverdueLine), "textPayload", "overdue", true, false},
		{jsonForm(indexBuildOverdueLine), "jsonPayload", "overdue", false, true},
		{bothForms(indexBuildOverdueLine), "both", "overdue", true, true},
	} {
		for name, line := range lines {
			text, structured, err := alertFilterSelects(row.filter, line)
			if err != nil {
				t.Fatalf("the %s filter of the %s form: %v", row.selects, row.form, err)
			}
			wantText, wantStructured := row.text && name == row.selects, row.structured && name == row.selects
			if text != wantText || structured != wantStructured {
				t.Errorf("the %s filter of the %s form selects the %s line's text entry %t and its structured entry %t; want %t and %t\nfilter: %s\nline: %s",
					row.selects, row.form, name, text, structured, wantText, wantStructured, row.filter, line)
			}
		}
	}
	for _, refused := range []string{
		`resource.type="k8s_container" AND resource.labels.container_name="envoy-dispatch"`,
		`textPayload=~"level=ERROR msg=\"` + indexBuildFailedLine,
		`(textPayload=~"level=ERROR" OR severity="ERROR"`,
		`textPayload=~"level=ERROR (" AND severity="ERROR"`,
	} {
		if _, _, err := alertFilterSelects(refused, failed); err == nil {
			t.Errorf("the filter %s answered no error; want one, as the matcher cannot read it or no clause of it reads a line", refused)
		} else {
			t.Logf("the filter %s: %v", refused, err)
		}
	}
}
