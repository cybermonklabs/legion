package pg

import (
	"go/types"
	"testing"

	"golang.org/x/tools/go/packages"
)

// exportedStatementConstructors reads the actual package's exported functions and methods with
// go/types. Aliases and pointer results are resolved before comparison with Statement.
func exportedStatementConstructors(t *testing.T, dir string) map[string]bool {
	t.Helper()
	loaded, err := packages.Load(&packages.Config{Dir: dir, Mode: packages.NeedName | packages.NeedTypes}, ".")
	if err != nil || len(loaded) != 1 {
		t.Fatalf("UNKNOWN: loading the pg package: %v (packages %d)", err, len(loaded))
	}
	pkg := loaded[0]
	if len(pkg.Errors) != 0 || pkg.Types == nil {
		t.Fatalf("UNKNOWN: type-checking the pg package: %v", pkg.Errors)
	}
	statement := pkg.Types.Scope().Lookup("Statement")
	if statement == nil {
		t.Fatal("UNKNOWN: the pg package has no Statement type")
	}
	statementType := types.Unalias(statement.Type())
	returnsStatement := func(fn *types.Func) bool {
		if !fn.Exported() {
			return false
		}
		sig, ok := fn.Type().(*types.Signature)
		if !ok {
			return false
		}
		for i := range sig.Results().Len() {
			result := types.Unalias(sig.Results().At(i).Type())
			if pointer, ok := result.(*types.Pointer); ok {
				result = types.Unalias(pointer.Elem())
			}
			if types.Identical(result, statementType) {
				return true
			}
		}
		return false
	}
	constructors := map[string]bool{}
	scope := pkg.Types.Scope()
	for _, name := range scope.Names() {
		switch obj := scope.Lookup(name).(type) {
		case *types.Func:
			if returnsStatement(obj) {
				constructors[obj.Name()] = true
			}
		case *types.TypeName:
			named, ok := types.Unalias(obj.Type()).(*types.Named)
			if !ok || named.Obj().Pkg() != pkg.Types || named.Obj() != obj {
				continue
			}
			for i := range named.NumMethods() {
				method := named.Method(i)
				if returnsStatement(method) {
					constructors[named.Obj().Name()+"."+method.Name()] = true
				}
			}
		}
	}
	if len(constructors) == 0 {
		t.Fatal("UNKNOWN: found no exported function returning Statement")
	}
	return constructors
}
