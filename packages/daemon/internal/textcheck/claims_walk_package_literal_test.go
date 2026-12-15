package textcheck

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

// A function literal that is a package-level value gives a package-level string variable a value as
// a function declaration does: an initializer that calls it gives the value while Go initializes the
// package, and a function value can be called at any time after. A send that reads such a variable
// can carry that value, so the walk must list the text it makes, or fail naming the send, as it
// fails where a function declaration or an init function gives the variable that value. Otherwise
// the inventory's rule that a statement with no where on claims fails never sees that text.
func TestTheClaimsWalkReadsAPackageVariableAPackageLevelFunctionLiteralWrites(t *testing.T) {
	t.Parallel()
	const store = `package store

type querier interface{ Query(any, string, ...any) (any, error) }

var Where = " where token = $1"

func many(ctx any, tx querier) { tx.Query(ctx, "select token from claims"+Where) }
`
	for _, tc := range []struct {
		name, writer string
	}{
		{
			name:   "an initializer that calls a function literal",
			writer: "var _ = func() int { store.Where = \"\"; return 0 }()\n",
		},
		{
			name:   "a function value",
			writer: "var Clear = func() { store.Where = \"\" }\n",
		},
		{
			name:   "a function declaration",
			writer: "func Clear() { store.Where = \"\" }\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			plantFile(t, root, "go.mod", "module example\n")
			plantFile(t, root, filepath.Join("cmd", "planted", "main.go"),
				"package main\n\nimport (\n\t_ \"example/internal/other\"\n\t_ \"example/internal/store\"\n)\n\nfunc main() {}\n")
			path := filepath.Join(root, "internal", "store", "planted.go")
			plantFile(t, root, filepath.Join("internal", "store", "planted.go"), store)
			plantFile(t, root, filepath.Join("internal", "other", "other.go"),
				"package other\n\nimport \"example/internal/store\"\n\n"+tc.writer)
			result, err := claimwalk.Walk(root, "claims")
			if err != nil {
				if !strings.Contains(err.Error(), path+":") {
					t.Fatalf("the refused send has no source location in %s: %v", path, err)
				}
				return
			}
			for _, want := range []string{"select token from claims", "select token from claims where token = $1"} {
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
