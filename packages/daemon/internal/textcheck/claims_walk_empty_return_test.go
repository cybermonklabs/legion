package textcheck

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

// A fragment function's return that holds no table text is still a value of its call, as a local's
// "" is a value of the local. A clause builder that returns a where clause in one branch and ""
// in the other lets its send read the whole table, and the walk must list that text, as it lists
// it where the same clause is held in a local, or fail naming the send. Otherwise the inventory's
// rule that a statement with no where on claims fails never sees that text.
func TestTheClaimsWalkReadsAFragmentFunctionsEmptyReturn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
	}{
		{
			name: "a fragment function",
			body: `func where(byIssue bool) string {
	if byIssue {
		return " where issue = (select issue from claims where token = $1)"
	}
	return ""
}

func many(ctx any, tx querier, byIssue bool) {
	tx.Query(ctx, "select token from claims"+where(byIssue))
}
`,
		},
		{
			name: "a local",
			body: `func many(ctx any, tx querier, byIssue bool) {
	where := ""
	if byIssue {
		where = " where issue = (select issue from claims where token = $1)"
	}
	tx.Query(ctx, "select token from claims"+where)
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
