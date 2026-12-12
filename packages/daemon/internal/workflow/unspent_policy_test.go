package workflow

import (
	"fmt"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// unspentWithoutAFactParameter is each function of this package that sets intake.Result.Unspent
// with no parameter of a fact type, and the test that holds its facts' policy instead.
var unspentWithoutAFactParameter = map[string]string{
	"apply": "its request refusal leaves an architect's refused request unspent, for every type that " +
		"carries one; intake's TestEachArchitectRequestFactRetriesWhenUnspent holds each such type",
}

// setsUnspent reports whether body sets intake.Result's Unspent: as a field of a Result literal,
// or by assigning to a selector named Unspent.
func setsUnspent(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CompositeLit:
			if sel, ok := node.Type.(*ast.SelectorExpr); ok && isIdent(sel.X, "intake") && sel.Sel.Name == "Result" {
				for _, elt := range node.Elts {
					if kv, ok := elt.(*ast.KeyValueExpr); ok && isIdent(kv.Key, "Unspent") {
						found = true
					}
				}
			}
		case *ast.AssignStmt:
			for _, lhs := range node.Lhs {
				if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "Unspent" {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

func isIdent(expr ast.Expr, name string) bool {
	ident, ok := expr.(*ast.Ident)
	return ok && ident.Name == name
}

// unspentPolicyFaults is, for each function of files that sets Unspent, each fact type among its
// parameters whose policy in owners neither retries when unspent nor judges every delivery, and
// each such function with no fact parameter that unspentWithoutAFactParameter does not name. It
// also returns how many functions it found that set Unspent.
func unspentPolicyFaults(t *testing.T, fset *gotoken.FileSet, files []*ast.File, owners *engine.Owners) (faults []string, producers int) {
	t.Helper()
	facts := map[string]engine.Kind{}
	for _, fact := range intake.Vocabulary() {
		facts[reflect.TypeOf(fact).Name()] = engine.KindOf(fact)
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || !setsUnspent(fn.Body) {
				continue
			}
			producers++
			var kinds []engine.Kind
			for _, param := range fn.Type.Params.List {
				if sel, ok := param.Type.(*ast.SelectorExpr); ok && isIdent(sel.X, "intake") {
					if kind, ok := facts[sel.Sel.Name]; ok {
						kinds = append(kinds, kind)
					}
				}
			}
			where := fmt.Sprintf("%s (%s)", fn.Name.Name, fset.Position(fn.Pos()))
			if len(kinds) == 0 {
				if _, named := unspentWithoutAFactParameter[fn.Name.Name]; !named {
					faults = append(faults, where+" sets Unspent and takes no fact type: name its facts' policy test in unspentWithoutAFactParameter")
				}
				continue
			}
			for _, kind := range kinds {
				row, err := owners.Check(kind)
				if err != nil {
					t.Fatal(err)
				}
				if row.Repeat != engine.RetryUnspent && row.Repeat != engine.Judge {
					faults = append(faults, fmt.Sprintf("%s sets Unspent for %s, whose policy is %s", where, kind, row.Repeat))
				}
			}
		}
	}
	return faults, producers
}

// Each handler that leaves a fact unspent handles a fact type that retries when unspent or is
// judged on every delivery: a Final fact left unspent would fail its task. The scan catches a
// planted copy of the push handler that leaves its fact unspent.
func TestEveryHandlerThatLeavesAFactUnspentRetriesIt(t *testing.T) {
	t.Parallel()
	owners, err := intake.FactOwners()
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := gotoken.NewFileSet()
	var files []*ast.File
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		files = append(files, file)
	}
	faults, producers := unspentPolicyFaults(t, fset, files, owners)
	if producers == 0 {
		t.Fatal("UNKNOWN: the scan found no function of this package that sets Unspent")
	}
	if len(faults) != 0 {
		t.Fatalf("%d of %d functions that set Unspent break their facts' policy:\n%s", len(faults), producers, strings.Join(faults, "\n"))
	}
	t.Logf("functions that set Unspent, each checked against its facts' policy: %d", producers)
	planted, err := parser.ParseFile(fset, "planted.go", `package workflow
func (e *Engine) push(ctx context.Context, tx pgx.Tx, fact intake.Push) (intake.Result, error) {
	return intake.Result{Unspent: true}, nil
}`, 0)
	if err != nil {
		t.Fatal(err)
	}
	faults, _ = unspentPolicyFaults(t, fset, []*ast.File{planted}, owners)
	if len(faults) != 1 || !strings.Contains(faults[0], "intake.Push, whose policy is final") {
		t.Fatalf("the scan of a push handler planted to leave its fact unspent found %v, want one fault naming intake.Push", faults)
	}
}
