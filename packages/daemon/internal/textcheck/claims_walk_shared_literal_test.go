package textcheck

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

// A readable use of a shared SQL literal must not hide another send whose text the walk cannot
// read. Each send is either represented by its actual text or refused with a source location,
// even where another statement already accounts for the literal that supplies its table name.
func TestTheClaimsWalkDoesNotHideASharedLiteralInAnUnreadSend(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
	}{
		{
			name: "a loop value",
			body: `func many(ctx any, tx querier) {
	for _, sql := range []string{selection} {
		tx.Query(ctx, sql)
	}
}
`,
		},
		{
			name: "a builder value",
			body: `func many(ctx any, tx querier) {
	var sql strings.Builder
	sql.WriteString(selection)
	tx.Query(ctx, sql.String())
}
`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := `package store

import "strings"

var _ = strings.Join

type querier interface { Query(any, string, ...any) (any, error) }

const selection = "select token from claims"

func one(ctx any, tx querier) {
	tx.Query(ctx, selection+" where token = $1")
}

` + tc.body
			root, path := plantStore(t, source)
			result, err := claimwalk.Walk(root, "claims")
			if err != nil {
				if !strings.Contains(err.Error(), path+":") {
					t.Fatalf("the refused send has no source location: %v", err)
				}
				return
			}
			for function, text := range map[string]string{
				"one":  "select token from claims where token = $1",
				"many": "select token from claims",
			} {
				found := false
				for _, statement := range result.Statements {
					if statement.Function == function && statement.Text == text {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("the walk returned no error but omitted %s's query %q; it listed %v", function, text, result.Statements)
				}
			}
		})
	}
}
