package sqlcheck

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

const breachLine = "sent under a tree scope without treelock.ProjectRead's refusal"

func TestTheReportNamesOnlyAClassedReadAcrossTheProjectABreach(t *testing.T) {
	t.Parallel()
	const keep = "update step_late_counts set count = $3 where project = $1 and issue = $2"
	const read = "select count from step_late_counts where project = $1"
	callers := []string{"internal/record.KeepAwaitedEndRead", "internal/daemon.(*workflowRuntime).keepObservedTotals.func1"}
	for _, tc := range []struct {
		name         string
		scoped       int
		reads        []Read
		failed       bool
		first        string
		lines        int
		breach, kept string
	}{
		{
			name:   "statements the build cannot parse",
			scoped: 3,
			reads: []Read{
				{SQL: keep, Refused: true, Err: errNoParser, Callers: callers},
				{SQL: keep, Refused: true, Err: errNoParser, Callers: callers},
			},
			failed: true,
			first:  "sqlcheck: 3 statements were sent under a tree scope, and none of them was checked: " + errNoParser.Error(),
			lines:  1,
		},
		{
			name:   "a statement whose function body cannot be read",
			scoped: 2,
			reads:  []Read{{SQL: keep, Refused: true, Err: errors.New("read the body of the function legion_tree_scope: no body"), Callers: callers}},
			failed: true,
			first:  "sqlcheck: 2 statements sent under a tree scope; 1 of them the daemon's reads of tree state across the project, or not classed",
			lines:  2,
			kept:   "sqlcheck: sent under a tree scope and not checked: " + `"` + keep + `"`,
		},
		{
			name:   "a read across the project",
			scoped: 2,
			reads:  []Read{{SQL: read, Refused: true, Callers: callers}},
			failed: true,
			first:  "sqlcheck: 2 statements sent under a tree scope; 1 of them the daemon's reads of tree state across the project, or not classed",
			lines:  2,
			breach: "sqlcheck: " + breachLine + ": " + `"` + read + `"`,
		},
		{
			name:  "no statement under a tree scope",
			first: "sqlcheck: no statement was sent under a tree scope, so this binary's tests checked none",
			lines: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			failed := report(&out, &Tracer{scoped: tc.scoped, reads: tc.reads})
			lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
			if failed != tc.failed || lines[0] != tc.first || len(lines) != tc.lines {
				t.Fatalf("report failed = %t, %d lines, first %q; want failed = %t, %d lines, first %q:\n%s",
					failed, len(lines), lines[0], tc.failed, tc.lines, tc.first, out.String())
			}
			for _, line := range lines[1:] {
				switch {
				case tc.breach != "" && strings.HasPrefix(line, tc.breach):
				case tc.kept != "" && strings.HasPrefix(line, tc.kept):
				default:
					t.Fatalf("report line %q, want only the breach %q or the unchecked statement %q:\n%s", line, tc.breach, tc.kept, out.String())
				}
			}
			if tc.breach == "" && strings.Contains(out.String(), breachLine) {
				t.Fatalf("report names a statement it could not class a breach:\n%s", out.String())
			}
		})
	}
}
