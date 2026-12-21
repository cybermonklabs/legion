//go:build !race

package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// refusalCodeAllowed lists the string literals of internal/dispatch's production code that equal a
// wire name apicode declares and are no refusal of Dispatch's, by file (slash-separated, under
// internal/dispatch) and literal, each with its reason. A Dispatch refusal's code is never
// listed: it is written as the apicode.Code that declares it. An entry that no literal of its
// file matches fails the test, so the list holds no word that has left the code.
var refusalCodeAllowed = map[string]map[string]string{
	"delivery/window_reconcile.go": {
		"NOT_FOUND": "the type of an entry of a GitHub GraphQL answer's errors, GitHub's own word and no refusal of Dispatch's",
	},
	"githubapp/deliveries.go": {
		"RATE_LIMITED": "the type of an entry of a GitHub GraphQL answer's errors, GitHub's own word and no refusal of Dispatch's",
	},
	"githubapp/file_at.go": {
		"NOT_FOUND": "the type of an entry of a GitHub GraphQL answer's errors, GitHub's own word and no refusal of Dispatch's",
	},
	"githubapp/repository_authority.go": {
		"NOT_FOUND": "the type of an entry of a GitHub GraphQL answer's errors, GitHub's own word and no refusal of Dispatch's",
	},
	"githubauthority/authority.go": {
		"INTERNAL": "a repository visibility GitHub answers, GitHub's own word and no refusal of Dispatch's",
	},
}

// refusalCodeLiteral is a string literal that names a wire name where a refusal's code is spelled.
type refusalCodeLiteral struct {
	pos   token.Position
	name  string
	where string
}

// refusalCodeLiterals is each string literal of file that equals one of wireNames and stands as a
// value of a const or var declaration (declaredValueLiterals), as an operand of == or !=, or as a
// case of a switch: the three places a refusal's code was spelled as a string before apicode
// declared every one.
func refusalCodeLiterals(fset *token.FileSet, file *ast.File, wireNames map[string]bool) []refusalCodeLiteral {
	var found []refusalCodeLiteral
	note := func(lit *ast.BasicLit, where string) {
		if lit.Kind != token.STRING {
			return
		}
		if name, err := strconv.Unquote(lit.Value); err == nil && wireNames[name] {
			found = append(found, refusalCodeLiteral{pos: fset.Position(lit.Pos()), name: name, where: where})
		}
	}
	noteExpr := func(expr ast.Expr, where string) {
		if lit, ok := ast.Unparen(expr).(*ast.BasicLit); ok {
			note(lit, where)
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.ValueSpec:
			for _, value := range node.Values {
				declaredValueLiterals(value, func(lit *ast.BasicLit) { note(lit, "the value of a const or var declaration") })
			}
		case *ast.BinaryExpr:
			if node.Op == token.EQL || node.Op == token.NEQ {
				noteExpr(node.X, "an operand of "+node.Op.String())
				noteExpr(node.Y, "an operand of "+node.Op.String())
			}
		case *ast.CaseClause:
			for _, expr := range node.List {
				noteExpr(expr, "a case of a switch")
			}
		}
		return true
	})
	return found
}

// declaredValueLiterals calls note with each string literal that is the value a const or var
// declaration holds: the literal itself, one of the elements (and map keys) of a composite
// literal, and the operand of a conversion to string or []byte (graphQLRateLimitedType's
// []byte("RATE_LIMITED")). A literal that is the argument of any other call is that call's
// business, not the declaration's value, so the route table's descriptions, which name codes
// through replyQuoteDescription("reply_to_block", "INVALID_COMMENT"), are not a spelling of one.
// What a func literal holds is judged where its statements stand. Read from syntax alone, a
// conversion to a type of the package's own is a call like any other.
func declaredValueLiterals(expr ast.Expr, note func(*ast.BasicLit)) {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.BasicLit:
		note(expr)
	case *ast.UnaryExpr:
		declaredValueLiterals(expr.X, note)
	case *ast.CompositeLit:
		for _, element := range expr.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				declaredValueLiterals(pair.Key, note)
				declaredValueLiterals(pair.Value, note)
				continue
			}
			declaredValueLiterals(element, note)
		}
	case *ast.CallExpr:
		if len(expr.Args) != 1 {
			return
		}
		switch fun := expr.Fun.(type) {
		case *ast.ArrayType:
			declaredValueLiterals(expr.Args[0], note)
		case *ast.Ident:
			if fun.Name == "string" {
				declaredValueLiterals(expr.Args[0], note)
			}
		}
	}
}

// declaredWireNames is every wire name apicode declares, under every spelling a code has: the
// name /api/v2 answers, the name /api/v1 answers, a server code's name and a frame code's.
func declaredWireNames() map[string]bool {
	names := map[string]bool{}
	for _, code := range apicode.All() {
		for _, name := range []string{code.Name(), code.V1Name(), code.ServerName(), code.FrameName()} {
			if name != "" {
				names[name] = true
			}
		}
	}
	return names
}

