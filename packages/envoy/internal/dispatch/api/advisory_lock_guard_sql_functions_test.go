//go:build !race

package api

import (
	"go/parser"
	"go/token"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// The static check refuses, outside the registry, a call of each SQL function that the registry
// lists as taking an advisory lock (advisorystore.SQLFunctions), as it refuses a pg_advisory call.
// A call of such a function in a handler takes its lock untimed and unrecorded, as a bare
// pg_advisory call would: main's priority_members_lock (migration 20261203101732) is called from Go
// as `select public.priority_members_lock()`.
func TestTheAdvisoryLockGuardRefusesACallOfEveryLockTakingSQLFunction(t *testing.T) {
	t.Parallel()
	serverPackages := advisoryLockServerPackages(t)
	const handler = "internal/dispatch/api/handler.go"
	names := make([]string, 0, len(advisorystore.SQLFunctions))
	for name := range advisorystore.SQLFunctions {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			positions := token.NewFileSet()
			code := "package planted\nfunc handle() { exec(\"select public." + name + "()\") }"
			file, err := parser.ParseFile(positions, handler, code, parser.ParseComments)
			if err != nil {
				t.Fatal(err)
			}
			if got := advisoryLockOffences(serverPackages, handler, moduleSource{file: file, positions: positions}); len(got) != 1 {
				t.Errorf("a handler's call of %s(), which takes the advisory lock of %s, gives offences %q, want one",
					name, advisorystore.SQLFunctions[name][0].Name, got)
			}
		})
	}
}
