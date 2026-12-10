package textcheck

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

// The Go spec leaves unspecified when a variable operand of an expression is read relative to a
// function call in the same expression ("Order of evaluation"). gc (go1.27.3) makes the call
// first, so where the call writes the variable, the expression reads the written value even at a
// read the source shows before the call. Built with gc, many below sends "select token from
// claims", a read of the whole table, while go/ssa reads w before the call. The walk must list the
// text gc sends, or refuse the send, naming it. The control reads w after the call in the source,
// which both orders agree on.
func TestTheClaimsWalkListsTheTextGoSendsWhereACallWritesAVariableItsExpressionReads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text string
	}{
		{name: "a read before the call", text: `"select token from claims" + w + reset()`},
		{name: "a read after the call", text: `"select token from claims" + reset() + w`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := `package store

type querier interface{ Query(any, string, ...any) (any, error) }

func many(ctx any, tx querier) {
	w := " where token = $1"
	reset := func() string { w = ""; return "" }
	tx.Query(ctx, ` + tc.text + `)
}
`
			root, path := plantStore(t, source)
			result, err := claimwalk.Walk(root, "claims")
			if err != nil {
				if !strings.Contains(err.Error(), path+":") {
					t.Fatalf("the refused send has no source location in %s: %v", path, err)
				}
				return
			}
			for _, statement := range result.Statements {
				if statement.Function == "many" && statement.Text == "select token from claims" {
					return
				}
			}
			t.Errorf("the walk returned no error but did not list %q, the text gc's build of many sends; it listed %v",
				"select token from claims", result.Statements)
		})
	}
}
