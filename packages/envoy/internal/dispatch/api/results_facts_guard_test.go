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
// stored run never confirms, so each such read goes through checkFacts.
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
