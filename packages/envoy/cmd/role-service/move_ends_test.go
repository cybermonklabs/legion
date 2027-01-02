package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/rolemove"
)

// The ends come from the source of the steps, so a new one without a result fails here.
func TestEachEndThatIsNotDoneHasACodeAndANextStep(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), "../../internal/rolemove/steps.go", nil, 0)
	require.NoError(t, err)
	var ends []rolemove.EndReason
	for _, decl := range file.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.CONST {
			continue
		}
		for _, spec := range group.Specs {
			value := spec.(*ast.ValueSpec)
			if kind, ok := value.Type.(*ast.Ident); !ok || kind.Name != "EndReason" {
				continue
			}
			word, err := strconv.Unquote(value.Values[0].(*ast.BasicLit).Value)
			require.NoError(t, err)
			ends = append(ends, rolemove.EndReason(word))
		}
	}
	require.Contains(t, ends, rolemove.EndDone)
	require.Contains(t, ends, rolemove.EndUnanswered)
	for _, end := range ends {
		if end == rolemove.EndDone {
			continue
		}
		result := resultOf[end]
		require.NotZero(t, result.code, end)
		require.NotEmpty(t, nextStep[result], end)
	}
}
