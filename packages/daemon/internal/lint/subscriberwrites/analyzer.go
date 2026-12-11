// Package subscriberwrites checks subscriber dependencies against their owning module.
package subscriberwrites

import (
	"go/ast"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/lint/layers"
	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{Name: "subscriberwrites", Doc: "restrict subscriber store dependencies", Run: run}

func subscriber(decl *ast.FuncDecl) string {
	if decl.Doc == nil {
		return ""
	}
	for _, comment := range decl.Doc.List {
		parts := strings.Fields(strings.TrimPrefix(comment.Text, "//"))
		if len(parts) == 2 && parts[0] == "legion:subscriber" {
			return parts[1]
		}
	}
	return ""
}

func run(pass *analysis.Pass) (any, error) {
	for _, file := range pass.Files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			owner := subscriber(fn)
			if owner == "" {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if !ok {
					return true
				}
				obj := pass.TypesInfo.Uses[id]
				if obj == nil || obj.Pkg() == nil {
					return true
				}
				rest, ok := strings.CutPrefix(obj.Pkg().Path(), layers.DomainRoot)
				if !ok {
					return true
				}
				parts := strings.Split(rest, "/")
				if len(parts) >= 2 && parts[1] == "store" && parts[0] != owner {
					pass.Reportf(id.Pos(), "subscriber %s references %s store", owner, parts[0])
				}
				return true
			})
		}
	}
	return nil, nil
}
