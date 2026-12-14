package textcheck

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

// A fragment function's named result holds "" until the body gives it a value, as a `var s string`
// does. A clause builder that gives its named result a where clause in one branch and returns it
// lets its send read the whole table in the other, and the walk must list that text, as it lists
// it where the same clause is held in a `var s string`, or fail naming the send. Otherwise the
// inventory's rule that a statement with no where on claims fails never sees that text.
func TestTheClaimsWalkReadsANamedResultsEmptyValue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
	}{
		{
			name: "a named result",
			body: `func where(byIssue bool) (out string) {
	if byIssue {
		out = " where issue = (select issue from claims where token = $1)"
	}
	return out
}

func many(ctx any, tx querier, byIssue bool) {
	tx.Query(ctx, "select token from claims"+where(byIssue))
}
`,
		},
		{
			name: "a var with no value",
			body: `func where(byIssue bool) string {
	var out string
	if byIssue {
		out = " where issue = (select issue from claims where token = $1)"
	}
	return out
}

func many(ctx any, tx querier, byIssue bool) {
	tx.Query(ctx, "select token from claims"+where(byIssue))
}
`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := "package store\n\ntype querier interface{ Query(any, string, ...any) (any, error) }\n\n" + tc.body
			root, path := plantStore(t, source)
			result, err := claimwalk.Walk(root, "claims")
			if err != nil {
				if !strings.Contains(err.Error(), path+":") {
					t.Fatalf("the refused send has no source location: %v", err)
				}
				return
			}
			for _, want := range []string{
				"select token from claims",
				"select token from claims where issue = (select issue from claims where token = $1)",
			} {
				found := false
				for _, statement := range result.Statements {
					if statement.Function == "many" && statement.Text == want {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("the walk returned no error but omitted the text %q that many can send; it listed %v", want, result.Statements)
				}
			}
		})
	}
}
