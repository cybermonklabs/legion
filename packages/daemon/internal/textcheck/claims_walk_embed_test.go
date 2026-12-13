package textcheck

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

// A `//go:embed` directive gives a package-level string variable the text of a file when the
// binary is built, and no statement of the source assigns it. A send that reads such a variable
// carries the file's text, not the variable's zero value, so the walk must list the text it sends
// or fail naming the send. Otherwise a whole-table read can hide in the file: a send with no other
// text of claims is no statement, and a where clause the file extends with " or true" passes the
// inventory's rule that a statement with no where on claims fails. A []byte or embed.FS the code
// reads is refused at the send today, and its subtests are the controls.
func TestTheClaimsWalkReadsAnEmbeddedVariableOrRefusesItsSend(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, file, source, sent string
	}{
		{
			name: "a string the send reads whole",
			file: "select token from claims",
			source: `//go:embed planted.sql
var every string

func many(ctx any, tx querier) { tx.Query(ctx, every) }
`,
			sent: "select token from claims",
		},
		{
			name: "a string that extends a where clause",
			file: " or true",
			source: `//go:embed planted.sql
var tail string

func many(ctx any, tx querier) { tx.Query(ctx, "select token from claims where token = $1"+tail) }
`,
			sent: "select token from claims where token = $1 or true",
		},
		{
			name: "a byte slice",
			file: "select token from claims",
			source: `//go:embed planted.sql
var every []byte

func many(ctx any, tx querier) { tx.Query(ctx, string(every)) }
`,
			sent: "select token from claims",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := "package store\n\nimport _ \"embed\"\n\ntype querier interface{ Query(any, string, ...any) (any, error) }\n\n" + tc.source
			root, path := plantStore(t, source)
			plantFile(t, root, filepath.Join("internal", "store", "planted.sql"), tc.file)
			result, err := claimwalk.Walk(root, "claims")
			if err != nil {
				if !strings.Contains(err.Error(), path+":") {
					t.Fatalf("the refused send has no source location in %s: %v", path, err)
				}
				return
			}
			for _, statement := range result.Statements {
				if statement.Function == "many" && statement.Text == tc.sent {
					return
				}
			}
			t.Errorf("the walk returned no error but did not list the text %q that many sends; it listed %v", tc.sent, result.Statements)
		})
	}
}
