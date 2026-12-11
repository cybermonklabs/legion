// Package oncommitonly limits commit hooks to the engine and store.
package oncommitonly

import (
	"go/ast"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
)

const root = "github.com/sjawhar/legion/daemon/internal/"

var Analyzer = &analysis.Analyzer{Name: "oncommitonly", Doc: "restrict store commit hooks", Run: run}

func run(pass *analysis.Pass) (any, error) {
	path := pass.Pkg.Path()
	if path == root+"store" || path == root+"engine" || strings.HasPrefix(path, root+"engine/") {
		return nil, nil
	}
	for _, file := range pass.Files {
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var id *ast.Ident
			switch fn := call.Fun.(type) {
			case *ast.Ident:
				id = fn
			case *ast.SelectorExpr:
				id = fn.Sel
			}
			if id == nil {
				return true
			}
			fn, ok := pass.TypesInfo.Uses[id].(*types.Func)
			if ok && fn.Pkg() != nil && fn.Pkg().Path() == root+"store" && fn.Name() == "OnCommit" {
				pass.Reportf(call.Pos(), "store.OnCommit is restricted to the engine")
			}
			return true
		})
	}
	return nil, nil
}
