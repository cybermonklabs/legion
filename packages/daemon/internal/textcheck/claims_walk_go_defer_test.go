package textcheck

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

// A go or a defer statement calls its function as a plain call does: "go tx.Query(ctx, sql)" sends
// sql on another goroutine, and "defer tx.Query(ctx, sql)" sends it when the function returns. In
// SSA each is an instruction of its own, not a call, so the walk must treat its callee as it treats
// a call's: list the text it sends, or refuse it, naming it. The table name here is a defined-type
// package variable, so no constant of the source names the table as a relation and the check of
// unread constants cannot stand in for the send. The plain call is the control.
func TestTheClaimsWalkReadsASendInAGoOrDeferStatement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, send string
	}{
		{name: "a go statement", send: "go tx.Query(ctx, \"select token from \"+string(table))"},
		{name: "a defer statement", send: "defer tx.Query(ctx, \"select token from \"+string(table))"},
		{name: "a call", send: "tx.Query(ctx, \"select token from \"+string(table))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := "package store\n\ntype querier interface{ Query(any, string, ...any) (any, error) }\n\n" +
				"type builtSQL string\n\nvar table builtSQL = \"claims\"\n\n" +
				"func many(ctx any, tx querier) { " + tc.send + " }\n"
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
			t.Errorf("the walk returned no error but did not list %q, which many sends; it listed %v",
				"select token from claims", result.Statements)
		})
	}
}
