// Package dispatchlogtest holds the assertion of a test that reads a log the server writes.
package dispatchlogtest

import (
	"encoding/json/jsontext"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
)

// CloudLines is each line of written, a log every line of which logging.NewCloudHandler wrote,
// read by dispatchlog.CloudMembers, in order. It fails t naming each line that is not in that form,
// and a last line with no newline, and then stops the test.
func CloudLines(t testing.TB, written string) []map[string]jsontext.Value {
	t.Helper()
	var lines []map[string]jsontext.Value
	number, refused := 0, false
	for line := range strings.Lines(written) {
		number++
		raw, ended := strings.CutSuffix(line, "\n")
		if !ended {
			t.Errorf("line %d of the log does not end: %q", number, line)
			refused = true
			continue
		}
		members, err := dispatchlog.CloudMembers(raw)
		if err != nil {
			t.Errorf("line %d of the log is not in the form logging.NewCloudHandler writes: %v\n%s", number, err, raw)
			refused = true
			continue
		}
		lines = append(lines, members)
	}
	if refused {
		t.FailNow()
	}
	return lines
}
