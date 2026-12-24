// Command nodespans prints the line span of each declaration, statement, composite-literal
// element and comment group of one Go file, one "kind<TAB>start<TAB>end" line each.
//
// A block statement is left out: its lines belong to the statement or declaration that holds it.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: nodespans FILE")
		os.Exit(2)
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, os.Args[1], nil, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	span := func(kind string, n ast.Node) {
		fmt.Printf("%s\t%d\t%d\n", kind, fset.Position(n.Pos()).Line, fset.Position(n.End()).Line)
	}
	for _, g := range f.Comments {
		span("comment", g)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl, *ast.GenDecl:
			span("decl", n)
		case *ast.BlockStmt:
		case ast.Stmt:
			span("stmt", n)
		case *ast.CompositeLit:
			for _, e := range n.Elts {
				span("elt", e)
			}
		}
		return true
	})
}
