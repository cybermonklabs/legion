package daemon

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// endsNamedByStopCarried are the functions that hand stopCarried an end that names no run yet, with how many each
// builds: stopCarried names on it the run its caller read before it read the issue (request = request.Seen(...)).
var endsNamedByStopCarried = map[string]int{
	"stopElsewhereWhile": 1,
	"stopInLeftTree":     1,
}

// endSenderDirs are the packages whose production code sends ends of a claim's session.
var endSenderDirs = []string{".", "../api"}

// endNamers are the supervise requests that name the run of the claim they were decided on, with the methods that
// name it.
var endNamers = map[string][]string{
	"RequestEnd":       {"Seen", "AnyRun"},
	"RequestTreeClose": {"Seen", "In"},
}

type unnamedEnd struct{ function, at string }

// unnamedEnds lists the literals of file of a request in endNamers that name no run: none is the receiver of a call
// to a method that names it. ends counts every such request's literal of file.
func unnamedEnds(fset *token.FileSet, file *ast.File) (unnamed []unnamedEnd, ends int) {
	named := map[*ast.CompositeLit]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
				if lit, ok := ast.Unparen(sel.X).(*ast.CompositeLit); ok && slices.Contains(endNamers[endRequest(lit.Type)], sel.Sel.Name) {
					named[lit] = true
				}
			}
		}
		return true
	})
	ast.Inspect(file, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok || endNamers[endRequest(lit.Type)] == nil {
			return true
		}
		ends++
		if !named[lit] {
			unnamed = append(unnamed, unnamedEnd{enclosingFunc(file, lit.Pos()), fset.Position(lit.Pos()).String()})
		}
		return true
	})
	return unnamed, ends
}

// endRequest is the name of the supervise request expr names, or "".
func endRequest(expr ast.Expr) string {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "supervise" {
		return ""
	}
	return sel.Sel.Name
}

func enclosingFunc(file *ast.File, at token.Pos) string {
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Pos() <= at && at < fn.End() {
			return fn.Name.Name
		}
	}
	return "(package level)"
}

// namesItsRequest reports whether function of file names the end it is handed: request = request.Seen(...).
func namesItsRequest(file *ast.File, function string) bool {
	found := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != function || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			assign, ok := n.(*ast.AssignStmt)
			if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
				return true
			}
			to, ok := assign.Lhs[0].(*ast.Ident)
			call, isCall := assign.Rhs[0].(*ast.CallExpr)
			if !ok || !isCall || to.Name != "request" {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if from, isIdent := sel.X.(*ast.Ident); isIdent && from.Name == "request" && sel.Sel.Name == "Seen" {
				found = true
			}
			return true
		})
	}
	return found
}

func TestEverySenderOfAnEndNamesTheRunItWasDecidedOn(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	var unnamed []unnamedEnd
	files, ends, stopCarriedNames := 0, 0, false
	for _, dir := range endSenderDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			files++
			found, n := unnamedEnds(fset, file)
			unnamed, ends = append(unnamed, found...), ends+n
			stopCarriedNames = stopCarriedNames || namesItsRequest(file, "stopCarried")
		}
	}
	if files == 0 || ends == 0 {
		t.Fatalf("the scan of %v read %d production files and %d ends: it can see nothing, so it passes nothing", endSenderDirs, files, ends)
	}
	counts := map[string]int{}
	for _, end := range unnamed {
		counts[end.function]++
		if _, handed := endsNamedByStopCarried[end.function]; !handed {
			t.Errorf("%s: %s sends an end that names no run; build it with supervise.RequestEnd{...}.Seen(issue, run) on the run of the issue "+
				"its sender read (Machine.RunSeen) before it read the issue, AnyRun() for an end of whatever the claim runs, or "+
				"supervise.RequestTreeClose{...}.Seen(issue, run) or .In(tree)", end.at, end.function)
		}
	}
	for function, want := range endsNamedByStopCarried {
		if counts[function] != want {
			t.Errorf("%s hands stopCarried %d ends that name no run, want %d: review the change and this census", function, counts[function], want)
		}
	}
	if !stopCarriedNames {
		t.Error("stopCarried no longer names on the end it is handed the run its caller read (request = request.Seen(...))")
	}
	t.Logf("ends read: %d in %d files; handed to stopCarried unnamed: %d", ends, files, len(unnamed))

	t.Run("control: an end that names no run is found", func(t *testing.T) {
		t.Parallel()
		const source = `package daemon

func sends(ctx context.Context, m *supervise.Machine, c supervise.Claim) {
	_ = m.Handle(ctx, supervise.RequestEnd{Claim: c.Token, Reason: "names no run"})
	_ = m.Handle(ctx, supervise.RequestEnd{Claim: c.Token, Reason: "names its run"}.Seen(c.Issue, 1))
	_ = m.Handle(ctx, supervise.RequestEnd{Claim: c.Token, Reason: "ends any run"}.AnyRun())
	_ = m.Handle(ctx, supervise.RequestTreeClose{Claim: c.Token}.In(c.Tree))
	_ = m.Handle(ctx, supervise.RequestTreeClose{Claim: c.Token})
	_ = m.Handle(ctx, supervise.RequestStop{Claim: c.Token}.In(c.Tree))
}
`
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "fixture.go", source, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		found, n := unnamedEnds(fset, file)
		if n != 5 || len(found) != 2 || found[0].function != "sends" || !strings.HasPrefix(found[0].at, "fixture.go:4:") ||
			!strings.HasPrefix(found[1].at, "fixture.go:8:") {
			t.Fatalf("the scan of the fixture read %d ends and found %+v unnamed, want 5 ends and the ones on lines 4 and 8 of sends", n, found)
		}
	})
}
