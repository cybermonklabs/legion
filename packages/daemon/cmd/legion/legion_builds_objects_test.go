package main

import (
	"go/ast"
	"go/token"
	"go/types"
	"path"
)

// legionObjects resolves each identifier of file to the object it denotes, by a go/types check of
// file alone in which each import is a package that declares nothing (legionNoImports), since the
// walk runs no go command and builds nothing a file imports. So a name that another file of the
// package or an import declares resolves to no object. The check takes an error handler that drops
// each error, because without one it stops at its first, and each such name is one. It evaluates
// no expression past one it gives up on, such as a map literal's value after a key it cannot
// resolve, so a function literal there gets no scope. Each such literal is checked again alone, as
// a function declaration with its signature and body, and so is each literal that such a check
// skips in turn. A name in a literal checked again resolves in the check of the innermost one that
// holds it; where that check finds no object, or only the universe's, which the code around the
// literal can shadow, the check around the literal resolves it. So a name the literal declares is
// its own, scoped as go/types scopes it, and a name it does not declare is the enclosing
// function's. Any other name a check did not reach is looked up in the scope it stands in where it
// is a use. Where it declares something, as a definition, a spec, a parameter, a field or a label
// does, or is a selector's name, it resolves to nothing: the object it would denote is unknown.
func legionObjects(fset *token.FileSet, file *ast.File) func(*ast.Ident) types.Object {
	config := types.Config{Importer: legionNoImports{}, Error: func(error) {}}
	type check struct {
		node  ast.Node
		info  *types.Info
		scope *types.Scope
	}
	checked := func(node ast.Node, of *ast.File) check {
		info := &types.Info{
			Defs:   map[*ast.Ident]types.Object{},
			Uses:   map[*ast.Ident]types.Object{},
			Scopes: map[ast.Node]*types.Scope{},
		}
		pkg, _ := config.Check(file.Name.Name, fset, []*ast.File{of}, info)
		return check{node: node, info: info, scope: pkg.Scope()}
	}
	checks := []check{checked(file, file)}
	// Not a range, which reads the length once: a check of a literal can skip literals of its own.
	for i := 0; i < len(checks); i++ {
		scopes := checks[i].info.Scopes
		ast.Inspect(checks[i].node, func(node ast.Node) bool {
			lit, ok := node.(*ast.FuncLit)
			if !ok || scopes[lit.Type] != nil {
				return true
			}
			decl := &ast.FuncDecl{Name: ast.NewIdent("_"), Type: lit.Type, Body: lit.Body}
			checks = append(checks, checked(lit, &ast.File{Name: file.Name, Decls: []ast.Decl{decl}}))
			return false
		})
	}
	notUses := map[*ast.Ident]bool{}
	mark := func(exprs ...ast.Expr) {
		for _, expr := range exprs {
			if id, ok := expr.(*ast.Ident); ok && id != nil {
				notUses[id] = true
			}
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.SelectorExpr:
			mark(n.Sel)
		case *ast.AssignStmt:
			if n.Tok == token.DEFINE {
				mark(n.Lhs...)
			}
		case *ast.RangeStmt:
			if n.Tok == token.DEFINE {
				mark(n.Key, n.Value)
			}
		case *ast.ValueSpec:
			for _, name := range n.Names {
				mark(name)
			}
		case *ast.Field:
			for _, name := range n.Names {
				mark(name)
			}
		case *ast.TypeSpec:
			mark(n.Name)
		case *ast.LabeledStmt:
			mark(n.Label)
		case *ast.BranchStmt:
			mark(n.Label)
		}
		return true
	})
	return func(id *ast.Ident) types.Object {
		for i := len(checks) - 1; ; i-- {
			c := checks[i]
			if i > 0 && (id.Pos() < c.node.Pos() || id.Pos() >= c.node.End()) {
				continue
			}
			if obj, declared := c.info.Defs[id]; declared {
				return obj
			}
			obj := c.info.Uses[id]
			if obj == nil && !notUses[id] {
				_, obj = c.scope.Innermost(id.Pos()).LookupParent(id.Name, id.Pos())
			}
			if i == 0 || obj != nil && obj.Parent() != types.Universe {
				return obj
			}
		}
	}
}

// legionNoImports imports each path as a complete package that declares nothing, named for the
// path's last element.
type legionNoImports struct{}

func (legionNoImports) Import(importPath string) (*types.Package, error) {
	imported := types.NewPackage(importPath, path.Base(importPath))
	imported.MarkComplete()
	return imported, nil
}
