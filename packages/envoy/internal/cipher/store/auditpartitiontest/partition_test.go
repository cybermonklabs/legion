package auditpartitiontest

import (
	"strings"
	"testing"
)

// TestATupleChangeDisclosesNoRowContent: tupleChange, whose lines keptProblems and the retention
// scenario report and the runtime driver keeps as evidence, holds nothing of either row it
// compares. Both the row as it was and the row as it reads now hold caller text, and the line
// holds neither.
func TestATupleChangeDisclosesNoRowContent(t *testing.T) {
	t.Parallel()
	was := auditTuple{relation: 16401, ctid: "(0,3)", xmin: "812", row: `{"id":7,"detail":{"reason":"old-caller-text-sentinel"}}`}
	got := auditTuple{relation: 16500, ctid: "(2,1)", xmin: "913", row: `{"id":7,"detail":{"reason":"new-caller-text-sentinel"}}`}
	line := tupleChange(7, got, was)
	for _, payload := range []string{was.row, got.row, "old-caller-text-sentinel", "new-caller-text-sentinel"} {
		if strings.Contains(line, payload) {
			t.Errorf("tupleChange answered %q, which holds %q of a compared row", line, payload)
		}
	}
}
