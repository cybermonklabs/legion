package requests

//ci:reads packages/envoy/internal/cipher/requests/machine_read.go baselineReadQueries evaluates the actual selected baseline query definitions, never a frozen pre-maintenance copy
// The /v1/pending oracle is read from the selected source, never frozen here.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/testbaseline"
)

// baselineReadQueries reads SQL from the exact source selected by the existing
// baseline helper. The deliberately small evaluator accepts string composition
// and single-return string helpers, refusing an unsupported expression instead
// of substituting an obsolete SQL oracle. Head definitions are checked against
// their runtime values before trusting the same extraction at the baseline.
func baselineReadQueries(t testing.TB) map[string]string {
	t.Helper()
	commit := testbaseline.Commit(t)
	source, err := os.ReadFile("machine_read.go")
	if err != nil {
		t.Fatal(err)
	}
	current := evaluateReadQueries(t, source)
	for name, query := range map[string]string{"reuseLookupQuery": reuseLookupQuery, "pendingForApproverQuery": pendingForApproverQuery, "pendingOrExpiredForApproverQuery": pendingOrExpiredForApproverQuery} {
		if current[name] != query {
			t.Fatalf("SQL source extraction differs from executed %s", name)
		}
	}
	read := func(revision string) []byte {
		cmd := exec.Command("git", "show", revision+":packages/envoy/internal/cipher/requests/machine_read.go")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("read %s query definitions: %v: %s", revision, err, out)
		}
		return out
	}
	queries := evaluateReadQueries(t, read(commit))
	t.Logf("SQL oracle source=%s; this is the selected merge base, not the older frozen SQL", commit)
	return queries
}

func evaluateReadQueries(t testing.TB, source []byte) map[string]string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "machine_read.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]ast.Expr{}
	functions := map[string]*ast.FuncDecl{}
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				if spec, ok := spec.(*ast.ValueSpec); ok {
					for i, name := range spec.Names {
						if i < len(spec.Values) {
							values[name.Name] = spec.Values[i]
						}
					}
				}
			}
		case *ast.FuncDecl:
			if decl.Recv == nil {
				functions[decl.Name.Name] = decl
			}
		}
	}
	var eval func(ast.Expr, map[string]string) string
	eval = func(expr ast.Expr, locals map[string]string) string {
		switch expr := expr.(type) {
		case *ast.BasicLit:
			value, err := strconv.Unquote(expr.Value)
			if err != nil {
				t.Fatal(err)
			}
			return value
		case *ast.Ident:
			if value, ok := locals[expr.Name]; ok {
				return value
			}
			value, ok := values[expr.Name]
			if !ok {
				t.Fatalf("baseline query references unknown value %s", expr.Name)
			}
			return eval(value, locals)
		case *ast.ParenExpr:
			return eval(expr.X, locals)
		case *ast.BinaryExpr:
			if expr.Op == token.ADD {
				return eval(expr.X, locals) + eval(expr.Y, locals)
			}
		case *ast.CallExpr:
			name, ok := expr.Fun.(*ast.Ident)
			if !ok {
				break
			}
			fn := functions[name.Name]
			if fn == nil || fn.Body == nil || len(fn.Body.List) != 1 {
				break
			}
			ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
			if !ok || len(ret.Results) != 1 {
				break
			}
			args := map[string]string{}
			i := 0
			for _, field := range fn.Type.Params.List {
				for _, name := range field.Names {
					if i >= len(expr.Args) {
						t.Fatal("baseline helper argument missing")
					}
					args[name.Name] = eval(expr.Args[i], locals)
					i++
				}
			}
			return eval(ret.Results[0], args)
		}
		t.Fatalf("unsupported baseline SQL expression %s; capture this baseline's real query rather than guessing", fmt.Sprintf("%T", expr))
		return ""
	}
	out := map[string]string{}
	for _, name := range []string{"reuseLookupQuery", "pendingForApproverQuery", "pendingOrExpiredForApproverQuery"} {
		value, ok := values[name]
		if !ok {
			t.Fatalf("baseline has no %s", name)
		}
		out[name] = eval(value, nil)
	}
	return out
}
