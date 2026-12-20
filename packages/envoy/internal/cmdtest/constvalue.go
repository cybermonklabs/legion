package cmdtest

import (
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
)

// ErrNoConstant is what ConstValue's error wraps when the file declares no constant of the name
// with a value of its own: the constant was renamed or removed, rather than written in a form that
// does not evaluate.
var ErrNoConstant = errors.New("no constant of that name")

// ConstValue is the value of the constant named name in the Go file at path, which it parses and
// evaluates. A command's test that holds a number the infra module copies by hand reads the copy
// with it: that module (packages/envoy/infra) is a Go module of its own, which no command imports,
// so the test reads the constant out of its source.
//
// The constant's expression is evaluated in the universe scope, so a copy that is still a constant
// expression of literals is read whatever its spelling (10 + 5 + 13, or 28), and one that names
// something of its own package is an error rather than a value skipped in silence. A spec that
// carries no value - a line of a const block that repeats the one above it, as an iota run does -
// is no expression to evaluate, so it reads as the name being absent (ErrNoConstant) rather than as
// the previous line's. A file that cannot be read or parsed is an error too.
func ConstValue(path, name string) (constant.Value, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	expr := constExpr(file, name)
	if expr == nil {
		return nil, fmt.Errorf("%s declares %w: %s", path, ErrNoConstant, name)
	}
	text := types.ExprString(expr)
	evaluated, err := types.Eval(fset, nil, token.NoPos, text)
	if err != nil {
		return nil, fmt.Errorf("%s declares %s = %s, which is no constant expression of literals: %w", path, name, text, err)
	}
	if evaluated.Value == nil {
		return nil, fmt.Errorf("%s declares %s = %s, which has no constant value", path, name, text)
	}
	return evaluated.Value, nil
}

// constExpr is the expression the constant named name is declared with in file, or nil when the
// file declares no constant of that name with a value of its own.
func constExpr(file *ast.File, name string) ast.Expr {
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			valueSpec, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, ident := range valueSpec.Names {
				if ident.Name == name && i < len(valueSpec.Values) {
					return valueSpec.Values[i]
				}
			}
		}
	}
	return nil
}
