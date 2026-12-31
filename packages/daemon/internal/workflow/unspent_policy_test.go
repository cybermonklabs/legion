package workflow

import (
	"fmt"
	"go/ast"
	"go/types"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/typedsource"
)

const intakePackagePath = "github.com/sjawhar/legion/daemon/internal/intake"
const workflowPackagePath = "github.com/sjawhar/legion/daemon/internal/workflow"

func namedType(typ types.Type) *types.Named {
	if typ == nil {
		return nil
	}
	typ = types.Unalias(typ)
	if pointer, ok := typ.(*types.Pointer); ok {
		typ = types.Unalias(pointer.Elem())
	}
	named, _ := typ.(*types.Named)
	return named
}

func isNamed(typ types.Type, path, name string) bool {
	named := namedType(typ)
	return named != nil && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == path && named.Obj().Name() == name
}

func isIdent(expr ast.Expr, name string) bool {
	ident, ok := expr.(*ast.Ident)
	return ok && ident.Name == name
}

func setsUnspent(body *ast.BlockStmt, info *types.Info) bool {
	found := false
	ast.Inspect(body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CompositeLit:
			if isNamed(info.TypeOf(node), intakePackagePath, "Result") {
				for _, elt := range node.Elts {
					if kv, ok := elt.(*ast.KeyValueExpr); ok && isIdent(kv.Key, "Unspent") {
						found = true
					}
				}
			}
		case *ast.AssignStmt:
			for _, lhs := range node.Lhs {
				if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "Unspent" && isNamed(info.TypeOf(sel.X), intakePackagePath, "Result") {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

func unspentPolicyFaults(t *testing.T, pkg *typedsource.Package, owners *engine.Owners) (faults []string, producers int) {
	t.Helper()
	facts := map[engine.Kind]bool{}
	for _, fact := range intake.Vocabulary() {
		facts[engine.KindOf(fact)] = true
	}
	for _, file := range pkg.Files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || !setsUnspent(fn.Body, pkg.Info) {
				continue
			}
			producers++
			var kinds []engine.Kind
			for _, param := range fn.Type.Params.List {
				named := namedType(pkg.Info.TypeOf(param.Type))
				if named == nil || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != intakePackagePath {
					continue
				}
				kind := engine.Kind("intake." + named.Obj().Name())
				if facts[kind] {
					kinds = append(kinds, kind)
				}
			}
			where := fmt.Sprintf("%s (%s)", fn.Name.Name, pkg.Fset.Position(fn.Pos()))
			if len(kinds) == 0 {
				genericApply := fn.Name.Name == "apply" && fn.Recv != nil && len(fn.Recv.List) == 1 &&
					isNamed(pkg.Info.TypeOf(fn.Recv.List[0].Type), workflowPackagePath, "Engine")
				if !genericApply {
					faults = append(faults, where+" sets Unspent and takes no fact type")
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

func TestEveryHandlerThatLeavesAFactUnspentRetriesIt(t *testing.T) {
	t.Parallel()
	owners, err := intake.FactOwners()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(testcheckout.RepositoryRoot(t), "packages/daemon/internal/workflow")
	faults, producers := unspentPolicyFaults(t, typedsource.Load(t, workflowPackagePath, dir), owners)
	if producers == 0 {
		t.Fatal("UNKNOWN: the scan found no function that sets Unspent")
	}
	if len(faults) != 0 {
		t.Fatalf("%d of %d functions that set Unspent break their facts' policy:\n%s", len(faults), producers, strings.Join(faults, "\n"))
	}
	t.Logf("functions that set Unspent, each checked against its facts' policy: %d", producers)
}
