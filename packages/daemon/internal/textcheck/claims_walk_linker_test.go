package textcheck

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

// The linker's -X sets a package string variable wherever the compiler gave it its value
// statically, and the compiler does that for an initializer it can fold: a call of a small function
// of the source that it inlines, or a function literal called in place, as much as a constant. Built
// with -ldflags "-X example/internal/store.where=", each variable below holds "" (go1.27.3), so many
// sends "select token from claims", a read of the whole table. The walk must refuse such a send,
// naming it, as it refuses one that reads a variable with a constant initializer; reading the
// variable through its initializer lists a where clause the binary need not send.
func TestTheClaimsWalkRefusesAPackageStringTheLinkerCanSetThroughAFoldedCall(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, declarations string
	}{
		{
			name: "a call of a function of the source",
			declarations: `func clause() string { return " where token = $1" }

var where = clause()
`,
		},
		{
			name:         "a function literal called in place",
			declarations: "var where = func() string { return \" where token = $1\" }()\n",
		},
		{
			name: "a call beside another value",
			declarations: `func clause() string { return " where token = $1" }

var n, where = 1, clause()
`,
		},
		{
			name:         "a constant",
			declarations: "var where = \" where token = $1\"\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := "package store\n\ntype querier interface{ Query(any, string, ...any) (any, error) }\n\n" + tc.declarations +
				"\nfunc many(ctx any, tx querier) { tx.Query(ctx, \"select token from claims\"+where) }\n"
			root, path := plantStore(t, source)
			result, err := claimwalk.Walk(root, "claims")
			if err == nil {
				t.Fatalf("the walk returned no error for a send of a variable -X can set; it listed %v", result.Statements)
			}
			if !strings.Contains(err.Error(), path+":") {
				t.Fatalf("the refused send has no source location in %s: %v", path, err)
			}
		})
	}
}
