// Package policyliterals checks policy source for sentence-shaped literals.
package policyliterals

import (
	"go/ast"
	"go/token"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{Name: "policyliterals", Doc: "reject sentences in policy literals", Run: run}
var sentence = regexp.MustCompile(`\p{L}{2,}\s+\p{L}{2,}`)

func run(pass *analysis.Pass) (any, error) {
	if !slices.Contains(strings.Split(pass.Pkg.Path(), "/"), "policy") {
		return nil, nil
	}
	for _, file := range pass.Files {
		ast.Inspect(file, func(n ast.Node) bool {
			literal, ok := n.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			value, err := strconv.Unquote(literal.Value)
			if err == nil && sentence.MatchString(value) {
				pass.Reportf(literal.Pos(), "policy string contains a sentence")
			}
			return true
		})
	}
	return nil, nil
}
