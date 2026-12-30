package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

type inlineFactRead struct {
	at   token.Pos
	what string
}

func decidesThroughFacts(file string, function *ast.FuncDecl) bool {
	if file == "results_pass_stands.go" {
		return true
	}
	if function.Recv == nil || len(function.Recv.List) != 1 {
		return false
	}
	receiver := function.Recv.List[0].Type
	if star, ok := receiver.(*ast.StarExpr); ok {
		receiver = star.X
	}
	name, ok := receiver.(*ast.Ident)
	return ok && name.Name == "comparisonReader"
}

func readsTheirWords(call *ast.CallExpr) bool {
	method, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || method.Sel.Name != "annotate" {
		return false
	}
	owner, ok := method.X.(*ast.SelectorExpr)
	return ok && owner.Sel.Name == "words"
}

func inlineFactReads(body *ast.BlockStmt) []inlineFactRead {
	var reads []inlineFactRead
	ast.Inspect(body, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok && readsTheirWords(call) {
			return false
		}
		selector, ok := node.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch selector.Sel.Name {
		case "Attributor", "resultsGitHub", "PrefetchDefaultBranchCommit":
			reads = append(reads, inlineFactRead{at: selector.Pos(), what: selector.Sel.Name})
		case "Pool":
			if owner, ok := selector.X.(*ast.SelectorExpr); ok && owner.Sel.Name == "Store" {
				reads = append(reads, inlineFactRead{at: selector.Pos(), what: "Store.Pool"})
			}
		case "branches":
			if owner, ok := selector.X.(*ast.SelectorExpr); ok && owner.Sel.Name == "server" {
				reads = append(reads, inlineFactRead{at: selector.Pos(), what: "server.branches"})
			}
		}
		return true
	})
	return reads
}

// The close decides twice with the same code: once over the live source and once over the stored
// snapshot. A reader method or verdict function that reads storage or GitHub itself reads a fact the
// stored run never confirms, so each such read goes through checkFacts. The one read left in place
// is words.annotate's, of a check's text at the versions its results name, which no later write
// changes.
// If this test fails because it is brittle, delete it.
func TestTheDecidingCodeReadsEachFactThroughItsSource(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	files := token.NewFileSet()
	checked := 0
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			function, ok := decl.(*ast.FuncDecl)
			if !ok || function.Body == nil || !decidesThroughFacts(name, function) {
				continue
			}
			checked++
			for _, read := range inlineFactReads(function.Body) {
				t.Errorf("%s: %s reads %s itself; read the fact through checkFacts", files.Position(read.at), function.Name.Name, read.what)
			}
		}
	}
	if checked == 0 {
		t.Fatal("found no reader method or verdict function to check")
	}
}

func decisionStep(node ast.Node) string {
	switch node := node.(type) {
	case *ast.CallExpr:
		method, ok := node.Fun.(*ast.SelectorExpr)
		if !ok {
			return ""
		}
		switch method.Sel.Name {
		case "learn", "deriveCIResults":
			return method.Sel.Name
		case "answer":
			if len(node.Args) == 2 {
				if address, ok := node.Args[1].(*ast.UnaryExpr); ok && address.Op == token.AND {
					return method.Sel.Name
				}
			}
		}
	case *ast.AssignStmt:
		for _, target := range node.Lhs {
			if field, ok := target.(*ast.SelectorExpr); ok && field.Sel.Name == "headCI" {
				return field.Sel.Name
			}
		}
	}
	return ""
}

func callsDecideChecks(node ast.Node) bool {
	call, ok := node.(*ast.CallExpr)
	if !ok {
		return false
	}
	method, ok := call.Fun.(*ast.SelectorExpr)
	return ok && method.Sel.Name == "decideChecks"
}

// The results read and the close's stored run decide with one deciding code, so each takes the
// decision's steps (learn, deriveCIResults, headCI, answer) only through decideChecks: a step one
// path takes alone lets the stored run decide otherwise over unchanged storage.
// If this test fails because it is brittle, delete it.
func TestBothDecisionsTakeTheirStepsThroughDecideChecks(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	files := token.NewFileSet()
	steps := map[string]bool{}
	deciders := map[string]bool{}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			function, ok := decl.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				if callsDecideChecks(node) {
					deciders[function.Name.Name] = true
				}
				step := decisionStep(node)
				if step == "" {
					return true
				}
				if function.Name.Name == "decideChecks" {
					steps[step] = true
				} else {
					t.Errorf("%s: %s takes the decision's step %s itself; take it through decideChecks", files.Position(node.Pos()), function.Name.Name, step)
				}
				return true
			})
		}
	}
	for _, step := range []string{"learn", "deriveCIResults", "headCI", "answer"} {
		if !steps[step] {
			t.Errorf("decideChecks does not take the decision's step %s", step)
		}
	}
	for _, path := range []string{"discoverIssueChecksView", "decideFromStorage"} {
		if !deciders[path] {
			t.Errorf("%s does not decide through decideChecks", path)
		}
	}
}
