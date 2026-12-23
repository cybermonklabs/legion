package api

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

// wantLineNames holds line to each attribute of want.
func wantLineNames(t *testing.T, line, want map[string]string) {
	t.Helper()
	for key, value := range want {
		if line[key] != value {
			t.Errorf("the line's %s = %q, want %q: %v", key, line[key], value, line)
		}
	}
}

// oneStatusLine is the one line of the server's log whose message is msg; a log with no such line,
// or more than one, fails the test.
func oneStatusLine(t *testing.T, h *harness, msg string) map[string]string {
	t.Helper()
	lines := statusLines(t, h, msg)
	if len(lines) != 1 {
		t.Fatalf("the log holds %d lines %q, want one:\n%s", len(lines), msg, h.serverLog)
	}
	return lines[0]
}

// statusLines is every line of the server's log whose message is msg, each as its attributes by
// key (textLogAttributes).
func statusLines(t *testing.T, h *harness, msg string) []map[string]string {
	t.Helper()
	var found []map[string]string
	for line := range strings.Lines(h.serverLog.String()) {
		attributes, err := textLogAttributes(strings.TrimSuffix(line, "\n"))
		if err != nil {
			t.Fatalf("the log line %q is not in slog's text format: %v", line, err)
		}
		if attributes["msg"] == msg {
			found = append(found, attributes)
		}
	}
	return found
}

// textLogAttributes reads one line of slog's text format (slog.TextHandler, the harness's log) as
// its attributes by key: `key=value` pairs parted by a space, a value quoted as Go quotes a string
// where it holds a space, a quote, an equals sign or a character that does not print.
func textLogAttributes(line string) (map[string]string, error) {
	attributes := map[string]string{}
	for line != "" {
		key, rest, found := strings.Cut(line, "=")
		if !found || key == "" || strings.Contains(key, " ") {
			return nil, fmt.Errorf("%q is no key=value pair", line)
		}
		var value string
		if strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				return nil, fmt.Errorf("the value of %s: %w", key, err)
			}
			if value, err = strconv.Unquote(quoted); err != nil {
				return nil, fmt.Errorf("the value of %s: %w", key, err)
			}
			rest = strings.TrimPrefix(rest[len(quoted):], " ")
		} else {
			value, rest, _ = strings.Cut(rest, " ")
		}
		attributes[key] = value
		line = rest
	}
	return attributes, nil
}
