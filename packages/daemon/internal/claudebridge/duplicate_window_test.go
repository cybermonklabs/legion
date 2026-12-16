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

// TestTheDuplicateWindowIsTheContractsOwn holds deliveryDuplicateWindow to the contract's
// DELIVERY_DUPLICATE_WINDOW_MS (packages/contracts/src/dispatch-api-constants.ts), which this
// module cannot import, so it reads the constant the contract's generator
// (packages/contracts/scripts/gen-go.ts) writes from it into Envoy's contracts package. A longer
// Envoy window beside a stale copy would let a restored_rows record lapse while a relay can still
// bring a frame it covers again, so a change of either fails here until the other follows.
func TestTheDuplicateWindowIsTheContractsOwn(t *testing.T) {
	path := filepath.Join("..", "..", "..", "envoy", "internal", "contracts", "generated.go")
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse the contract's generated Go: %v", err)
	}
	var windows []time.Duration
	for _, decl := range file.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.CONST {
			continue
		}
		for _, spec := range group.Specs {
			value := spec.(*ast.ValueSpec)
			for i, name := range value.Names {
				if name.Name != "DeliveryDuplicateWindow" {
					continue
				}
				if len(value.Values) != len(value.Names) {
					t.Fatalf("%s declares DeliveryDuplicateWindow with no value of its own", path)
				}
				windows = append(windows, generatedMilliseconds(t, path, value.Values[i]))
			}
		}
	}
	if len(windows) != 1 {
		t.Fatalf("%s declares %d constants DeliveryDuplicateWindow, want one", path, len(windows))
	}
	if windows[0] != deliveryDuplicateWindow {
		t.Fatalf("%s declares DeliveryDuplicateWindow as %v, but native_writes.go declares deliveryDuplicateWindow as %v: make the bridge's copy the contract's",
			path, windows[0], deliveryDuplicateWindow)
	}
}

// generatedMilliseconds is the duration expr denotes, in the form gen-go.ts writes the window:
// an integer literal times time.Millisecond.
func generatedMilliseconds(t *testing.T, path string, expr ast.Expr) time.Duration {
	t.Helper()
	product, ok := expr.(*ast.BinaryExpr)
	if ok && product.Op == token.MUL {
		literal, isLiteral := product.X.(*ast.BasicLit)
		unit, isUnit := product.Y.(*ast.SelectorExpr)
		if isLiteral && literal.Kind == token.INT && isUnit && types.ExprString(unit) == "time.Millisecond" {
			milliseconds, err := strconv.ParseInt(literal.Value, 0, 64)
			if err != nil {
				t.Fatalf("read the milliseconds of DeliveryDuplicateWindow in %s: %v", path, err)
			}
			return time.Duration(milliseconds) * time.Millisecond
		}
	}
	t.Fatalf("%s declares DeliveryDuplicateWindow as %s, want <integer> * time.Millisecond, the form gen-go.ts writes", path, types.ExprString(expr))
	return 0
}