// No production file of internal/dispatch outside apicode spells a refusal's code as a string: a
// constant or variable that holds a wire name, a comparison with one and a case of one are each a
// second declaration of a code that apicode declares, which a rename of the code would leave
// behind. A refusal is written, and a refusal's code is compared, as the apicode.Code (or its
// Name) that declares it. The one word outside apicode that equals a wire name and is no refusal of
// Dispatch's is listed with its reason (refusalCodeAllowed).
func TestNoRefusalCodeStringOutsideApicode(t *testing.T) {
	t.Parallel()
	wireNames := declaredWireNames()
	if len(wireNames) == 0 || !wireNames["NOT_FOUND"] || !wireNames["INVALID_FRAME"] || !wireNames["TEST_HOOK_TIMEOUT"] {
		t.Fatalf("apicode declares %d wire names, none of them NOT_FOUND, INVALID_FRAME and TEST_HOOK_TIMEOUT together", len(wireNames))
	}

	const root = ".." // internal/dispatch, from this package's directory.
	apicodeDir := filepath.Join(root, "api", "apicode")
	allowedUsed := map[string]map[string]bool{}
	files := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if path == apicodeDir || name == "testdata" || name == "node_modules" || (path != root && strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		files++
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		for _, literal := range refusalCodeLiterals(fset, file, wireNames) {
			if _, listed := refusalCodeAllowed[rel][literal.name]; listed {
				if allowedUsed[rel] == nil {
					allowedUsed[rel] = map[string]bool{}
				}
				allowedUsed[rel][literal.name] = true
				continue
			}
			t.Errorf("%s:%d: the string %q, a wire name apicode declares, is %s outside apicode: use the apicode.Code that declares it (Name, V1Name, ServerName or FrameName for its spelling)",
				rel, literal.pos.Line, literal.name, literal.where)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan internal/dispatch: %v", err)
	}
	if files < 100 {
		t.Fatalf("the scan read %d production files of internal/dispatch, want its whole tree", files)
	}
	for rel, literals := range refusalCodeAllowed {
		for name, reason := range literals {
			if reason == "" {
				t.Errorf("the allow list names %q in %s with no reason", name, rel)
			}
			if !allowedUsed[rel][name] {
				t.Errorf("the allow list names %q in %s, which holds no such literal where a code is spelled: remove the entry", name, rel)
			}
		}
	}
}

// The scan reads a file for a wire name as the value of a const or var, an operand of == or !=, or
// a case of a switch, and reads a name written through apicode, or a literal elsewhere, as no
// refusal's spelling.
func TestRefusalCodeLiteralsAreFoundWhereACodeIsSpelled(t *testing.T) {
	t.Parallel()
	wireNames := declaredWireNames()
	for _, test := range []struct {
		what  string
		src   string
		where []string
	}{
		{
			what:  "a const of a wire name",
			src:   `const x = "NOT_FOUND"`,
			where: []string{"the value of a const or var declaration"},
		},
		{
			what:  "a var of a wire name in a function",
			src:   `func f() { var x = "INVALID_FRAME"; _ = x }`,
			where: []string{"the value of a const or var declaration"},
		},
		{
			what:  "a wire name inside a var's value",
			src:   `var x = []byte("RATE_LIMITED")`,
			where: []string{"the value of a const or var declaration"},
		},
		{
			what:  "a wire name in a var's map",
			src:   `var x = map[string]bool{"NOT_FOUND": true}`,
			where: []string{"the value of a const or var declaration"},
		},
		{
			what:  "a wire name converted to a string in a var",
			src:   `var x = string("NOT_FOUND")`,
			where: []string{"the value of a const or var declaration"},
		},
		{
			what:  "a wire name in a var's struct",
			src:   `var x = &row{Code: "NOT_FOUND"}`,
			where: []string{"the value of a const or var declaration"},
		},
		{
			what:  "a comparison with a wire name",
			src:   `func f(s string) bool { return s == "NOT_FOUND" }`,
			where: []string{"an operand of =="},
		},
		{
			what:  "a comparison, the name first",
			src:   `func f(s string) bool { return ("TEST_HOOK_TIMEOUT") != s }`,
			where: []string{"an operand of !="},
		},
		{
			what:  "a case of a switch",
			src:   "func f(s string) { switch s { case \"x\", `NOT_FOUND`: } }",
			where: []string{"a case of a switch"},
		},
		{
			what:  "a comparison with the declared code's name",
			src:   `func f(s string) bool { return s == apicode.NotFound.Name() }`,
			where: nil,
		},
		{
			what:  "a case of the declared code's name",
			src:   `func f(s string) { switch s { case apicode.NotFound.Name(): } }`,
			where: nil,
		},
		{
			what:  "a literal that is no wire name",
			src:   `const x = "NOT_A_CODE"; func f(s string) bool { return s == "not_found" }`,
			where: nil,
		},
		{
			what:  "a wire name in a sentence",
			src:   `const x = "NOT_FOUND is a code"; func f() string { return "NOT_FOUND" }`,
			where: nil,
		},
		{
			what:  "a wire name that is the argument of a call in a var, as a route's description names one",
			src:   `var x = describe("reply_to_block", "INVALID_COMMENT")`,
			where: nil,
		},
		{
			what:  "a wire name returned from a func literal in a var",
			src:   `var x = func() string { return "NOT_FOUND" }`,
			where: nil,
		},
		{
			what:  "a wire name passed to a call, which no writer takes as a code",
			src:   `func f() { log("NOT_FOUND") }`,
			where: nil,
		},
	} {
		t.Run(test.what, func(t *testing.T) {
			t.Parallel()
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "in_memory.go", "package p\n"+test.src, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse %q: %v", test.src, err)
			}
			var got []string
			for _, literal := range refusalCodeLiterals(fset, file, wireNames) {
				got = append(got, literal.where)
			}
			if !slices.Equal(got, test.where) {
				t.Errorf("%q reports %q, want %q", test.src, got, test.where)
			}
		})
	}
}
