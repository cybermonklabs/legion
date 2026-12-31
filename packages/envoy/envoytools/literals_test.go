package envoytools_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

const copiedLength = 25

var independentLiterals = map[string]string{
	"%s was not called: %d problem": "frozen spec.md R17 row P6 part (a), line 579: a bad input gives `<tool> was not called: N problems`",
}

type literal struct {
	text  string
	where string
}

func foldString(expr ast.Expr) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		text, err := strconv.Unquote(e.Value)
		return text, err == nil
	case *ast.ParenExpr:
		return foldString(e.X)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		left, ok := foldString(e.X)
		if !ok {
			return "", false
		}
		right, ok := foldString(e.Y)
		return left + right, ok
	}
	return "", false
}

func stringLiterals(t *testing.T, dir string, tests bool) []literal {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []literal
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") != tests {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		skip := map[ast.Node]bool{}
		for _, spec := range file.Imports {
			skip[spec.Path] = true
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if n == nil || skip[n] {
				return false
			}
			if field, ok := n.(*ast.Field); ok && field.Tag != nil {
				skip[field.Tag] = true
			}
			expr, ok := n.(ast.Expr)
			if !ok {
				return true
			}
			if text, ok := foldString(expr); ok {
				out = append(out, literal{text, fset.Position(expr.Pos()).String()})
			}
			return true
		})
	}
	return out
}

func copies(code, tests []literal) []string {
	var out []string
	for _, test := range tests {
		if _, ok := independentLiterals[test.text]; ok {
			continue
		}
		for _, c := range code {
			if (len(test.text) >= copiedLength && strings.Contains(c.text, test.text)) || (len(c.text) >= copiedLength && strings.Contains(test.text, c.text)) {
				out = append(out, test.where+" copies "+c.where+": "+strconv.Quote(test.text))
				break
			}
		}
	}
	return out
}

func TestNoTestStringCopiesAStringOfTheCode(t *testing.T) {
	dir := testcheckout.In(t, ".")
	code, tests := stringLiterals(t, dir, false), stringLiterals(t, dir, true)
	if len(code) == 0 || len(tests) == 0 {
		t.Fatalf("%d literals in the code and %d in the tests of %s, so nothing was compared: UNKNOWN", len(code), len(tests), dir)
	}
	for _, found := range copies(code, tests) {
		t.Error(found)
	}
	for text, source := range independentLiterals {
		if source == "" {
			t.Errorf("the exception %q names no independent source", text)
		}
	}
}

func TestTheCopyCheckFindsAPlantedCopy(t *testing.T) {
	dir := t.TempDir()
	long := strings.Repeat("a planted sentence ", 3)
	files := map[string]string{
		"code.go":       "package p\n\nconst sentence = \"" + long + "\" + \"and its tail\"\n",
		"equal_test.go": "package p\n\nconst copied = \"" + long + "and its tail\"\n",
		"part_test.go":  "package p\n\nvar part = \"" + long[:copiedLength] + "\"\n",
		"wider_test.go": "package p\n\nvar wider = `before " + long + "and its tail after`\n",
		"short_test.go": "package p\n\nvar short = \"" + long[:copiedLength-1] + "\"\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	found := copies(stringLiterals(t, dir, false), stringLiterals(t, dir, true))
	for _, want := range []string{"equal_test.go", "part_test.go", "wider_test.go"} {
		if !strings.Contains(strings.Join(found, "\n"), want) {
			t.Errorf("the check missed the planted copy in %s; found %q", want, found)
		}
	}
	if strings.Contains(strings.Join(found, "\n"), "short_test.go") {
		t.Errorf("the check flagged a string of %d characters, under its length; found %q", copiedLength-1, found)
	}
}
