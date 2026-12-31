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

	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
)

const indexBuildFailedLine = "dispatch: an index build failed"

var (
	alertFilterComparison  = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_.]*)(=~|=|:)("(?:[^"\\\x00-\x1f]|\\["\\])*")`)
	alertFilterGreaterThan = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_.]*)>([0-9]+)`)
)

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

var alertFilterQuoted = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

var alertFilterField = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_.]*)(?:=~|=|:|>)`)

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

func alertLogEntries(line string) (text, structured map[string]any, err error) {
	read, err := dispatchlog.TextLine(line)
	structuredLine := err != nil
	if structuredLine {
		if read, err = dispatchlog.CloudLine(line); err != nil {
			return nil, nil, fmt.Errorf("%q is no line of slog's text handler or of the cloud handler: %w", line, err)
		}
	}
	stamp, _ := read.Field(slog.TimeKey)
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return nil, nil, fmt.Errorf("read the time of %q: %w", line, err)
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(strings.Replace(read.Level, "WARNING", "WARN", 1))); err != nil {
		return nil, nil, fmt.Errorf("read the level of %q: %w", line, err)
	}
	record := slog.NewRecord(at, level, read.Message, 0)
	for name := range read.Attrs {
		if name != slog.TimeKey {
			value, _ := read.Field(name)
			record.AddAttrs(slog.String(name, value))
		}
	}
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
	textLine := line
	if structuredLine {
		var rendered bytes.Buffer
		if err := slog.NewTextHandler(&rendered, nil).Handle(context.Background(), record); err != nil {
			return nil, nil, fmt.Errorf("write the text of %q: %w", line, err)
		}
		textLine = strings.TrimSuffix(rendered.String(), "\n")
	}
	return map[string]any{"severity": "ERROR", "textPayload": textLine},
		map[string]any{"severity": severity, "jsonPayload": payload}, nil
}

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
