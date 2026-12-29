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

var ErrNoConstant = errors.New("no constant of that name")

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
