package claudebridge

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// TestTheDuplicateWindowIsTheContractsOwn holds deliveryDuplicateWindow and keptRoleWindowMax to
// the contract's DELIVERY_DUPLICATE_WINDOW_MS and KEPT_ROLE_WINDOW_MAX_MS
// (packages/contracts/src/dispatch-api-constants.ts), which this module cannot import, so it reads
// the constants the contract's generator (packages/contracts/scripts/gen-go.ts) writes from them
// into Envoy's contracts package. A longer Envoy window beside a stale copy would let a
// restored_rows record, or a dropped hand-over's kept event id, lapse while a relay can still
// bring a frame it covers again, so a change of either side fails here until the other follows.
func TestTheDuplicateWindowIsTheContractsOwn(t *testing.T) {
	path := filepath.Join("..", "..", "..", "envoy", "internal", "contracts", "generated.go")
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse the contract's generated Go: %v", err)
	}
	for name, copied := range map[string]time.Duration{
		"DeliveryDuplicateWindow": deliveryDuplicateWindow,
		"KeptRoleWindowMax":       keptRoleWindowMax,
	} {
		var windows []time.Duration
		for _, decl := range file.Decls {
			group, ok := decl.(*ast.GenDecl)
			if !ok || group.Tok != token.CONST {
				continue
			}
			for _, spec := range group.Specs {
				value := spec.(*ast.ValueSpec)
				for i, ident := range value.Names {
					if ident.Name != name {
						continue
					}
					if len(value.Values) != len(value.Names) {
						t.Fatalf("%s declares %s with no value of its own", path, name)
					}
					windows = append(windows, generatedMilliseconds(t, path, name, value.Values[i]))
				}
			}
		}
		if len(windows) != 1 {
			t.Fatalf("%s declares %d constants %s, want one", path, len(windows), name)
		}
		if windows[0] != copied {
			t.Fatalf("%s declares %s as %v, but the bridge's copy is %v: make the bridge's copy the contract's",
				path, name, windows[0], copied)
		}
	}
}

// generatedMilliseconds is the duration expr denotes, in the form gen-go.ts writes a window: an
// integer literal times time.Millisecond.
func generatedMilliseconds(t *testing.T, path, name string, expr ast.Expr) time.Duration {
	t.Helper()
	product, ok := expr.(*ast.BinaryExpr)
	if ok && product.Op == token.MUL {
		literal, isLiteral := product.X.(*ast.BasicLit)
		unit, isUnit := product.Y.(*ast.SelectorExpr)
		if isLiteral && literal.Kind == token.INT && isUnit && types.ExprString(unit) == "time.Millisecond" {
			milliseconds, err := strconv.ParseInt(literal.Value, 0, 64)
			if err != nil {
				t.Fatalf("read the milliseconds of %s in %s: %v", name, path, err)
			}
			return time.Duration(milliseconds) * time.Millisecond
		}
	}
	t.Fatalf("%s declares %s as %s, want <integer> * time.Millisecond, the form gen-go.ts writes", path, name, types.ExprString(expr))
	return 0
}
