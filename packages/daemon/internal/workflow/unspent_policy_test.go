package workflow

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
	"golang.org/x/tools/go/packages"

	"github.com/cybermonklabs/legion/packages/daemon/internal/engine"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

const intakePackagePath = "github.com/cybermonklabs/legion/packages/daemon/internal/intake"
const workflowPackagePath = "github.com/cybermonklabs/legion/packages/daemon/internal/workflow"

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

func unspentPolicyFaults(t *testing.T, pkg *packages.Package, owners *engine.Owners) (faults []string, producers int) {
	t.Helper()
	facts := map[engine.Kind]bool{}
	for _, fact := range intake.Vocabulary() {
		facts[engine.KindOf(fact)] = true
	}
	for _, file := range pkg.Syntax {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || !setsUnspent(fn.Body, pkg.TypesInfo) {
				continue
			}
			producers++
			var kinds []engine.Kind
			for _, param := range fn.Type.Params.List {
				named := namedType(pkg.TypesInfo.TypeOf(param.Type))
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
					isNamed(pkg.TypesInfo.TypeOf(fn.Recv.List[0].Type), workflowPackagePath, "Engine")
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

func loadWorkflow(t *testing.T, dir string, overlay map[string][]byte) *packages.Package {
	t.Helper()
	if srcdir := os.Getenv("TEST_SRCDIR"); srcdir != "" {
		return loadBazelWorkflow(t, srcdir, dir, overlay)
	}
	cfg := &packages.Config{Dir: dir, Overlay: overlay,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax |
			packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports}
	loaded, err := packages.Load(cfg, ".")
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 1 || loaded[0].TypesInfo == nil || packages.PrintErrors(loaded) != 0 {
		t.Fatalf("UNKNOWN: cannot load workflow types: %d packages", len(loaded))
	}
	return loaded[0]
}

func workflowSourceDir(t *testing.T) string {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") != "" {
		return testcheckout.Runfile("packages/daemon/internal/workflow")
	}
	return testcheckout.Dir(t)
}

func loadBazelWorkflow(t *testing.T, srcdir, dir string, overlay map[string][]byte) *packages.Package {
	t.Helper()
	path := os.Getenv("WORKFLOW_SOURCE_EXPORTS")
	if path == "" {
		t.Fatal("UNKNOWN: Bazel declared no workflow export data")
	}
	encoded, err := os.ReadFile(filepath.Join(srcdir, path))
	if err != nil {
		t.Fatal(err)
	}
	var exports struct {
		Packages map[string]string `json:"packages"`
		Stdlib   string            `json:"stdlib"`
	}
	if err := json.Unmarshal(encoded, &exports); err != nil {
		t.Fatal(err)
	}
	match, err := build.ImportDir(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	pkg := &packages.Package{Fset: token.NewFileSet(), TypesInfo: &types.Info{
		Types: make(map[ast.Expr]types.TypeAndValue),
	}}
	for _, name := range match.GoFiles {
		path := filepath.Join(dir, name)
		var source any
		if planted, ok := overlay[path]; ok {
			source = planted
		}
		file, err := parser.ParseFile(pkg.Fset, path, source, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		pkg.Syntax = append(pkg.Syntax, file)
	}
	lookup := func(name string) (io.ReadCloser, error) {
		if path, ok := exports.Packages[name]; ok {
			return os.Open(filepath.Join(srcdir, path))
		}
		pattern := filepath.Join(srcdir, exports.Stdlib, runtime.GOOS+"_"+runtime.GOARCH+"*", name+".a")
		paths, err := filepath.Glob(pattern)
		if err != nil {
			return nil, err
		}
		if len(paths) != 1 {
			return nil, fmt.Errorf("found %d compiled archives for %s, want exactly one", len(paths), name)
		}
		return os.Open(paths[0])
	}
	config := types.Config{Importer: importer.ForCompiler(pkg.Fset, "gc", lookup)}
	if _, err := config.Check(workflowPackagePath, pkg.Fset, pkg.Syntax, pkg.TypesInfo); err != nil {
		t.Fatalf("UNKNOWN: cannot type-check workflow sources: %v", err)
	}
	return pkg
}

func waitDueControl(t *testing.T, path string, source []byte) []byte {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, source, 0)
	if err != nil {
		t.Fatal(err)
	}
	pos := -1
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "waitDue" || fn.Recv == nil || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			lit, ok := node.(*ast.CompositeLit)
			if !ok || len(lit.Elts) != 0 {
				return pos < 0
			}
			sel, ok := lit.Type.(*ast.SelectorExpr)
			if ok && isIdent(sel.X, "intake") && sel.Sel.Name == "Result" {
				pos = fset.Position(lit.Lbrace).Offset + 1
			}
			return pos < 0
		})
	}
	if pos < 0 {
		t.Fatal("UNKNOWN: no empty Result literal in the actual waitDue handler")
	}
	planted := make([]byte, 0, len(source)+len("Unspent: true"))
	planted = append(planted, source[:pos]...)
	planted = append(planted, "Unspent: true"...)
	return append(planted, source[pos:]...)
}

func TestEveryHandlerThatLeavesAFactUnspentRetriesIt(t *testing.T) {
	t.Parallel()
	owners, err := intake.FactOwners()
	if err != nil {
		t.Fatal(err)
	}
	dir := workflowSourceDir(t)
	faults, producers := unspentPolicyFaults(t, loadWorkflow(t, dir, nil), owners)
	if producers == 0 {
		t.Fatal("UNKNOWN: the scan found no function that sets Unspent")
	}
	if len(faults) != 0 {
		t.Fatalf("%d of %d functions that set Unspent break their facts' policy:\n%s", len(faults), producers, strings.Join(faults, "\n"))
	}
	t.Logf("functions that set Unspent, each checked against its facts' policy: %d", producers)
	path := filepath.Join(dir, "wait.go")
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	planted := waitDueControl(t, path, source)
	faults, _ = unspentPolicyFaults(t, loadWorkflow(t, dir, map[string][]byte{path: planted}), owners)
	if len(faults) != 1 || !strings.Contains(faults[0], "waitDue (") || !strings.Contains(faults[0], "intake.WaitDue, whose policy is final") {
		t.Fatalf("the planted actual waitDue handler gave %v, want one fault naming intake.WaitDue", faults)
	}
}

func TestUnspentPolicyWalkResolvesAliasedFactTypes(t *testing.T) {
	t.Parallel()
	owners, err := intake.FactOwners()
	if err != nil {
		t.Fatal(err)
	}
	dir := workflowSourceDir(t)
	path := filepath.Join(dir, "wait.go")
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	source = append(source, []byte(`
type unspentTestAlias = intake.WaitDue
func (e *Engine) unspentTestAliasProbe(f unspentTestAlias) intake.Result { return intake.Result{Unspent: true} }
`)...)
	faults, _ := unspentPolicyFaults(t, loadWorkflow(t, dir, map[string][]byte{path: source}), owners)
	if len(faults) != 1 || !strings.Contains(faults[0], "unspentTestAliasProbe (") || !strings.Contains(faults[0], "intake.WaitDue, whose policy is final") {
		t.Fatalf("alias probe faults = %v; want one fault for the probe naming final intake.WaitDue", faults)
	}
}
